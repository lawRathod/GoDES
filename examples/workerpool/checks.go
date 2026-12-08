package workerpool

import (
	"fmt"
	"strings"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// Checks is this bench's invariants, read while the pool is still up. A check recuses (NA) when
// its evidence is absent, rather than reporting a pass on nothing.
func (s *System) Checks() []runner.Verdict {
	snap := s.snapshot()
	return []runner.Verdict{
		everyJobSettled(snap),
		singleTerminalOutcome(snap),
		attemptsWithinBudget(snap, s.cfg.Retries+1),
		queueDrained(snap),
	}
}

// everyJobSettled: every offered job reached success or terminal failure. A job still in flight
// is not lost, so without the end snapshot this check cannot tell the two apart and recuses.
func everyJobSettled(s snapshot) runner.Verdict {
	if !s.Closed {
		return runner.Verdict{Name: "every_job_settled", State: runner.Na,
			Detail: "the run ended before its end snapshot: in-flight and lost work are indistinguishable"}
	}
	var missing []int
	for _, id := range s.Offered {
		if s.OK[id] == 0 {
			if _, failed := s.Failed[id]; !failed {
				missing = append(missing, id)
			}
		}
	}
	settled := len(s.Offered) - len(missing)
	if len(missing) == 0 {
		return runner.Verdict{Name: "every_job_settled", State: runner.Pass,
			Detail: fmt.Sprintf("offered=%d settled=%d", len(s.Offered), settled)}
	}
	return runner.Verdict{Name: "every_job_settled", State: runner.Fail,
		Detail: fmt.Sprintf("offered=%d settled=%d, no terminal outcome for %d: %s",
			len(s.Offered), settled, len(missing), ids(missing))}
}

// singleTerminalOutcome: a job has one outcome, not two and not two successes.
func singleTerminalOutcome(s snapshot) runner.Verdict {
	var bad []string
	for _, id := range s.Offered {
		_, failed := s.Failed[id]
		if s.OK[id] > 1 || (s.OK[id] > 0 && failed) {
			bad = append(bad, fmt.Sprintf("%d ok=%d failed=%v", id, s.OK[id], failed))
		}
	}
	if len(bad) == 0 {
		return runner.Verdict{Name: "single_terminal_outcome", State: runner.Pass,
			Detail: fmt.Sprintf("offered=%d every job has at most one outcome", len(s.Offered))}
	}
	return runner.Verdict{Name: "single_terminal_outcome", State: runner.Fail,
		Detail: fmt.Sprintf("%d job(s) ended more than once: %s", len(bad), head(bad))}
}

// attemptsWithinBudget: no job was tried more times than its retry budget allows.
func attemptsWithinBudget(s snapshot, budget int) runner.Verdict {
	maxAttempts, over := 0, 0
	worst := ""
	for _, id := range s.Offered {
		n := s.Attempts[id]
		if n > maxAttempts {
			maxAttempts = n
		}
		if n > budget {
			over++
			if worst == "" {
				worst = fmt.Sprintf("job %d used %d attempts", id, n)
			}
		}
	}
	if over == 0 {
		return runner.Verdict{Name: "attempts_within_budget", State: runner.Pass,
			Detail: fmt.Sprintf("max_attempts=%d budget=%d", maxAttempts, budget)}
	}
	return runner.Verdict{Name: "attempts_within_budget", State: runner.Fail,
		Detail: fmt.Sprintf("%s, budget=%d (%d job(s) over)", worst, budget, over)}
}

// queueDrained: the pool ended idle. As with everyJobSettled, a run without its end snapshot
// recuses: a queue that is still moving is not evidence that it never drains.
func queueDrained(s snapshot) runner.Verdict {
	if !s.Closed {
		return runner.Verdict{Name: "queue_drained", State: runner.Na,
			Detail: "the run ended before its end snapshot: the queue was still moving"}
	}
	if s.Depth != 0 || s.Active != 0 {
		return runner.Verdict{Name: "queue_drained", State: runner.Fail,
			Detail: fmt.Sprintf("at the end: queued=%d active=%d", s.Depth, s.Active)}
	}
	return runner.Verdict{Name: "queue_drained", State: runner.Pass,
		Detail: fmt.Sprintf("at the end: queued=0 active=0 peak_depth=%d", s.Peak)}
}

// ids renders at most the first few ids, so a failure names its evidence without a dump.
func ids(xs []int) string {
	parts := make([]string, 0, len(xs))
	for _, id := range xs {
		parts = append(parts, fmt.Sprint(id))
	}
	return "[" + head(parts) + "]"
}

func head(xs []string) string {
	const show = 5
	if len(xs) <= show {
		return strings.Join(xs, " ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(xs[:show], " "), len(xs)-show)
}
