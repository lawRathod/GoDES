//go:build dstseed

package overlaycheck

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

func lockRow(addr uintptr) (try, cont, block uint32, found bool) {
	for i := uint32(0); i < dstLockCapN(); i++ {
		a, t, c, b := dstLockAt(i)
		if a == addr {
			return t, c, b, true
		}
	}
	return 0, 0, 0, false
}

// TestContractLockAccounting proves the three lock-cost events are distinct:
// a failed TryLock, entering lockSlow, and actually blocking all increment their
// own counter on the lock's row.
func TestContractLockAccounting(t *testing.T) {
	declareContract(t,
		"hooks/internal/sync/mutex.hook:45",
		"hooks/internal/sync/mutex.hook:50",
		"hooks/internal/sync/mutex.hook:52",
	)

	dstLockReset()
	dstLockEnable(1)
	defer dstLockEnable(0)

	// Fast path only: an uncontended lock must not create a row.
	plain := new(sync.Mutex)
	for i := 0; i < 64; i++ {
		plain.Lock()
		plain.Unlock()
	}
	if _, _, _, found := lockRow(uintptr(unsafe.Pointer(plain))); found {
		t.Fatal("an uncontended lock was counted")
	}

	dstLockReset()
	mu := new(sync.Mutex)
	const tries = 64
	var failed int
	mu.Lock()
	waiter := make(chan struct{})
	go func() {
		mu.Lock() // contended: main holds it
		close(waiter)
		mu.Unlock()
	}()
	runtime.Gosched() // let the waiter reach lockSlow and block
	for i := 0; i < tries; i++ {
		if mu.TryLock() {
			mu.Unlock()
		} else {
			failed++
		}
	}
	mu.Unlock()
	<-waiter

	if failed != tries {
		t.Fatalf("test setup: %d of %d TryLock calls failed, want all", failed, tries)
	}
	try, cont, block, found := lockRow(uintptr(unsafe.Pointer(mu)))
	if !found {
		t.Fatal("the contended lock has no counter row")
	}
	if try < tries {
		t.Errorf("TryLock failures counted %d, want at least %d (held-lock path)", try, tries)
	}
	if cont == 0 {
		t.Errorf("entering lockSlow was not counted as contention")
	}
	if block == 0 {
		t.Errorf("a blocked waiter was not counted as blocked")
	}
	if dstLockOverflow() != 0 {
		t.Errorf("lock table overflowed: %d", dstLockOverflow())
	}
}

// TestContractLockTryCAS proves the compare-and-swap failure path of TryLock is
// counted too. Two goroutines on two Ps race TryLock; every failed call must
// appear in the lock's try counter, including the ones that loaded an unlocked
// state and lost the CAS.
func TestContractLockTryCAS(t *testing.T) {
	declareContract(t, "hooks/internal/sync/mutex.hook:57")

	prev := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(prev)
	dstLockReset()
	dstLockEnable(1)
	defer dstLockEnable(0)

	mu := new(sync.Mutex)
	var failed atomic.Int64
	var wg sync.WaitGroup
	const rounds = 200000
	wg.Add(2)
	for w := 0; w < 2; w++ {
		go func() {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				if mu.TryLock() {
					mu.Unlock()
				} else {
					failed.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	try, _, _, found := lockRow(uintptr(unsafe.Pointer(mu)))
	if !found {
		t.Fatal("the raced lock has no counter row")
	}
	if failed.Load() == 0 {
		t.Fatal("no TryLock call failed: the CAS-failure path was not exercised")
	}
	if int64(try) != failed.Load() {
		t.Fatalf("failed TryLock calls %d but the lock counter says %d (CAS-failure path missing)", failed.Load(), try)
	}
}

// TestContractMutexProfileOff proves mutexSampleContention refuses to sample
// while the seam is active. With the profile rate at 1 the stock predicate is
// always true, so a seam-on false is the recipe's observable effect.
func TestContractMutexProfileOff(t *testing.T) {
	declareContract(t, "hooks/runtime/lock_spinbit.hook:14")

	prev := runtime.SetMutexProfileFraction(1)
	defer runtime.SetMutexProfileFraction(prev)

	dstSetSeed(42)
	if dstMutexSampleContentionProbe() {
		t.Fatal("mutexSampleContention sampled with the seam on")
	}
	dstSetSeed(0)
	if !dstMutexSampleContentionProbe() {
		t.Fatal("control: mutexSampleContention did not sample with the seam off and rate 1")
	}
	dstSetSeed(42)
}
