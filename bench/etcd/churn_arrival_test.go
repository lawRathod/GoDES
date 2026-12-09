package etcd

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
)

func TestChurnArrivalIdentity(t *testing.T) {
	base := churnWorld{Keys: 200, ValueBytes: 256, Over: 20, EveryMs: 100}
	if got, want := base.String(), "keys=200 value_bytes=256 over=20 quota_bytes=0 sample_every=0 every_ms=100 period=\"\""; got != want {
		t.Fatalf("const envelope changed: got %q want %q", got, want)
	}
	if got, want := base.arm(), "-compaction-off"; got != want {
		t.Fatalf("const arm changed: got %q want %q", got, want)
	}
	exp := base
	exp.Arrival = "exp"
	if got, want := exp.String(), base.String()+" arrival=exp"; got != want {
		t.Fatalf("exp envelope: got %q want %q", got, want)
	}
	if got, want := exp.arm(), base.arm()+"-exp"; got != want {
		t.Fatalf("exp arm: got %q want %q", got, want)
	}
}

func TestChurnArrivalRefusals(t *testing.T) {
	t.Setenv("DST_ARRIVAL", "exp")
	if w := churnWorldFromEnv(); w.refused == "" {
		t.Fatal("exp without a mean gap must be refused, and it was not")
	}
	t.Setenv("DST_EVERY", "100")
	if w := churnWorldFromEnv(); w.refused != "" {
		t.Fatalf("exp with a mean gap was refused: %s", w.refused)
	}
	t.Setenv("DST_ARRIVAL", "gamma")
	if w := churnWorldFromEnv(); w.refused == "" {
		t.Fatal("an unknown arrival kind must be refused, and it was not")
	}
	t.Setenv("DST_ARRIVAL", "const")
	w := churnWorldFromEnv()
	if w.refused != "" || w.Arrival != "" {
		t.Fatalf("const must normalize to empty and no refusal: refused=%q arrival=%q", w.refused, w.Arrival)
	}
	// A pin bypasses the env check, so the kind is re-validated against the pinned value.
	t.Setenv("DST_ARRIVAL", "")
	t.Setenv("DSTPIN", "arrival=gamma")
	if w := churnWorldFromEnv(); w.refused == "" {
		t.Fatal("a pinned unknown arrival kind must be refused, and it was not")
	}
	t.Setenv("DSTPIN", "arrival=exp")
	t.Setenv("DST_EVERY", "0")
	if w := churnWorldFromEnv(); w.refused == "" {
		t.Fatal("a pinned exp without a mean gap must be refused, and it was not")
	}
}

func TestChurnArrivalScheduleDeterministic(t *testing.T) {
	a := runner.Arrival{Kind: runner.ArrivalExp, Mean: 100 * time.Millisecond}
	var first []time.Duration
	for run := 0; run < 5; run++ {
		sched, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(7, "arrival"))
		if err != nil {
			t.Fatalf("schedule: %v", err)
		}
		if len(sched) == 0 {
			t.Fatal("the horizon must hold arrivals at this mean")
		}
		if run == 0 {
			first = sched
			continue
		}
		if len(sched) != len(first) {
			t.Fatalf("run %d: %d instants against %d on the first run — same seed, different load", run, len(sched), len(first))
		}
		for i := range sched {
			if sched[i] != first[i] {
				t.Fatalf("run %d: instant %d is %d against %d — same seed, different load", run, i, sched[i], first[i])
			}
		}
	}
	// A different seed draws a different load: if it did not, the sweep would measure the instrument.
	other, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(8, "arrival"))
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if sameSchedule(other, first) {
		t.Fatal("a different seed produced the same schedule")
	}
	// The substream NAME is part of the derivation, so a schedule drawn for the retry stream cannot be
	// mistaken for the arrival stream's.
	renamed, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(7, "load"))
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if sameSchedule(renamed, first) {
		t.Fatal("a different substream name produced the same schedule")
	}
}

func sameSchedule(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
