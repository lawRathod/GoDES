//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"sync"
	"testing"
	"testing/synctest"
	"unsafe"
)

// Lock-acquisition kinds, mirroring the dstLock* constants in the seam. There is
// no spin kind: the mutex's adaptive spin cannot fire at GOMAXPROCS=1.
const (
	lockKindTry     = 1
	lockKindContend = 2
	lockKindBlock   = 3
)

// lockEntry finds the counter row for one lock by its address, so an assertion is
// about OUR lock and not about whatever the test framework happened to lock.
func lockEntry(addr uintptr) (try, cont, block uint32, found bool) {
	for i := uint32(0); i < dstLockCapN(); i++ {
		a, t, c, b := dstLockAt(i)
		if a == addr {
			return t, c, b, true
		}
	}
	return 0, 0, 0, false
}

func TestLockAccounting(t *testing.T) {
	setGOMAX(t)
	dstLockReset()
	dstLockEnable(1)
	defer dstLockEnable(0)

	// 1. Uncontended: fast path only, so our lock must have no row at all.
	plain := new(sync.Mutex)
	synctest.Test(t, func(t *testing.T) {
		for i := 0; i < 64; i++ {
			plain.Lock()
			plain.Unlock()
		}
	})
	if _, _, _, found := lockEntry(uintptr(unsafe.Pointer(plain))); found {
		t.Error("an uncontended lock was counted")
	}
	fmt.Println("LOCK uncontended row=absent")

	dstLockReset()
	mu := new(sync.Mutex)
	var spinFails int
	const tries = 64
	synctest.Test(t, func(t *testing.T) {
		mu.Lock()
		waiter := make(chan struct{})
		go func() {
			mu.Lock() // contended: main holds it
			close(waiter)
			mu.Unlock()
		}()
		runtime.Gosched() // let the waiter reach the slow path and block
		for i := 0; i < tries; i++ {
			if mu.TryLock() {
				mu.Unlock()
			} else {
				spinFails++
			}
		}
		mu.Unlock()
		<-waiter
	})

	lt, lc, lb, found := lockEntry(uintptr(unsafe.Pointer(mu)))
	fmt.Printf("LOCK spin_fails=%d ourlock try=%d cont=%d block=%d found=%v overflow=%d\n",
		spinFails, lt, lc, lb, found, dstLockOverflow())

	if !found {
		t.Fatal("the contended lock has no counter row")
	}
	if lt < tries {
		t.Errorf("try-fails on our lock: want >= %d, got %d", tries, lt)
	}
	if lc == 0 {
		t.Error("contended: want > 0, got 0")
	}
	if lb == 0 {
		t.Error("blocked: want > 0, got 0")
	}
	if dstLockOverflow() != 0 {
		t.Errorf("lock table overflowed: %d", dstLockOverflow())
	}

	// Report shape: rows sorted by work, so a run report can name the hot lock.
	type row struct {
		addr    uintptr
		t, c, b uint32
	}
	var rows []row
	for i := uint32(0); i < dstLockCapN(); i++ {
		a, x, y, z := dstLockAt(i)
		if a == 0 {
			continue
		}
		rows = append(rows, row{a, x, y, z})
	}
	sort.Slice(rows, func(i, j int) bool {
		wi, wj := rows[i].t+rows[i].c+rows[i].b, rows[j].t+rows[j].c+rows[j].b
		if wi != wj {
			return wi > wj
		}
		return rows[i].addr < rows[j].addr
	})
	for i, r := range rows {
		if i == 5 {
			break
		}
		fmt.Printf("LOCK site=%#x try=%d cont=%d block=%d\n", r.addr, r.t, r.c, r.b)
	}
}

func TestLockRun(t *testing.T) {
	setGOMAX(t)
	on := os.Getenv("CHECK_LOCK") == "1"
	if on {
		dstLockReset()
		dstLockEnable(1)
	} else {
		dstLockEnable(0)
	}

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		measure("RESEED")
		// Real contention, so the counters have something to count.
		var mu sync.Mutex
		var wg sync.WaitGroup
		n := 0
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				mu.Lock()
				n++
				mu.Unlock()
			}()
		}
		wg.Wait()
		if n != 4 {
			t.Errorf("workload: want 4 increments, got %d", n)
		}
	})
	dstLockEnable(0)
	fmt.Printf("LOCKRUN enabled=%v try=%d cont=%d block=%d\n", on,
		dstLockTotalN(lockKindTry), dstLockTotalN(lockKindContend), dstLockTotalN(lockKindBlock))
}
