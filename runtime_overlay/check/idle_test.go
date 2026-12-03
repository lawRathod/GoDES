//go:build dstseed

package overlaycheck

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestMutexWaitIsIdle(t *testing.T) {
	setGOMAX(t)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		held := make(chan struct{})
		waiterDone := make(chan struct{})

		go func() {
			mu.Lock()
			close(held)
			time.Sleep(10 * time.Millisecond) // virtual, and under the lock
			mu.Unlock()
		}()
		<-held
		go func() {
			mu.Lock()
			mu.Unlock()
			close(waiterDone)
		}()
		synctest.Wait() // the waiter is parked on the mutex here

		start := time.Now() // virtual
		select {
		case <-waiterDone:
		case <-time.After(time.Second):
			t.Fatal("the mutex waiter never became idle: the clock could not advance past the holder's sleep")
		}
		elapsed := time.Since(start)
		if elapsed < 10*time.Millisecond {
			t.Fatalf("the waiter got the lock after %v of virtual time, before the holder's 10ms sleep elapsed", elapsed)
		}
		fmt.Printf("IDLEMUTEX virtual_ms=%d\n", elapsed.Milliseconds())
	})
}

// TestRWMutexWaitIsIdle is the same assertion for the two RWMutex wait paths, which are
// separate park reasons (and separate semaphore paths in internal/sync).
func TestRWMutexWaitIsIdle(t *testing.T) {
	setGOMAX(t)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.RWMutex
		held := make(chan struct{})
		writerDone := make(chan struct{})

		go func() {
			mu.RLock()
			close(held)
			time.Sleep(10 * time.Millisecond) // virtual, and under the read lock
			mu.RUnlock()
		}()
		<-held
		go func() {
			mu.Lock() // blocks while the reader sleeps
			mu.Unlock()
			close(writerDone)
		}()
		synctest.Wait()

		start := time.Now() // virtual
		select {
		case <-writerDone:
		case <-time.After(time.Second):
			t.Fatal("the RWMutex writer never became idle: the clock could not advance past the reader's sleep")
		}
		if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
			t.Fatalf("the writer got the lock after %v of virtual time, before the 10ms read-lock sleep elapsed", elapsed)
		}
		fmt.Printf("IDLEMUTEX rw virtual_ms=%d\n", time.Since(start).Milliseconds())
	})
}
