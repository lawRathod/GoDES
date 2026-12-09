package runner

import (
	"testing"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// TestApplySchedPolicyResolution pins the precedence and the fail-closed
// cases: DSTSCHED overrides a bench's declaration, fifo works without a seam,
// and an unknown or unhonourable policy is refused.
func TestApplySchedPolicyResolution(t *testing.T) {
	t.Setenv("DSTSCHED", "")
	if err := applySchedPolicy(Bench[struct{}]{Name: "default"}); err != nil {
		t.Fatalf("default policy: %v", err)
	}
	if err := applySchedPolicy(Bench[struct{}]{Name: "bad", Sched: "bogus"}); err == nil {
		t.Fatal("an unknown bench policy was accepted")
	}

	// The environment is the override: a bench declaration that would be
	// refused is not reached when DSTSCHED names a valid policy.
	t.Setenv("DSTSCHED", "fifo")
	if err := applySchedPolicy(Bench[struct{}]{Name: "override", Sched: "bogus"}); err != nil {
		t.Fatalf("DSTSCHED=fifo did not override the bench declaration: %v", err)
	}

	t.Setenv("DSTSCHED", "")
	if !rtseam.SeamPresent() {
		if err := applySchedPolicy(Bench[struct{}]{Name: "lifo", Sched: "lifo"}); err == nil {
			t.Fatal("a stock build accepted a non-fifo policy")
		}
	}
}

// TestRowKeyIncludesSchedPolicy proves two policies at one seed are two cells:
// the failure-row dedupe key must not let one policy's failure suppress the
// other's row.
func TestRowKeyIncludesSchedPolicy(t *testing.T) {
	base := Record{Bench: "bench", Seed: 1, Profile: "quiet", Arm: "quiet", Sched: &Sched{Policy: "fifo"}}
	other := base
	other.Sched = &Sched{Policy: "seeded"}
	if rowKey(base) == rowKey(other) {
		t.Fatalf("rowKey ignores the policy: both are %q", rowKey(base))
	}
}
