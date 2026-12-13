package runner

import (
	"strings"
	"testing"
)

// TestPCTChangePointVerdict is the failing control for the reachability
// check: a drawn change point beyond the run's actual scheduling decisions
// must fail loudly, while a reached point passes and a non-pct run recuses.
func TestPCTChangePointVerdict(t *testing.T) {
	off := pctChangePointVerdictOf(&Sched{Policy: "fifo"})
	if off.State != Na || off.Name != "pct_change_points_reached" {
		t.Fatalf("non-pct verdict = %+v, want NA pct_change_points_reached", off)
	}
	if got := pctChangePointVerdictOf(nil); got.State != Na {
		t.Fatalf("nil scheduler verdict = %+v, want NA", got)
	}
	reached := pctChangePointVerdictOf(&Sched{
		Policy: "pct", Depth: 2, Steps: 90_000, StepCount: 10_000,
		ChangePoints: []uint32{4_207},
	})
	if reached.State != Pass {
		t.Fatalf("reached change point = %+v, want PASS", reached)
	}
	beyond := pctChangePointVerdictOf(&Sched{
		Policy: "pct", Depth: 2, Steps: 2_000_000, StepCount: 89_136,
		ChangePoints: []uint32{937_922},
	})
	if beyond.State != Fail {
		t.Fatalf("unreached change point = %+v, want FAIL", beyond)
	}
	if !strings.Contains(beyond.Detail, "937922") || !strings.Contains(beyond.Detail, "step_count=89136") {
		t.Fatalf("unreached detail %q does not name the point and step count", beyond.Detail)
	}
	noPoints := pctChangePointVerdictOf(&Sched{Policy: "pct", Depth: 1, Steps: 10, StepCount: 7})
	if noPoints.State != Pass {
		t.Fatalf("pct d=1 = %+v, want PASS with no change points", noPoints)
	}
}
