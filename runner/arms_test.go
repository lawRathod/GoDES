package runner

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/faults"
)

// TestExpectedArms pins the arm sets the sweep trusts. The deterministic
// pair is not asserted here because a stock test process has no seam; the
// godes probe test exercises that case with dstseam.
func TestExpectedArms(t *testing.T) {
	b := Bench[*struct{}]{}
	if got := strings.Join(expectedArms(b, nil), ","); got != "quiet" {
		t.Errorf("quiet arms = %s, want quiet", got)
	}
	b.OneBubblePerProcess = true
	if got := strings.Join(expectedArms(b, nil), ","); got != "quiet" {
		t.Errorf("one-bubble quiet arms = %s, want quiet", got)
	}
	if got := strings.Join(expectedArms(b, &faults.Schedule{}), ","); got != "armed" {
		t.Errorf("one-bubble faulted arms = %s, want armed", got)
	}

	b.OneBubblePerProcess = false
	if got := strings.Join(expectedArms(b, &faults.Schedule{}), ","); got != "armed,control" {
		t.Errorf("faulted arms = %s, want armed,control", got)
	}
}
