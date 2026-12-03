//go:build dstseed && faultcheck

package overlaycheck

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
)

func TestFaultSelective(t *testing.T) {
	installFaults(t)
	setGOMAX(t)

	var sel uint32
	var ord string
	var completed int

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)

		// A contended mutex: every Lock that finds a waiter parks in
		// semacquire, and each Unlock hands a token to exactly one of them.
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 4; k++ {
					mu.Lock()
					completed++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		sel, ord = selectSignature(), runqSignature()
		fmt.Printf("RESEED SEED=42 GOMAXPROCS=1 SELECT=%08x ORDER=%s\n", sel, ord)
		fmt.Printf("SELECTIVE completed=%d\n", completed)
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
	fmt.Printf("SELECTIVERUN completed=%d\n", completed)
}
