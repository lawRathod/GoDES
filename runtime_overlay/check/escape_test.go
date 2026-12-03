//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"testing"
	"testing/synctest"
)

// TestClockEscapes is feature B's certificate: real syscalls made while a bubble is in scope are counted, attributed by caller PC.
func TestClockEscapes(t *testing.T) {
	setGOMAX(t)

	dstEscReset()
	dstEscEnable(1)
	defer dstEscEnable(0)

	// Phase 1: pure computation in a bubble. Pre-registered expectation: zero.
	dstSetSeed(42)
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		selectSignature()
		runqSignature()
	})
	clean := dstEscTotalN()

	// Phase 2: the positive control -- a real read inside the bubble.
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		b, err := os.ReadFile("go.mod")
		if err != nil {
			t.Fatalf("positive control read: %v", err)
		}
		if len(b) == 0 {
			t.Fatal("positive control read returned no data")
		}
	})
	dirty := dstEscTotalN()

	fmt.Printf("ESCAPE clean=%d with_real_read=%d overflow=%d\n", clean, dirty, dstEscOverflow())
	for i := uint32(0); i < dstEscCapN(); i++ {
		pc, n := dstEscAt(i)
		if n == 0 {
			continue
		}
		fmt.Printf("ESCAPE site=%#x count=%d\n", pc, n)
	}

	if clean != 0 {
		t.Errorf("a pure bubble made %d real syscall(s), want 0", clean)
	}
	if dirty == 0 {
		t.Error("positive control: a real file read inside the bubble counted no escape")
	}
}
