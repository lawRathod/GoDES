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

// TestSchedSpecOfPCT pins how a bench states pct's K: in Sched ("pct:3") or
// as PCTLevels beside a bare "pct". Missing or conflicting K is refused.
func TestSchedSpecOfPCT(t *testing.T) {
	t.Setenv("DSTSCHED", "")
	want := rtseam.SchedSpec{Policy: rtseam.SchedPCT, K: 3}
	for _, b := range []Bench[struct{}]{
		{Name: "spelled", Sched: "pct:3"},
		{Name: "field", Sched: "pct", PCTLevels: 3},
		{Name: "both", Sched: "pct:3", PCTLevels: 3},
	} {
		got, err := schedSpecOf(b)
		if err != nil || got != want {
			t.Errorf("%s: schedSpecOf = %+v, %v; want %+v", b.Name, got, err, want)
		}
	}
	for _, b := range []Bench[struct{}]{
		{Name: "no-k", Sched: "pct"},
		{Name: "zero", Sched: "pct:0"},
		{Name: "negative", Sched: "pct", PCTLevels: -1},
		{Name: "conflict", Sched: "pct:2", PCTLevels: 3},
		{Name: "not-pct", Sched: "lifo", PCTLevels: 3},
		{Name: "no-policy", PCTLevels: 3},
	} {
		if got, err := schedSpecOf(b); err == nil {
			t.Errorf("%s: schedSpecOf accepted %+v", b.Name, got)
		}
	}
	t.Setenv("DSTSCHED", "pct")
	if got, err := schedSpecOf(Bench[struct{}]{Name: "env", PCTLevels: 3}); err == nil {
		t.Errorf("DSTSCHED=pct without K was accepted: %+v", got)
	}
	t.Setenv("DSTSCHED", "pct:5")
	if got, err := schedSpecOf(Bench[struct{}]{Name: "env", Sched: "fifo"}); err != nil || got.K != 5 {
		t.Errorf("DSTSCHED=pct:5 = %+v, %v; want pct with K 5", got, err)
	}
}

// TestRowKeyIncludesPCTLevels: pct at two K values is two cells.
func TestRowKeyIncludesPCTLevels(t *testing.T) {
	a := Record{Bench: "bench", Seed: 1, Profile: "quiet", Arm: "quiet", Sched: &Sched{Policy: "pct", K: 2}}
	b := a
	b.Sched = &Sched{Policy: "pct", K: 5}
	if rowKey(a) == rowKey(b) {
		t.Fatalf("rowKey ignores pct's K: both are %q", rowKey(a))
	}
}
