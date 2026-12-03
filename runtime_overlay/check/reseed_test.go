//go:build dstseed

// The patched-toolchain-only arm: it linknames the runtime seam that ../mkpatch.py adds.
package overlaycheck

import (
	"fmt"
	"runtime"
	"testing"
	"testing/synctest"
)

func TestReseedInProcess(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	for pass, seed := range []uint64{42, 42, 7} {
		synctest.Test(t, func(t *testing.T) {
			dstSetSeed(seed)
			fmt.Printf("PASS=%d SEED=%-6d GOMAXPROCS=%d SELECT=%08x ORDER=%s\n",
				pass, seed, runtime.GOMAXPROCS(0), selectSignature(), runqSignature())
		})
	}
}
