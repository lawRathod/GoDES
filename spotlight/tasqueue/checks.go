package tasqueue

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

var checkNames = []string{
	"accounting",
	"all_arrivals_placed",
	"no_vanished",
	"no_double_terminal",
	"no_duplicate_completion",
	"completed_entered",
	"retry_budget",
	"chain_advances",
	"unroutable_task_resolved",
	"quiesced",
}

func (s *System) Checks() []runner.Verdict {
	if s.obs == nil {
		na := "no record: the run never reached its measurement point"
		out := make([]runner.Verdict, 0, len(checkNames))
		for _, name := range checkNames {
			if name == "all_arrivals_placed" {
				out = append(out, allArrivalsPlaced(s.offered, s.cfg.Jobs))
				continue
			}
			out = append(out, runner.Verdict{Name: name, State: runner.Na, Detail: na})
		}
		return out
	}
	return []runner.Verdict{
		accounting(s.obs),
		allArrivalsPlaced(s.offered, s.cfg.Jobs),
		noVanished(s.obs, s.quiesced),
		noDoubleTerminal(s.obs),
		noDuplicateCompletion(s.obs),
		completedEntered(s.obs),
		retryBudget(s.obs, s.cfg.RetryBudget()),
		chainAdvances(s.obs, s.cfg, s.chains),
		unroutableTaskResolved(s.obs, s.cfg, s.unroutable),
		quiesced(s.quiesced, s.obs),
	}
}

// accounting: every admitted job is either resolved (terminal) or still on the queue.
func accounting(obs *Observation) runner.Verdict {
	if !obs.PendingReported {
		return runner.Verdict{Name: "accounting", State: runner.Na,
			Detail: "the queue's run-end contents could not be read, so the remainder is unobservable"}
	}
	admitted, resolved := len(obs.Admitted), len(obs.Resolved())
	detail := fmt.Sprintf("admitted=%d resolved=%d queued=%d max_depth=%d",
		admitted, resolved, len(obs.QueuedAtEnd), obs.MaxDepth)
	if admitted != resolved+len(obs.QueuedAtEnd) {
		return runner.Verdict{Name: "accounting", State: runner.Fail,
			Detail: detail + fmt.Sprintf(" — resolved+queued=%d does not account for what was admitted",
				resolved+len(obs.QueuedAtEnd))}
	}
	return runner.Verdict{Name: "accounting", State: runner.Pass, Detail: detail}
}

// allArrivalsPlaced: the run placed every ARRIVAL it declared.
func allArrivalsPlaced(offered, declared int) runner.Verdict {
	if offered == declared {
		return runner.Verdict{Name: "all_arrivals_placed", State: runner.Pass,
			Detail: fmt.Sprintf("%d of %d arrivals placed", offered, declared)}
	}
	return runner.Verdict{Name: "all_arrivals_placed", State: runner.Fail,
		Detail: fmt.Sprintf("the queue would not take %d of %d arrivals within the run bound: it was still full",
			declared-offered, declared)}
}

// noVanished: every admitted job is in one of the observed buckets.
func noVanished(obs *Observation, quiesced bool) runner.Verdict {
	if !quiesced {
		return runner.Verdict{Name: "no_vanished", State: runner.Na,
			Detail: "not owed: the run ended with work in flight, so in-transit and lost jobs are indistinguishable"}
	}
	v := obs.Vanished()
	if len(v) == 0 {
		return runner.Verdict{Name: "no_vanished", State: runner.Pass,
			Detail: fmt.Sprintf("every admitted job is terminal, queued, dispatched or entered (dispatched=%d)",
				len(obs.Dispatched))}
	}
	return runner.Verdict{Name: "no_vanished", State: runner.Fail,
		Detail: fmt.Sprintf("%d job(s) are in no bucket at all: not terminal, queued at the end, dispatched or entered: %s",
			len(v), names(v))}
}

// noDoubleTerminal: the terminal partition is a partition — no job may be recorded both success and failed.
func noDoubleTerminal(obs *Observation) runner.Verdict {
	if !obs.HasWriteRecord() {
		return noDoubleTerminalFromPartition(obs)
	}
	writes := obs.TerminalWrites()
	seen := make(map[string]uint8, len(writes))
	var both []string
	for _, w := range writes {
		bit := uint8(1) // success
		if w.Verdict == VerdictFailed {
			bit = 2
		}
		before := seen[w.ID]
		if before&bit != 0 {
			continue // the same verdict again: a duplicate, not a contradiction
		}
		seen[w.ID] = before | bit
		if seen[w.ID] == 3 {
			both = append(both, w.ID)
		}
	}
	if len(both) == 0 {
		return runner.Verdict{Name: "no_double_terminal", State: runner.Pass,
			Detail: fmt.Sprintf("terminal_writes=%d jobs=%d disjoint", len(writes), len(seen))}
	}
	return runner.Verdict{Name: "no_double_terminal", State: runner.Fail,
		Detail: fmt.Sprintf("%d job(s) recorded BOTH success and failed: %s (terminal_writes=%d)",
			len(both), names(both), len(writes))}
}

// noDoubleTerminalFromPartition is the frozen-partition form, used when no write record exists (an
// Observation built by hand, or a backend whose terminal writes are not wrapped).
func noDoubleTerminalFromPartition(obs *Observation) runner.Verdict {
	completed := set(obs.Completed)
	var both []string
	for _, id := range obs.Failed {
		if _, ok := completed[id]; ok {
			both = append(both, id)
		}
	}
	if len(both) == 0 {
		return runner.Verdict{Name: "no_double_terminal", State: runner.Pass,
			Detail: fmt.Sprintf("completed=%d failed=%d disjoint (frozen partition)", len(obs.Completed), len(obs.Failed))}
	}
	return runner.Verdict{Name: "no_double_terminal", State: runner.Fail,
		Detail: fmt.Sprintf("%d job(s) are BOTH completed and failed: %s", len(both), names(both))}
}

// noDuplicateCompletion: a job is marked complete at most once.
func noDuplicateCompletion(obs *Observation) runner.Verdict {
	if !obs.HasWriteRecord() {
		return runner.Verdict{Name: "no_duplicate_completion", State: runner.Na,
			Detail: "no terminal-write record, so a repeated completion is unobservable"}
	}
	successes := map[string]int{}
	for _, w := range obs.TerminalWrites() {
		if w.Verdict == VerdictSuccess {
			successes[w.ID]++
		}
	}
	var twice []string
	for id, n := range successes {
		if n > 1 {
			twice = append(twice, fmt.Sprintf("%s x%d", id, n))
		}
	}
	if len(twice) == 0 {
		return runner.Verdict{Name: "no_duplicate_completion", State: runner.Pass,
			Detail: fmt.Sprintf("%d job(s) completed, each exactly once", len(successes))}
	}
	return runner.Verdict{Name: "no_duplicate_completion", State: runner.Fail,
		Detail: fmt.Sprintf("%d job(s) were completed more than once: %s", len(twice), names(twice))}
}

// completedEntered cross-checks the two independent records a success is built from: the results backend's success row, and the handler entry the bench counted.
func completedEntered(obs *Observation) runner.Verdict {
	var missing []string
	for _, id := range obs.Completed {
		if obs.Attempts[id] < 1 {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return runner.Verdict{Name: "completed_entered", State: runner.Pass,
			Detail: fmt.Sprintf("all %d completed job(s) were entered at least once", len(obs.Completed))}
	}
	return runner.Verdict{Name: "completed_entered", State: runner.Fail,
		Detail: fmt.Sprintf("%d completed job(s) have no handler entry: %s", len(missing), names(missing))}
}

// retryBudget: no job ran more attempts than the run's own retry cap permits.
func retryBudget(obs *Observation, budget int) runner.Verdict {
	var over []string
	for id, n := range obs.Attempts {
		if n > budget {
			over = append(over, fmt.Sprintf("%s x%d", id, n))
		}
	}
	if len(over) == 0 {
		return runner.Verdict{Name: "retry_budget", State: runner.Pass,
			Detail: fmt.Sprintf("no job ran more than %d attempt(s) (%d job(s) entered)", budget, len(obs.Attempts))}
	}
	return runner.Verdict{Name: "retry_budget", State: runner.Fail,
		Detail: fmt.Sprintf("attempts past the declared budget of %d: %d %s", budget, len(over), names(over))}
}

func quiesced(quiesced bool, obs *Observation) runner.Verdict {
	detail := fmt.Sprintf("offered=%d resolved=%d queued=%d", len(obs.Admitted), len(obs.Resolved()), len(obs.QueuedAtEnd))
	if quiesced {
		return runner.Verdict{Name: "quiesced", State: runner.Pass, Detail: detail}
	}
	return runner.Verdict{Name: "quiesced", State: runner.Fail,
		Detail: "still in flight at the end: " + detail}
}

// chainAdvances: every step whose PREDECESSOR SUCCEEDED reaches a terminal row.
func chainAdvances(obs *Observation, cfg Config, chains [][]string) runner.Verdict {
	if cfg.ChainSteps < 2 || len(chains) == 0 {
		return runner.Verdict{Name: "chain_advances", State: runner.Na,
			Detail: "not owed: the world places no chains"}
	}
	terminal := set(obs.Resolved())
	admitted := set(obs.Admitted)
	owed := 0
	var stuck, never []string
	for _, chain := range chains {
		for k, id := range chain {
			if k > 0 && !inSet(obs.Completed, chain[k-1]) {
				break // the predecessor did not succeed, so this step is not owed
			}
			owed++
			if _, ok := terminal[id]; ok {
				continue
			}
			if _, ok := admitted[id]; ok {
				stuck = append(stuck, id)
				continue
			}
			never = append(never, id)
		}
	}
	detail := fmt.Sprintf("%d chain(s) x %d step(s): owed=%d terminal=%d admitted=%d",
		len(chains), cfg.ChainSteps, owed, len(terminal), len(admitted))
	if len(stuck)+len(never) == 0 {
		return runner.Verdict{Name: "chain_advances", State: runner.Pass, Detail: detail}
	}
	return runner.Verdict{Name: "chain_advances", State: runner.Fail,
		Detail: fmt.Sprintf("%s -- %d step(s) admitted but not terminal %s; %d step(s) NEVER admitted %s",
			detail, len(stuck), names(stuck), len(never), names(never))}
}

// unroutableTaskResolved: a job whose task has no registered handler is terminal, or still in the broker at the end.
func unroutableTaskResolved(obs *Observation, cfg Config, unroutable []string) runner.Verdict {
	if cfg.Unroutable < 1 || len(unroutable) == 0 {
		return runner.Verdict{Name: "unroutable_task_resolved", State: runner.Na,
			Detail: "not owed: every arrival names a registered task"}
	}
	terminal := set(obs.Resolved())
	queued := set(obs.QueuedAtEnd)
	var lost []string
	for _, id := range unroutable {
		if _, ok := terminal[id]; ok {
			continue
		}
		if _, ok := queued[id]; ok {
			continue
		}
		lost = append(lost, fmt.Sprintf("%s (dispatched=%v handler_entries=%d queued_at_end=false)",
			id, inSet(obs.Dispatched, id), obs.Attempts[id]))
	}
	if len(lost) == 0 {
		return runner.Verdict{Name: "unroutable_task_resolved", State: runner.Pass,
			Detail: fmt.Sprintf("all %d unroutable job(s) are terminal or still queued", len(unroutable))}
	}
	return runner.Verdict{Name: "unroutable_task_resolved", State: runner.Fail,
		Detail: fmt.Sprintf("%d unroutable job(s) are in NO bucket — consumed and dropped: %s",
			len(lost), strings.Join(lost, " "))}
}

// names renders at most the first few entities, so a failure names its evidence without a dump.
func names(xs []string) string {
	sort.Strings(xs)
	const show = 5
	head := xs
	suffix := ""
	if len(xs) > show {
		head = xs[:show]
		suffix = fmt.Sprintf(" (+%d more)", len(xs)-show)
	}
	return "[" + strings.Join(head, " ") + "]" + suffix
}
