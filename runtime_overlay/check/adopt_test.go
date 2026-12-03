//go:build dstseed

package overlaycheck

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// foreignChan is created at package init: it belongs to no bubble, which is exactly the
// situation the adoption patch exists for.
var foreignChan = make(chan struct{})

// TestBubbleAdoption: a select whose cases include a package-init channel must count as idle inside a bubble, so the clock can reach the other cases' timer.
func TestBubbleAdoption(t *testing.T) {
	setGOMAX(t)
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		go func() {
			select {
			case <-foreignChan: // never sent to; the point is that this case is foreign
			case <-time.After(10 * time.Millisecond):
			}
			close(done)
		}()
		synctest.Wait() // let the select park before anything is measured

		start := time.Now() // virtual
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("the foreign-channel select never became idle: the clock could not advance")
		}
		if elapsed := time.Since(start); elapsed < 10*time.Millisecond {
			t.Fatalf("the 10 ms timer fired after only %v of virtual time", elapsed)
		}
		fmt.Printf("ADOPT virtual_ms=%d\n", time.Since(start).Milliseconds())
	})
}
