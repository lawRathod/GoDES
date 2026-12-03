//go:build dstseed && faultcheck

package overlaycheck

import (
	"fmt"
	"math/rand"
	"testing"
	"testing/synctest"
	"time"
)

// TestFaultTimerDrop is the certificate for fault A4: a timer arming is pushed to maxWhen, so the deadline never takes effect while the run has other work.
func TestFaultTimerDrop(t *testing.T) {
	installFaults(t)
	setGOMAX(t)

	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		start := time.Now()
		done := make(chan struct{})
		go func() {
			time.Sleep(10 * time.Millisecond)
			close(done)
		}()
		<-done
		elapsed = time.Since(start)
	})

	armed, reached, fired := dstFaultStats()
	fmt.Printf("FAULTSTATS armed=%d reached=%d fired=%d\n", armed, reached, fired)
	fmt.Printf("TIMERRUN elapsed_ms=%d\n", elapsed.Milliseconds())
}

func TestFaultSeedCollapse(t *testing.T) {
	installFaults(t)
	setGOMAX(t)

	var a, b int64
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		a = rand.New(rand.NewSource(1)).Int63()
		b = rand.New(rand.NewSource(2)).Int63()
	})

	distinct := 2
	if a == b {
		distinct = 1
	}
	fmt.Printf("SEEDCOLLAPSE a=%d b=%d distinct=%d\n", a, b, distinct)
}
