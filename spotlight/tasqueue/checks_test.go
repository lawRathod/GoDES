package tasqueue

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	// healthy is a run that satisfies every universal check: one job, admitted, entered once, completed
	// once, a single success write, nothing left queued, and quiescence reached.
	healthy := func() *Observation {
		rec := newRecorder()
		rec.noteTerminal("J00000", VerdictSuccess)
		o := rec.observation([]string{"J00000"}, nil, nil, 0, true)
		o.Admitted = []string{"J00000"}
		o.Attempts = map[string]int{"J00000": 1}
		return o
	}

	// chainObs builds the record a chain arm produces: the IDs the world declared, and the subset the
	// server admitted.
	chainObs := func(terminal, admitted []string) *Observation {
		rec := newRecorder()
		for _, id := range terminal {
			rec.noteTerminal(id, VerdictSuccess)
		}
		o := rec.observation(terminal, nil, nil, 0, true)
		o.Admitted = admitted
		o.Attempts = map[string]int{}
		for _, id := range admitted {
			o.Attempts[id] = 1
		}
		return o
	}

	const budget = 2

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "accounting",
			token:   "does not account for",
			healthy: accounting(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Completed = nil // registered as admitted, and in no bucket at all
				return accounting(o)
			}(),
		},
		{
			name:    "all_arrivals_placed",
			token:   "would not take 3 of 8",
			healthy: allArrivalsPlaced(8, 8),
			broken:  allArrivalsPlaced(5, 8),
		},
		{
			name:    "no_vanished",
			token:   "J00001",
			healthy: noVanished(healthy(), true),
			broken: func() runner.Verdict {
				o := healthy()
				o.Admitted = []string{"J00000", "J00001"}
				return noVanished(o, true)
			}(),
		},
		{
			name:    "no_double_terminal",
			token:   "BOTH success and failed",
			healthy: noDoubleTerminal(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.terminal.noteTerminal("J00000", VerdictFailed)
				return noDoubleTerminal(o)
			}(),
		},
		{
			name:    "no_duplicate_completion",
			token:   "more than once",
			healthy: noDuplicateCompletion(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.terminal.noteTerminal("J00000", VerdictSuccess)
				return noDuplicateCompletion(o)
			}(),
		},
		{
			name:    "completed_entered",
			token:   "no handler entry",
			healthy: completedEntered(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Attempts = map[string]int{}
				return completedEntered(o)
			}(),
		},
		{
			name:    "retry_budget",
			token:   "budget of 2",
			healthy: retryBudget(healthy(), budget),
			broken: func() runner.Verdict {
				o := healthy()
				o.Attempts = map[string]int{"J00000": budget + 1}
				return retryBudget(o, budget)
			}(),
		},
		{
			name:  "chain_advances",
			token: "NEVER admitted",
			healthy: chainAdvances(chainObs([]string{"C000S0", "C000S1"}, []string{"C000S0", "C000S1"}),
				Config{Jobs: 1, ChainSteps: 2}, [][]string{{"C000S0", "C000S1"}}),
			broken: func() runner.Verdict {
				o := chainObs(nil, []string{"C000S0"})
				return chainAdvances(o, Config{Jobs: 1, ChainSteps: 2}, [][]string{{"C000S0", "C000S1"}})
			}(),
		},
		{
			name:    "unroutable_task_resolved",
			token:   "consumed and dropped",
			healthy: unroutableTaskResolved(healthy(), Config{Unroutable: 1}, []string{"J00000"}),
			broken: func() runner.Verdict {
				o := healthy()
				o.Completed = nil // no terminal row: the job was popped and nothing was written
				o.Dispatched = []string{"J00000"}
				o.Attempts = map[string]int{}
				return unroutableTaskResolved(o, Config{Unroutable: 1}, []string{"J00000"})
			}(),
		},
		{
			name:    "quiesced",
			token:   "still in flight",
			healthy: quiesced(true, healthy()),
			broken:  quiesced(false, healthy()),
		},
	}

	if len(cases) != len(checkNames) {
		t.Fatalf("the bench has %d checks with controls, the canonical list has %d: every check needs one",
			len(cases), len(checkNames))
	}
	for i, c := range cases {
		if c.name != checkNames[i] {
			t.Errorf("control %d is %q, the canonical check is %q: the lists have drifted", i, c.name, checkNames[i])
		}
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

func TestChecksProduceTheCanonicalList(t *testing.T) {
	rec := newRecorder()
	rec.noteTerminal("J00000", VerdictSuccess)
	full := rec.observation([]string{"J00000"}, nil, nil, 0, true)
	full.Attempts = map[string]int{"J00000": 1}

	for _, tc := range []struct {
		name string
		sys  *System
	}{
		{"no record", &System{cfg: Config{Jobs: 1, ChainSteps: 1}}},
		{"record", &System{cfg: Config{Jobs: 1, ChainSteps: 1}, obs: full, offered: 1, quiesced: true}},
	} {
		got := tc.sys.Checks()
		if len(got) != len(checkNames) {
			t.Fatalf("%s: %d verdicts, want %d", tc.name, len(got), len(checkNames))
		}
		for i, v := range got {
			if v.Name != checkNames[i] {
				t.Errorf("%s: verdict %d is %q, want %q", tc.name, i, v.Name, checkNames[i])
			}
		}
	}
}

func TestChainClaimDoesNotBlameAFailedStep(t *testing.T) {
	rec := newRecorder()
	rec.noteTerminal("C000S0", VerdictFailed)
	o := rec.observation(nil, []string{"C000S0"}, nil, 0, true)
	o.Admitted = []string{"C000S0"}
	o.Attempts = map[string]int{"C000S0": 1}

	v := chainAdvances(o, Config{Jobs: 1, ChainSteps: 2}, [][]string{{"C000S0", "C000S1"}})
	if v.State != runner.Pass {
		t.Fatalf("a chain stopped by a FAILED step is not a finding: got %s (%s)", v.State, v.Detail)
	}
	if !strings.Contains(v.Detail, "owed=1") {
		t.Errorf("the detail should show only the root owed its terminal row: %s", v.Detail)
	}
}
