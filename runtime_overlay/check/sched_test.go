package overlaycheck

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

const (
	selectTrials = 32 // one signature bit per trial
	workers      = 8
)

// Decision sites, mirroring the dstSite* constants in the runtime seam
// (mkpatch.py SEAM). A draw's address is (actor, site, ordinal).
const (
	siteRunq    = 1
	siteShuffle = 2
	siteSelect  = 3
	siteMap     = 4
	siteTimer   = 5
	siteRand    = 6
	siteCheap   = 7
	siteCrypto  = 8
)

// selectSignature takes selectTrials selects, each with exactly two ready cases, and records which case won as a bit.
func selectSignature() uint32 {
	var sig uint32
	for i := 0; i < selectTrials; i++ {
		a := make(chan struct{}, 1)
		b := make(chan struct{}, 1)
		a <- struct{}{}
		b <- struct{}{}
		select {
		case <-a:
			sig |= 1 << i
		case <-b:
		}
	}
	return sig
}

// runqSignature spawns workers goroutines that race for a ticket.
func runqSignature() string {
	var ticket atomic.Int64
	order := make([]int, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for id := 0; id < workers; id++ {
		go func() {
			defer wg.Done()
			order[int(ticket.Add(1))-1] = id
		}()
	}
	wg.Wait()
	out := make([]byte, 0, workers)
	for _, id := range order {
		out = append(out, byte('0'+id))
	}
	return string(out)
}

func measure(label string) {
	seed := os.Getenv("DSTSEED")
	if seed == "" {
		seed = "unset"
	}
	fmt.Printf("%-5s SEED=%-6s GOMAXPROCS=%d SELECT=%08x ORDER=%s\n",
		label, seed, runtime.GOMAXPROCS(0), selectSignature(), runqSignature())
}

// setGOMAX uses CHECK_GOMAX if set, else 1.
func setGOMAX(t *testing.T) {
	n := 1
	if v := os.Getenv("CHECK_GOMAX"); v != "" {
		if got, err := strconv.Atoi(v); err == nil {
			n = got
		}
	}
	prev := runtime.GOMAXPROCS(n)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
}

func TestSeededScheduling(t *testing.T) {
	setGOMAX(t)

	synctest.Test(t, func(t *testing.T) {
		seedRuntime(os.Getenv("DSTSEED"))
		measure("RESEED")
	})
}

// TestSeededSchedulingBootOnly relies on the seed being read once at runtime startup (the patch reads DSTSEED in schedinit) and nothing else.
func TestSeededSchedulingBootOnly(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	synctest.Test(t, func(t *testing.T) {
		measure("BOOT")
	})
}

func TestDecisionAddresses(t *testing.T) {
	setGOMAX(t)

	synctest.Test(t, func(t *testing.T) {
		seedRuntime(os.Getenv("DSTSEED"))
		a := actorIdentity()
		fmt.Printf("ADDR ACTOR=%016x site=%d: %016x %016x %016x   site=%d: %016x %016x\n",
			a, siteSelect,
			decisionValue(a, siteSelect, 0),
			decisionValue(a, siteSelect, 1),
			decisionValue(a, siteSelect, 2),
			siteRunq,
			decisionValue(a, siteRunq, 0),
			decisionValue(a, siteRunq, 1))
	})
}

// TestOrderOnly measures nothing but the run queue, so the only decisions in play are the runqput coin flips.
func TestOrderOnly(t *testing.T) {
	setGOMAX(t)

	synctest.Test(t, func(t *testing.T) {
		seedRuntime(os.Getenv("DSTSEED"))
		fmt.Printf("ORDERONLY GOMAXPROCS=%d ORDER=%s\n", runtime.GOMAXPROCS(0), runqSignature())
	})
}
