//go:build dstseed

package overlaycheck

import (
	"sort"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// TestContractNodePause freezes n1 from 90ms to 300ms. n1's 50ms sleeper has
// already parked when the window opens, so its 100ms wake is held: it records
// no beat inside the window and resumes exactly at 300ms. n2's identical
// sleeper is untouched and beats at 50/100/150ms. The values are hand-derived
// from the two timers; nothing is read back from the implementation.
func TestContractNodePause(t *testing.T) {
	declareContract(t,
		"faulthooks/runtime/proc.hook:19",
		"faulthooks/runtime/proc.hook:25",
		"faulthooks/runtime/proc.hook:30",
		"hooks/runtime/runtime2.hook:57",
		"hooks/runtime/runtime2.hook:67",
		"hooks/runtime/runtime2.hook:73",
	)

	bindClockNodes(t)
	type beat struct {
		node uint32
		at   time.Duration
	}
	var got []beat
	wedged := runner.Drive(t, runner.Options{Name: "node-pause", Budget: time.Minute}, func(bt *testing.T) error {
		ch := make(chan beat, 8)
		for _, node := range []uint32{1, 2} {
			node := node
			go func() {
				dstNodeSet(node)
				start := time.Now()
				for i := 0; i < 3; i++ {
					time.Sleep(50 * time.Millisecond)
					ch <- beat{node: node, at: time.Since(start)}
				}
			}()
		}
		go func() {
			time.Sleep(90 * time.Millisecond)
			dstNodeFreeze(1)
			time.Sleep(210 * time.Millisecond) // thaw at 300ms
			dstNodeThaw(1)
		}()
		for i := 0; i < 6; i++ {
			got = append(got, <-ch)
		}
		synctest.Wait()
		return nil
	})
	if wedged {
		t.Fatalf("a paused node was reported as a wedge: %+v", runner.WedgeAtDeadlock())
	}
	t.Logf("beats: %v", got)
	var one, two []time.Duration
	for _, b := range got {
		switch b.node {
		case 1:
			one = append(one, b.at)
		case 2:
			two = append(two, b.at)
		}
	}
	sort.Slice(one, func(i, j int) bool { return one[i] < one[j] })
	sort.Slice(two, func(i, j int) bool { return two[i] < two[j] })
	wantOne := []time.Duration{50 * time.Millisecond, 300 * time.Millisecond, 350 * time.Millisecond}
	wantTwo := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 150 * time.Millisecond}
	if len(one) != len(wantOne) || len(two) != len(wantTwo) {
		t.Fatalf("beats: n1=%v n2=%v, want n1=%v n2=%v", one, two, wantOne, wantTwo)
	}
	for i := range wantOne {
		if one[i] != wantOne[i] {
			t.Fatalf("n1 beats %v, want %v: the 100ms wake was not held to the window's end", one, wantOne)
		}
		if two[i] != wantTwo[i] {
			t.Fatalf("n2 beats %v, want %v: another node's timers were disturbed", two, wantTwo)
		}
	}
}
