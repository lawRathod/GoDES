package temporal

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// wantChecks is the number of verdicts System.Checks() returns.
const wantChecks = 12

// healthySystem is a run in which every check has something to say and the invariant held.
func healthySystem() *System {
	resetLedger("checks-control")
	ledger.charge("checks-control", "tn-00001")
	ledger.charge("checks-control", "tn-00002")
	// One activity attempt, executed once: the healthy state the duplicate-attempt check reads.
	ledger.execution("checks-control", "tn-00001#1")
	// Two sequential executions of one activity: the healthy shape for the overlap check (a retry, not a
	// duplicate), so the fixture has a workflow with two spans that do not overlap.
	ledger.span("checks-control", "tn-00001", 1, 0, 10)
	ledger.span("checks-control", "tn-00001", 2, 12, 20)

	sample := func(at int64, rate float64) runner.Sample {
		return runner.Sample{AtMs: at, Values: map[string]float64{"task_rate": rate}}
	}
	return &System{
		cfg: Config{Workload: "charge", ActivityMs: 10},
		// The behaviour has to be the one whose return value op_within_declared judges; a fixture without one
		// makes that check recuse (which is the fix for fanout, and a trap for a fixture).
		behaviour: Workload{Name: "charge", ReportsOpMs: true},
		window:    runner.RegimeWindow{StartMs: 100, EndMs: 200},
		samples: []runner.Sample{
			sample(0, 0.5),   // baseline
			sample(150, 2.5), // the push: the rate moved
			sample(250, 0.5), // back in band -- the last sample the regime judges
			sample(300, 0.5), // the drain: system_drained reads the levels, the regime does not
		},
		// The drain judgement's two levels, as the sample loop leaves them.
		backlogLast: 0,
		pendingLast: 2,
		stopIndex:   3,
		// The fixture's samples carry backlog values, i.e. the server DID emit its gauge in that
		// world; a run where it never did recuses separately (TestDrainRecusesWithoutAGauge).
		backlogSeen: true,
		res: &Result{
			Started: 2, Completed: 2,
			MaxOpMs:    20,
			Samples:    3,
			ServerRead: 2,
		},
		// One activity, scheduled and started: the healthy shape for the dropped-work check.
		history: HistoryCounts{ActivityScheduled: 1, ActivityTaskStarts: 1},
	}
}

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	cases := []struct {
		name    string
		token   string
		breakIt func(*System)
	}{
		{
			name:  "all_runs_finished",
			token: "still running after the",
			breakIt: func(s *System) {
				// A start that the drain could not finish: counted, never guessed.
				s.res.Unfinished = 1
			},
		},
		{
			name:  "no_rejected_start",
			token: "starts refused",
			breakIt: func(s *System) {
				// One start the frontend did not accept inside the per-start bound.
				s.res.Rejected = 1
			},
		},
		{
			name:  "state_returned",
			token: "not_returned=task_rate",
			breakIt: func(s *System) {
				s.samples[2].Values["task_rate"] = 9
			},
		},
		{
			name:  "system_drained",
			token: "matching backlog=5",
			breakIt: func(s *System) {
				// Work still queued in matching when the drain sample was taken.
				s.backlogLast = 5
			},
		},
		{
			name:  "no_duplicate_charge",
			token: "charged more than once",
			breakIt: func(s *System) {
				// The ledger's second application of the same non-idempotent charge. The retry
				// policy allows one attempt, so this cannot be a retry.
				ledger.charge("checks-control", "tn-00001")
			},
		},
		{
			name:  "no_duplicate_attempt",
			token: "tn-00001#1",
			breakIt: func(s *System) {
				// The SAME attempt of the same activity, executing a second time. A retry would be a
				// new attempt number and therefore a new key, so this cannot be one.
				ledger.execution("checks-control", "tn-00001#1")
			},
		},
		{
			name:  "client_server_agree",
			token: "disagreed with the client",
			breakIt: func(s *System) {
				s.res.Mismatch = 1
			},
		},
		{
			name:  "client_observed_outcome",
			token: "unobserved:Unavailable",
			breakIt: func(s *System) {
				s.res.Unobserved = 1
				s.res.ClientErrors = map[string]int{"unobserved:Unavailable": 1}
			},
		},
		{
			name:  "no_execution_left_open",
			token: "open: 1 with a workflow task dispatched and unanswered",
			breakIt: func(s *System) {
				// The server's own record says one accepted execution never finished, and
				// the task it is waiting for was DISPATCHED to a worker that never answered.
				s.res.OpenAtEnd = 1
				s.res.OpenTaskStarted = 1
				s.res.StatusAtEnd = map[string]int{"Completed": 1, "Running": 1}
			},
		},
		{
			name:  "no_activity_dropped_unstarted",
			token: "NO schedule-to-start timeout",
			breakIt: func(s *System) {
				s.history.ActivityScheduled = 2
				s.history.ActivityNeverStarted = 1
			},
		},
		{
			name:  "no_overlapping_executions",
			token: "LIVE at once",
			breakIt: func(s *System) {
				// A third execution that starts before the second ends: two live at the same instant.
				ledger.span("checks-control", "tn-00001", 3, 15, 25)
			},
		},
		{
			name:  "op_within_declared",
			token: "slowest activity attempt 1000ms",
			breakIt: func(s *System) {
				// A stall or a re-execution: far outside 5x the declared 10ms plus 100ms.
				s.res.MaxOpMs = 1000
			},
		},
	}

	if len(cases) != wantChecks {
		t.Fatalf("the bench has %d checks with controls, want %d: every check needs one", len(cases), wantChecks)
	}
	if n := len(healthySystem().Checks()); n != wantChecks {
		t.Fatalf("Checks() returns %d verdicts, this file has controls for %d: keep them in step", n, wantChecks)
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			healthy := healthySystem()
			if got := verdictNamed(t, c.name, healthy.Checks()); got.State != runner.Pass {
				t.Errorf("want PASS on the healthy record, got %s (%s)", got.State, got.Detail)
			}

			broken := healthySystem()
			c.breakIt(broken)
			verdicts := broken.Checks()
			if len(verdicts) != wantChecks {
				t.Fatalf("Checks() returned %d verdicts, want %d", len(verdicts), wantChecks)
			}
			got := verdictNamed(t, c.name, verdicts)
			if got.State != runner.Fail {
				t.Errorf("want FAIL on its broken control, got %s (%s)", got.State, got.Detail)
			}
			if got.Detail == "" {
				t.Errorf("failed without naming its evidence")
			}
			if !strings.Contains(got.Detail, c.token) {
				t.Errorf("the detail does not name its evidence: want %q in %q", c.token, got.Detail)
			}
			for _, other := range verdicts {
				if other.Name != c.name && other.State != runner.Pass {
					t.Errorf("%s: the control also moved %s to %s (%s)", c.name, other.Name, other.State, other.Detail)
				}
			}
		})
	}
}

// TestDrainRecusesWithoutAGauge pins the vacuous-pass guard: a drain sample whose backlog came from a gauge the server never emitted is not "backlog 0".
func TestDrainRecusesWithoutAGauge(t *testing.T) {
	resetLedger("checks-nogauge")
	s := healthySystem()
	s.backlogSeen = false
	if got := verdictNamed(t, "system_drained", s.Checks()); got.State != runner.Na {
		t.Errorf("system_drained = %s with no gauge emitted, want NA (%s)", got.State, got.Detail)
	}
	// With the gauge seen, the same record grades normally.
	s.backlogSeen = true
	if got := verdictNamed(t, "system_drained", s.Checks()); got.State != runner.Pass {
		t.Errorf("system_drained = %s with a gauge emitted, want PASS (%s)", got.State, got.Detail)
	}
}

// TestChecksRecuseWithoutAResult pins the recusal path: a run that produced no result owes an NA
// for every check, never a PASS. "We could not look" is not "it was fine".
func TestChecksRecuseWithoutAResult(t *testing.T) {
	verdicts := (&System{}).Checks()
	if len(verdicts) != wantChecks {
		t.Fatalf("a resultless run returned %d verdicts, want %d", len(verdicts), wantChecks)
	}
	for _, v := range verdicts {
		if v.State != runner.Na {
			t.Errorf("%s = %s with no result, want NA", v.Name, v.State)
		}
		if v.Detail == "" {
			t.Errorf("%s recused without a reason", v.Name)
		}
	}
}

// TestChecksRecuseWithoutEvidence pins the other recusals: a result whose evidence a check cannot see must read NA rather than PASS.
func TestChecksRecuseWithoutEvidence(t *testing.T) {
	resetLedger("checks-empty") // no charge was written
	s := &System{
		cfg: Config{Workload: "timer", ActivityMs: 10},
		res: &Result{Started: 1, Completed: 1, MaxOpMs: 10, ServerRead: 1},
		// No samples, and therefore no drain tail either.
	}
	verdicts := s.Checks()
	for _, c := range []string{"state_returned", "system_drained", "no_duplicate_charge", "no_duplicate_attempt", "no_activity_dropped_unstarted", "no_overlapping_executions"} {
		if got := verdictNamed(t, c, verdicts); got.State != runner.Na {
			t.Errorf("%s = %s with no evidence for it, want NA (%s)", c, got.State, got.Detail)
		}
	}
	for _, v := range verdicts {
		if v.State == runner.Fail {
			t.Errorf("%s failed on a record with no evidence for it (%s)", v.Name, v.Detail)
		}
	}
}

// verdictNamed returns one check's verdict, failing the test when the bench does not declare it.
func verdictNamed(t *testing.T, name string, verdicts []runner.Verdict) runner.Verdict {
	t.Helper()
	for _, v := range verdicts {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("no check named %q among %d verdicts", name, len(verdicts))
	return runner.Verdict{}
}
