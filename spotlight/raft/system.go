package raft

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hraft "github.com/hashicorp/raft"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// This is the raft bench: a real hashicorp/raft cluster, N nodes, in-memory stores and a REAL loopback transport, in the runner's bubble.

const (
	// applyTimeout is how long one Apply waits for its entry to commit.
	applyTimeout = 2 * time.Second
	// leaderWait bounds the wait for an election or for the cluster to converge.
	leaderWait = 10 * time.Second
	// applyAttempts caps the retries of one command whose leader changed under it. The join path retries the
	// same failure 8 times, so the two phases now behave alike instead of one hiding what the other reports.
	applyAttempts = 8
	// pollMs is the sampling cadence while the run works.
	pollMs = 5
	// driveBoundMs bounds the whole work phase.
	driveBoundMs = 120_000
)

// node is one running raft node.
type node struct {
	id   hraft.ServerID
	addr hraft.ServerAddress
	fsm  *FSM
	raft *hraft.Raft
	// store is the CONCRETE in-memory store: raft wants the same object as both a LogStore and a
	// StableStore, and only the concrete type satisfies both.
	store    *hraft.InmemStore
	logStore hraft.LogStore
	snaps    hraft.SnapshotStore
	trans    *hraft.NetworkTransport
	owned    transportCloser
}

// System is one raft cluster: the nodes, the send recorder, and the run's record.
type logRing struct {
	mu  sync.Mutex
	buf []byte
	max int
	now func() int64
}

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.now != nil {
		r.buf = append(r.buf, []byte(fmt.Sprintf("t=%dms ", r.now()))...)
	}
	r.buf = append(r.buf, p...)
	if r.max > 0 && len(r.buf) > r.max {
		r.buf = r.buf[len(r.buf)-r.max:]
	}
	return len(p), nil
}

func (r *logRing) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
}

// RaftLog returns the captured tail of raft's log (see logRing).
func (s *System) RaftLog() string {
	if s.logs == nil {
		return ""
	}
	return s.logs.String()
}

type System struct {
	cfg               Config
	logs              *logRing
	nodes             []*node
	rec               *sendRecorder
	obs               *Observation
	leadershipChanges int
	applied           int
	ran               bool
	convergeChecked   bool
	converged         bool
	convergeErr       error
	runStart          time.Time
	diag              map[string]any
	gate              *gate
	gates             []*gateTransport
	gatesByID         map[hraft.ServerID]*gateTransport
	stores            map[hraft.ServerID]*blockableStore
	// messages are the message-site wrappers, one per node, in node order, so a test can install the
	// receiver-side guard after NewRaft (the guard needs the raft instance, which needs the transport).
	messages []*messageTransport
	// owned are the transports this bench opened, in creation order, so teardown closes every listener
	// even on a bring-up failure that never reached s.nodes.
	owned []transportCloser
}

// transportCloser is the part of a raft transport this bench owns: its listener and its goroutines.
type transportCloser interface{ Close() error }

const (
	// transportPoolSize is raft's per-peer connection pool (hashicorp/raft's own TCP default).
	transportPoolSize = 5
	transportTimeout  = 10 * time.Second
)

// transportLog is where raft's own transport writes.
func transportLog() io.Writer {
	if strings.EqualFold(envOr("RAFT_LOG", "ERROR"), "ERROR") {
		return io.Discard
	}
	return os.Stderr
}

type seamStream struct {
	net.Listener
	mu       sync.Mutex
	accepted []net.Conn
	closed   bool
}

func newSeamStream(addr string) (*seamStream, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return &seamStream{Listener: ln}, nil
}

// Accept records the connection, because Close has to end it.
func (s *seamStream) Accept() (net.Conn, error) {
	c, err := s.Listener.Accept()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		_ = c.Close()
		return nil, net.ErrClosed
	}
	s.accepted = append(s.accepted, c)
	return c, nil
}

// Close ends the listener AND every connection it accepted. Idempotent: the connected-run teardown calls it
// once per node, and raft may have closed some peers already.
func (s *seamStream) Close() error {
	s.mu.Lock()
	s.closed = true
	conns := s.accepted
	s.accepted = nil
	s.mu.Unlock()
	err := s.Listener.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	return err
}

// Dial reaches a peer THROUGH the seam: net.DialTimeout funnels into (*net.Dialer).DialContext, which is
// one of the two functions the seam splices.
func (s *seamStream) Dial(address hraft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("tcp", string(address), timeout)
}

// traceStep prints a bring-up step's virtual elapsed time when RAFT_TRACE is set.
func (s *System) traceStep(step string) {
	if os.Getenv("RAFT_TRACE") == "" {
		return
	}
	fmt.Printf("RTRACE step=%s at_ms=%d\n", step, time.Since(s.runStart).Milliseconds())
}

// leaderChangeRetryable reports whether a join error is a transient leader change that the join loop retries.
func leaderChangeRetryable(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "leadership lost") ||
		strings.Contains(err.Error(), "node is not the leader")
}

// Build is the ONE way this world comes up: N nodes over in-memory transports, one bootstrapped, the
// rest joined through the leader, then a leader waited for.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()
	if cfg.Nodes < 1 {
		return nil, fmt.Errorf("raft: nodes must be >= 1, got %d", cfg.Nodes)
	}

	rec := &sendRecorder{}
	s := &System{cfg: cfg, rec: rec, runStart: time.Now(), gate: newGate(), logs: &logRing{max: 1 << 20}}
	s.logs.now = func() int64 { return time.Since(s.runStart).Milliseconds() }

	type pending struct {
		n    *node
		hcfg *hraft.Config
	}
	pend := make([]pending, 0, cfg.Nodes+cfg.Nonvoters)
	for i := 0; i < cfg.Nodes+cfg.Nonvoters; i++ {
		id := hraft.ServerID(fmt.Sprintf("node-%d", i))
		stream, err := newSeamStream("127.0.0.1:0")
		if err != nil {
			s.shutdown()
			return nil, fmt.Errorf("raft: listener for %s: %w", id, err)
		}
		trans := hraft.NewNetworkTransport(stream, transportPoolSize, transportTimeout, transportLog())
		s.owned = append(s.owned, trans)
		addr := trans.LocalAddr()

		hcfg := hraft.DefaultConfig()
		hcfg.LocalID = id
		hcfg.LogLevel = envOr("RAFT_LOG", "ERROR")
		// Always capture raft's own words; the level decides how much is said. The study needs WARN.
		hcfg.LogOutput = s.logs
		hcfg.HeartbeatTimeout = time.Duration(cfg.HeartbeatMs) * time.Millisecond
		hcfg.ElectionTimeout = time.Duration(cfg.ElectionMs) * time.Millisecond
		hcfg.CommitTimeout = time.Duration(cfg.CommitMs) * time.Millisecond
		hcfg.LeaderLeaseTimeout = time.Duration(cfg.LeaseMs) * time.Millisecond
		hcfg.PreVoteDisabled = cfg.PreVoteDisabled
		if cfg.SnapshotThreshold > 0 {
			hcfg.SnapshotThreshold = uint64(cfg.SnapshotThreshold)
			hcfg.TrailingLogs = uint64(cfg.TrailingLogs)
			hcfg.SnapshotInterval = 100 * time.Millisecond
		} else {
			hcfg.SnapshotThreshold = 1<<63 - 1
			hcfg.SnapshotInterval = time.Hour
			hcfg.TrailingLogs = 1<<63 - 1
		}

		store := hraft.NewInmemStore()
		// The LogStore is the blockable wrapper (a no-op unless stalled): blocking it is the #666 disk stall,
		// and the StableStore stays the plain store so terms/votes still persist.
		bs := &blockableStore{InmemStore: store}
		if s.stores == nil {
			s.stores = make(map[hraft.ServerID]*blockableStore)
		}
		s.stores[id] = bs
		snaps := hraft.SnapshotStore(hraft.NewInmemSnapshotStore())
		pend = append(pend, pending{
			n:    &node{id: id, addr: addr, fsm: NewFSM(), store: store, logStore: bs, snaps: snaps, trans: trans},
			hcfg: hcfg,
		})
	}

	for i := range pend {
		wrapped := &countingTransport{NetworkTransport: pend[i].n.trans, rec: rec}
		// The peer gate sits UNDER the message site, so a node marked unavailable is invisible to
		// raft's own traffic in both directions (a partition of the PROCESS, not of a packet).
		gt := newGateTransport(wrapped, s.gate, pend[i].n.id)
		s.gates = append(s.gates, gt)
		if s.gatesByID == nil {
			s.gatesByID = make(map[hraft.ServerID]*gateTransport)
		}
		s.gatesByID[pend[i].n.id] = gt
		gated := hraft.Transport(gt)
		var transport hraft.Transport = gated
		if e.Schedule != nil {
			mt := &messageTransport{
				Transport: gated,
				sched:     e.Schedule,
				now: func() core.SimTime {
					return core.SimTime(time.Since(s.runStart).Milliseconds())
				},
			}
			s.messages = append(s.messages, mt)
			transport = mt
		}
		if i == 0 {
			conf := hraft.Configuration{Servers: []hraft.Server{{
				Suffrage: hraft.Voter, ID: pend[i].n.id, Address: pend[i].n.addr,
			}}}
			if err := hraft.BootstrapCluster(pend[i].hcfg, pend[i].n.logStore, pend[i].n.store,
				pend[i].n.snaps, transport, conf); err != nil {
				s.shutdown()
				return nil, fmt.Errorf("raft: bootstrap %s: %w", pend[i].n.id, err)
			}
		}
		r, err := hraft.NewRaft(pend[i].hcfg, pend[i].n.fsm, pend[i].n.logStore, pend[i].n.store,
			pend[i].n.snaps, transport)
		if err != nil {
			s.shutdown()
			return nil, fmt.Errorf("raft: NewRaft %s: %w", pend[i].n.id, err)
		}
		pend[i].n.raft = r
		if i < len(s.messages) {
			node := pend[i].n
			s.messages[i].isLeader = func() bool { return node.raft.State() == hraft.Leader }
		}
		s.nodes = append(s.nodes, pend[i].n)
	}

	s.traceStep("before-first-waitLeader")
	if _, err := s.waitLeader(); err != nil {
		s.shutdown()
		return nil, fmt.Errorf("raft: %w", err)
	}
	s.traceStep("after-first-waitLeader")
	for i := 1; i < cfg.Nodes+cfg.Nonvoters; i++ {
		joined := false
		var lastErr error
		for attempt := 0; attempt < 8 && !joined; attempt++ {
			s.traceStep(fmt.Sprintf("join-%d-attempt-%d-waitLeader", i, attempt))
			leader, err := s.waitLeader()
			if err != nil {
				lastErr = err
				break
			}
			s.traceStep(fmt.Sprintf("join-%d-attempt-%d-AddVoter", i, attempt))
			if i < cfg.Nodes {
				lastErr = leader.raft.AddVoter(s.nodes[i].id, s.nodes[i].addr, 0, leaderWait).Error()
			} else {
				lastErr = leader.raft.AddNonvoter(s.nodes[i].id, s.nodes[i].addr, 0, leaderWait).Error()
			}
			if lastErr == nil {
				joined = true
			} else if !leaderChangeRetryable(lastErr) {
				break
			}
		}
		s.traceStep(fmt.Sprintf("joined-%d", i))
		if !joined {
			// Report what every node says about itself before giving up. "No leader" alone does not say
			// whether the cluster is split across terms, waiting on a dead peer, or never started.
			states := make([]string, 0, len(s.nodes))
			for _, n := range s.nodes {
				states = append(states, fmt.Sprintf("%s(state=%s term=%d last=%d applied=%d leader=%q)",
					n.id, n.raft.State(), n.raft.CurrentTerm(), n.raft.LastIndex(), n.raft.AppliedIndex(), n.raft.Leader()))
			}
			s.shutdown()
			return nil, fmt.Errorf("raft: joining %s: %w; cluster: %s", s.nodes[i].id, lastErr, strings.Join(states, " "))
		}
	}
	// The configuration change needs a majority, so the leader is re-established once all voters are
	// known; and every node must have caught up before the run means anything.
	if err := s.waitConverged(); err != nil {
		s.shutdown()
		return nil, fmt.Errorf("raft: %w", err)
	}
	return s, nil
}

// Drive applies the run's commands through the leader, sampling every node as it goes.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	s.sample(0)
	for i := 0; i < s.cfg.Commands; i++ {
		var (
			applied  bool
			lastErr  error
			lastLead string
		)
		for attempt := 0; attempt < applyAttempts && !applied; attempt++ {
			leader, err := s.waitLeader()
			if err != nil {
				lastErr = err
				break
			}
			lastLead = string(leader.id)
			future := leader.raft.Apply([]byte(fmt.Sprintf("cmd-%05d", i)), applyTimeout)
			if lastErr = future.Error(); lastErr == nil {
				applied = true
				break
			}
			if !leaderChangeRetryable(lastErr) {
				break
			}
			s.leadershipChanges++
		}
		if !applied {
			return fmt.Errorf("raft: apply %d through %s: %w (leadership changes so far: %d)",
				i, lastLead, lastErr, s.leadershipChanges)
		}
		s.applied++
		s.sample(time.Since(s.runStart).Milliseconds())
	}
	// Every command committed on the leader, so wait for the followers to apply them before reading the
	// record: a snapshot taken mid-catch-up would report a divergence that is only lag.
	s.convergeChecked = true
	s.converged = true
	if err := s.waitConverged(); err != nil {
		s.converged = false
		s.convergeErr = err
		t.Logf("raft: convergence: %v", err)
	}
	s.sample(time.Since(s.runStart).Milliseconds())
	s.obs = s.assemble()
	s.ran = true
	return nil
}

// waitLeader waits, on the virtual clock, for a node to report itself leader.
func (s *System) waitLeader() (*node, error) {
	for waited := time.Duration(0); waited < leaderWait; waited += pollMs * time.Millisecond {
		for _, n := range s.nodes {
			if n.raft.State() == hraft.Leader {
				return n, nil
			}
		}
		time.Sleep(pollMs * time.Millisecond)
	}
	return nil, errors.New("no node became leader")
}

func (s *System) waitConverged() error {
	for waited := time.Duration(0); waited < leaderWait; waited += pollMs * time.Millisecond {
		leader, err := s.waitLeader()
		if err != nil {
			return err
		}
		want := leader.raft.AppliedIndex()
		converged := true
		for _, n := range s.nodes {
			if n.raft.AppliedIndex() < want {
				converged = false
				break
			}
		}
		if converged {
			return nil
		}
		time.Sleep(pollMs * time.Millisecond)
	}
	return errors.New("the cluster did not converge within the bound")
}

// sample records every node's own view at one instant.
func (s *System) sample(atMs int64) {
	smp := Sample{AtMs: atMs}
	for _, n := range s.nodes {
		stats := n.raft.Stats()
		applied, hash := n.fsm.LenHash()
		smp.Nodes = append(smp.Nodes, NodeSample{
			ID:           string(n.id),
			Term:         n.raft.CurrentTerm(),
			Leader:       s.idForAddr(string(n.raft.Leader())),
			LastIndex:    n.raft.LastIndex(),
			CommitIndex:  statUint(stats, "commit_index"),
			AppliedIndex: applied,
			FSMHash:      hash,
		})
	}
	s.obs = &Observation{Series: append(s.obsSeries(), smp)}
}

// idForAddr maps a raft peer ADDRESS to the node ID this bench knows it by, and returns the address unchanged when it names no node of this cluster.
func (s *System) idForAddr(addr string) string {
	if addr == "" {
		return ""
	}
	for _, n := range s.nodes {
		if string(n.addr) == addr {
			return string(n.id)
		}
	}
	return addr
}

func (s *System) RegimeSamples() []runner.Sample {
	series := s.obsSeries()
	out := make([]runner.Sample, 0, len(series))
	for _, smp := range series {
		if len(smp.Nodes) == 0 {
			out = append(out, runner.Sample{AtMs: smp.AtMs})
			continue
		}
		beliefs := map[string]struct{}{}
		hashes := map[uint64]struct{}{}
		selfDeclared := 0
		var maxTerm uint64
		minApplied, maxApplied := smp.Nodes[0].AppliedIndex, smp.Nodes[0].AppliedIndex
		for _, n := range smp.Nodes {
			if n.Leader != "" {
				beliefs[n.Leader] = struct{}{}
			}
			if n.Leader == n.ID {
				selfDeclared++
			}
			hashes[n.FSMHash] = struct{}{}
			if n.Term > maxTerm {
				maxTerm = n.Term
			}
			if n.AppliedIndex < minApplied {
				minApplied = n.AppliedIndex
			}
			if n.AppliedIndex > maxApplied {
				maxApplied = n.AppliedIndex
			}
		}
		spread := maxApplied - minApplied
		diverged := 0.0
		if spread == 0 && len(hashes) > 1 {
			diverged = 1
		}
		out = append(out, runner.Sample{AtMs: smp.AtMs, Values: map[string]float64{
			"self_declared":  float64(selfDeclared),
			"leader_beliefs": float64(len(beliefs)),
			"max_term":       float64(maxTerm),
			"applied_spread": float64(spread),
			"fsm_variants":   float64(len(hashes)),
			"fsm_diverged":   diverged,
		}})
	}
	return out
}

// obsSeries is the samples recorded so far (nil before the record exists).
func (s *System) obsSeries() []Sample {
	if s.obs == nil {
		return nil
	}
	return s.obs.Series
}

// assemble takes the end-of-run record: each node's position, its raw log, and whether its committed
// prefix agrees with the rest.
func (s *System) assemble() *Observation {
	obs := &Observation{Series: s.obsSeries(), Commands: s.cfg.Commands, LeaderApplied: s.applied,
		SnapshotSends: s.rec.snapshot(), Converged: s.convergeChecked && s.converged}
	if s.convergeErr != nil {
		obs.ConvergeErr = s.convergeErr.Error()
	}

	for _, n := range s.nodes {
		stats := n.raft.Stats()
		rec := NodeRecord{
			ID:           string(n.id),
			Leader:       s.idForAddr(string(n.raft.Leader())),
			Term:         n.raft.CurrentTerm(),
			LastIndex:    n.raft.LastIndex(),
			CommitIndex:  statUint(stats, "commit_index"),
			AppliedIndex: n.raft.AppliedIndex(),
			PrefixOK:     true,
		}
		rec.RaftLog, rec.LogCapped = readLog(n.store, rec.AppliedIndex)
		obs.Nodes = append(obs.Nodes, rec)
	}

	seen := map[uint64]LogEntry{}
	for i := range obs.Nodes {
		n := &obs.Nodes[i]
		for _, e := range n.RaftLog {
			if e.Index > n.AppliedIndex {
				break // the committed prefix ends here; the rest is a suffix raft may still truncate
			}
			prev, ok := seen[e.Index]
			if !ok {
				seen[e.Index] = e
				continue
			}
			if prev.Term != e.Term || prev.Hash != e.Hash {
				n.PrefixOK = false
			}
		}
	}
	return obs
}

// readLog reads a node's raw log from its store, up to LogCap entries, reporting whether it was capped.
func readLog(store hraft.LogStore, upTo uint64) ([]LogEntry, bool) {
	first, err := store.FirstIndex()
	if err != nil {
		return nil, false
	}
	last, err := store.LastIndex()
	if err != nil {
		return nil, false
	}
	if upTo > 0 && upTo < last {
		last = upTo
	}
	capped := false
	if last >= first && last-first+1 > LogCap {
		last = first + LogCap - 1
		capped = true
	}
	var out []LogEntry
	for i := first; i <= last; i++ {
		var l hraft.Log
		if err := store.GetLog(i, &l); err != nil {
			break
		}
		out = append(out, LogEntry{Index: l.Index, Term: l.Term, Hash: hashBytes(l.Data)})
	}
	return out, capped
}

// statUint reads one field of raft's own status report, which reports every numeric as a string.
func statUint(stats map[string]string, key string) uint64 {
	v, err := strconv.ParseUint(stats[key], 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// Describe names the world this seed drew, and — once the run has happened — what it did.
func (s *System) Describe() string {
	out := s.cfg.String()
	if !s.ran || s.obs == nil {
		return out
	}
	leaders := 0
	for _, n := range s.obs.Nodes {
		if n.Leader == n.ID {
			leaders++
		}
	}
	return fmt.Sprintf("%s applied=%d leaders=%d samples=%d snapshot_sends=%d virtual_ms=%d",
		out, s.obs.LeaderApplied, leaders, len(s.obs.Series), len(s.obs.SnapshotSends),
		time.Since(s.runStart).Milliseconds())
}

func (s *System) Stop(t *testing.T) {
	t.Helper()
	s.shutdown()
}

// shutdown stops every node that was started, then closes the listeners.
func (s *System) SetLogDelay(id hraft.ServerID, ms int) {
	if b := s.stores[id]; b != nil {
		b.delay.Store(int64(ms))
	}
}

func (s *System) StallLog(id hraft.ServerID, on bool) {
	if b := s.stores[id]; b != nil {
		b.stall(on)
	}
}

func (s *System) shutdown() {
	// Release every stalled store FIRST: a blocked GetLog is a raft goroutine that would never exit.
	for _, b := range s.stores {
		b.stall(false)
	}
	for _, n := range s.nodes {
		if n == nil || n.raft == nil {
			continue
		}
		if err := n.raft.Shutdown().Error(); err != nil {
			continue
		}
	}
	// The gate goes after raft: forwarding must stop only once nothing is reading, and the consumer
	// channel must never be closed underneath raft's main loop.
	s.CloseGate()
	for _, c := range s.owned {
		_ = c.Close()
	}
	s.owned = nil
}

// envOr reads an environment variable, or returns the default when it is unset or empty.
func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// Summary is what only this bench can read. It is deliberately NOT the whole observation: the raw logs
// are up to LogCap entries per node, and a row that carried them would be a dump rather than a datum.
func (s *System) Summary() map[string]any {
	out := map[string]any{
		"nodes": len(s.nodes),
		// The run's own duration in VIRTUAL ms: a measurement of the system, not of the harness
		// (the harness's cost is the runner's wall_ms), and a cost table has to keep them apart.
		"virtual_ms":     time.Since(s.runStart).Milliseconds(),
		"applied":        s.applied,
		"commands":       s.cfg.Commands,
		"snapshot_sends": len(s.rec.snapshot()),
		// The number a sustained delay actually produces. Zero in a quiet run, and the point of the retry
		// above: the run still reports its verdicts, and the churn is a measurement rather than a dead cell.
		"leadership_changes": s.leadershipChanges,
	}
	if s.obs == nil {
		return out
	}
	nodes := make([]map[string]any, 0, len(s.obs.Nodes))
	for _, n := range s.obs.Nodes {
		nodes = append(nodes, map[string]any{
			"id": n.ID, "term": n.Term, "leader": n.Leader,
			"last_index": n.LastIndex, "applied": n.AppliedIndex,
			"log_entries": len(n.RaftLog), "prefix_ok": n.PrefixOK,
		})
	}
	out["nodes_seen"] = nodes
	out["samples"] = len(s.obs.Series)
	for k, v := range s.diag {
		out[k] = v
	}
	return out
}

// Envelope is this bench's IDENTITY, and it is deliberately narrower than its Summary.
func (s *System) Envelope() string {
	var b strings.Builder
	fmt.Fprintf(&b, "world nodes=%d heartbeat_ms=%d election_ms=%d commit_ms=%d lease_ms=%d commands=%d\n",
		s.cfg.Nodes, s.cfg.HeartbeatMs, s.cfg.ElectionMs, s.cfg.CommitMs, s.cfg.LeaseMs, s.cfg.Commands)
	fmt.Fprintf(&b, "applied=%d\n", s.applied)
	if s.obs != nil && len(s.obs.Series) > 0 {
		last := s.obs.Series[len(s.obs.Series)-1]
		nodes := append([]NodeSample(nil), last.Nodes...)
		sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
		for _, n := range nodes {
			fmt.Fprintf(&b, "%s applied=%d fsm=%x\n", n.ID, n.AppliedIndex, n.FSMHash)
		}
	}
	return b.String()
}

type messageTransport struct {
	hraft.Transport
	sched *faults.Schedule
	now   func() core.SimTime
	guard func() bool
	// isLeader answers the guard's question for THIS node; wired after NewRaft.
	isLeader func() bool
	// dropped counts copies the guard suppressed, so a run can prove the guard was the difference.
	dropped atomic.Int64
}

func (t *messageTransport) TimeoutNow(id hraft.ServerID, addr hraft.ServerAddress,
	req *hraft.TimeoutNowRequest, resp *hraft.TimeoutNowResponse) error {
	if t.sched == nil {
		return t.Transport.TimeoutNow(id, addr, req, resp)
	}
	at := t.now()
	view := t.sched.At(faults.SiteMessage)

	if _, dup := view.HitKind(at, "timeout-now", faults.Duplicate); !dup {
		// A Delay is a MAGNITUDE, not an event decision: HitKind never answers for it, Magnitude
		// does (sampler.go). So the bare-Delay shape asks Magnitude for the offset and sleeps.
		if m, ok := view.Magnitude(at, "timeout-now"); ok && m.Offset > 0 {
			time.Sleep(time.Duration(m.Offset.Int64()) * time.Millisecond)
		}
		return t.Transport.TimeoutNow(id, addr, req, resp)
	}

	fault, _ := view.HitKind(at, "timeout-now", faults.Duplicate)
	if err := t.Transport.TimeoutNow(id, addr, req, resp); err != nil {
		return err
	}
	m, _ := view.Magnitude(at, "timeout-now")
	spacing := time.Duration(m.Offset.Int64()) * time.Millisecond
	if spacing <= 0 {
		spacing = time.Millisecond
	}
	copies := fault.Repeat
	if copies < 2 {
		copies = 2
	}
	replay := *req
	for i := uint64(2); i <= copies; i++ {
		wait := spacing * time.Duration(i-1)
		time.AfterFunc(wait, func() {
			if t.guard != nil && t.guard() {
				t.dropped.Add(1)
				return
			}
			_ = t.Transport.TimeoutNow(id, addr, &replay, &hraft.TimeoutNowResponse{})
		})
	}
	return nil
}
