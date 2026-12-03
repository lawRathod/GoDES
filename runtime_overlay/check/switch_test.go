//go:build dstseed

package overlaycheck

import (
	"fmt"
	"testing"
	"testing/synctest"
)

// TestSwitchDelay is feature D's certificate.
func TestSwitchDelay(t *testing.T) {
	setGOMAX(t)

	dstSetSeed(42)
	dstTraceReset()
	dstTraceEnable(1)

	var sel uint32
	var ord string
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		sel, ord = selectSignature(), runqSignature()
		fmt.Printf("RESEED SEED=42 GOMAXPROCS=1 SELECT=%08x ORDER=%s\n", sel, ord)
	})

	events, hash := dstTraceStats()
	fmt.Printf("DELAY k=%d events=%d hash=%#x delay_total=%d\n",
		dstSwitchDelayK(), events, hash, dstDelayTotalN())
}
