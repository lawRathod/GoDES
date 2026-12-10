//go:build dstseed

package overlaycheck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// wedgeChild runs one child probe and returns the WEDGE line it printed.
func wedgeChild(t *testing.T, name string, env map[string]string) (string, error) {
	t.Helper()
	out, err := runTestBinary(t, name, env, 30*time.Second)
	if err != nil {
		return out, err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "WEDGE ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "WEDGE ")), err
		}
	}
	t.Fatalf("%s printed no WEDGE line:\n%s", name, out)
	return "", nil
}

func wedgeJSON(t *testing.T, line string) runner.Wedge {
	t.Helper()
	if line == "none" {
		t.Fatalf("child reported no wedge block")
	}
	var w runner.Wedge
	if err := json.Unmarshal([]byte(line), &w); err != nil {
		t.Fatalf("decoding wedge block %q: %v", line, err)
	}
	return w
}

// wedgeNodes returns the stuck goroutines grouped by node name.
func wedgeNodes(w runner.Wedge) map[string][]runner.WedgeGoroutine {
	out := map[string][]runner.WedgeGoroutine{}
	for _, n := range w.Nodes {
		name := n.Node
		if name == "" {
			name = "harness"
		}
		out[name] = append(out[name], n.Goroutines...)
	}
	return out
}

// TestContractWedgeLockCycle proves a deliberate lock cycle across two nodes
// produces a wedge block naming both goroutines, their nodes and wait reasons
// (mutex), with the blocked durations hand-derived from the timers that put
// them there. The same block must come out of three separate processes.
//
// Node n1's goroutine holds l1, sleeps 30ms and then blocks on l2. Node n2's
// goroutine holds l2, sleeps 80ms and then blocks on l1. The bubble's clock
// therefore reaches 80ms: n1 has been blocked for 50ms, n2 for 0ms.
func TestContractWedgeLockCycle(t *testing.T) {
	declareContract(t,
		"hooks/runtime/synctest.hook:26",
		"hooks/runtime/proc.hook:14",
		"hooks/runtime/proc.hook:47",
	)

	env := map[string]string{"OVERLAY_CHILD_WEDGE": "1"}
	first, err := wedgeChild(t, "TestChildWedgeLockCycle", env)
	if err != nil {
		t.Fatalf("lock-cycle child failed: %v", err)
	}
	w := wedgeJSON(t, first)
	if w.Reason != "deadlock" {
		t.Fatalf("wedge reason = %q, want deadlock", w.Reason)
	}
	if w.AtMs != 80 {
		t.Fatalf("wedge captured at %dms, want 80ms: the bubble clock did not stop at n2's park", w.AtMs)
	}
	byNode := wedgeNodes(w)
	n1, n2 := byNode["n1"], byNode["n2"]
	if len(n1) != 1 || len(n2) != 1 {
		t.Fatalf("want one stuck goroutine per node, got %d on n1 and %d on n2:\n%s", len(n1), len(n2), first)
	}
	for name, g := range map[string]runner.WedgeGoroutine{"n1": n1[0], "n2": n2[0]} {
		if g.Wait != "sync.Mutex.Lock" {
			t.Errorf("%s waits for %q, want sync.Mutex.Lock", name, g.Wait)
		}
		if g.On != "mutex" {
			t.Errorf("%s blocked on %q, want mutex", name, g.On)
		}
		if !strings.Contains(g.In, "semacquire") {
			t.Errorf("%s parked in %q, want a runtime.semacquire frame", name, g.In)
		}
		if !strings.Contains(g.Spawn.Func, "wedgeChildProbe") {
			t.Errorf("%s spawn function = %q, want the child helper", name, g.Spawn.Func)
		}
		if !strings.HasSuffix(g.Spawn.File, "contracts_wedge_test.go") {
			t.Errorf("%s spawn file = %q, want contracts_wedge_test.go", name, g.Spawn.File)
		}
	}
	if got := n1[0].BlockedMs; got != 50 {
		t.Errorf("n1 blocked_ms = %d, want 50 (parked at 30ms, captured at 80ms)", got)
	}
	if got := n1[0].BlockedAtMs; got != 30 {
		t.Errorf("n1 blocked_at_ms = %d, want 30", got)
	}
	if got := n2[0].BlockedMs; got != 0 {
		t.Errorf("n2 blocked_ms = %d, want 0 (parked at the capture instant)", got)
	}
	if got := n2[0].BlockedAtMs; got != 80 {
		t.Errorf("n2 blocked_at_ms = %d, want 80", got)
	}

	for i := 0; i < 2; i++ {
		again, err := wedgeChild(t, "TestChildWedgeLockCycle", env)
		if err != nil {
			t.Fatalf("lock-cycle child %d failed: %v", i+2, err)
		}
		if again != first {
			t.Fatalf("process %d captured a different block:\nfirst: %s\nagain: %s", i+2, first, again)
		}
	}
}

// TestContractWedgeChannel proves a channel deadlock names the channel wait.
// Two goroutines receive from two bubble channels with no sender; the one that
// arrived at 20ms has waited 30ms when the one that arrived at 50ms stops the
// bubble.
func TestContractWedgeChannel(t *testing.T) {
	declareContract(t,
		"hooks/runtime/synctest.hook:26",
		"hooks/runtime/proc.hook:14",
		"hooks/runtime/proc.hook:47",
	)

	line, err := wedgeChild(t, "TestChildWedgeChannel", map[string]string{"OVERLAY_CHILD_WEDGE": "1"})
	if err != nil {
		t.Fatalf("channel-deadlock child failed: %v", err)
	}
	w := wedgeJSON(t, line)
	if w.Reason != "deadlock" {
		t.Fatalf("wedge reason = %q, want deadlock", w.Reason)
	}
	byNode := wedgeNodes(w)
	var waits []runner.WedgeGoroutine
	for _, name := range []string{"n1", "n2"} {
		for _, g := range byNode[name] {
			if g.On == "channel" {
				waits = append(waits, g)
			}
		}
	}
	if len(waits) != 2 {
		t.Fatalf("want two goroutines blocked on channels, got %d:\n%s", len(waits), line)
	}
	for _, g := range waits {
		if !strings.Contains(g.Wait, "chan receive") {
			t.Errorf("wait = %q, want a channel receive", g.Wait)
		}
		if !strings.Contains(g.In, "chanrecv") {
			t.Errorf("blocked in %q, want runtime.chanrecv", g.In)
		}
	}
	durations := []int64{waits[0].BlockedMs, waits[1].BlockedMs}
	if !(durations[0] == 30 && durations[1] == 0) && !(durations[0] == 0 && durations[1] == 30) {
		t.Fatalf("blocked durations = %v, want 30 and 0 (20ms and 50ms parks, captured at 50ms):\n%s",
			durations, line)
	}
}

// TestContractWedgeHealthy proves a healthy run has no block: the same Drive
// path that captures a deadlock leaves no snapshot when the bubble returns.
func TestContractWedgeHealthy(t *testing.T) {
	declareContract(t, "hooks/runtime/synctest.hook:26")

	line, err := wedgeChild(t, "TestChildWedgeHealthy", map[string]string{"OVERLAY_CHILD_WEDGE": "1"})
	if err != nil {
		t.Fatalf("healthy child failed: %v", err)
	}
	if line != "none" {
		t.Fatalf("healthy run produced a wedge block: %s", line)
	}
}

// TestContractWedgeBudget proves the wall-budget arm of the detector: a bubble
// whose goroutines keep waking on timers never deadlocks, so only the real
// budget ends it, and the abort record still names what was stuck. The same
// child run twice checks the opt-out: a bench that declares it expects to
// stall records NA instead of FAIL.
func TestContractWedgeBudget(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:47",
		"hooks/runtime/proc.hook:151",
	)

	for _, tc := range []struct {
		name   string
		child  string
		state  string
		expect string
	}{
		{name: "fails by default", child: "TestChildWedgeBudget", state: "FAIL"},
		{name: "opt out gives NA", child: "TestChildWedgeBudgetExpected", state: "NA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			out, err := runTestBinary(t, tc.child, map[string]string{
				"OVERLAY_CHILD_WEDGE": "1",
				"DST_RECORD":          dir,
			}, 30*time.Second)
			if err == nil {
				t.Fatalf("%s returned normally; a budget abort must end the process:\n%s", tc.child, out)
			}
			path := findRecord(t, dir)
			if path == "" {
				t.Fatalf("%s wrote no record under %s:\n%s", tc.child, dir, out)
			}
			var row struct {
				Outcome string        `json:"outcome"`
				Wedge   *runner.Wedge `json:"wedge"`
				Checks  []struct {
					Name  string `json:"name"`
					State string `json:"state"`
				} `json:"checks"`
			}
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				t.Fatalf("reading %s: %v", path, rerr)
			}
			if uerr := json.Unmarshal(b, &row); uerr != nil {
				t.Fatalf("decoding %s: %v", path, uerr)
			}
			if row.Outcome != "budget-aborted" {
				t.Errorf("outcome = %q, want budget-aborted", row.Outcome)
			}
			if row.Wedge == nil {
				t.Fatalf("budget abort has no wedge block:\n%s", b)
			}
			if row.Wedge.Reason != "budget" {
				t.Errorf("wedge reason = %q, want budget", row.Wedge.Reason)
			}
			var channelWait, live bool
			for _, n := range row.Wedge.Nodes {
				for _, g := range n.Goroutines {
					if g.On == "channel" {
						channelWait = true
					}
					if g.State == "running" || g.State == "runnable" {
						live = true
					}
				}
			}
			if !channelWait {
				t.Errorf("wedge block names no channel waiter:\n%s", b)
			}
			if !live {
				t.Errorf("wedge block names no runnable/running goroutine for the livelock:\n%s", b)
			}
			got := ""
			for _, c := range row.Checks {
				if c.Name == "no_wedge" {
					got = c.State
				}
			}
			if got != tc.state {
				t.Errorf("no_wedge state = %q, want %q:\n%s", got, tc.state, b)
			}
		})
	}
}

func findRecord(t *testing.T, root string) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "record.json" {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// ---- child probes --------------------------------------------------------

func TestChildWedgeLockCycle(t *testing.T) {
	wedgeChildProbe(t, "lock-cycle")
}

func TestChildWedgeChannel(t *testing.T) {
	wedgeChildProbe(t, "channel")
}

func TestChildWedgeHealthy(t *testing.T) {
	wedgeChildProbe(t, "healthy")
}

func TestChildWedgeBudget(t *testing.T) {
	wedgeChildProbe(t, "budget-default")
}

func TestChildWedgeBudgetExpected(t *testing.T) {
	wedgeChildProbe(t, "budget-expected")
}

// wedgeChildProbe is the shared entry. mode selects one deliberate world; an
// unknown mode is a test failure, not a silent pass.
func wedgeChildProbe(t *testing.T, mode string) {
	if os.Getenv("OVERLAY_CHILD_WEDGE") != "1" {
		t.Skip("child probe")
	}
	switch mode {
	case "lock-cycle":
		var l1, l2 sync.Mutex
		wedged := runner.Drive(t, runner.Options{Name: "wedge-lock-cycle", Budget: time.Minute},
			func(bt *testing.T) error {
				runner.WithNode("n1", func() {
					go func() {
						l1.Lock()
						time.Sleep(30 * time.Millisecond)
						l2.Lock()
						l2.Unlock()
						l1.Unlock()
					}()
				})
				runner.WithNode("n2", func() {
					go func() {
						l2.Lock()
						time.Sleep(80 * time.Millisecond)
						l1.Lock()
						l1.Unlock()
						l2.Unlock()
					}()
				})
				select {}
			})
		printWedge(wedged)
	case "channel":
		wedged := runner.Drive(t, runner.Options{Name: "wedge-channel", Budget: time.Minute},
			func(bt *testing.T) error {
				ch1 := make(chan struct{})
				ch2 := make(chan struct{})
				runner.WithNode("n1", func() {
					go func() {
						time.Sleep(20 * time.Millisecond)
						<-ch1
					}()
				})
				runner.WithNode("n2", func() {
					go func() {
						time.Sleep(50 * time.Millisecond)
						<-ch2
					}()
				})
				select {}
			})
		printWedge(wedged)
	case "healthy":
		wedged := runner.Drive(t, runner.Options{Name: "wedge-healthy", Budget: time.Minute},
			func(bt *testing.T) error {
				time.Sleep(10 * time.Millisecond)
				return nil
			})
		if wedged {
			t.Fatal("healthy run reported wedged")
		}
		_ = runner.WedgeAtDeadlock()
		fmt.Println("WEDGE none")
	case "budget-default", "budget-expected":
		runner.Drive(t, runner.Options{
			Name: "wedge-budget", BenchName: "wedge-budget", BenchSeed: 1,
			BenchProfile: "quiet", BenchArm: "quiet", Budget: 150 * time.Millisecond,
			ExpectsStall: mode == "budget-expected",
			RecordRoot:   os.Getenv("DST_RECORD"),
		}, func(bt *testing.T) error {
			idle := make(chan struct{})
			go func() { <-idle }()
			// A timer loop keeps the bubble active forever: every iteration
			// is durably blocked, but a virtual timer always wakes it, so
			// synctest never declares a deadlock and only the wall budget
			// can end the run.
			for {
				time.Sleep(time.Millisecond)
			}
		})
		t.Fatal("the budget never fired")
	default:
		t.Fatalf("unknown wedge child mode %q", mode)
	}
}

func printWedge(wedged bool) {
	if !wedged {
		fmt.Println("WEDGE none")
		return
	}
	w := runner.WedgeAtDeadlock()
	if w == nil {
		fmt.Println("WEDGE none")
		return
	}
	b, err := json.Marshal(w)
	if err != nil {
		fmt.Printf("WEDGE marshal_error %v\n", err)
		return
	}
	fmt.Printf("WEDGE %s\n", b)
}
