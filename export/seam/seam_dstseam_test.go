//go:build dstseam

package export

import (
	"os"
	"testing"
)

// TestSeamStatePresent pins the other half of the SeamState contract: a -tags=dstseam build must actually carry the probe.
func TestSeamStatePresent(t *testing.T) {
	present, active := SeamState()
	if !present {
		t.Fatal("dstseam build reports no probe — the tag did not compile seam_dstseam.go")
	}
	want := os.Getenv("DSTSEED") != "0"
	if active != want {
		t.Errorf("SeamState active=%v with DSTSEED=%q, want %v (DSTSEED=0 is the explicit off switch)",
			active, os.Getenv("DSTSEED"), want)
	}
}
