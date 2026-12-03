package raft

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// This file is the bench's invariants — the raft/consensus family, which is why this bench is the one whose invariants are not about entity lifecycles.
func (s *System) Checks() []runner.Verdict {
	obs := s.obs
	if obs == nil {
		if s.cfg.Commands > 0 {
			obs = &Observation{}
		} else {
			na := "no record: the run never reached its measurement point"
			return []runner.Verdict{
				{Name: "commands_applied", State: runner.Na, Detail: na},
				{Name: "converged", State: runner.Na, Detail: na},
				{Name: "single_leader", State: runner.Na, Detail: na},
				{Name: "one_leader_per_term", State: runner.Na, Detail: na},
				{Name: "term_monotone_per_node", State: runner.Na, Detail: na},
				{Name: "commit_index_monotonic", State: runner.Na, Detail: na},
				{Name: "no_applied_log_regression", State: runner.Na, Detail: na},
				{Name: "log_matching", State: runner.Na, Detail: na},
				{Name: "atomicity", State: runner.Na, Detail: na},
				{Name: "snapshot_resend_bounded", State: runner.Na, Detail: na},
			}
		}
	}
	judged := *obs
	if judged.Commands == 0 {
		judged.Commands = s.cfg.Commands
	}
	if judged.LeaderApplied == 0 {
		judged.LeaderApplied = s.applied
	}
	return append([]runner.Verdict{
		commandsApplied(&judged),
		converged(&judged),
		singleLeader(&judged),
		oneLeaderPerTerm(&judged),
		termMonotonePerNode(&judged),
		commitIndexMonotonic(&judged),
		noAppliedLogRegression(&judged),
		logMatching(&judged),
		atomicity(&judged),
		snapshotResendBounded(&judged),
	}, leadershipChurn(s.leadershipChanges, s.cfg.MaxLeadershipChanges)...)
}

func leadershipChurn(changes, configured int) []runner.Verdict {
	limit := configured
	if limit == 0 {
		limit = 2
	}
	if limit < 0 {
		return []runner.Verdict{{Name: "leadership_churn", State: runner.Na,
			Detail: "not judged: this world's subject is churn (MaxLeadershipChanges < 0)"}}
	}
	state := runner.Pass
	detail := fmt.Sprintf("%d leadership change(s), limit %d", changes, limit)
	if changes > limit {
		state = runner.Fail
	}
	return []runner.Verdict{{Name: "leadership_churn", State: state, Detail: detail}}
}

// converged: every node applied the leader's committed prefix after the workload.
func converged(obs *Observation) runner.Verdict {
	switch {
	case obs.ConvergeErr != "":
		return runner.Verdict{Name: "converged", State: runner.Fail, Detail: obs.ConvergeErr}
	case !obs.Converged:
		return runner.Verdict{Name: "converged", State: runner.Na,
			Detail: "not owed: the run did not reach the convergence wait"}
	case len(obs.Nodes) < 2:
		return runner.Verdict{Name: "converged", State: runner.Na,
			Detail: "fewer than 2 nodes recorded, so convergence has no subject"}
	default:
		return runner.Verdict{Name: "converged", State: runner.Pass,
			Detail: fmt.Sprintf("all %d nodes reached the leader's applied index", len(obs.Nodes))}
	}
}

// commandsApplied: the leader committed every entry the run asked for.
func commandsApplied(obs *Observation) runner.Verdict {
	if obs.Commands == 0 {
		return runner.Verdict{Name: "commands_applied", State: runner.Na,
			Detail: "no command was offered, so there is nothing to commit"}
	}
	if obs.LeaderApplied == obs.Commands {
		return runner.Verdict{Name: "commands_applied", State: runner.Pass,
			Detail: fmt.Sprintf("%d of %d command(s) committed", obs.LeaderApplied, obs.Commands)}
	}
	return runner.Verdict{Name: "commands_applied", State: runner.Fail,
		Detail: fmt.Sprintf("the leader committed %d of %d command(s)", obs.LeaderApplied, obs.Commands)}
}

// singleLeader: at most one node believes it leads.
func singleLeader(obs *Observation) runner.Verdict {
	if len(obs.Nodes) < 2 {
		return runner.Verdict{Name: "single_leader", State: runner.Na,
			Detail: "fewer than 2 nodes recorded, so a concurrent leader is unobservable"}
	}
	var leaders []string
	for _, n := range obs.Nodes {
		if n.Leader == n.ID {
			leaders = append(leaders, n.ID)
		}
	}
	if len(leaders) > 1 {
		return runner.Verdict{Name: "single_leader", State: runner.Fail,
			Detail: fmt.Sprintf("%d concurrent leaders across %d node(s): %s",
				len(leaders), len(obs.Nodes), strings.Join(leaders, ","))}
	}
	return runner.Verdict{Name: "single_leader", State: runner.Pass,
		Detail: fmt.Sprintf("%d leader across %d node(s)", len(leaders), len(obs.Nodes))}
}

// oneLeaderPerTerm: at most one node ever acted as leader within any single term.
func oneLeaderPerTerm(obs *Observation) runner.Verdict {
	if len(obs.Series) == 0 {
		return runner.Verdict{Name: "one_leader_per_term", State: runner.Na,
			Detail: "not owed: the run recorded no series"}
	}
	leadersByTerm := map[uint64][]string{}
	for _, s := range obs.Series {
		for _, n := range s.Nodes {
			if n.Leader != n.ID {
				continue // not a self-declared leader at this instant
			}
			if !containsString(leadersByTerm[n.Term], n.ID) {
				leadersByTerm[n.Term] = append(leadersByTerm[n.Term], n.ID)
			}
		}
	}
	terms := make([]uint64, 0, len(leadersByTerm))
	for t := range leadersByTerm {
		terms = append(terms, t)
	}
	sort.Slice(terms, func(i, j int) bool { return terms[i] < terms[j] })
	if len(terms) == 0 {
		return runner.Verdict{Name: "one_leader_per_term", State: runner.Na,
			Detail: "no sample showed a node leading, so agreement about terms has no subject"}
	}
	for _, t := range terms {
		if len(leadersByTerm[t]) > 1 {
			return runner.Verdict{Name: "one_leader_per_term", State: runner.Fail,
				Detail: fmt.Sprintf("term %d had %d distinct leaders: %s",
					t, len(leadersByTerm[t]), strings.Join(leadersByTerm[t], ","))}
		}
	}
	return runner.Verdict{Name: "one_leader_per_term", State: runner.Pass,
		Detail: fmt.Sprintf("%d sample(s) over %d term(s), one leader each", len(obs.Series), len(terms))}
}

// termMonotonePerNode: no node's term ever decreases. A term a node has observed can never be
// unobserved — a backwards step means the node's state was rolled back.
func termMonotonePerNode(obs *Observation) runner.Verdict {
	if len(obs.Series) < 2 {
		return runner.Verdict{Name: "term_monotone_per_node", State: runner.Na,
			Detail: fmt.Sprintf("not owed: a monotone trend needs two samples, and the run recorded %d", len(obs.Series))}
	}
	prev := map[string]uint64{}
	seen := map[string]bool{}
	for _, s := range obs.Series {
		for _, n := range s.Nodes {
			if seen[n.ID] && n.Term < prev[n.ID] {
				return runner.Verdict{Name: "term_monotone_per_node", State: runner.Fail,
					Detail: fmt.Sprintf("%s term regressed %d -> %d", n.ID, prev[n.ID], n.Term)}
			}
			prev[n.ID] = n.Term
			seen[n.ID] = true
		}
	}
	return runner.Verdict{Name: "term_monotone_per_node", State: runner.Pass,
		Detail: fmt.Sprintf("%d sample(s), %d node(s), never regressed", len(obs.Series), len(prev))}
}

// commitIndexMonotonic: no node's applied-command count ever decreases. A committed entry is never
// un-applied.
func commitIndexMonotonic(obs *Observation) runner.Verdict {
	if len(obs.Series) < 2 {
		return runner.Verdict{Name: "commit_index_monotonic", State: runner.Na,
			Detail: fmt.Sprintf("not owed: a monotone trend needs two samples, and the run recorded %d", len(obs.Series))}
	}
	prev := map[string]uint64{}
	seen := map[string]bool{}
	for _, s := range obs.Series {
		for _, n := range s.Nodes {
			if seen[n.ID] && n.AppliedIndex < prev[n.ID] {
				return runner.Verdict{Name: "commit_index_monotonic", State: runner.Fail,
					Detail: fmt.Sprintf("%s applied index regressed %d -> %d", n.ID, prev[n.ID], n.AppliedIndex)}
			}
			prev[n.ID] = n.AppliedIndex
			seen[n.ID] = true
		}
	}
	return runner.Verdict{Name: "commit_index_monotonic", State: runner.Pass,
		Detail: fmt.Sprintf("%d sample(s), %d node(s), never regressed", len(obs.Series), len(prev))}
}

// noAppliedLogRegression: an applied log never loses or replaces entries.
func noAppliedLogRegression(obs *Observation) runner.Verdict {
	if len(obs.Series) < 2 {
		return runner.Verdict{Name: "no_applied_log_regression", State: runner.Na,
			Detail: fmt.Sprintf("not owed: a monotone trend needs two samples, and the run recorded %d", len(obs.Series))}
	}
	prevLen := map[string]uint64{}
	prevHash := map[string]uint64{}
	for _, s := range obs.Series {
		for _, n := range s.Nodes {
			if l, ok := prevLen[n.ID]; ok && n.AppliedIndex == l && n.FSMHash != prevHash[n.ID] {
				return runner.Verdict{Name: "no_applied_log_regression", State: runner.Fail,
					Detail: fmt.Sprintf("%s applied log changed content at length %d (%x -> %x)",
						n.ID, l, prevHash[n.ID], n.FSMHash)}
			}
			prevLen[n.ID] = n.AppliedIndex
			prevHash[n.ID] = n.FSMHash
		}
	}
	return runner.Verdict{Name: "no_applied_log_regression", State: runner.Pass,
		Detail: fmt.Sprintf("%d sample(s), %d node(s), applied logs only grew", len(obs.Series), len(prevLen))}
}

func logMatching(obs *Observation) runner.Verdict {
	recorded := 0
	for _, n := range obs.Nodes {
		if len(n.RaftLog) > 0 {
			recorded++
		}
	}
	if recorded < 2 {
		return runner.Verdict{Name: "log_matching", State: runner.Na,
			Detail: "fewer than 2 nodes recorded a raw raft log"}
	}
	type key struct{ index, term uint64 }
	type held struct {
		hash uint64
		node string
	}
	seen := map[key]held{}
	entries := 0
	for _, n := range obs.Nodes {
		for _, e := range n.RaftLog {
			entries++
			k := key{index: e.Index, term: e.Term}
			if prev, ok := seen[k]; ok {
				if prev.hash != e.Hash {
					return runner.Verdict{Name: "log_matching", State: runner.Fail,
						Detail: fmt.Sprintf("Log Matching violated at index=%d term=%d: %s and %s hold different entries",
							e.Index, e.Term, prev.node, n.ID)}
				}
				continue
			}
			seen[k] = held{hash: e.Hash, node: n.ID}
		}
	}
	return runner.Verdict{Name: "log_matching", State: runner.Pass,
		Detail: fmt.Sprintf("%d raw entr(ies) over %d node(s), every (index,term) slot agrees", entries, recorded)}
}

// atomicity: no node's COMMITTED log diverges from another's — the observational form of "no divergent
// committed prefix". It recuses itself below two nodes.
func atomicity(obs *Observation) runner.Verdict {
	if len(obs.Nodes) < 2 {
		return runner.Verdict{Name: "atomicity", State: runner.Na,
			Detail: "fewer than 2 nodes recorded, so a divergent prefix is unobservable"}
	}
	var bad []string
	for _, n := range obs.Nodes {
		if !n.PrefixOK {
			bad = append(bad, n.ID)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return runner.Verdict{Name: "atomicity", State: runner.Fail,
			Detail: fmt.Sprintf("%d node(s) diverge from the committed prefix: %s", len(bad), strings.Join(bad, ","))}
	}
	return runner.Verdict{Name: "atomicity", State: runner.Pass,
		Detail: fmt.Sprintf("all %d node logs are prefix-compatible", len(obs.Nodes))}
}

// maxSnapshotResendsPerIndex is the bound snapshot_resend_bounded enforces.
const maxSnapshotResendsPerIndex = 2

// snapshotResendBounded: a leader does not keep sending the SAME snapshot to the SAME follower.
func snapshotResendBounded(obs *Observation) runner.Verdict {
	if len(obs.SnapshotSends) == 0 {
		return runner.Verdict{Name: "snapshot_resend_bounded", State: runner.Na,
			Detail: "not owed: no snapshot was sent"}
	}
	worst := obs.SnapshotSends[0]
	for _, r := range obs.SnapshotSends {
		if r.Sends > worst.Sends {
			worst = r
		}
	}
	if worst.Sends > maxSnapshotResendsPerIndex {
		return runner.Verdict{Name: "snapshot_resend_bounded", State: runner.Fail,
			Detail: fmt.Sprintf("snapshot index %d sent to %s %d times (bound %d): the follower accepts the snapshot and keeps rejecting the AppendEntries that follows",
				worst.Index, worst.To, worst.Sends, maxSnapshotResendsPerIndex)}
	}
	return runner.Verdict{Name: "snapshot_resend_bounded", State: runner.Pass,
		Detail: fmt.Sprintf("%d (target,index) send(s), worst %s idx=%d x%d",
			len(obs.SnapshotSends), worst.To, worst.Index, worst.Sends)}
}

func containsString(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}
