package etcd

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	healthy := func() *Observation {
		return &Observation{
			Keys:             []string{"k0000", "k0001"},
			Want:             map[string]string{"k0000": "v", "k0001": "v"},
			Got:              map[string]string{"k0000": "v", "k0001": "v"},
			Revisions:        []int64{2, 3},
			Samples:          []Sample{{Leader: 1, Term: 2, Revision: 3}, {Leader: 1, Term: 2, Revision: 3}},
			Offered:          2,
			Declared:         2,
			RaftIndex:        10,
			RaftAppliedIndex: 10,
			StatusRead:       true,
			AlarmRead:        true,
		}
	}

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "all_arrivals_placed",
			token:   "1 of 5 writes could not be placed",
			healthy: allArrivalsPlaced(5, 5),
			broken:  allArrivalsPlaced(4, 5),
		},
		{
			name:    "no_write_loss",
			token:   "did not read back",
			healthy: noWriteLoss(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Missing = []string{"k0001"}
				delete(o.Got, "k0001")
				return noWriteLoss(o)
			}(),
		},
		{
			name:    "revision_monotone",
			token:   "went backwards",
			healthy: revisionMonotone(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Revisions = []int64{2, 5, 3}
				return revisionMonotone(o)
			}(),
		},
		{
			name:    "leader_stable",
			token:   "leader changed",
			healthy: leaderStable(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Samples = []Sample{{Leader: 1}, {Leader: 7}}
				return leaderStable(o)
			}(),
		},
		{
			name:    "applied_caught_up",
			token:   "committed entr(ies) unapplied",
			healthy: appliedCaughtUp(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.RaftAppliedIndex = 8
				return appliedCaughtUp(o)
			}(),
		},
		{
			name:    "store_healthy",
			token:   "read(s) failed",
			healthy: storeHealthy(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.StatusErrs = []string{"status: context deadline exceeded"}
				return storeHealthy(o)
			}(),
		},
		{
			name:    "no_alarm",
			token:   "raised 1 alarm(s)",
			healthy: noAlarm(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Alarms = []string{"NOSPACE"}
				return noAlarm(o)
			}(),
		},
		{
			name:    "client_budget_accounted",
			token:   "1 of 5 arrivals are unaccounted",
			healthy: clientBudgetAccounted(5, 4, 0, 1, 0),
			broken:  clientBudgetAccounted(5, 3, 0, 1, 0),
		},
	}

	const wantChecks = 8
	if len(cases) != wantChecks {
		t.Fatalf("the bench has %d checks with controls, want %d: every check needs one", len(cases), wantChecks)
	}

	for _, c := range cases {
		if c.broken.Name != c.name {
			t.Errorf("%s: the broken verdict names itself %q", c.name, c.broken.Name)
		}
		if c.broken.State != runner.Fail {
			t.Errorf("%s: want FAIL on its broken control, got %s (%s)", c.name, c.broken.State, c.broken.Detail)
		}
		if c.broken.Detail == "" {
			t.Errorf("%s: failed without naming its evidence", c.name)
		}
		if !strings.Contains(c.broken.Detail, c.token) {
			t.Errorf("%s: the detail does not name its evidence: want %q in %q", c.name, c.token, c.broken.Detail)
		}
		if c.healthy.State != runner.Pass {
			t.Errorf("%s: want PASS on the healthy input, got %s (%s)", c.name, c.healthy.State, c.healthy.Detail)
		}
	}
}
