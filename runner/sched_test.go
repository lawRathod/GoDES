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

// TestSchedSpecOfRandPrio pins how a bench states the old policy's K: in
// Sched ("randprio:3") or as RandPrioLevels beside a bare "randprio".
func TestSchedSpecOfRandPrio(t *testing.T) {
	t.Setenv("DSTSCHED", "")
	t.Setenv("DSTPCTSTEPS", "")
	want := rtseam.SchedSpec{Policy: rtseam.SchedRandPrio, K: 3}
	for _, b := range []Bench[struct{}]{
		{Name: "spelled", Sched: "randprio:3"},
		{Name: "field", Sched: "randprio", RandPrioLevels: 3},
		{Name: "both", Sched: "randprio:3", RandPrioLevels: 3},
	} {
		got, err := schedSpecOf(b)
		if err != nil || got != want {
			t.Errorf("%s: schedSpecOf = %+v, %v; want %+v", b.Name, got, err, want)
		}
	}
	for _, b := range []Bench[struct{}]{
		{Name: "no-k", Sched: "randprio"},
		{Name: "zero", Sched: "randprio:0"},
		{Name: "negative", Sched: "randprio", RandPrioLevels: -1},
		{Name: "conflict", Sched: "randprio:2", RandPrioLevels: 3},
		{Name: "not-randprio", Sched: "lifo", RandPrioLevels: 3},
		{Name: "no-policy", RandPrioLevels: 3},
	} {
		if got, err := schedSpecOf(b); err == nil {
			t.Errorf("%s: schedSpecOf accepted %+v", b.Name, got)
		}
	}
}

// TestSchedSpecOfPCT pins real pct's inputs: the depth is in Sched or
// PCTDepth, and k comes from PCTSteps or DSTPCTSTEPS. Missing k is refused.
func TestSchedSpecOfPCT(t *testing.T) {
	t.Setenv("DSTSCHED", "")
	t.Setenv("DSTPCTSTEPS", "")
	want := rtseam.SchedSpec{Policy: rtseam.SchedPCT, Depth: 3, Steps: 100}
	for _, b := range []Bench[struct{}]{
		{Name: "spelled", Sched: "pct:3", PCTSteps: 100},
		{Name: "field", Sched: "pct", PCTDepth: 3, PCTSteps: 100},
		{Name: "both", Sched: "pct:3", PCTDepth: 3, PCTSteps: 100},
	} {
		got, err := schedSpecOf(b)
		if err != nil || got != want {
			t.Errorf("%s: schedSpecOf = %+v, %v; want %+v", b.Name, got, err, want)
		}
	}
	for _, b := range []Bench[struct{}]{
		{Name: "no-depth", Sched: "pct", PCTSteps: 100},
		{Name: "zero-depth", Sched: "pct:0", PCTSteps: 100},
		{Name: "no-k", Sched: "pct:3"},
		{Name: "negative-k", Sched: "pct:3", PCTSteps: -1},
		{Name: "too-large-k", Sched: "pct:3", PCTSteps: int(rtseam.MaxPCTSteps) + 1},
		{Name: "depth-conflict", Sched: "pct:2", PCTDepth: 3, PCTSteps: 100},
		{Name: "not-pct", Sched: "lifo", PCTDepth: 3, PCTSteps: 100},
	} {
		if got, err := schedSpecOf(b); err == nil {
			t.Errorf("%s: schedSpecOf accepted %+v", b.Name, got)
		}
	}

	t.Setenv("DSTSCHED", "randprio:5")
	if got, err := schedSpecOf(Bench[struct{}]{Name: "env"}); err != nil || got.K != 5 || got.Policy != rtseam.SchedRandPrio {
		t.Errorf("DSTSCHED=randprio:5 = %+v, %v; want randprio with K 5", got, err)
	}
	t.Setenv("DSTSCHED", "pct")
	if got, err := schedSpecOf(Bench[struct{}]{Name: "env", PCTSteps: 100}); err == nil {
		t.Errorf("DSTSCHED=pct without a depth was accepted: %+v", got)
	}
	t.Setenv("DSTSCHED", "pct:5")
	if got, err := schedSpecOf(Bench[struct{}]{Name: "env", PCTSteps: 100}); err == nil {
		t.Errorf("DSTSCHED=pct:5 without DSTPCTSTEPS was accepted (bench PCTSteps must not silently supply it): %+v", got)
	}
	t.Setenv("DSTPCTSTEPS", "200")
	if got, err := schedSpecOf(Bench[struct{}]{Name: "env", Sched: "fifo"}); err != nil || got.Policy != rtseam.SchedPCT || got.Depth != 5 || got.Steps != 200 {
		t.Errorf("DSTSCHED=pct:5 DSTPCTSTEPS=200 = %+v, %v; want pct depth 5 steps 200", got, err)
	}
}

// TestRowKeyIncludesSchedParams: two policies, pct depths or pct step budgets
// at one seed are different cells.
func TestRowKeyIncludesSchedParams(t *testing.T) {
	base := Record{Bench: "bench", Seed: 1, Profile: "quiet", Arm: "quiet", Sched: &Sched{Policy: "pct", Depth: 2, Steps: 100}}
	for _, other := range []*Sched{
		{Policy: "pct", Depth: 3, Steps: 100},
		{Policy: "pct", Depth: 2, Steps: 200},
		{Policy: "randprio", K: 2},
		{Policy: "fifo"},
	} {
		o := base
		o.Sched = other
		if rowKey(base) == rowKey(o) {
			t.Fatalf("rowKey ignores scheduler parameters: both %q for %+v and %+v", rowKey(base), base.Sched, other)
		}
	}
}
