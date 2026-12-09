package temporal

import (
	"testing"
	"time"
)

// TestQueuePeak pins the sweep's three judgements: concurrent depth, when it peaked, and the deferred-only depth.
func TestQueuePeak(t *testing.T) {
	cases := []struct {
		name         string
		tasks        []ActivityTaskTiming
		wantPeak     int
		wantPeakAt   int64
		wantDeferred int
	}{
		{
			name:     "empty",
			tasks:    nil,
			wantPeak: 0,
		},
		{
			name: "peak is the overlap, not the count",
			tasks: []ActivityTaskTiming{
				{ScheduledMs: 100, StartedMs: 200},
				{ScheduledMs: 150, StartedMs: 450},
				{ScheduledMs: 400, StartedMs: 900},
			},
			wantPeak:   2,
			wantPeakAt: 150,
		},
		{
			name: "a close in the same millisecond as an open does not inflate the peak",
			tasks: []ActivityTaskTiming{
				{ScheduledMs: 100, StartedMs: 300},
				{ScheduledMs: 300, StartedMs: 600},
			},
			wantPeak:   1,
			wantPeakAt: 100,
		},
		{
			name: "a task that never started and never expired counts as queued to the end",
			tasks: []ActivityTaskTiming{
				{ScheduledMs: 100},
				{ScheduledMs: 200, StartedMs: 500},
			},
			wantPeak:   2,
			wantPeakAt: 200,
		},
		{
			name: "deferred and fresh are swept separately",
			tasks: []ActivityTaskTiming{
				{ScheduledMs: 100, StartedMs: 400, Deferred: true},
				{ScheduledMs: 120, StartedMs: 200},
				{ScheduledMs: 300, StartedMs: 900, Deferred: true},
			},
			wantPeak:     2,
			wantPeakAt:   120,
			wantDeferred: 2,
		},
		{
			name: "a deadline close frees the slot it held",
			tasks: []ActivityTaskTiming{
				{ScheduledMs: 100, TimedOutMs: 1100},
				{ScheduledMs: 300, StartedMs: 800},
			},
			wantPeak:   2,
			wantPeakAt: 300,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			peak, at, deferred := queuePeak(c.tasks)
			if peak != c.wantPeak || at != c.wantPeakAt || deferred != c.wantDeferred {
				t.Fatalf("queuePeak = (%d, %d, %d), want (%d, %d, %d)",
					peak, at, deferred, c.wantPeak, c.wantPeakAt, c.wantDeferred)
			}
		})
	}
}

func TestBurstEvidenceProfile(t *testing.T) {
	s := &System{
		runStart: time.Unix(0, 0),
		cfg:      Config{Restarts: []Restart{{AtMs: 5000, PauseMs: 15000}}},
		history: HistoryCounts{ActivityTasks: []ActivityTaskTiming{
			// deferred, scheduled 20 ms and 150 ms after recovery
			{ScheduledMs: 20020, StartedMs: 20200, Deferred: true},
			{ScheduledMs: 20150, StartedMs: 20900, Deferred: true},
			// fresh, must not enter the profile
			{ScheduledMs: 20010, StartedMs: 20020},
			// deferred but scheduled before recovery: counted in the witness counter, not the profile
			{ScheduledMs: 19000, StartedMs: 19500, Deferred: true},
		}},
	}
	got := s.burstEvidence()
	if got == nil {
		t.Fatal("burstEvidence returned nil for a non-empty history")
	}
	if got["deferred"] != 3 || got["fresh"] != 1 {
		t.Fatalf("cohorts = %v/%v, want 3/1", got["deferred"], got["fresh"])
	}
	if got["release_scheduled_before_recovery"] != 1 {
		t.Fatalf("scheduled-before-recovery witness = %v, want 1", got["release_scheduled_before_recovery"])
	}
	profile, ok := got["release_profile_ms"].([]int)
	if !ok {
		t.Fatalf("release_profile_ms is %T", got["release_profile_ms"])
	}
	if profile[0] != 1 || profile[1] != 1 {
		t.Fatalf("buckets 0/1 (0-100, 100-200 ms after recovery) = %d/%d, want 1/1", profile[0], profile[1])
	}
	if got["release_p90_ms"] != int64(100) {
		t.Fatalf("release p90 = %v, want 100 (both deferred tasks land in the first bucket)", got["release_p90_ms"])
	}
	if got["queue_peak"] != 2 {
		t.Fatalf("queue peak = %v, want 2", got["queue_peak"])
	}
	if got["degradation_end_ms"] != int64(20000) {
		t.Fatalf("outage end = %v, want 20000", got["degradation_end_ms"])
	}
}

// TestBurstEvidenceNoOutage guards the case that must not be read as "a burst of zero": a world with no worker
// outage has no release profile at all, and the evidence must say so by omission rather than by a row of zeros.
func TestBurstEvidenceNoOutage(t *testing.T) {
	s := &System{
		runStart: time.Unix(0, 0),
		history: HistoryCounts{ActivityTasks: []ActivityTaskTiming{
			{ScheduledMs: 100, StartedMs: 120},
		}},
	}
	got := s.burstEvidence()
	if _, ok := got["release_profile_ms"]; !ok {
		t.Fatal("profile missing; the key is present but empty by construction, which the reader needs")
	}
	if _, ok := got["degradation_end_ms"]; ok {
		t.Fatal("degradation_end_ms present for a world with no outage")
	}
	if got["release_scheduled_before_recovery"] != 0 {
		t.Fatalf("witness = %v, want 0", got["release_scheduled_before_recovery"])
	}
}

// TestScaledSlots pins the floor and the "zero means unlimited" trap: a capacity window must never compute a
// slot count of 0, because the SDK reads 0 as UNLIMITED and the cell would measure a speed-up as a degradation.
func TestScaledSlots(t *testing.T) {
	cases := []struct{ base, pct, want int }{
		{5, 100, 5}, {5, 40, 2}, {5, 20, 1}, {5, 1, 1}, {5, 250, 12}, {0, 40, 0}, {5, 0, 5},
	}
	for _, c := range cases {
		if got := scaledSlots(c.base, c.pct); got != c.want {
			t.Errorf("scaledSlots(%d, %d) = %d, want %d", c.base, c.pct, got, c.want)
		}
	}
}

// TestConcWindowPin pins the parser: three integers per episode, semicolon-separated episodes, and a refusal of
// pct=0 (which would silently mean unlimited).
func TestConcWindowPin(t *testing.T) {
	p, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return "conc_window=5000/15000/40;25000/5000/250"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(p.CapacityWindows) != 2 {
		t.Fatalf("got %d windows, want 2", len(p.CapacityWindows))
	}
	w := p.CapacityWindows[0]
	if w.AtMs != 5000 || w.DurMs != 15000 || w.Pct != 40 {
		t.Fatalf("window = %+v", w)
	}
	if _, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return "conc_window=5000/15000/0"
		}
		return ""
	}); err == nil {
		t.Fatal("pct=0 was accepted; it reads as UNLIMITED slots")
	}
}

// TestPollerWindowPin pins the ramp parser: three integers per episode, semicolon-separated, and a refusal of a
// zero or negative poller count (which would be a worker that cannot poll at all, i.e. an outage in disguise).
func TestPollerWindowPin(t *testing.T) {
	p, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return "pollers_window=20000/5000/2;25000/10000/8"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(p.PollerWindows) != 2 {
		t.Fatalf("got %d ramps, want 2", len(p.PollerWindows))
	}
	if w := p.PollerWindows[1]; w.AtMs != 25000 || w.DurMs != 10000 || w.Pollers != 8 {
		t.Fatalf("ramp = %+v", w)
	}
	if _, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return "pollers_window=20000/5000/0"
		}
		return ""
	}); err == nil {
		t.Fatal("pollers=0 was accepted")
	}
}
