//go:build dstseed

package overlaycheck

import (
	"testing"
	"testing/synctest"
	"time"
)

// foreignChan is created at package init: it belongs to no bubble, exactly the
// situation the adoption recipes exist for.
var foreignChan = make(chan struct{})

// foreignSelectChan is a second package-init channel: adoption is permanent for
// the channel, so the two contracts must not share one and inherit a dead bubble.
var foreignSelectChan = make(chan struct{})

// foreignClosedChan and foreignClosedSelectChan are closed at package init,
// before any bubble exists. context.closedchan has exactly this shape: every
// canceled context's Done returns it, in whichever bubble asks. A closed channel
// can never block, so adoption must leave it pre-bubble and every bubble must be
// able to receive from it.
var foreignClosedChan = make(chan struct{})
var foreignClosedSelectChan = make(chan struct{})

func init() {
	close(foreignClosedChan)
	close(foreignClosedSelectChan)
}

// TestContractChanAdoption proves a direct receive on a package-init channel
// becomes idle inside a bubble, so the clock can advance to another case.
func TestContractChanAdoption(t *testing.T) {
	declareContract(t, "hooks/runtime/chan.hook:20")

	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		go func() {
			<-foreignChan // never sent to; adoption makes this wait idle
			close(done)
		}()
		synctest.Wait()

		start := time.Now()
		select {
		case <-done:
			t.Fatal("the foreign-channel receive completed without a send")
		case <-time.After(10 * time.Millisecond):
		}
		if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
			t.Fatalf("the 10ms timer fired after %v: the foreign receive was not idle", elapsed)
		}
		// Release the receiver so the bubble has no goroutines left when the
		// test goroutine returns; the same adoption makes this send legal.
		foreignChan <- struct{}{}
		<-done
	})
}

// TestContractChanClosedAdoption proves an already-closed package-init channel
// stays usable in a later bubble. Before the closed check in dstAdopt, the first
// bubble adopted context.closedchan, and the second bubble's receive on it was a
// fatal "receive on synctest channel from outside bubble".
func TestContractChanClosedAdoption(t *testing.T) {
	declareContract(t, "hooks/runtime/chan.hook:20")

	for i := 0; i < 2; i++ {
		synctest.Test(t, func(t *testing.T) {
			// A direct receive: this is chanrecv's adoption call, not select's.
			// The channel is closed, so the receive cannot block; a pinned bubble
			// would fatal before it returned.
			<-foreignClosedChan
		})
	}
}

// TestContractSelectClosedAdoption is the select path's half: a select whose
// closed package-init case is ready must not adopt that channel either.
func TestContractSelectClosedAdoption(t *testing.T) {
	declareContract(t, "hooks/runtime/select.hook:21")

	for i := 0; i < 2; i++ {
		bubble := i + 1
		synctest.Test(t, func(t *testing.T) {
			select {
			case <-foreignClosedSelectChan:
			default:
				t.Fatalf("bubble %d: a select on a channel closed before any bubble was not ready", bubble)
			}
		})
	}
}

// TestContractSelectAdoption proves a select whose cases include a package-init
// channel still counts as idle inside a bubble.
func TestContractSelectAdoption(t *testing.T) {
	declareContract(t, "hooks/runtime/select.hook:21")

	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		go func() {
			select {
			case <-foreignSelectChan:
			case <-time.After(10 * time.Millisecond):
			}
			close(done)
		}()
		synctest.Wait()

		start := time.Now()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("the foreign-channel select never became idle: the clock could not advance")
		}
		if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
			t.Fatalf("the 10ms timer fired after %v of virtual time", elapsed)
		}
	})
}
