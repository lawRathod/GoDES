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
