package cockroach

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	healthy := func() *Observation {
		return &Observation{
			Order:    []string{"k0000", "k0001"},
			Want:     map[string]string{"k0000": "v", "k0001": "v"},
			Read:     map[int]map[string]string{0: {"k0000": "v", "k0001": "v"}, 1: {"k0000": "v", "k0001": "v"}, 2: {"k0000": "v", "k0001": "v"}},
			ReadErr:  map[int]map[string]string{0: {}, 1: {}, 2: {}},
			Declared: 2,
			Nodes:    3,
		}
	}

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "all_writes_placed",
			token:   "refused",
			healthy: allWritesPlaced(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Declared = 3
				o.PutErrs = []string{"k0002: context deadline exceeded"}
				return allWritesPlaced(o)
			}(),
		},
		{
			name:    "load_readable",
			token:   "did not read back",
			healthy: loadReadable(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Read[0]["k0001"] = "different"
				return loadReadable(o)
			}(),
		},
		{
			name:    "nodes_agree",
			token:   "k0001",
			healthy: nodesAgree(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				o.Read[2]["k0001"] = "stale"
				return nodesAgree(o)
			}(),
		},
		{
			name:    "no_read_errors",
			token:   "did not answer",
			healthy: noReadErrors(healthy()),
			broken: func() runner.Verdict {
				o := healthy()
				delete(o.Read[1], "k0001")
				o.ReadErr[1]["k0001"] = "missing"
				return noReadErrors(o)
			}(),
		},
	}

	const wantChecks = 4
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

func TestNodeLevelsCountKeysPerNode(t *testing.T) {
	keys := []string{"k0000", "k0001", "k0002"}
	have := func(pairs ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i+1 < len(pairs); i += 2 {
			m[pairs[i]] = pairs[i+1]
		}
		return m
	}
	read := map[int]map[string]string{
		0: have("k0000", "v", "k0001", "v", "k0002", "v"), // the writer's view: the baseline
		1: have("k0000", "v", "k0001", "stale", "k0002", "v"),
		2: have("k0000", "v"),
	}
	readErr := map[int]map[string]string{
		0: {},
		1: {},
		2: {"k0001": "missing", "k0002": "missing"},
	}
	for _, c := range []struct {
		name     string
		node     int
		answered float64
		matching float64
	}{
		{"writer agrees with itself", 0, 3, 3},
		{"up but behind", 1, 3, 2},
		{"two keys unanswerable", 2, 1, 1},
	} {
		vals := nodeLevels(read, readErr, c.node, keys)
		if got := vals["answered"]; got != c.answered {
			t.Errorf("%s: answered = %v, want %v", c.name, got, c.answered)
		}
		if got := vals["matching"]; got != c.matching {
			t.Errorf("%s: matching = %v, want %v", c.name, got, c.matching)
		}
	}
	// A reference that could not be read is not agreement with anything.
	blind := map[int]map[string]string{0: have("k0000", "v"), 1: have("k0000", "v", "k0001", "v", "k0002", "v")}
	if got := nodeLevels(blind, map[int]map[string]string{}, 1, keys)["matching"]; got != 1 {
		t.Errorf("node 0 read one key: matching = %v, want 1 (only the key the reference answered)", got)
	}
}

// TestNodesAgreeCountsAnUnansweredNodeAsDisagreement pins the rule that a node which could not be asked
// is not a node that agrees: an unreadable answer must never be read as consensus.
func TestNodesAgreeCountsAnUnansweredNodeAsDisagreement(t *testing.T) {
	o := &Observation{
		Order: []string{"k0000"},
		Want:  map[string]string{"k0000": "v"},
		// Nodes 0 and 1 agree; node 2 never answered.
		Read:    map[int]map[string]string{0: {"k0000": "v"}, 1: {"k0000": "v"}, 2: {}},
		ReadErr: map[int]map[string]string{0: {}, 1: {}, 2: {"k0000": "context deadline exceeded"}},
		Nodes:   3,
	}
	if got := nodesAgree(o); got.State != runner.Fail {
		t.Fatalf("nodes_agree = %s, want FAIL when a node did not answer (detail=%q)", got.State, got.Detail)
	}
}

func TestEmptyEvidenceRecuses(t *testing.T) {
	empty := &Observation{}
	for _, c := range []struct {
		name    string
		verdict runner.Verdict
	}{
		{"load_readable", loadReadable(empty)},
		{"nodes_agree", nodesAgree(empty)},
		{"no_read_errors", noReadErrors(empty)},
	} {
		if c.verdict.State != runner.Na {
			t.Errorf("%s: empty evidence gave %v, want NA (a check that cannot fail is worse than no check)",
				c.name, c.verdict.State)
		}
	}
}
