//go:build dstseed && faultcheck

package overlaycheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// TestIOFault is the certificate for the machine I/O site: the five functions in internal/poll that every fd operation funnels through.
func TestIOFault(t *testing.T) {
	installFaults(t)
	setGOMAX(t)

	armed := os.Getenv("DSTFAULT_IO") != ""
	dir := t.TempDir()
	path := filepath.Join(dir, "io.txt")

	var wrote, readErr error
	var elapsed time.Duration

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		wrote = os.WriteFile(path, []byte("payload"), 0o600)
		_, readErr = os.ReadFile(path)
		elapsed = time.Since(start)
	})

	injected := 0
	if readErr != nil {
		injected = 1
	}
	fmt.Printf("IORUN armed=%d elapsed_ms=%d fail_injected=%d\n", b2i(armed), elapsed.Milliseconds(), injected)

	if !armed {
		// The control: with no machine.io faults the operations are the identity.
		if wrote != nil {
			t.Fatalf("control write failed: %v", wrote)
		}
		if readErr != nil {
			t.Fatalf("control read failed: %v", readErr)
		}
		if elapsed > 15*time.Millisecond {
			t.Fatalf("control took %v: something is delaying I/O with no fault declared", elapsed)
		}
		return
	}

	// Delay: write + read, at least 20ms each.
	if elapsed < 40*time.Millisecond {
		t.Fatalf("two operations took %v: the declared 20ms-per-op delay did not apply", elapsed)
	}
	// Fail: reads only, so the write succeeded and the read carries the injected error.
	if wrote != nil {
		t.Fatalf("the write was failed, but the fault is keyed to reads: %v", wrote)
	}
	if !errors.Is(readErr, syscall.EIO) {
		t.Fatalf("want an injected EIO on the read, got %v", readErr)
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
