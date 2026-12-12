package runner

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// TestWedgeVerdictFailsByDefaultAndRecusesWhenExpected pins the owner's
// decision: a wedge fails the run unless the bench declared it expects to
// stall, and then the same evidence is NA.
func TestWedgeVerdictFailsByDefaultAndRecusesWhenExpected(t *testing.T) {
	w := &Wedge{
		Reason: "deadlock",
		AtMs:   80,
		Nodes: []WedgeNode{
			{Node: "n1", Index: 1, Goroutines: []WedgeGoroutine{{Goroutine: 7, Wait: "sync.Mutex.Lock", On: "mutex"}}},
			{Node: "n2", Index: 2, Goroutines: []WedgeGoroutine{{Goroutine: 8, Wait: "sync.Mutex.Lock", On: "mutex"}}},
		},
	}
	if v := wedgeVerdict(w, false); v.Name != "no_wedge" || v.State != Fail {
		t.Fatalf("default verdict = %s/%s, want no_wedge/FAIL", v.Name, v.State)
	}
	if v := wedgeVerdict(w, true); v.Name != "no_wedge" || v.State != Na {
		t.Fatalf("declared-stall verdict = %s/%s, want no_wedge/NA", v.Name, v.State)
	}
	if detail := wedgeSummary(w); !strings.Contains(detail, "2 goroutine(s) on 2 node(s)") {
		t.Fatalf("summary = %q, want the goroutine and node counts", detail)
	}
}

// TestWedgeOnClassifiesWaitReasons is the record reader's short answer to
// "blocked on what": channel, mutex, select and a net read are named from the
// wait reason, and the park frame is the fallback.
func TestWedgeOnClassifiesWaitReasons(t *testing.T) {
	cases := []struct{ wait, in, want string }{
		{"chan receive", "runtime.chanrecv", "channel"},
		{"chan send (durable)", "runtime.chansend", "channel"},
		{"select (no cases)", "runtime.block", "select"},
		{"select", "runtime.selectgo", "select"},
		{"sync.Mutex.Lock", "runtime.semacquire1", "mutex"},
		{"sync.RWMutex.RLock", "runtime.semacquire1", "mutex"},
		{"IO wait", "runtime.netpollblock", "net"},
		{"IO wait", "syscall.Read", "io"},
		{"sleep", "time.Sleep", "timer"},
		{"sync.WaitGroup.Wait", "sync.(*WaitGroup).Wait", "waitgroup"},
		{"", "runtime.selectgo", "select"},
		{"", "runtime.gopark", "other"},
	}
	for _, c := range cases {
		if got := wedgeOn(c.wait, c.in); got != c.want {
			t.Errorf("wedgeOn(%q, %q) = %q, want %q", c.wait, c.in, got, c.want)
		}
	}
}

// TestWedgeFromCaptureSortsNodesAndGoroutines keeps the block deterministic:
// node index ascending, goroutine id ascending inside a node, and the virtual
// wait duration in milliseconds.
func TestWedgeFromCaptureSortsNodesAndGoroutines(t *testing.T) {
	got := wedgeFromCapture(rtseam.WedgeCapture{
		Kind: rtseam.WedgeDeadlock,
		Now:  80 * time.Millisecond,
		Rows: []rtseam.WedgeRow{
			{Goroutine: 9, Node: 2, Status: 1, Blocked: 0, BlockedAt: 80 * time.Millisecond},
			{Goroutine: 8, Node: 1, Status: 1, Blocked: 50 * time.Millisecond, BlockedAt: 30 * time.Millisecond},
			{Goroutine: 7, Node: 1, Status: 1, Blocked: 50 * time.Millisecond, BlockedAt: 30 * time.Millisecond},
		},
	})
	if got.Reason != "deadlock" || got.AtMs != 80 {
		t.Fatalf("block header = %s at %dms, want deadlock at 80ms", got.Reason, got.AtMs)
	}
	if len(got.Nodes) != 2 || got.Nodes[0].Index != 1 || got.Nodes[1].Index != 2 {
		t.Fatalf("nodes = %+v, want index 1 then 2", got.Nodes)
	}
	first := got.Nodes[0].Goroutines
	if len(first) != 2 || first[0].Goroutine != 7 || first[1].Goroutine != 8 {
		t.Fatalf("node 1 goroutines = %+v, want 7 then 8", first)
	}
	if first[0].BlockedMs != 50 || first[0].BlockedAtMs != 30 {
		t.Fatalf("node 1 duration = %dms since %dms, want 50 since 30", first[0].BlockedMs, first[0].BlockedAtMs)
	}
}

// TestWedgeFromCaptureNamesTheTeardownVariant pins the split the record reader
// sees: a main-exited capture is a teardown leak, not a deadlock.
func TestWedgeFromCaptureNamesTheTeardownVariant(t *testing.T) {
	got := wedgeFromCapture(rtseam.WedgeCapture{
		Kind: rtseam.WedgeDeadlockMainExited,
		Now:  12720 * time.Millisecond,
	})
	if got.Reason != "teardown" {
		t.Fatalf("reason = %q, want teardown", got.Reason)
	}
	if !strings.Contains(got.Detail, "main goroutine exited") {
		t.Fatalf("detail = %q, want the main-goroutine-exited account", got.Detail)
	}
}

// TestWedgeFileTrimsKnownRoots keeps a record portable: GOROOT is stripped to
// its src-relative path and the checkout to its repository-relative path.
func TestWedgeFileTrimsKnownRoots(t *testing.T) {
	if goroot := runtime.GOROOT(); goroot != "" {
		got := wedgeFile(filepath.Join(goroot, "src", "runtime", "chan.go"))
		if got != "runtime/chan.go" {
			t.Fatalf("GOROOT file = %q, want runtime/chan.go", got)
		}
	}
	if wedgeRepoRoot != "" {
		got := wedgeFile(filepath.Join(wedgeRepoRoot, "runner", "wedge.go"))
		if got != "runner/wedge.go" {
			t.Fatalf("checkout file = %q, want runner/wedge.go", got)
		}
	}
	if got := wedgeFile("/some/unknown/place/service.go"); got != "service.go" {
		t.Fatalf("unknown file = %q, want its base name", got)
	}
}

// TestLiveDeadlockStillFailsNoWedge is the failing control for the teardown
// split: a body that hangs before returning keeps the no_wedge failure. If a
// live block is ever routed to the teardown judgment, this test fails.
func TestLiveDeadlockStillFailsNoWedge(t *testing.T) {
	live := &Wedge{
		Reason: "deadlock",
		AtMs:   80,
		Nodes: []WedgeNode{{Index: 0, Goroutines: []WedgeGoroutine{
			{Goroutine: 7, State: "waiting", Wait: "chan receive (durable)", On: "channel", In: "runtime.chanrecv", BlockedMs: 80},
		}}},
	}
	got := deadlockVerdicts(live, false)
	if len(got) != 1 || got[0].Name != "no_wedge" || got[0].State != Fail {
		t.Fatalf("live deadlock verdicts = %+v, want one no_wedge/FAIL", got)
	}
	for _, v := range got {
		if v.Name == "no_teardown_leak" {
			t.Fatalf("a live deadlock was reported as a teardown leak: %+v", v)
		}
	}
}

// TestTeardownLeakPassesNoWedge keeps the evidence but not the false failure:
// the body returned, so the leftovers are an NA on no_teardown_leak and
// no_wedge passes.
func TestTeardownLeakPassesNoWedge(t *testing.T) {
	leak := &Wedge{
		Reason: "teardown",
		AtMs:   12720,
		Nodes: []WedgeNode{{Index: 0, Goroutines: []WedgeGoroutine{
			{Goroutine: 20, State: "waiting", Wait: "chan receive (durable)", On: "channel", In: "runtime.chanrecv", BlockedMs: 12720},
			{Goroutine: 14, State: "waiting", Wait: "select (durable)", On: "select", In: "runtime.selectgo", BlockedMs: 12720},
		}}},
	}
	got := deadlockVerdicts(leak, false)
	if len(got) != 2 {
		t.Fatalf("teardown verdicts = %+v, want no_wedge and no_teardown_leak", got)
	}
	if got[0].Name != "no_wedge" || got[0].State != Pass {
		t.Fatalf("no_wedge = %s/%s, want pass", got[0].Name, got[0].State)
	}
	if got[1].Name != "no_teardown_leak" || got[1].State != Na {
		t.Fatalf("no_teardown_leak = %s/%s, want na", got[1].Name, got[1].State)
	}
	if !strings.Contains(got[1].Detail, "2 goroutine(s)") {
		// The count is in the detail; the block itself keeps the per-goroutine
		// state, wait reason, park site and spawn site, unchanged.
		t.Fatalf("no_teardown_leak detail = %q, want the goroutine count", got[1].Detail)
	}
}

// TestBenchTeardownLeakIsRecordedUnderItsOwnKey is the end-to-end regression:
// a bench whose body finishes its work and leaves one idle goroutine blocked
// on a bubble channel must pass, keep the block under teardown_leaks, and never
// record it as a wedge. Without the fix this run fails no_wedge.
func TestBenchTeardownLeakIsRecordedUnderItsOwnKey(t *testing.T) {
	b := Bench[string]{
		Name:   "teardown-leak",
		Seeds:  []int64{1},
		Budget: time.Minute,
		Build: func(*testing.T, Env) (string, error) {
			return "world", nil
		},
		Drive: func(*testing.T, string) error {
			never := make(chan struct{})
			go func() { <-never }()
			return nil
		},
		Checks: func(string) []Verdict {
			return []Verdict{{Name: "work_done", State: Pass, Detail: "the work finished"}}
		},
	}
	rec := runArm(t, b, 1, "quiet", "quiet", nil, RegimeWindow{})
	if rec.Wedge != nil {
		t.Fatalf("teardown leak was recorded as a wedge: %+v", rec.Wedge)
	}
	if rec.TeardownLeaks == nil {
		t.Fatal("teardown leak block is missing: the evidence was dropped")
	}
	if rec.TeardownLeaks.Reason != "teardown" {
		t.Fatalf("teardown leak reason = %q, want teardown", rec.TeardownLeaks.Reason)
	}
	if rec.Outcome != "ran" {
		t.Fatalf("outcome = %q, want ran", rec.Outcome)
	}
	var noWedge, noLeak *CheckRecord
	for i := range rec.Checks {
		switch rec.Checks[i].Name {
		case "no_wedge":
			noWedge = &rec.Checks[i]
		case "no_teardown_leak":
			noLeak = &rec.Checks[i]
		}
	}
	if noWedge == nil || noWedge.State != Pass.String() {
		t.Fatalf("no_wedge check = %+v, want pass", noWedge)
	}
	if noLeak == nil || noLeak.State != Na.String() {
		t.Fatalf("no_teardown_leak check = %+v, want na", noLeak)
	}
}
