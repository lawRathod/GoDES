package cockroach

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// Observation is one run's record: what the run wrote through node 0, and what each node answered when it was asked for those keys afterwards.
type Observation struct {
	// Order is the keys that were written, in write order.
	Order []string
	// Want is the value written for each key.
	Want map[string]string
	// Read is what each node returned: node index -> key -> value.
	Read map[int]map[string]string
	// ReadErr is where a node did not answer: node index -> key -> why ("missing", or the error).
	ReadErr map[int]map[string]string
	// PutErrs is every write the cluster refused.
	PutErrs []string
	// Declared is how many writes the run meant to issue, and Nodes the cluster's size.
	Declared int
	Nodes    int
}

// agreed reports whether every node returned the same value for a key. A node that did not answer
// counts as disagreement: the cluster could not be asked, so its state is not known to agree.
func (o *Observation) agreed(key string) bool {
	first, ok := o.Read[0][key]
	if !ok {
		return false
	}
	for i := 1; i < o.Nodes; i++ {
		if v, ok := o.Read[i][key]; !ok || v != first {
			return false
		}
	}
	return true
}

// readErrorCount is how many node/key reads did not answer.
func (o *Observation) readErrorCount() int {
	n := 0
	for _, perKey := range o.ReadErr {
		n += len(perKey)
	}
	return n
}

func (s *System) Checks() []runner.Verdict {
	if s.obs == nil {
		na := "no record: the run never reached its measurement point"
		return []runner.Verdict{
			{Name: "all_writes_placed", State: runner.Na, Detail: na},
			{Name: "load_readable", State: runner.Na, Detail: na},
			{Name: "nodes_agree", State: runner.Na, Detail: na},
			{Name: "no_read_errors", State: runner.Na, Detail: na},
		}
	}
	return []runner.Verdict{
		allWritesPlaced(s.obs),
		loadReadable(s.obs),
		nodesAgree(s.obs),
		noReadErrors(s.obs),
	}
}

// allWritesPlaced: the run wrote every key it declared. A write the cluster refused never became an
// entity, so it is invisible to every other check here.
func allWritesPlaced(obs *Observation) runner.Verdict {
	if len(obs.Order) == obs.Declared && len(obs.PutErrs) == 0 {
		return runner.Verdict{Name: "all_writes_placed", State: runner.Pass,
			Detail: fmt.Sprintf("%d of %d writes placed", len(obs.Order), obs.Declared)}
	}
	return runner.Verdict{Name: "all_writes_placed", State: runner.Fail,
		Detail: fmt.Sprintf("%d of %d writes placed; refused: %s",
			len(obs.Order), obs.Declared, names(obs.PutErrs))}
}

// loadReadable: every key the run wrote reads back with the value it wrote, through the node it was written through.
func loadReadable(obs *Observation) runner.Verdict {
	if len(obs.Order) == 0 {
		return runner.Verdict{Name: "load_readable", State: runner.Na,
			Detail: "no key was placed, so there is no read-back to check"}
	}
	var wrong []string
	for _, key := range obs.Order {
		want := obs.Want[key]
		got, ok := obs.Read[0][key]
		if !ok {
			why := obs.ReadErr[0][key]
			if why == "" {
				why = "no answer"
			}
			wrong = append(wrong, key+"("+why+")")
			continue
		}
		if got != want {
			wrong = append(wrong, key)
		}
	}
	if len(wrong) == 0 {
		return runner.Verdict{Name: "load_readable", State: runner.Pass,
			Detail: fmt.Sprintf("all %d written key(s) read back exactly", len(obs.Order))}
	}
	return runner.Verdict{Name: "load_readable", State: runner.Fail,
		Detail: fmt.Sprintf("%d written key(s) did not read back correctly: %s", len(wrong), names(wrong))}
}

// nodesAgree: every node answers the same value for every key.
func nodesAgree(obs *Observation) runner.Verdict {
	// Agreement about nothing is not agreement: with no key placed this would report "0 key(s) read
	// identically through all 3 node(s)" and pass.
	if len(obs.Order) == 0 {
		return runner.Verdict{Name: "nodes_agree", State: runner.Na,
			Detail: "no key was placed, so there is no reading to compare across nodes"}
	}
	var split []string
	for _, key := range obs.Order {
		if !obs.agreed(key) {
			split = append(split, key)
		}
	}
	if len(split) == 0 {
		return runner.Verdict{Name: "nodes_agree", State: runner.Pass,
			Detail: fmt.Sprintf("%d key(s) read identically through all %d node(s)", len(obs.Order), obs.Nodes)}
	}
	return runner.Verdict{Name: "nodes_agree", State: runner.Fail,
		Detail: fmt.Sprintf("%d key(s) disagree across the cluster: %s", len(split), names(split))}
}

// noReadErrors: every node answered every read. A read that did not answer is a fact about what the
// cluster could be asked, and the agreement check above is only as good as this one.
func noReadErrors(obs *Observation) runner.Verdict {
	// No reads were issued, so "every one answered" describes an empty set.
	if len(obs.Order) == 0 {
		return runner.Verdict{Name: "no_read_errors", State: runner.Na,
			Detail: "no key was placed, so no read was issued and none could answer"}
	}
	if n := obs.readErrorCount(); n == 0 {
		return runner.Verdict{Name: "no_read_errors", State: runner.Pass,
			Detail: fmt.Sprintf("%d read(s), every one answered", len(obs.Order)*obs.Nodes)}
	}
	var detail []string
	for i := 0; i < obs.Nodes; i++ {
		for key, why := range obs.ReadErr[i] {
			detail = append(detail, fmt.Sprintf("n%d/%s: %s", i, key, why))
			if len(detail) >= 6 {
				break
			}
		}
	}
	return runner.Verdict{Name: "no_read_errors", State: runner.Fail,
		Detail: fmt.Sprintf("%d read(s) did not answer: %s", obs.readErrorCount(), names(detail))}
}

// names renders at most the first few entities, so a failure names its evidence without a dump.
func names(xs []string) string {
	sorted := append([]string(nil), xs...)
	sort.Strings(sorted)
	const show = 5
	head := sorted
	suffix := ""
	if len(sorted) > show {
		head = sorted[:show]
		suffix = fmt.Sprintf(" (+%d more)", len(sorted)-show)
	}
	return "[" + strings.Join(head, " ") + "]" + suffix
}
