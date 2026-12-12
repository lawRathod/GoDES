//go:build dstseed

package overlaycheck

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/net/fake"
)

const (
	recipeSchedTimerArm  = "hooks/runtime/time.hook:21"
	recipeSchedTimerFire = "hooks/runtime/time.hook:23"
)

// schedSample is one node's bucket.
type schedSample struct {
	runnable, stamped                    uint32
	chanW, selectW, mutexW, netW, timerW uint32
	otherW, timers                       uint32
}

// schedAt reads one bucket, failing the test if the node never stamped it.
func schedAt(t *testing.T, node, bucket uint32) schedSample {
	t.Helper()
	seen, last, _ := dstSchedNodeAt(node)
	if seen == 0 || last < int32(bucket) {
		t.Fatalf("node %d has no evidence for bucket %d (seen=%d last=%d)", node, bucket, seen, last)
	}
	runnable, stamped, chanW, selectW, mutexW, netW, timerW, otherW, timers := dstSchedBucketAt(node, bucket)
	return schedSample{runnable, stamped, chanW, selectW, mutexW, netW, timerW, otherW, timers}
}

// TestContractSchedWaitReasons proves the goroutine ledger charges every park
// to the parking goroutine's node under the category its wait reason names,
// and that the simulated transport's socket waits read as network work rather
// than as channel receives.
//
// The expected numbers are the goroutines parked at the assertion: one channel
// receive (node 21), one two-case select (node 22), one mutex waiter (node 23)
// and one socket read (node 25).
func TestContractSchedWaitReasons(t *testing.T) {
	declareContract(t, recipeCPUStatus, "hooks/runtime/runtime2.hook:62")

	dstCPUReset()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		release2 := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			dstNodeSet(21)
			<-release
		}()
		go func() {
			defer wg.Done()
			dstNodeSet(22)
			select {
			case <-release:
			case <-release2:
			}
		}()
		var mu sync.Mutex
		mu.Lock()
		go func() {
			defer wg.Done()
			dstNodeSet(23)
			mu.Lock()
			mu.Unlock()
		}()
		a, _ := fake.NewFakeConnPair("a", "b", 0)
		wg.Add(1)
		go func() {
			defer wg.Done()
			dstNodeSet(25)
			buf := make([]byte, 8)
			_, _ = a.Read(buf)
		}()

		synctest.Wait()

		if s := schedAt(t, 21, 0); s.chanW != 1 {
			t.Fatalf("node 21 chan wait = %d, want 1", s.chanW)
		}
		if s := schedAt(t, 22, 0); s.selectW != 1 {
			t.Fatalf("node 22 select wait = %d, want 1", s.selectW)
		}
		if s := schedAt(t, 23, 0); s.mutexW != 1 {
			t.Fatalf("node 23 mutex wait = %d, want 1", s.mutexW)
		}
		if s := schedAt(t, 25, 0); s.netW != 1 {
			t.Fatalf("node 25 net wait = %d, want 1 (the fake conn's socket read)", s.netW)
		}
		close(release)
		close(release2)
		mu.Unlock()
		_ = a.Close()
		wg.Wait()
	})
}

// TestContractSchedRunnableMax proves the runnable cell is the most goroutines
// that were runnable in the bucket. Node 12 starts three children without
// yielding; they are all runnable at once before the spawner parks, and each
// then parks on the release channel.
func TestContractSchedRunnableMax(t *testing.T) {
	declareContract(t, recipeCPUStatus, "hooks/runtime/proc.hook:131")

	dstCPUReset()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			dstNodeSet(12)
			for i := 0; i < 3; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-release
				}()
			}
			<-release
		}()
		synctest.Wait()
		if s := schedAt(t, 12, 0); s.runnable != 3 {
			t.Fatalf("node 12 runnable max = %d, want 3", s.runnable)
		}
		close(release)
		wg.Wait()
	})
}

// TestContractSchedTimerFires proves a timer fire is counted on the node that
// armed the timer, not on the unlabelled timer goroutine. Omitting the arm hook
// leaves the fire on node 0; omitting the fire hook loses it on both.
func TestContractSchedTimerFires(t *testing.T) {
	declareContract(t, recipeSchedTimerArm, recipeSchedTimerFire)

	dstCPUReset()
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		go func() {
			dstNodeSet(14)
			time.Sleep(50 * time.Millisecond)
			close(done)
		}()
		// Blocking the bubble's main goroutine lets the clock advance to the
		// sleep's deadline; Wait alone does not move virtual time.
		<-done
		if s := schedAt(t, 14, 0); s.timers != 1 {
			t.Fatalf("node 14 timers fired = %d, want 1", s.timers)
		}
		if s := schedAt(t, 0, 0); s.timers != 0 {
			t.Fatalf("node 0 timers fired = %d, want 0: the fire belongs to the arming node", s.timers)
		}
	})
}

// TestContractSchedBuckets proves the ledger's 100 ms grid: a sleep of 150 ms
// fires in bucket 1, and the goroutine parks there afterwards. Bucket 0 stays
// empty, so a fire cannot be counted at the bubble's start.
func TestContractSchedBuckets(t *testing.T) {
	declareContract(t, recipeCPUStatus, recipeSchedTimerArm, recipeSchedTimerFire)

	dstCPUReset()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		slept := make(chan struct{})
		go func() {
			dstNodeSet(15)
			time.Sleep(150 * time.Millisecond)
			close(slept)
			<-release
		}()
		<-slept
		synctest.Wait()
		if s := schedAt(t, 15, 0); s.timers != 0 || s.chanW != 0 {
			t.Fatalf("bucket 0 = %+v, want no timer fire and no blocked goroutine", s)
		}
		if s := schedAt(t, 15, 1); s.timers != 1 || s.chanW != 1 {
			t.Fatalf("bucket 1 = %+v, want 1 timer fire and 1 channel wait", s)
		}
		close(release)
	})
}
