package kvstore

import (
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

func healthySnapshot() *snapshot {
	st := &snapshot{
		cfg:        Config{HorizonMs: 8000, BurstAtMs: 1000, BurstForMs: 500, BurstRequests: 100, RequestTTLMs: 2000},
		crashes:    1,
		restarts:   1,
		verify:     verifyResult{Acked: 3, Verified: 3},
		closed:     true,
		leadership: []leadership{{Node: "n1", Term: 1, StartNs: 0, EndNs: int64(500 * time.Millisecond)}},
	}
	for i := 0; i < 3; i++ {
		st.client.Reqs = append(st.client.Reqs, requestView{ID: uint64(i), Outcome: succeeded, Outcomes: 1, Attempts: 1})
	}
	st.client.Offered = 3
	st.client.OK = 3
	for at := int64(0); at < 1000; at += 100 {
		st.samples = append(st.samples, runner.Sample{AtMs: at, Values: map[string]float64{"goodput": 10}})
	}
	for at := int64(2000); at <= 7500; at += 100 {
		st.samples = append(st.samples, runner.Sample{AtMs: at, Values: map[string]float64{"goodput": 10}})
	}
	return st
}

// TestEveryCheckHasAFailingControl is the gate that a check measures something:
// each gets a world in which it must fire, and the detail must name the
// evidence. The healthy world must pass all four.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	cases := []struct {
		name   string
		check  func(*snapshot) runner.Verdict
		broken func(*snapshot)
		token  string
	}{
		{
			name:  "acked_writes_survive",
			check: ackedWritesSurvive,
			broken: func(s *snapshot) {
				s.verify.Verified = 2
				s.verify.Missing = []string{"key-000002 (want value-000002, got  found=false)"}
			},
			token: "missing=1",
		},
		{
			name:  "single_leader",
			check: singleLeader,
			broken: func(s *snapshot) {
				s.leadership = append(s.leadership, leadership{
					Node: "n2", Term: 2,
					StartNs: int64(300 * time.Millisecond), EndNs: int64(900 * time.Millisecond),
				})
			},
			token: "two leaders overlap",
		},
		{
			name:  "expired_work_bounded",
			check: expiredWorkBounded,
			broken: func(s *snapshot) {
				s.expiredWork = 3
				s.expiredDropped = 7
			},
			token: "expired_work=3",
		},
		{
			name:  "requests_resolved",
			check: requestsResolved,
			broken: func(s *snapshot) {
				s.client.Reqs[1].Outcomes = 2
				s.client.Reqs[2].Outcomes = 0
				s.client.Reqs[2].Attempts = 0
			},
			token: "doubled=1 lost=1",
		},
		{
			name:  "goodput_recovers",
			check: goodputRecovers,
			broken: func(s *snapshot) {
				for i := range s.samples {
					if s.samples[i].AtMs >= 2000 {
						s.samples[i].Values["goodput"] = 0
					}
				}
			},
			token: "did not recover",
		},
	}

	const wantChecks = 5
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

		snap := healthySnapshot()
		c.broken(snap)
		broken := c.check(snap)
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

// TestChecksRecuseWithoutEvidence pins NA apart from PASS and FAIL. A run with
// no crash has no durability boundary, no leadership has no overlap to judge,
// no request has no outcome, and no burst has no trigger to recover from.
func TestChecksRecuseWithoutEvidence(t *testing.T) {
	cases := []struct {
		name  string
		check func(*snapshot) runner.Verdict
		mut   func(*snapshot)
	}{
		{name: "acked_writes_survive", check: ackedWritesSurvive, mut: func(s *snapshot) { s.crashes = 0 }},
		{name: "single_leader", check: singleLeader, mut: func(s *snapshot) { s.leadership = nil }},
		{name: "requests_resolved", check: requestsResolved, mut: func(s *snapshot) { s.client.Reqs = nil }},
		{name: "expired_work_bounded", check: expiredWorkBounded, mut: func(s *snapshot) { s.cfg.BurstRequests = 0 }},
		{name: "goodput_recovers", check: goodputRecovers, mut: func(s *snapshot) { s.cfg.BurstRequests = 0 }},
	}
	for _, c := range cases {
		snap := healthySnapshot()
		c.mut(snap)
		v := c.check(snap)
		if v.State != runner.Na {
			t.Errorf("%s: want NA without its evidence, got %s (%s)", c.name, v.State, v.Detail)
		}
	}
}

// TestARunWithoutASnapshotRecuses covers the setup-failed path: no snapshot is
// not a green run.
func TestARunWithoutASnapshotRecuses(t *testing.T) {
	s := &System{}
	for _, v := range s.Checks() {
		if v.State != runner.Na {
			t.Errorf("%s: want NA without a snapshot, got %s", v.Name, v.State)
		}
	}
}
