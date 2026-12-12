//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// TestContractBubbleTime proves nanotime reads the bubble clock. The probe
// calls runtime.nanotime directly: time.Now has its own bubble path, so only
// the runtime clock shows whether this recipe is present.
func TestContractBubbleTime(t *testing.T) {
	declareContract(t, "hooks/runtime/time_nofake.hook:14")

	synctest.Test(t, func(t *testing.T) {
		start := dstNanotimeProbe()
		time.Sleep(50 * time.Millisecond)
		elapsed := time.Duration(dstNanotimeProbe() - start)
		if elapsed < 50*time.Millisecond {
			t.Fatalf("50ms virtual sleep advanced runtime.nanotime by %v: it is not the bubble clock", elapsed)
		}
		startWall := time.Now()
		time.Sleep(10 * time.Millisecond)
		if elapsed := time.Since(startWall); elapsed < 10*time.Millisecond {
			t.Fatalf("10ms virtual sleep advanced time.Now by %v", elapsed)
		}
	})
}

// TestContractTimerOrder proves the timer heap takes its tie-break from the
// timer site: arming a fake timer records a siteTimer draw, the same sequence
// reproduces the order, and several seeds do not all collapse to one order.
func TestContractTimerOrder(t *testing.T) {
	declareContract(t, "hooks/runtime/time.hook:14")

	const siteTimer = 5
	dstReachReset()
	dstReachEnable(1)
	defer dstReachEnable(0)

	order := func(seed uint64) string {
		dstSetSeed(seed)
		var out []byte
		synctest.Test(t, func(t *testing.T) {
			ch := make(chan int, 16)
			for i := 0; i < 16; i++ {
				i := i
				time.AfterFunc(time.Second, func() { ch <- i })
			}
			for i := 0; i < 16; i++ {
				out = append(out, byte('a'+<-ch))
			}
		})
		return string(out)
	}
	a, b := order(42), order(42)
	if a != b {
		t.Fatalf("same seed produced different timer orders: %q vs %q", a, b)
	}
	distinct := map[string]bool{a: true}
	for _, seed := range []uint64{7, 1234, 99, 5} {
		distinct[order(seed)] = true
	}
	if len(distinct) < 2 {
		t.Fatalf("five seeds produced one timer order: the heap is not seeded")
	}

	var timerDraws uint64
	for i := uint32(0); i < dstReachCapN(); i++ {
		_, site, count := dstReachAt(i)
		if site == siteTimer {
			timerDraws += uint64(count)
		}
	}
	if timerDraws == 0 {
		t.Fatalf("arming fake timers made no siteTimer draw: the timer site fell back")
	}
	dstSetSeed(42)
}

// TestContractGCSuppressed proves an automatic GC trigger is ignored while the
// seam is on, while an explicit cycle (and the stock runtime with seed 0) still
// collects.
func TestContractGCSuppressed(t *testing.T) {
	declareContract(t, "hooks/runtime/mgc.hook:14")

	prevPercent := debug.SetGCPercent(10)
	defer debug.SetGCPercent(prevPercent)
	defer dstSetSeed(42)

	alloc := func() {
		var keep [][]byte
		for i := 0; i < 2000; i++ {
			keep = append(keep, make([]byte, 32<<10))
		}
		if len(keep) != 2000 {
			t.Fatal("allocation loop did not keep its slices")
		}
	}

	dstSetSeed(0)
	runtime.GC()
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	alloc()
	runtime.ReadMemStats(&b)
	stockGC := b.NumGC - a.NumGC
	if stockGC == 0 {
		t.Fatalf("control: allocation with the seam off triggered no GC (GOGC may be disabled)")
	}

	dstSetSeed(42)
	runtime.GC()
	runtime.ReadMemStats(&a)
	alloc()
	runtime.ReadMemStats(&b)
	if got := b.NumGC - a.NumGC; got != 0 {
		t.Fatalf("automatic GC ran %d time(s) with the seam on, want 0", got)
	}

	// An explicit cycle is still allowed: the hook only refuses non-cycle
	// triggers, so a simulation can request a collection deliberately.
	before := b.NumGC
	runtime.GC()
	runtime.ReadMemStats(&b)
	if b.NumGC <= before {
		t.Fatalf("explicit runtime.GC() did not run a cycle with the seam on")
	}
}

// TestContractSysmonOff proves sysmon skips its retake/preempt work under the
// seam. With one P and a non-cooperative spinner, the main goroutine's 100ms
// timer cannot fire until the spinner finishes; with the seam off, sysmon
// retakes the P and the timer fires on schedule.
//
// The verdict is the outcome ("done" or "timer"), not an elapsed-time bound:
// time.Since reads the host clock, and a loaded machine can deschedule the
// child for seconds after sysmon has already retaken the P. The seam-on case
// only checks that the spinner really outlasted the 100ms timer, so the
// "done" outcome proves the timer could not run; load makes that interval
// longer, never shorter.
func TestContractSysmonOff(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:55")

	on := mustChild(t, "TestChildSysmon", map[string]string{
		"OVERLAY_CHILD_SYSMON": "1",
	}, 40*time.Second)
	if got := field(t, on, "SYSMON"); !strings.HasPrefix(got, "done ") {
		t.Fatalf("seam on: want the spinner to starve the timer, got %q\n%s", got, on)
	}
	var onElapsed int64
	if _, err := fmt.Sscanf(field(t, on, "SYSMON"), "done elapsed=%d", &onElapsed); err != nil {
		t.Fatalf("bad SYSMON line: %v", err)
	}
	if onElapsed < 100 {
		t.Fatalf("seam on: the spinner finished after %dms, before the 100ms timer was armed", onElapsed)
	}

	off := mustChild(t, "TestChildSysmon", map[string]string{
		"OVERLAY_CHILD_SYSMON": "1",
		"DSTSEED":              "0",
	}, 40*time.Second)
	if got := field(t, off, "SYSMON"); !strings.HasPrefix(got, "timer ") {
		t.Fatalf("seam off: sysmon did not retake the P, got %q\n%s", got, off)
	}
	var offElapsed int64
	if _, err := fmt.Sscanf(field(t, off, "SYSMON"), "timer elapsed=%d", &offElapsed); err != nil {
		t.Fatalf("bad SYSMON line: %v", err)
	}
	// "timer" is the whole contract: the 100ms timer fired while the spinner
	// was still runnable, so sysmon retook the P. offElapsed includes any time
	// the host descheduled the child and is deliberately not bounded.
}

func TestChildSysmon(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_SYSMON") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	done := make(chan struct{})
	go func() {
		spin()
		close(done)
	}()
	start := time.Now()
	select {
	case <-done:
		fmt.Printf("SYSMON done elapsed=%d\n", time.Since(start).Milliseconds())
	case <-time.After(100 * time.Millisecond):
		fmt.Printf("SYSMON timer elapsed=%d\n", time.Since(start).Milliseconds())
	}
}

//go:noinline
func spin() {
	x := 0
	for i := 0; i < 1<<31; i++ {
		x += i
	}
	_ = x
}

// TestContractTraceEvents proves spawn, ready and park each reach the trace
// buffer, so the order-sensitive hash sees the whole event set.
func TestContractTraceEvents(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:14",
		"hooks/runtime/proc.hook:35",
		"hooks/runtime/proc.hook:53",
	)

	dstTraceEnable(1)
	dstTraceReset()
	defer dstTraceEnable(0)

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		ch := make(chan struct{})
		go func() { <-ch }()
		synctest.Wait()
		close(ch)
	})

	count, hash := dstTraceStats()
	if count == 0 {
		t.Fatal("trace buffer is empty after a spawn/park/wake workload")
	}
	seen := map[uint8]int{}
	good := map[uint8]int{}
	readyWithWaker := 0
	limit := count
	if limit > 262144 {
		limit = 262144
	}
	for i := uint64(0); i < limit; i++ {
		kind, actor, goid, parent := dstTraceAt(i)
		seen[kind]++
		if actor != 0 && goid != 0 {
			good[kind]++
		}
		if kind == 2 && parent != 0 {
			readyWithWaker++
		}
	}
	for kind, name := range map[uint8]string{1: "spawn", 2: "ready", 3: "park"} {
		if seen[kind] == 0 {
			t.Fatalf("trace has no %s event (hash %#x)", name, hash)
		}
		if good[kind] == 0 {
			t.Fatalf("trace has no %s event with both an actor and a goid (hash %#x)", name, hash)
		}
	}
	if readyWithWaker == 0 {
		t.Fatalf("trace has no ready event naming its waker (hash %#x)", hash)
	}

}

// TestContractIdentityLeak proves identity entries carry parent, spawn PC and
// blocking PC, and that an exited goroutine is removed.
func TestContractIdentityLeak(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:14",
		"hooks/runtime/proc.hook:43",
		"hooks/runtime/proc.hook:47",
	)

	dstIdentReset()
	dstIdentEnable(1)
	defer dstIdentEnable(0)

	const leaks = 3
	var helperActor uint64
	type key struct{ spawnPC, blockPC uintptr }
	groups := func() (map[key]int, int) {
		t.Helper()
		g := map[key]int{}
		total := 0
		for i := uint32(0); i < dstIdentCapN(); i++ {
			_, parent, spawnPC, blockPC, live := dstIdentAt(i)
			if live == 0 || parent != helperActor {
				continue
			}
			g[key{spawnPC, blockPC}]++
			total++
		}
		return g, total
	}

	var first, second map[key]int
	var firstTotal, secondTotal int
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		transient := make(chan struct{})
		stop := make(chan struct{})
		ready := make(chan struct{})
		go func() {
			dstSetSeed(0x5eed)
			helperActor = dstActor()
			go func() { <-transient }() // exits: must be removed between samples
			for i := 0; i < leaks; i++ {
				go func() { <-stop }() // survivors share one spawn site
			}
			close(ready)
		}()
		<-ready
		synctest.Wait()
		first, firstTotal = groups()
		close(transient)
		synctest.Wait()
		second, secondTotal = groups()
		close(stop)
	})

	if firstTotal != leaks+1 {
		t.Errorf("first sample: want %d live entries (transient + survivors), got %d", leaks+1, firstTotal)
	}
	if secondTotal != leaks {
		t.Errorf("after the transient exited: want %d survivors, got %d", leaks, secondTotal)
	}
	if len(second) != 1 {
		t.Fatalf("survivors should share one (spawn, block) site, got %d sites", len(second))
	}
	for k, n := range second {
		if n != leaks {
			t.Errorf("spawn site %#x: want %d survivors, got %d", k.spawnPC, leaks, n)
		}
		if k.blockPC == 0 {
			t.Errorf("spawn site %#x: survivor has no blocking PC", k.spawnPC)
		}
	}
	gone := 0
	for k := range first {
		if _, ok := second[k]; !ok {
			gone++
		}
	}
	if gone != 1 {
		t.Errorf("want exactly one spawn site freed on exit, got %d", gone)
	}

}

// TestContractClockEscapes proves a pure bubble makes no real syscalls while a
// real file read inside the bubble is counted with its caller PC.
func TestContractClockEscapes(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:45")

	dstEscReset()
	dstEscEnable(1)
	defer dstEscEnable(0)

	dstSetSeed(42)
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		selectSignature()
		runqSignature(8)
	})
	clean := dstEscTotalN()

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		b, err := os.ReadFile("go.mod")
		if err != nil {
			t.Fatalf("positive control read: %v", err)
		}
		if len(b) == 0 {
			t.Fatal("positive control read returned no data")
		}
	})
	dirty := dstEscTotalN()

	if clean != 0 {
		t.Errorf("a pure bubble made %d real syscall(s), want 0", clean)
	}
	if dirty == 0 {
		t.Error("a real file read inside the bubble counted no escape")
	}
	if dstEscOverflow() != 0 {
		t.Errorf("escape table overflowed: %d", dstEscOverflow())
	}
}

// TestContractMutexWaitIdle proves mutex and RWMutex waits are bubble-idle: a
// holder's virtual sleep expires while another goroutine waits for the lock.
func TestContractMutexWaitIdle(t *testing.T) {
	declareContract(t, "hooks/runtime/runtime2.hook:55")

	t.Run("mutex", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			start := time.Now()
			started := make(chan struct{})
			go func() {
				mu.Lock()
				close(started)
				time.Sleep(10 * time.Millisecond)
				mu.Unlock()
			}()
			<-started
			acq := make(chan struct{})
			go func() {
				mu.Lock()
				mu.Unlock()
				close(acq)
			}()
			<-acq
			if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
				t.Fatalf("waiter acquired after %v, want at least the holder's 10ms sleep", elapsed)
			}
		})
	})

	t.Run("rwmutex-writer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.RWMutex
			started := make(chan struct{})
			go func() {
				mu.RLock()
				close(started)
				time.Sleep(10 * time.Millisecond)
				mu.RUnlock()
			}()
			<-started
			done := make(chan struct{})
			go func() {
				mu.Lock()
				mu.Unlock()
				close(done)
			}()
			<-done
		})
	})

	t.Run("rwmutex-reader", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.RWMutex
			started := make(chan struct{})
			go func() {
				mu.Lock()
				close(started)
				time.Sleep(10 * time.Millisecond)
				mu.Unlock()
			}()
			<-started
			done := make(chan struct{})
			go func() {
				mu.RLock()
				mu.RUnlock()
				close(done)
			}()
			<-done
		})
	})
}
