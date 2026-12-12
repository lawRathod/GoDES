package runner

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/fake"
)

// TestBuildTimelineCarriesGridLinksAndEvents is the multi-node contract: one
// line per node per 100ms step, the link's share on its sender's lane, and the
// event kinds a crash and a pause need to be shaded and labelled.
func TestBuildTimelineCarriesGridLinksAndEvents(t *testing.T) {
	now := int64(0)
	obs := newNetObserver(func() int64 { return now })
	obs.OnWrite(fake.WriteObs{Conn: "a:1", Peer: "b:2", Len: 10})
	obs.mu.Lock()
	obs.links["a:1 -> b:2"].node = "m0"
	obs.mu.Unlock()
	now = 100
	obs.OnDial(fake.DialObs{Node: "m0", Peer: "b:2"})
	obs.OnReset(fake.ResetObs{Link: "a:1 -> b:2", From: "m0", To: "m1"})

	disk := &armDisk{clock: func() time.Duration { return 100 * time.Millisecond }, syncs: map[string][]int64{}}
	disk.noteSync("m0")

	ledger := rtseam.CPULedger{
		BucketNs: 100 * time.Millisecond.Nanoseconds(),
		Buckets:  2000,
		Nodes: []rtseam.CPUNode{
			{Index: 0},
			{Index: 1, BusyPs: 2_000_000_000, Series: []uint64{2_000_000_000, 0}},
		},
	}
	sched := rtseam.SchedLedger{
		BucketNs: 100 * time.Millisecond.Nanoseconds(),
		Buckets:  2000,
		Nodes: []rtseam.SchedNode{{
			Index:      1,
			LastBucket: 1,
			Runnable:   []uint32{3, 0},
			Wait: [][rtseam.WaitKinds]uint32{
				{1, 0, 0, 2, 0, 0},
				{0, 1, 0, 3, 1, 0},
			},
			Timers: []uint32{0, 4},
		}},
	}
	rec := Record{
		Bench: "x", Seed: 1, Arm: "quiet", Profile: "quiet",
		Nodes: []NodeRecord{{Name: "m0", Index: 1}},
		CPU:   &CPU{HorizonMs: 200},
		Phases: []Phase{
			{Name: "fault/transport.write/drop", StartMs: 0, EndMs: 100},
			{Name: "fault/node/crash.host", StartMs: 100, EndMs: 200},
		},
	}
	b, err := buildTimeline(rec, obs, disk, ledger, sched)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 1+4+4 { // meta, two lanes x two steps, four events
		t.Fatalf("timeline has %d lines, want 9:\n%s", len(lines), b)
	}
	var meta timelineMeta
	mustLine(t, lines[0], &meta)
	if meta.Schema != timelineSchema || meta.GridMs != 100 || meta.SpanMs != 200 {
		t.Fatalf("meta = %+v, want schema %s, 100ms grid, 200ms span", meta, timelineSchema)
	}
	if len(meta.Nodes) != 2 || meta.Nodes[0].Name != "harness" || meta.Nodes[1].Name != "m0" || meta.Nodes[1].Index != 1 {
		t.Fatalf("meta nodes = %+v, want harness then m0 index 1", meta.Nodes)
	}
	for _, sig := range []string{"cpu_busy", "messages", "bytes", "dials", "resets", "fsync", "runnable", "blocked", "timers"} {
		if !slices.Contains(meta.Signals, sig) {
			t.Errorf("signals = %v, want %q", meta.Signals, sig)
		}
	}

	var s0, harness, s1 timelineSample
	mustLine(t, lines[1], &harness)
	mustLine(t, lines[2], &s0)
	mustLine(t, lines[3], &harness)
	mustLine(t, lines[4], &s1)
	if s0.AtMs != 0 || s0.Node != "m0" || s0.CPUBusyMs != 2 || s0.Messages != 1 || s0.Bytes != 10 {
		t.Fatalf("first m0 sample = %+v, want at 0, 2ms CPU, 1 message of 10 bytes", s0)
	}
	if s0.Runnable != 3 || s0.Blocked == nil || s0.Blocked.Chan != 1 || s0.Blocked.Net != 2 || s0.TimersFired != 0 {
		t.Fatalf("first m0 goroutine sample = %+v blocked=%+v, want runnable 3, 1 chan + 2 net blocked", s0, s0.Blocked)
	}
	if s1.AtMs != 100 || s1.Node != "m0" || s1.Dials != 1 || s1.Resets != 1 || s1.Fsyncs != 1 {
		t.Fatalf("second m0 sample = %+v, want at 100 with 1 dial, 1 reset, 1 fsync", s1)
	}
	if s1.Runnable != 0 || s1.Blocked == nil || s1.Blocked.Select != 1 || s1.Blocked.Net != 3 || s1.Blocked.Timer != 1 || s1.TimersFired != 4 {
		t.Fatalf("second m0 goroutine sample = %+v blocked=%+v, want 1 select + 3 net + 1 timer blocked and 4 timers fired", s1, s1.Blocked)
	}
	if len(s1.Links) != 1 || s1.Links[0].Resets != 1 || s1.Links[0].Link != "a:1 -> b:2" {
		t.Fatalf("second m0 sample links = %+v, want the reset on a:1 -> b:2", s1.Links)
	}

	kinds := map[string]int{}
	for _, line := range lines[3:] {
		var e timelineEvent
		mustLine(t, line, &e)
		kinds[e.Kind]++
	}
	for _, k := range []string{"fault.begin", "fault.end", "crash", "restart"} {
		if kinds[k] == 0 {
			t.Errorf("event kinds = %v, want %q", kinds, k)
		}
	}

	// The same finished evidence must produce the same bytes: the file is
	// compared across processes, so a map iteration order must not reach it.
	again, err := buildTimeline(rec, obs, disk, ledger, sched)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, again) {
		t.Fatal("two builds of the same evidence differ")
	}

	// The timeline is not a record field: it cannot move the fingerprint the
	// determinism command compares.
	rec.Checks = []CheckRecord{{Name: "ok", State: "PASS"}}
	before := fingerprintOf(rec)
	rec.timeline = b
	if after := fingerprintOf(rec); after != before {
		t.Fatalf("fingerprint moved when the timeline was attached: %s -> %s", before, after)
	}
	row, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(row, []byte("timeline")) {
		t.Fatalf("record JSON carries the timeline: %s", row)
	}
}

// TestTimelineSpanUsesTheRunNotTheLedgersCapacity pins the workerpool-shaped
// case: the CPU ledger has 2000 buckets (200 s), but a 71ms run must not write a
// 200 s timeline.
func TestTimelineSpanUsesTheRunNotTheLedgersCapacity(t *testing.T) {
	rec := Record{CPU: &CPU{HorizonMs: 71}}
	ledger := rtseam.CPULedger{BucketNs: 100 * time.Millisecond.Nanoseconds(), Buckets: 2000,
		Nodes: []rtseam.CPUNode{{Index: 0, Series: []uint64{1_000_000}}}}
	buckets, span, truncated := timelineSpan(rec, nil, nil, ledger, rtseam.SchedLedger{})
	if truncated || buckets != 1 || span != 100 {
		t.Fatalf("span = %dms in %d bucket(s), truncated=%v; want 100ms in 1, not the ledger's capacity", span, buckets, truncated)
	}
	rec.CPU.HorizonMs = 61_000
	buckets, span, truncated = timelineSpan(rec, nil, nil, ledger, rtseam.SchedLedger{})
	if truncated || buckets != 610 || span != 61_000 {
		t.Fatalf("61s run = %dms in %d bucket(s), truncated=%v; want the timeline's own 100ms grid", span, buckets, truncated)
	}
	rec.CPU.HorizonMs = 201_000
	buckets, span, truncated = timelineSpan(rec, nil, nil, ledger, rtseam.SchedLedger{})
	if !truncated || buckets != timelineMaxBuckets || span != timelineMaxBuckets*netBucketMs {
		t.Fatalf("201s run = %dms in %d bucket(s), truncated=%v; want a stated %d-bucket cap", span, buckets, truncated, timelineMaxBuckets)
	}
}

func mustLine(t *testing.T, line string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(line), v); err != nil {
		t.Fatalf("decoding %q: %v", line, err)
	}
}

// TestEmitRowWritesTimelineBesideTheRecord is the sink contract: a row with a
// timeline gets both files in the same run directory, and a row without one
// (a failure row written before the evidence exists) writes only record.json.
func TestEmitRowWritesTimelineBesideTheRecord(t *testing.T) {
	dir := t.TempDir()
	row := Record{
		Bench: "x", Seed: 1, Arm: "quiet", Profile: "quiet", Outcome: "ran",
		RunDir: dir, Checks: []CheckRecord{{Name: "ok", State: "PASS"}},
		timeline: []byte("{\"type\":\"meta\"}\n"),
	}
	if err := emitRow(row); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"record.json", TimelineFileName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bare := Record{Bench: "x", Seed: 1, Arm: "quiet", Profile: "quiet", Outcome: "ran", RunDir: t.TempDir(),
		Checks: []CheckRecord{{Name: "ok", State: "PASS"}}}
	if err := emitRow(bare); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bare.RunDir, TimelineFileName)); !os.IsNotExist(err) {
		t.Errorf("a row without a timeline wrote one: %v", err)
	}
}
