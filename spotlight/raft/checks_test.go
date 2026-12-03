package raft

import (
	"errors"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	// healthy is a three-node cluster that agreed: one leader, one term, logs identical over the
	// committed prefix, every command applied, no snapshot sent.
	healthyObs := func() *Observation {
		entry := func(index, term uint64) LogEntry { return LogEntry{Index: index, Term: term, Hash: 100 + index} }
		rec := func(id string) NodeRecord {
			return NodeRecord{
				ID: id, Leader: "node-0", Term: 2,
				LastIndex: 3, CommitIndex: 3, AppliedIndex: 3,
				RaftLog:  []LogEntry{entry(1, 1), entry(2, 1), entry(3, 2)},
				PrefixOK: true,
			}
		}
		mkSample := func() Sample {
			return Sample{AtMs: 10, Nodes: []NodeSample{
				{ID: "node-0", Term: 2, Leader: "node-0", LastIndex: 3, CommitIndex: 3, AppliedIndex: 3, FSMHash: 7},
				{ID: "node-1", Term: 2, Leader: "node-0", LastIndex: 3, CommitIndex: 3, AppliedIndex: 3, FSMHash: 7},
				{ID: "node-2", Term: 2, Leader: "node-0", LastIndex: 3, CommitIndex: 3, AppliedIndex: 3, FSMHash: 7},
			}}
		}
		return &Observation{
			Nodes:         []NodeRecord{rec("node-0"), rec("node-1"), rec("node-2")},
			Series:        []Sample{mkSample(), mkSample()},
			Commands:      3,
			LeaderApplied: 3,
			Converged:     true,
		}
	}

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "commands_applied",
			token:   "committed 2 of 3",
			healthy: commandsApplied(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.LeaderApplied = 2
				return commandsApplied(o)
			}(),
		},
		{
			name:    "converged",
			token:   "did not converge",
			healthy: converged(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.Converged = false
				o.ConvergeErr = "the cluster did not converge within the bound"
				return converged(o)
			}(),
		},
		{
			name:    "single_leader",
			token:   "2 concurrent leaders",
			healthy: singleLeader(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				// The stale-lease shape: a second node believes it still leads.
				o.Nodes[1].Leader = "node-1"
				return singleLeader(o)
			}(),
		},
		{
			name:    "one_leader_per_term",
			token:   "distinct leaders",
			healthy: oneLeaderPerTerm(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.Series[1].Nodes[1].Leader = "node-1" // same term, two leaders claimed
				return oneLeaderPerTerm(o)
			}(),
		},
		{
			name:    "term_monotone_per_node",
			token:   "term regressed",
			healthy: termMonotonePerNode(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.Series[1].Nodes[2].Term = 1 // was 2
				return termMonotonePerNode(o)
			}(),
		},
		{
			name:    "commit_index_monotonic",
			token:   "applied index regressed",
			healthy: commitIndexMonotonic(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.Series[1].Nodes[0].AppliedIndex = 2 // was 3
				return commitIndexMonotonic(o)
			}(),
		},
		{
			name:    "no_applied_log_regression",
			token:   "changed content at length 3",
			healthy: noAppliedLogRegression(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.Series[1].Nodes[0].FSMHash = 99 // same length, different content
				return noAppliedLogRegression(o)
			}(),
		},
		{
			name:    "log_matching",
			token:   "Log Matching violated",
			healthy: logMatching(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				// Same index, same term, different entry: exactly what Election Safety forbids.
				o.Nodes[2].RaftLog[2] = LogEntry{Index: 3, Term: 2, Hash: 999}
				return logMatching(o)
			}(),
		},
		{
			name:    "atomicity",
			token:   "diverge from the committed prefix",
			healthy: atomicity(healthyObs()),
			broken: func() runner.Verdict {
				o := healthyObs()
				o.Nodes[2].PrefixOK = false
				return atomicity(o)
			}(),
		},
		{
			name:    "snapshot_resend_bounded",
			token:   "sent to node-2 11 times",
			healthy: snapshotResendBounded(&Observation{SnapshotSends: []SnapshotSend{{To: "node-1", Index: 4, Sends: 2}}}),
			broken: snapshotResendBounded(&Observation{
				SnapshotSends: []SnapshotSend{{To: "node-1", Index: 4, Sends: 2}, {To: "node-2", Index: 4, Sends: 11}},
			}),
		},
	}

	const wantChecks = 10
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

func TestAgreementChecksRecuseOnASingleNode(t *testing.T) {
	one := &Observation{Nodes: []NodeRecord{{ID: "node-0", Leader: "node-0", PrefixOK: true}}}
	for _, v := range []runner.Verdict{singleLeader(one), atomicity(one), logMatching(one)} {
		if v.State != runner.Na {
			t.Errorf("%s = %s on a single node, want NA (detail=%q)", v.Name, v.State, v.Detail)
		}
	}
}

// TestSnapshotCheckRecusesWithoutASnapshot pins the other recusal: a run whose snapshot threshold never
// fired owes no verdict about the snapshot path.
func TestSnapshotCheckRecusesWithoutASnapshot(t *testing.T) {
	if got := snapshotResendBounded(&Observation{}); got.State != runner.Na {
		t.Fatalf("snapshot_resend_bounded = %s with no snapshot sent, want NA (detail=%q)", got.State, got.Detail)
	}
}

// TestEmptyEvidenceRecuses pins the raft half of the rule: a run that OFFERED no command cannot say whether
// commands commit. Observed live as "0 of 0 command(s) committed" PASS on a run that could not elect a leader.
func TestEmptyEvidenceRecuses(t *testing.T) {
	v := commandsApplied(&Observation{})
	if v.State != runner.Na {
		t.Errorf("commands_applied with no command offered gave %v, want NA", v.State)
	}
}

func TestUndecidableEvidenceRecuses(t *testing.T) {
	one := &Observation{Series: []Sample{{AtMs: 0, Nodes: []NodeSample{{ID: "n1"}}}}}
	if v := oneLeaderPerTerm(one); v.State != runner.Na {
		t.Errorf("one_leader_per_term with no leader in any sample gave %v, want NA", v.State)
	}
	for _, c := range []struct {
		name    string
		verdict runner.Verdict
	}{
		{"term_monotone_per_node", termMonotonePerNode(one)},
		{"commit_index_monotonic", commitIndexMonotonic(one)},
		{"no_applied_log_regression", noAppliedLogRegression(one)},
	} {
		if c.verdict.State != runner.Na {
			t.Errorf("%s: one sample gave %v, want NA (a trend needs two points)", c.name, c.verdict.State)
		}
	}
}

func TestFailedDriveFailsCommandsApplied(t *testing.T) {
	s := &System{
		cfg:     Config{Commands: 50},
		applied: 1,
		obs: &Observation{Series: []Sample{{AtMs: 0, Nodes: []NodeSample{
			{ID: "node-0", Leader: "node-0", Term: 2},
		}}}},
	}
	var got runner.Verdict
	for _, v := range s.Checks() {
		if v.Name == "commands_applied" {
			got = v
		}
	}
	if got.State != runner.Fail {
		t.Fatalf("commands_applied on a 1-of-50 stall = %s (%s), want FAIL", got.State, got.Detail)
	}
	if !strings.Contains(got.Detail, "1 of 50") {
		t.Fatalf("commands_applied detail %q does not name the evidence 1 of 50", got.Detail)
	}
}

// TestConvergenceRecusesWhenNotAskedOrSingleNode pins the two absences.
func TestConvergenceRecusesWhenNotAskedOrSingleNode(t *testing.T) {
	if v := converged(&Observation{}); v.State != runner.Na {
		t.Errorf("converged on a run that never waited = %s, want NA", v.State)
	}
	one := &Observation{Converged: true, Nodes: []NodeRecord{{ID: "node-0"}}}
	if v := converged(one); v.State != runner.Na {
		t.Errorf("converged on one node = %s, want NA", v.State)
	}
}

func TestNoRecordReturnsEveryCheck(t *testing.T) {
	s := &System{cfg: Config{}}
	v := s.Checks()
	if len(v) != 10 {
		t.Fatalf("no-record Checks returned %d verdicts, want 10", len(v))
	}
	for _, x := range v {
		if x.State != runner.Na {
			t.Errorf("%s = %s on a no-record run, want NA", x.Name, x.State)
		}
	}
}

// TestLeaderChangeRetryable pins the two transient leader-change errors the join loop must retry.
func TestLeaderChangeRetryable(t *testing.T) {
	for _, msg := range []string{
		"leadership lost while committing log",
		"node is not the leader",
	} {
		if !leaderChangeRetryable(errors.New(msg)) {
			t.Errorf("leaderChangeRetryable(%q) = false, want true", msg)
		}
	}
	if leaderChangeRetryable(errors.New("permission denied")) {
		t.Error("leaderChangeRetryable(permission denied) = true, want false")
	}
}
