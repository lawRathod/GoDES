//go:build mutexprobe

// Package overlaycheck: mutex deadlock/livelock probes.
package overlaycheck

import (
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
)

// A: lock-order inversion. Both goroutines hold one lock and then want the
// other; main parks so nothing else can change the outcome.
func TestOrderInversionDeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l1, l2 sync.Mutex
		held := make(chan struct{}, 2)
		release := make(chan struct{})

		go func() {
			l1.Lock()
			held <- struct{}{}
			<-release
			l2.Lock() // blocks: l2 is held by the other goroutine
			l2.Unlock()
			l1.Unlock()
		}()
		go func() {
			l2.Lock()
			held <- struct{}{}
			<-release
			l1.Lock() // blocks: l1 is held by the other goroutine
			l1.Unlock()
			l2.Unlock()
		}()
		<-held
		<-held
		close(release)
		select {} // main durably blocked; the two deadlock on each other
	})
}

// B: self-reentry. A non-reentrant mutex locked twice by one goroutine.
func TestSelfReentryDeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		mu.Lock()
		mu.Lock() // blocks forever: this goroutine already holds it
	})
}

// C: non-yielding spin.
func TestNonYieldingSpinLivelock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		mu.Lock() // main holds it for the whole test
		done := make(chan struct{})

		go func() {
			for {
				if mu.TryLock() { // never succeeds
					mu.Unlock()
					close(done)
					return
				}
			}
		}()
		<-done // main blocks; the spinner never yields, so nothing advances
	})
}

// D: RWMutex recursive read with a pending writer.
func TestRWMutexRecursiveReadDeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.RWMutex
		mu.RLock() // held for the whole test

		writerArrived := make(chan struct{})
		go func() {
			close(writerArrived)
			mu.Lock() // waits for the read lock to be released
			mu.Unlock()
		}()
		<-writerArrived
		runtime.Gosched() // let the writer reach Lock and park as a pending writer

		mu.RLock() // refused while a writer waits -> deadlock
	})
}

// E: WaitGroup that is waited on but never completed.
func TestWaitGroupDeadlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(1)
		wg.Wait() // nobody will ever call Done
	})
}
