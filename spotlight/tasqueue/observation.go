package tasqueue

import (
	"context"
	"sort"
	"strings"
	"sync"

	tasq "github.com/kalbhor/tasqueue/v2"
	"github.com/vmihailenco/msgpack/v5"
)

// jobMsgPrefix is the results-store key prefix for per-job status rows (Tasqueue/jobs.go "job:msg:").
const jobMsgPrefix = "job:msg:"

// The two terminal verdicts a results backend can be asked to record.
const (
	VerdictSuccess = "success"
	VerdictFailed  = "failed"
)

// TerminalWrite is one write to the results backend: which job, and the verdict.
type TerminalWrite struct {
	ID      string
	Verdict string
}

// Observation is one run's per-ID record, assembled from the server's own writes, the queue's own state, and the handler entries the harness counts.
type DepthPoint struct {
	AtMs  int64
	Depth int64
}

type Observation struct {
	// Admitted is every job ID whose status row was written, i.e. accepted by the
	// server before it reached the broker.
	Admitted []string
	// Completed and Failed are the terminal partition.
	Completed []string
	Failed    []string
	// QueuedAtEnd is what the broker still held when the run ended.
	QueuedAtEnd []string
	Dispatched  []string
	// Attempts is the handler entries per job ID: the only place a retry is
	// visible, since the results backend keeps one terminal row per job.
	Attempts    map[string]int
	InFlightMax int
	// MaxDepth is the deepest the queue got, and Backpressure how many arrival
	// ticks could not be placed because it was full.
	MaxDepth        int64
	Backpressure    int
	PendingReported bool
	terminal        *recorder
}

// TerminalWrites returns every terminal verdict the results backend recorded, in write order — including writes that landed after the run's frozen partition.
func (o *Observation) TerminalWrites() []TerminalWrite {
	if o == nil || o.terminal == nil {
		return nil
	}
	return o.terminal.terminalWrites()
}

// Resolved is what the run accounted for: a terminal row of either kind. There is no third bucket:
// a job arrives, runs, and terminates, and anything else is either still on the queue or vanished.
func (o *Observation) Resolved() []string {
	return union(o.Completed, o.Failed)
}

// HasWriteRecord reports whether this observation came from a run that wrapped the results backend's terminal writes.
func (o *Observation) HasWriteRecord() bool { return o != nil && o.terminal != nil }

// Vanished reports the admitted jobs in no bucket at all: not terminal, not dropped, not still queued, never dispatched, never entered.
func (o *Observation) Vanished() []string {
	queued := set(o.QueuedAtEnd)
	var out []string
	for _, id := range o.Admitted {
		if inSet(o.Completed, id) || inSet(o.Failed, id) {
			continue
		}
		if _, ok := queued[id]; ok {
			continue
		}
		if o.Attempts[id] > 0 {
			continue // entered at least once: in flight when the run ended
		}
		if inSet(o.Dispatched, id) {
			continue // handed to the server's work channel, not yet entered
		}
		out = append(out, id)
	}
	return out
}

// Retried reports whether any job ran more than one attempt.
func (o *Observation) Retried() bool {
	for _, n := range o.Attempts {
		if n > 1 {
			return true
		}
	}
	return false
}

// recorder accumulates a run's observation.
type recorder struct {
	mu          sync.Mutex
	admitted    map[string]struct{}
	dispatched  map[string]struct{}
	attempts    map[string]int
	inflight    map[string]int
	inflightMax map[string]int
	maxDepth    int64
	depth       []DepthPoint
	terminal    []TerminalWrite
}

func newRecorder() *recorder {
	return &recorder{
		admitted:    map[string]struct{}{},
		dispatched:  map[string]struct{}{},
		attempts:    map[string]int{},
		inflight:    map[string]int{},
		inflightMax: map[string]int{},
	}
}

// observeRow records the accept universe from a status row.
func (r *recorder) observeRow(payload []byte) {
	var jm tasq.JobMessage
	if err := msgpack.Unmarshal(payload, &jm); err != nil {
		return
	}
	if jm.Meta.ID == "" || jm.Job == nil {
		return
	}
	r.mu.Lock()
	r.admitted[jm.Meta.ID] = struct{}{}
	r.mu.Unlock()
}

// noteDispatched records one message the transport handed to the server's work
// channel. Recorded BEFORE the forward, so it means "handed on", not "received".
func (r *recorder) noteDispatched(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.dispatched[id] = struct{}{}
	r.mu.Unlock()
}

// noteAttempt records one handler entry for a job ID.
func (r *recorder) noteAttempt(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.attempts[id]++
	r.mu.Unlock()
}

// admittedCount is how many distinct jobs the server has accepted so far.
func (r *recorder) admittedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.admitted)
}

// noteEnter records the start of one handler execution for a job, keeping the deepest overlap
// that job ever reached.
func (r *recorder) noteEnter(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.inflight[id]++
	if r.inflight[id] > r.inflightMax[id] {
		r.inflightMax[id] = r.inflight[id]
	}
	r.mu.Unlock()
}

// noteExit records the end of one handler execution for a job.
func (r *recorder) noteExit(id string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.inflight[id]--
	r.mu.Unlock()
}

// noteDepthAt records the queue's depth at one instant: the running maximum for the record, and the instant in the series the regime channel reads.
func (r *recorder) noteDepthAt(atMs int64, depth int) {
	r.mu.Lock()
	if int64(depth) > r.maxDepth {
		r.maxDepth = int64(depth)
	}
	r.depth = append(r.depth, DepthPoint{AtMs: atMs, Depth: int64(depth)})
	r.mu.Unlock()
}

// depthSeries is the recorded depth series, for the regime channel.
func (r *recorder) depthSeries() []DepthPoint {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]DepthPoint(nil), r.depth...)
}

// noteTerminal records one terminal write.
func (r *recorder) noteTerminal(id, verdict string) {
	if id == "" {
		return
	}
	r.mu.Lock()
	r.terminal = append(r.terminal, TerminalWrite{ID: id, Verdict: verdict})
	r.mu.Unlock()
}

// terminalWrites returns a copy of the terminal-write record, in write order.
func (r *recorder) terminalWrites() []TerminalWrite {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]TerminalWrite, len(r.terminal))
	copy(out, r.terminal)
	return out
}

func sortedCopy(ids []string) []string {
	out := nonEmpty(ids)
	sort.Strings(out)
	return out
}

// observation assembles the sorted record, taking the run-end queue contents from
// the caller (the broker snapshot is the authoritative remainder).
func (r *recorder) observation(completed, failed, queued []string, backpressure int,
	pendingReported bool) *Observation {
	r.mu.Lock()
	defer r.mu.Unlock()

	attempts := make(map[string]int, len(r.attempts))
	for id, n := range r.attempts {
		attempts[id] = n
	}
	// The deepest overlap over ANY job: one is the serialized baseline, more is an attempt running
	// beside the attempt that replaced it.
	inFlightMax := 0
	for _, n := range r.inflightMax {
		if n > inFlightMax {
			inFlightMax = n
		}
	}
	return &Observation{
		Admitted:        sortedKeys(r.admitted),
		Completed:       sortedCopy(completed),
		Failed:          sortedCopy(failed),
		QueuedAtEnd:     sortedCopy(queued),
		Dispatched:      sortedKeys(r.dispatched),
		Attempts:        attempts,
		InFlightMax:     inFlightMax,
		MaxDepth:        r.maxDepth,
		Backpressure:    backpressure,
		PendingReported: pendingReported,
		terminal:        r,
	}
}

// resultRecorder wraps the results backend so the accept universe is observed at the server's own status writes.
type resultRecorder struct {
	tasq.Results
	rec *recorder
}

// Set intercepts the status rows (job:msg:<ID>) and delegates everything else
// (JobCtx.Save rows are keyed by the raw job ID).
func (r *resultRecorder) Set(ctx context.Context, key string, b []byte) error {
	if strings.HasPrefix(key, jobMsgPrefix) {
		r.rec.observeRow(b)
	}
	return r.Results.Set(ctx, key, b)
}

// SetSuccess and SetFailed are the terminal writes.
func (r *resultRecorder) SetSuccess(ctx context.Context, id string) error {
	r.rec.noteTerminal(id, VerdictSuccess)
	return r.Results.SetSuccess(ctx, id)
}

func (r *resultRecorder) SetFailed(ctx context.Context, id string) error {
	r.rec.noteTerminal(id, VerdictFailed)
	return r.Results.SetFailed(ctx, id)
}

// decodedID extracts the job ID from an enqueued message, so the handoff proxy can
// attribute a dispatch without asking the server.
func decodedID(msg []byte) string {
	var jm tasq.JobMessage
	if err := msgpack.Unmarshal(msg, &jm); err != nil {
		return ""
	}
	return jm.Meta.ID
}

// set, inSet, union and sortedKeys are small set helpers over sorted or unsorted
// slices. They are used on read paths only, and none of them iterate a map.
func set(ids []string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

func inSet(ids []string, id string) bool {
	i := sort.SearchStrings(ids, id)
	return i < len(ids) && ids[i] == id
}

func union(a, b []string) []string {
	out := append(append([]string(nil), a...), b...)
	sort.Strings(out)
	return dedupe(out)
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, id := range sorted {
		if i == 0 || id != sorted[i-1] {
			out = append(out, id)
		}
	}
	return out
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

type dispatchBroker struct {
	tasq.Broker
	rec *recorder
}

func (b *dispatchBroker) Consume(ctx context.Context, work chan []byte, queue string) {
	proxied := make(chan []byte)
	go func() {
		for msg := range proxied {
			b.rec.noteDispatched(decodedID(msg))
			work <- msg
		}
		close(work)
	}()
	b.Broker.Consume(ctx, proxied, queue)
}

// nonEmpty drops the empty strings the in-memory results backend leaves at the head of every returned
// slice.
func nonEmpty(ids []string) []string {
	out := ids[:0:0]
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}
