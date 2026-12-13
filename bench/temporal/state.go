package temporal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
	metricstest "go.temporal.io/server/common/metrics/metricstest"
)

// State is what this bench considers worth watching during a run: the server's own backlog and pending counts, and the rate at which it is completing tasks.
type State struct {
	// Backlog is the sum of the matching backlog gauges across priorities.
	Backlog float64
	Pending float64
	// TaskRate is tasks completed per millisecond since the previous sample.
	TaskRate float64
	// Started and Completed are cumulative: starts the server accepted, and completions the client has
	// seen, at this instant. They only ever grow, so they can be plotted and can never be judged.
	Started          int
	Completed        int
	PersistReq       uint64
	PersistErr       uint64
	PersistLatencyMs float64
	// Offered and Goodput are the bucket since the previous sample: workflows started, and workflows
	// that completed successfully. Goodput is a workflow's success, not an activity attempt's, so a
	// zombie attempt whose result the server discards does not count.
	Offered     int
	Goodput     int
	Throughput  int
	ZombieSlots int
	DSInFlight  int
	// Attempts is the activity attempts begun since the previous sample.
	Attempts int
	// HasDownstream says this sample came from the downstream arm: only then do the new
	// offered/attempts buckets belong in the record, so every other arm's series stay as they were.
	HasDownstream bool
	DSP50Ms       int64
	DSP99Ms       int64
}

// Values renders the state as the named scalars the regime channel compares.
func (s State) Values() map[string]float64 {
	return map[string]float64{
		"task_rate": s.TaskRate,
	}
}

func (s State) Recorded() map[string]float64 {
	out := map[string]float64{
		"backlog":   s.Backlog,
		"pending":   s.Pending,
		"started":   float64(s.Started),
		"completed": float64(s.Completed),
		// The persistence path. Q4 shows persistence appears when this path is starved, so a run has to carry
		// its own record of how hard the path was working and how slow it was.
		"persistence_requests":   float64(s.PersistReq),
		"persistence_errors":     float64(s.PersistErr),
		"persistence_latency_ms": s.PersistLatencyMs,
		// The downstream arm's panel. Goodput, throughput and the gauges are recorded for every arm
		// (zero outside the downstream world); offered and attempts are the arm's own load buckets, so
		// they are added only there and no other arm's series move.
		"goodput":             float64(s.Goodput),
		"throughput":          float64(s.Throughput),
		"zombie_slots":        float64(s.ZombieSlots),
		"downstream_inflight": float64(s.DSInFlight),
		"downstream_p50_ms":   float64(s.DSP50Ms),
		"downstream_p99_ms":   float64(s.DSP99Ms),
	}
	if s.HasDownstream {
		out["offered"] = float64(s.Offered)
		out["attempts"] = float64(s.Attempts)
	}
	return out
}

// readState pulls one instant of the state out of a capture snapshot.
func (s *System) readState(snap metricstest.CaptureSnapshot, dtMs int64) (State, uint64, bool, bool) {
	backlog, liveBacklog := s.backlogGauge.level(snap["approximate_backlog_count"])
	pending, livePending := s.pendingGauge.level(snap["pending_tasks"])
	if !liveBacklog {
		backlog = s.backlogLast
	}
	if !livePending {
		pending = s.pendingLast
	}
	st := State{Backlog: backlog, Pending: pending, Started: s.runCount()}
	st.PersistReq = sumRecordings(snap, "persistence_requests")
	st.PersistErr = sumRecordings(snap, "persistence_errors")
	st.PersistLatencyMs = maxRecording(snap, "persistence_latency")
	if s.res != nil {
		st.Completed = s.res.Completed
	}
	total := sumRecordings(snap, "task_count")
	if s.havePrev && dtMs > 0 && total >= s.prevTotal {
		st.TaskRate = float64(total-s.prevTotal) / float64(dtMs)
	}
	return st, total, liveBacklog, livePending
}

// gaugeRead is one gauge's reading state across samples: each series' last value, and how far into the capture's append-ordered slice it has already been read.
type gaugeRead struct {
	processed int
	last      map[string]float64
}

// level sums the last value of every series that emitted since the previous call, and reports whether any did.
func (g *gaugeRead) level(recs []*metricstest.CapturedRecording) (float64, bool) {
	if g.processed > len(recs) {
		*g = gaugeRead{} // the capture was replaced under us; start over rather than mis-slice
	}
	if g.last == nil {
		g.last = make(map[string]float64, 8)
	}
	grew := make(map[string]bool, 8)
	for _, rec := range recs[g.processed:] {
		key := seriesKey(rec.Tags)
		g.last[key] = metricFloat(rec.Value)
		grew[key] = true
	}
	g.processed = len(recs)
	if len(grew) == 0 {
		return 0, false
	}
	var sum float64
	for key := range grew {
		sum += g.last[key]
	}
	return sum, true
}

// seriesKey is one gauge series' identity: every tag, in a stable order.
func seriesKey(tags map[string]string) string {
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(tags[k])
		b.WriteByte(';')
	}
	return b.String()
}

// sumRecordings totals a counter, which the capture records once per increment.
func sumRecordings(snap metricstest.CaptureSnapshot, name string) uint64 {
	var sum uint64
	for _, rec := range snap[name] {
		sum += uint64(metricFloat(rec.Value))
	}
	return sum
}

// maxRecording is the slowest series' last value -- for a timer, the worst operation the capture last saw.
// Summing would be meaningless for a duration, and the last value of one series is only one operation's read.
func maxRecording(snap metricstest.CaptureSnapshot, name string) float64 {
	var max float64
	for _, rec := range snap[name] {
		if v := metricFloat(rec.Value); v > max {
			max = v
		}
	}
	return max
}

// metricFloat reads a captured value as a float. An unhandled type reads 0, which is
// the honest answer for a metric this bench does not know how to interpret.
func metricFloat(v any) float64 {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case uint32:
		return float64(x)
	case uint64:
		return float64(x)
	case float32:
		return float64(x)
	case float64:
		return x
	case time.Duration:
		return float64(x) / float64(time.Millisecond)
	default:
		return 0
	}
}

// sample records one instant of the state for the regime channel.
func (s *System) sample(atMs int64) {
	if s.captured == nil {
		return
	}
	if s.cfg.CallerTimeoutMs > 0 {
		return
	}
	if atMs-s.prevAtMs < s.cfg.sampleEveryMs() && s.havePrev {
		return
	}
	snap := s.captured.Snapshot()
	dt := atMs - s.prevAtMs
	st, total, liveBacklog, livePending := s.readState(snap, dt)
	started, successes := s.progress()
	st.Started = started
	st.Offered = started - s.prevStarted
	st.Goodput = successes - s.prevSuccesses
	st.HasDownstream = downstreamHub != nil
	if downstreamHub != nil {
		st.Throughput = 0
		g := downstreamHub.gauge()
		st.Throughput = g.Throughput
		st.Attempts = g.Attempts - s.prevAttempts
		s.prevAttempts = g.Attempts
		st.ZombieSlots, st.DSInFlight = g.ZombieSlots, g.InFlight
		st.DSP50Ms, st.DSP99Ms = g.P50Ms, g.P99Ms
		// The same instant, in the arm's own series: the gauge the brief asks for at 1 s is read here at the
		// bench's sampling cadence (100 ms), which is finer, and stamped on the run's clock.
		downstreamHub.observe(atMs)
	}
	s.prevStarted, s.prevSuccesses = started, successes
	s.prevTotal, s.prevAtMs, s.havePrev = total, atMs, true
	if livePending {
		s.pendingLast = st.Pending
	}
	if liveBacklog {
		s.backlogLast = st.Backlog
	}
	if st.Backlog > s.backlogPeak {
		s.backlogPeak = st.Backlog
	}
	if liveBacklog {
		s.backlogSeen = true
	}
	s.samples = append(s.samples, runner.Sample{AtMs: atMs, Values: st.Values(), Recorded: st.Recorded()})
	s.writeProgress(atMs, st)
}

// Samples is the state series the regime channel judges.
func (s *System) Samples() []runner.Sample {
	if s.stopIndex > len(s.samples) {
		return s.samples
	}
	return s.samples[:s.stopIndex]
}

func (s *System) writeProgress(atMs int64, st State) {
	if s.runDir == "" {
		return
	}
	p := struct {
		VirtualMs   int64   `json:"virtual_ms"`
		Goodput     int     `json:"goodput"`
		Throughput  int     `json:"throughput"`
		Attempts    int     `json:"attempts"`
		ZombieSlots int     `json:"zombie_slots"`
		BusySlots   int     `json:"busy_slots"`
		InFlight    int     `json:"downstream_inflight"`
		P50Ms       int64   `json:"p50_ms"`
		P99Ms       int64   `json:"p99_ms"`
		Backlog     float64 `json:"backlog"`
	}{atMs, st.Goodput, st.Throughput, 0, st.ZombieSlots, st.DSInFlight, st.DSInFlight, st.DSP50Ms, st.DSP99Ms, st.Backlog}
	if d := downstreamHub; d != nil {
		d.mu.Lock()
		p.Attempts = d.attempts
		d.mu.Unlock()
	}
	b, err := json.Marshal(p)
	if err != nil {
		return
	}
	s.progressLines = append(s.progressLines, b)
}

// writeProgressLog flushes the buffered progress after the world has stopped.
// Writing it from writeProgress would put a host file operation inside the
// live bubble, where its wall latency is a host input to the synctest schedule.
func (s *System) writeProgressLog(t *testing.T) {
	if s.runDir == "" || len(s.progressLines) == 0 {
		return
	}
	var buf strings.Builder
	for _, b := range s.progressLines {
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(s.runDir, "progress.jsonl"), []byte(buf.String()), 0o644); err != nil {
		t.Logf("progress.jsonl: %v", err)
	}
}
