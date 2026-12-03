//go:build dstseed && faultcheck

package overlaycheck

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// TestFaultMagnitude is the certificate for the fault module's MAGNITUDE mode: the clock transform and the deadline scale.
func TestFaultMagnitude(t *testing.T) {
	installFaults(t)
	setGOMAX(t)

	const (
		workers = 4
		sleeps  = 3
		sleepMs = 10
	)

	var sel uint32
	var ord string
	var elapsed time.Duration

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)

		start := time.Now()
		var done sync.WaitGroup
		for i := 0; i < workers; i++ {
			done.Add(1)
			go func(i int) {
				defer done.Done()
				for k := 0; k < sleeps; k++ {
					time.Sleep(time.Duration(sleepMs+i) * time.Millisecond)
				}
			}(i)
		}
		done.Wait()
		elapsed = time.Since(start)

		sel, ord = selectSignature(), runqSignature()
		fmt.Printf("RESEED SEED=42 GOMAXPROCS=1 SELECT=%08x ORDER=%s\n", sel, ord)
	})

	nwins, clockPermille, deadlinePermille, lostWakePermille, strandPermille, skewOffsetMs := dstFaultCfg()
	armed, reached, fired := dstFaultStats()
	fmt.Printf("FAULTCFG nwins=%d clock_permille=%d deadline_permille=%d lostwake_permille=%d strand_permille=%d skew_offset_ms=%d\n",
		nwins, clockPermille, deadlinePermille, lostWakePermille, strandPermille, skewOffsetMs)
	fmt.Printf("FAULTSTATS armed=%d reached=%d fired=%d\n", armed, reached, fired)
	for i := uint64(0); i < dstFaultRecCount() && i < dstFaultRecCapN(); i++ {
		kind, at, actor, ordinal := dstFaultAt(i)
		fmt.Printf("FAULTREC kind=%d at_offset_ms=%d actor=%#x ordinal=%d\n",
			kind, (at-dstFaultBaseN())/1e6, actor, ordinal)
	}
	fmt.Printf("FAULTRUN elapsed_ms=%d\n", elapsed.Milliseconds())
}
