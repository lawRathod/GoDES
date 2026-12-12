//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

// TestChildHeapAddress is the child half of the heap-address contract. It
// allocates two small objects and prints their addresses. The heap base is
// chosen in mallocinit, before any test code can run, so two processes are the
// only place the choice is observable.
func TestChildHeapAddress(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_HEAP") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	a := new(int)
	b := new(int)
	*a, *b = 1, 2
	fmt.Printf("HEAP %p %p\n", a, b)
	fmt.Printf("HEAPDRAW %d\n", dstHeapSeedProbe())
}

// TestContractHeapAddressDeterminism proves the heap base is a function of the
// seed, not of the host. Before the heap recipe, mallocinit drew the base from
// bootstrapRand, whose state is seeded from host entropy at startup; the same
// seed then landed the heap at a different address in every process. Code that
// orders work by a pointer address -- a tree tiebreak, a struct map key that
// holds a pointer -- follows that address, so the run was not a function of the
// seed.
//
// The probe is deliberately two allocations rather than a broad layout: their
// addresses move if and only if the base (or the allocator's first span) moves.
// A constant heap seed is not enough: seeds 1 and 2 must disagree, so a
// hard-coded base fails the second half even though it makes repeats equal.
func TestContractHeapAddressDeterminism(t *testing.T) {
	declareContract(t, "hooks/runtime/malloc.hook:9")

	child := func(seed string) string {
		t.Helper()
		return mustChild(t, "TestChildHeapAddress", map[string]string{
			"OVERLAY_CHILD_HEAP": "1",
			"DSTSEED":            seed,
			"GOMAXPROCS":         "1",
			"GODEBUG":            "asyncpreemptoff=1",
		}, 30*time.Second)
	}

	// This is the deterministic half: without the recipe mallocinit never calls
	// dstHeapRand, whatever the host's entropy happened to be.
	first := child("1")
	if draws := field(t, first, "HEAPDRAW"); draws != "1" {
		t.Fatalf("the heap seed draw ran %s time(s), want once: the heap base did not come from the seam's draw", draws)
	}
	base := field(t, first, "HEAP")
	for i := 0; i < 7; i++ {
		if got := field(t, child("1"), "HEAP"); got != base {
			t.Fatalf("seed 1 process %d allocated at %s, first process at %s: the heap base followed the host, not the seed", i+2, got, base)
		}
	}
	if other := field(t, child("2"), "HEAP"); other == base {
		t.Fatalf("seeds 1 and 2 both produced heap addresses %s: the base is constant, not drawn from the seed", base)
	}
}
