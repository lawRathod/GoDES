//go:build dstseed

package overlaycheck

import (
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"testing/synctest"
	_ "unsafe" // for go:linkname
)

//go:linkname dstAutoGCSet runtime.dstAutoGCSet
func dstAutoGCSet(on uint32)

//go:linkname dstAutoGCSetStep runtime.dstAutoGCSetStep
func dstAutoGCSetStep(bytes uint64)

// readMetric reads one uint64 runtime metric.
func readMetric(name string) uint64 {
	sample := []metrics.Sample{{Name: name}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

// The allocation every case makes: 2000 objects of 32 KiB, a size class of
// its own, so they add exactly 2000 x 32 KiB = 62.5 MiB to the count.
const (
	autoGCObjects = 2000
	autoGCObject  = 32 << 10
)

// autoGCCount makes the allocation, inside a synctest bubble when bubble is
// true, with the trigger's step restarted at step bytes, and returns how many
// GC cycles ran meanwhile.
func autoGCCount(t *testing.T, bubble bool, step uint64) uint32 {
	t.Helper()
	var n uint32
	var kept int
	body := func() {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		keep := make([][]byte, 0, autoGCObjects)
		dstAutoGCSetStep(step)
		for i := 0; i < autoGCObjects; i++ {
			keep = append(keep, make([]byte, autoGCObject))
			if i%50 == 0 {
				// Yield so the background mark worker gets the P.
				runtime.Gosched()
			}
		}
		runtime.ReadMemStats(&b)
		kept = len(keep)
		n = b.NumGC - a.NumGC
	}
	runtime.GC()
	if bubble {
		synctest.Test(t, func(*testing.T) { body() })
	} else {
		body()
	}
	if kept != autoGCObjects {
		t.Fatal("allocation loop did not keep its slices")
	}
	return n
}

var autoGCSink []byte

// autoGCSwept allocates 32 KiB garbage objects in a bubble with a 4 MiB step
// until the first automatic cycle has run, and returns how many objects were
// garbage by then and how many of them were freed when the allocating
// goroutine saw the cycle's count move.
func autoGCSwept(t *testing.T) (garbage, freed uint64) {
	t.Helper()
	runtime.GC()
	synctest.Test(t, func(t *testing.T) {
		cycles := readMetric("/gc/cycles/automatic:gc-cycles")
		frees := readMetric("/gc/heap/frees:objects")
		dstAutoGCSetStep(4 << 20)
		for i := uint64(1); ; i++ {
			autoGCSink = make([]byte, autoGCObject)
			if readMetric("/gc/cycles/automatic:gc-cycles") != cycles {
				garbage, freed = i-1, readMetric("/gc/heap/frees:objects")-frees
				return
			}
			if i > 4*autoGCObjects {
				t.Error("no automatic cycle started")
				return
			}
		}
	})
	autoGCSink = nil
	return garbage, freed
}

// TestContractAutoGC proves DST_AUTOGC's in-process effects with the seam on.
//
// The trigger counts only a bubble goroutine's allocations: with a 4 MiB step,
// 62.5 MiB of allocation crosses 15 steps, so 15 cycles run (16 if the loop's
// own small allocations push the count over one more). The stock pacer with
// GOGC=10 would run a different number, and a 4 MiB memory limit, which would
// otherwise start a cycle on nearly every allocation, does not change it. An
// allocation outside a bubble, or with the knob off, starts none.
//
// A cycle stops the world and sweeps eagerly, so by the time the allocating
// goroutine sees the cycle's count move, the 127 objects that were garbage
// when the step was crossed have been freed. A background cycle sweeps
// lazily, on later allocations, so almost none would be yet.
func TestContractAutoGC(t *testing.T) {
	declareContract(t,
		"hooks/runtime/malloc.hook:11",
		"hooks/runtime/mgc.hook:14",
		"hooks/runtime/mgc.hook:20",
		"hooks/runtime/mgc.hook:25",
	)

	const step = 4 << 20
	const want = autoGCObjects * autoGCObject / step // 15

	prevPercent := debug.SetGCPercent(10)
	defer debug.SetGCPercent(prevPercent)
	dstSetSeed(42)
	defer dstSetSeed(42)
	defer dstAutoGCSetStep(64 << 20)

	if got := autoGCCount(t, true, step); got != 0 {
		t.Fatalf("knob off: automatic GC ran %d time(s) in a bubble, want 0", got)
	}

	dstAutoGCSet(1)
	defer dstAutoGCSet(0)
	if got := autoGCCount(t, false, step); got != 0 {
		t.Fatalf("knob on: automatic GC ran %d time(s) outside a bubble, want 0", got)
	}
	if got := autoGCCount(t, true, step); got != want && got != want+1 {
		t.Fatalf("knob on: %d MiB allocated in a bubble with a %d MiB step ran %d cycles, want %d", autoGCObjects*autoGCObject>>20, step>>20, got, want)
	}

	prevLimit := debug.SetMemoryLimit(4 << 20)
	if got := autoGCCount(t, true, step); got != want && got != want+1 {
		t.Errorf("knob on: a 4 MiB memory limit gave %d cycles, want %d (the limit ignored)", got, want)
	}
	debug.SetMemoryLimit(prevLimit)

	garbage, freed := autoGCSwept(t)
	if garbage < 100 || freed < garbage-2 {
		t.Errorf("knob on: %d of %d garbage objects freed when the cycle returned, want all (a stop-the-world cycle sweeps eagerly)", freed, garbage)
	}
}
