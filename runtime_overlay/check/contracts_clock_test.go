//go:build dstseed && faultcheck

package overlaycheck

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

// bindClockNodes gives runtime node indices 1 and 2 the names the schedules
// target. A normal run binds these when the node first registers; the contract
// sets an index directly, so it binds the name the same way.
func bindClockNodes(t *testing.T) {
	t.Helper()
	dstFaultNodeNameSet(1, "n1")
	dstFaultNodeNameSet(2, "n2")
}

// installClockSchedule arms faults that may name n1 or n2.
func installClockSchedule(t *testing.T, seed uint64, fs ...faults.Fault) {
	t.Helper()
	bindClockNodes(t)
	s, err := faults.NewFor(seed, 0, []string{"n1", "n2"}, fs...)
	if err != nil {
		t.Fatalf("build clock schedule: %v", err)
	}
	installSchedule(t, s)
}

// at reads time.Now while the calling goroutine carries node index.
func at(index uint32) time.Time {
	prev := dstNodeSet(index)
	now := time.Now()
	dstNodeSet(prev)
	return now
}

// sleepAt sleeps on one node's clock and returns the wall and monotonic
// readings around the sleep.
func sleepAt(index uint32, d time.Duration) (start, end time.Time, elapsed time.Duration) {
	prev := dstNodeSet(index)
	defer dstNodeSet(prev)
	start = time.Now()
	time.Sleep(d)
	end = time.Now()
	return start, end, end.Sub(start)
}

// TestContractNodeClockOffset is the declared-offset contract: two nodes read
// time.Now at the same shared instant, and the target reads exactly the
// declared 100 ms ahead. The untargeted node is unchanged.
func TestContractNodeClockOffset(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:20")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
		Offset: 100 * time.Millisecond, Rate: 1000,
	})

	synctest.Test(t, func(t *testing.T) {
		one := at(1).UnixNano()
		two := at(2).UnixNano()
		if diff := time.Duration(one - two); diff != 100*time.Millisecond {
			t.Fatalf("n1 - n2 = %v, want exactly the declared 100ms", diff)
		}
	})
}

// TestContractNodeClockWindowStats: the runtime's per-window counters say which
// target reached and fired, and a reading on the other node does not count.
func TestContractNodeClockWindowStats(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:20")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
		Offset: 100 * time.Millisecond, Rate: 1000,
	})

	synctest.Test(t, func(t *testing.T) {
		_ = at(2)
		if reached, fired := dstFaultWindowStats(0); reached != 0 || fired != 0 {
			t.Fatalf("n2's reading reported the n1 window reached=%d fired=%d, want 0/0", reached, fired)
		}
		_ = at(1)
		if reached, fired := dstFaultWindowStats(0); reached != 1 || fired == 0 {
			t.Fatalf("n1's reading reported reached=%d fired=%d, want 1 and >0", reached, fired)
		}
	})
}

// TestContractNodeClockStep: a step at 100ms moves only the target's wall
// reading, and only from its scheduled instant. The monotonic reading does not
// move, so time.Since across the step measures 100ms while the wall difference
// is 200ms. The other node's reading is unchanged.
func TestContractNodeClockStep(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:20")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
		Offset: 100 * time.Millisecond, Rate: 1000, Start: 100 * time.Millisecond,
	})

	synctest.Test(t, func(t *testing.T) {
		before := at(1)
		sleepAt(0, 50*time.Millisecond)
		mid := at(1)
		if d := mid.UnixNano() - before.UnixNano(); d != int64(50*time.Millisecond) {
			t.Fatalf("n1 moved %v before the step, want 50ms", time.Duration(d))
		}
		_, after, elapsed := sleepAt(1, 100*time.Millisecond)
		if elapsed != 100*time.Millisecond {
			t.Fatalf("time.Since across the step = %v, want 100ms: the step moved monotonic time", elapsed)
		}
		if d := after.UnixNano() - mid.UnixNano(); d != int64(200*time.Millisecond) {
			t.Fatalf("n1 wall moved %v across a 100ms sleep and a 100ms step, want 200ms", time.Duration(d))
		}
		other := at(2)
		if d := after.UnixNano() - other.UnixNano(); d != int64(100*time.Millisecond) {
			t.Fatalf("after the step n1 - n2 = %v, want the 100ms step", time.Duration(d))
		}
	})
}

// TestContractNodeClockDriftPersists: a drift window that closes leaves the
// offset it accumulated. From 0 to 100ms a 2000 permille node gains 100ms; at
// 150ms its wall reads 250ms, not a snap back to 150ms.
func TestContractNodeClockDriftPersists(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:20")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
		Scale: 2000, Rate: 1000, Start: 0, End: 100 * time.Millisecond,
	})

	synctest.Test(t, func(t *testing.T) {
		base := time.Now().UnixNano()
		sleepAt(0, 50*time.Millisecond)
		if got := at(1).UnixNano() - base; got != int64(100*time.Millisecond) {
			t.Fatalf("n1 at 50ms of shared time reads %v, want 100ms (2x)", time.Duration(got))
		}
		sleepAt(0, 100*time.Millisecond)
		if got := at(1).UnixNano() - base; got != int64(250*time.Millisecond) {
			t.Fatalf("n1 at 150ms of shared time reads %v, want 250ms (100ms gained in the window, then 1x)", time.Duration(got))
		}
	})
}

// TestContractNodeClockDriftTimers: a node running at 2000 permille fires its
// 1s timer after 500ms of shared virtual time, and reports 1s elapsed on its
// own monotonic reading; the untargeted node's 1s timer still waits 1s. The
// values are derived by hand: 1s / 2 = 500ms, and 2 x 500ms = 1s.
func TestContractNodeClockDriftTimers(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:20", "faulthooks/runtime/time.hook:30")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
		Scale: 2000, Rate: 1000,
	})

	type fire struct {
		node    uint32
		elapsed time.Duration
	}
	synctest.Test(t, func(t *testing.T) {
		base := time.Now().UnixNano()
		ch := make(chan fire, 2)
		for _, node := range []uint32{1, 2} {
			node := node
			go func() {
				_, _, elapsed := sleepAt(node, time.Second)
				ch <- fire{node: node, elapsed: elapsed}
			}()
		}
		first := <-ch
		firstAt := time.Duration(time.Now().UnixNano() - base)
		second := <-ch
		secondAt := time.Duration(time.Now().UnixNano() - base)
		if first.node != 1 || second.node != 2 {
			t.Fatalf("timers fired %d then %d, want the drifting n1 then n2", first.node, second.node)
		}
		if firstAt != 500*time.Millisecond {
			t.Fatalf("n1's 1s timer fired at %v of shared time, want 500ms", firstAt)
		}
		if secondAt != time.Second {
			t.Fatalf("n2's 1s timer fired at %v of shared time, want 1s", secondAt)
		}
		if first.elapsed != time.Second {
			t.Fatalf("n1 measured %v on its own clock across a 1s timer, want 1s", first.elapsed)
		}
		if second.elapsed != time.Second {
			t.Fatalf("n2 measured %v across a 1s timer, want 1s", second.elapsed)
		}
		if wall := at(1).UnixNano(); wall-base != int64(2*time.Second) {
			t.Fatalf("n1's wall at n2's fire = %v since start, want 2s (2x over 1s)", time.Duration(wall-base))
		}
	})
}

// TestContractNodeClockTimerArms: time.NewTimer on a drifting node is stretched
// at arming, not only time.Sleep. A 1s timer fires at 500ms of shared time.
func TestContractNodeClockTimerArms(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:30")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
		Scale: 2000, Rate: 1000,
	})

	synctest.Test(t, func(t *testing.T) {
		base := time.Now().UnixNano()
		var timer *time.Timer
		done := make(chan struct{})
		go func() {
			prev := dstNodeSet(1)
			timer = time.NewTimer(time.Second)
			dstNodeSet(prev)
			<-timer.C
			close(done)
		}()
		<-done
		if got := time.Duration(time.Now().UnixNano() - base); got != 500*time.Millisecond {
			t.Fatalf("a drifting node's NewTimer(1s) fired at %v, want 500ms", got)
		}
	})
}

// TestContractNodeClockTicker: a ticker's period follows the node's rate too,
// so a 1s ticker on a 2000 permille node ticks at 500ms and 1000ms of shared
// time, not only at its first deadline.
func TestContractNodeClockTicker(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:30")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
		Scale: 2000, Rate: 1000,
	})

	synctest.Test(t, func(t *testing.T) {
		base := time.Now().UnixNano()
		var ticker *time.Ticker
		first, second := make(chan time.Duration, 1), make(chan time.Duration, 1)
		go func() {
			prev := dstNodeSet(1)
			ticker = time.NewTicker(time.Second)
			dstNodeSet(prev)
			<-ticker.C
			first <- time.Duration(time.Now().UnixNano() - base)
			<-ticker.C
			second <- time.Duration(time.Now().UnixNano() - base)
			ticker.Stop()
		}()
		// The goroutine records the first tick after it receives it, so wait for
		// both reports and compare the instants it observed.
		gotFirst, gotSecond := <-first, <-second
		if gotFirst != 500*time.Millisecond {
			t.Fatalf("a drifting node's first 1s tick arrived at %v, want 500ms", gotFirst)
		}
		if gotSecond != time.Second {
			t.Fatalf("a drifting node's second 1s tick arrived at %v, want 1s", gotSecond)
		}
	})
}

// TestContractNodeClockTimerReset: Reset arms by the resetting node's drift, so
// a timer first made an hour out fires 500ms after Reset(1s) on a 2000 permille
// node.
func TestContractNodeClockTimerReset(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:32")
	installClockSchedule(t, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
		Scale: 2000, Rate: 1000,
	})

	synctest.Test(t, func(t *testing.T) {
		prev := dstNodeSet(1)
		timer := time.NewTimer(time.Hour)
		dstNodeSet(prev)
		base := time.Now().UnixNano()
		prev = dstNodeSet(1)
		timer.Reset(time.Second)
		dstNodeSet(prev)
		<-timer.C
		if got := time.Duration(time.Now().UnixNano() - base); got != 500*time.Millisecond {
			t.Fatalf("Reset(1s) on a drifting node fired at %v, want 500ms", got)
		}
	})
}

// nodeClockDigest is one note's clock observations, in a stable shape.
func nodeClockDigest(t *testing.T, seed uint64) string {
	installClockSchedule(t, seed,
		faults.Fault{Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
			Offset: 100 * time.Millisecond, Rate: 1000},
		faults.Fault{Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
			Offset: 250 * time.Millisecond, Rate: 1000, Start: 100 * time.Millisecond},
		faults.Fault{Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
			Scale: 2000, Rate: 1000},
	)
	var out []string
	synctest.Test(t, func(t *testing.T) {
		base := time.Now().UnixNano()
		offset := at(1).UnixNano() - at(2).UnixNano()
		start, end, mono := sleepAt(1, 250*time.Millisecond)
		out = append(out,
			fmt.Sprintf("offset=%d", offset),
			fmt.Sprintf("wall=%d", end.UnixNano()-start.UnixNano()),
			fmt.Sprintf("mono=%d", mono.Nanoseconds()),
			fmt.Sprintf("at=%d", time.Now().UnixNano()-base),
		)
	})
	return strings.Join(out, ";")
}

// TestChildNodeClock is the cross-process child: it runs one node-clock
// scenario and prints one digest line.
func TestChildNodeClock(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_NODECLOCK") != "1" {
		t.Skip("child probe")
	}
	seed, _ := strconv.ParseUint(os.Getenv("DSTFAULTSEED"), 10, 64)
	fmt.Printf("NODECLOCK %s\n", nodeClockDigest(t, seed))
}

// TestContractNodeClockAcrossProcesses: every seed produces the same digest in
// three fresh processes. The clock arithmetic is a function of the bubble's
// time, not of scheduling or the host.
func TestContractNodeClockAcrossProcesses(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:20", "faulthooks/runtime/time.hook:30")
	want := ""
	for _, seed := range []string{"1", "2", "3"} {
		for proc := 0; proc < 3; proc++ {
			out := mustChild(t, "TestChildNodeClock", map[string]string{
				"OVERLAY_CHILD_NODECLOCK": "1",
				"DSTFAULTSEED":            seed,
				"GOMAXPROCS":              "1",
				"GODEBUG":                 "asyncpreemptoff=1",
			}, 60*time.Second)
			got := field(t, out, "NODECLOCK")
			if want == "" {
				want = got
				continue
			}
			if got != want {
				t.Fatalf("seed %s process %d: NODECLOCK %q, want %q\n%s", seed, proc, got, want, out)
			}
		}
	}
}
