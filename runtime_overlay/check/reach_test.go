//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"testing"
	"testing/synctest"
)

func TestReachRun(t *testing.T) {
	setGOMAX(t) // the seam assumes one P; without this the schedule is not a decision at all
	on := os.Getenv("CHECK_REACH") == "1"
	if on {
		dstReachReset()
		dstReachEnable(1)
	} else {
		dstReachEnable(0)
	}
	before := drawCount()
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		measure("RESEED")
	})
	draws := drawCount() - before
	dstReachEnable(0)
	fmt.Printf("REACH draws=%d enabled=%v\n", draws, on)

	if !on {
		return
	}

	perSite := map[uint32]uint64{}
	actors := map[uint32]map[uint64]bool{}
	var total uint64
	for i := uint32(0); i < dstReachCapN(); i++ {
		actor, site, count := dstReachAt(i)
		if count == 0 {
			continue
		}
		if actors[site] == nil {
			actors[site] = map[uint64]bool{}
		}
		actors[site][actor] = true
		perSite[site] += uint64(count)
		total += uint64(count)
	}
	if total == 0 {
		t.Fatal("reach table empty after an enabled run")
	}
	if len(actors[siteSelect]) == 0 {
		t.Error("no select-site reach recorded")
	}
	fifo := os.Getenv("DSTSCHED_FIFO")
	if fifo == "" {
		fifo = "1" // the simulated default, see base.go
	}
	switch {
	case fifo == "0" && len(actors[siteRunq]) == 0:
		t.Error("no runq-site reach recorded with the stock tie-break active")
	case fifo != "0" && len(actors[siteRunq]) != 0:
		t.Error("runq-site reach recorded while the run-queue FIFO is in play")
	}
	// Iterate the fixed site list, never the map: the report must be stable
	// whatever the runtime happens to have reached.
	for _, site := range []uint32{siteRunq, siteShuffle, siteSelect, siteMap, siteTimer, siteRand, siteCheap, siteCrypto} {
		if perSite[site] == 0 {
			continue
		}
		fmt.Printf("REACH site=%d actors=%d draws=%d\n", site, len(actors[site]), perSite[site])
	}
	fmt.Printf("REACH TOTAL draws=%d slots=%d overflow=%d\n", total, dstReachCapN(), dstReachOverflow())
}

// drawCount reports the seam's cumulative draw count from the coverage counters.
func drawCount() uint64 {
	stamped, unstamped := dstCoverageCounts()
	return stamped + unstamped
}
