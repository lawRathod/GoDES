package workerpool

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// healthySnapshot is a pool that ran cleanly: three jobs, one of them retried once, and an end
// snapshot. Every check must PASS on it.
func healthySnapshot() snapshot {
	return snapshot{
		Offered:  []int{0, 1, 2},
		Attempts: map[int]int{0: 1, 1: 2, 2: 1},
		OK:       map[int]int{0: 1, 1: 1, 2: 1},
		Failed:   map[int]struct{}{},
		Peak:     3,
		Closed:   true,
	}
}

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an
// assertion: each one gets a world in which it must fire, and the detail must name the evidence.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	cases := []struct {
		name   string
		check  func(snapshot) runner.Verdict
		broken snapshot
		token  string
	}{
		{
			name:  "every_job_settled",
			check: everyJobSettled,
			broken: func() snapshot {
				s := healthySnapshot()
				delete(s.OK, 2) // job 2 neither succeeded nor failed
				return s
			}(),
			token: "no terminal outcome",
		},
		{
			name:  "single_terminal_outcome",
			check: singleTerminalOutcome,
			broken: func() snapshot {
				s := healthySnapshot()
				s.OK[2] = 2 // job 2 succeeded twice
				return s
			}(),
			token: "ok=2",
		},
		{
			name:  "attempts_within_budget",
			check: func(s snapshot) runner.Verdict { return attemptsWithinBudget(s, 2) },
			broken: func() snapshot {
				s := healthySnapshot()
				s.Attempts[2] = 3 // one attempt past a budget of two
				return s
			}(),
			token: "used 3 attempts",
		},
		{
			name:  "queue_drained",
			check: queueDrained,
			broken: func() snapshot {
				s := healthySnapshot()
				s.Depth = 1 // work still waiting at the end
				return s
			}(),
			token: "queued=1",
		},
	}

	const wantChecks = 4
	if len(cases) != wantChecks {
		t.Fatalf("the bench has %d checks with controls, want %d: every check needs one", len(cases), wantChecks)
	}

	for _, c := range cases {
		healthy := c.check(healthySnapshot())
		if healthy.Name != c.name {
			t.Errorf("%s: the healthy verdict names itself %q", c.name, healthy.Name)
		}
		if healthy.State != runner.Pass {
			t.Errorf("%s: want PASS on the healthy input, got %s (%s)", c.name, healthy.State, healthy.Detail)
		}

		broken := c.check(c.broken)
		if broken.Name != c.name {
			t.Errorf("%s: the broken verdict names itself %q", c.name, broken.Name)
		}
		if broken.State != runner.Fail {
			t.Errorf("%s: want FAIL on its broken control, got %s (%s)", c.name, broken.State, broken.Detail)
		}
		if !strings.Contains(broken.Detail, c.token) {
			t.Errorf("%s: the detail does not name its evidence: want %q in %q", c.name, c.token, broken.Detail)
		}
	}
}

// TestChecksRecuseWithoutAnEndSnapshot pins NA apart from PASS and FAIL: a run whose evidence
// stops early must recuse, not claim the queue drained.
func TestChecksRecuseWithoutAnEndSnapshot(t *testing.T) {
	s := healthySnapshot()
	s.Closed = false
	for _, v := range []runner.Verdict{everyJobSettled(s), queueDrained(s)} {
		if v.State != runner.Na {
			t.Errorf("%s: want NA without an end snapshot, got %s (%s)", v.Name, v.State, v.Detail)
		}
	}
}
