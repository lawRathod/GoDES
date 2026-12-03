package raft

import (
	"encoding/json"
	"hash/fnv"
	"io"
	"sort"
	"sync"

	hraft "github.com/hashicorp/raft"
)

// LogEntry is one raw raft log entry, reduced to the slot raft's Log Matching property is about: where
// it sits (index), which term authored it, and a fingerprint of its content.
type LogEntry struct {
	Index uint64
	Term  uint64
	Hash  uint64
}

// NodeRecord is one node seen once, at the end of the run: the node's own view of who leads, its raw
// log, and whether its committed prefix agrees with the rest of the cluster.
type NodeRecord struct {
	// ID is the node's identity ("node-0"), and Leader is who the node believes leads — its own ID when
	// it believes it leads itself, which is what single_leader counts.
	ID     string
	Leader string
	// Term, LastIndex, CommitIndex and AppliedIndex are the node's own raft position, from its own
	// status report.
	Term         uint64
	LastIndex    uint64
	CommitIndex  uint64
	AppliedIndex uint64
	// RaftLog is the node's raw log, capped (LogCap) so a long run cannot turn the record into a dump.
	RaftLog []LogEntry
	// LogCapped records that the log was truncated at LogCap, so a check that reads the whole log knows
	// it is reading a prefix.
	LogCapped bool
	// PrefixOK reports whether every COMMITTED entry this node holds agrees with the other nodes' at the
	// same index. Computed from the committed prefixes, never from a count.
	PrefixOK bool
}

// NodeSample is one node at one instant.
type NodeSample struct {
	ID           string
	Term         uint64
	Leader       string
	LastIndex    uint64
	CommitIndex  uint64
	AppliedIndex uint64
	// FSMHash fingerprints what the node has APPLIED. AppliedIndex alone cannot see an applied entry
	// being replaced rather than appended; the hash can.
	FSMHash uint64
}

// Sample is every node at one instant.
type Sample struct {
	AtMs  int64
	Nodes []NodeSample
}

// SnapshotSend is how many times one snapshot index was sent to one follower.
type SnapshotSend struct {
	To    string
	Index uint64
	Sends int
}

// Observation is one run's record.
type Observation struct {
	// Nodes is every node at the end of the run, in node order.
	Nodes []NodeRecord
	// Series is the sampling that happened while the run ran, in order.
	Series []Sample
	// SnapshotSends is one row per (target, index) a snapshot was sent for.
	SnapshotSends []SnapshotSend
	// Commands is how many entries the run asked for, and LeaderApplied how many the leader committed.
	Commands      int
	LeaderApplied int
	Converged     bool
	ConvergeErr   string
}

// LogCap bounds how much of a node's raw log is carried into the record.
const LogCap = 2000

// sendRecorder counts InstallSnapshot sends, keyed by (target, index). Observation only: every call is
// forwarded untouched, and nothing it records feeds a decision.
type sendRecorder struct {
	mu    sync.Mutex
	sends map[sendKey]int
}

type sendKey struct {
	to    string
	index uint64
}

func (r *sendRecorder) note(to hraft.ServerAddress, index uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sends == nil {
		r.sends = map[sendKey]int{}
	}
	r.sends[sendKey{to: string(to), index: index}]++
}

// snapshot renders the counts as rows, sorted by target and index so two runs compare line for line.
func (r *sendRecorder) snapshot() []SnapshotSend {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]SnapshotSend, 0, len(r.sends))
	for k, n := range r.sends {
		out = append(out, SnapshotSend{To: k.to, Index: k.index, Sends: n})
	}
	sortSends(out)
	return out
}

// countingTransport is a raft Transport that forwards everything and counts InstallSnapshot sends.
type countingTransport struct {
	*hraft.NetworkTransport
	rec *sendRecorder
}

func (t *countingTransport) InstallSnapshot(id hraft.ServerID, target hraft.ServerAddress,
	args *hraft.InstallSnapshotRequest, resp *hraft.InstallSnapshotResponse, data io.Reader) error {
	t.rec.note(target, args.LastLogIndex)
	return t.NetworkTransport.InstallSnapshot(id, target, args, resp, data)
}

var (
	_ hraft.WithPreVote = (*countingTransport)(nil)
	_ hraft.WithClose   = (*countingTransport)(nil)
)

// FSM is the in-memory state machine every applied command lands in: an ordered slice of the applied
// command bytes.
type FSM struct {
	mu   sync.Mutex
	logs [][]byte
}

var _ hraft.FSM = (*FSM)(nil)

// NewFSM returns an empty FSM.
func NewFSM() *FSM { return &FSM{} }

// Apply appends a COPY of the command and returns the new entry count.
func (f *FSM) Apply(l *hraft.Log) interface{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, append([]byte(nil), l.Data...))
	return len(f.logs)
}

// Len is how many entries have been applied.
func (f *FSM) Len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.logs)
}

// LenHash reads the applied length and the content fingerprint under ONE lock, and they must be read together.
func (f *FSM) LenHash() (uint64, uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := fnv.New64a()
	for _, l := range f.logs {
		_, _ = h.Write(l)
		_, _ = h.Write([]byte{0})
	}
	return uint64(len(f.logs)), h.Sum64()
}

// Snapshot captures the applied log.
func (f *FSM) Snapshot() (hraft.FSMSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]byte, len(f.logs))
	for i, l := range f.logs {
		out[i] = append([]byte(nil), l...)
	}
	return &fsmSnapshot{logs: out}, nil
}

// Restore replaces the applied log from a snapshot reader.
func (f *FSM) Restore(r io.ReadCloser) error {
	defer r.Close()
	var logs [][]byte
	if err := json.NewDecoder(r).Decode(&logs); err != nil {
		return err
	}
	f.mu.Lock()
	f.logs = logs
	f.mu.Unlock()
	return nil
}

// Applied returns a copy of the applied commands, in commit order.
func (f *FSM) Applied() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]byte, len(f.logs))
	for i, l := range f.logs {
		out[i] = append([]byte(nil), l...)
	}
	return out
}

// fsmSnapshot is one captured FSM state.
type fsmSnapshot struct {
	logs [][]byte
}

func (s *fsmSnapshot) Persist(sink hraft.SnapshotSink) error {
	if err := json.NewEncoder(sink).Encode(s.logs); err != nil {
		_ = sink.Cancel()
		return err
	}
	return sink.Close()
}

func (s *fsmSnapshot) Release() {}

// hashBytes is the per-entry fingerprint the raw-log record carries.
func hashBytes(b []byte) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64()
}

// sortSends orders the snapshot rows so two runs compare line for line.
func sortSends(rows []SnapshotSend) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].To != rows[j].To {
			return rows[i].To < rows[j].To
		}
		return rows[i].Index < rows[j].Index
	})
}
