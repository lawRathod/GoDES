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
