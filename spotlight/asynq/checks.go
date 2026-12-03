package asynq

import (
	"fmt"
	"sort"

	asynq "github.com/hibiken/asynq"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func (s *System) Checks() []runner.Verdict {
	executed := s.snapshot()
	var out []runner.Verdict
	out = append(out, noTaskLost(s.enqueuedIDs(), executed))
	out = append(out, noDuplicateExecution(executed))

	info, err := s.insp.GetQueueInfo(queue)
	if err != nil {
		// The queue could not be read: no answer is available about what the system believes, so
		// both system-side checks recuse themselves rather than reporting a pass on nothing.
		why := fmt.Sprintf("queue %q could not be read: %v", queue, err)
		out = append(out,
			runner.Verdict{Name: "queue_quiesced", State: runner.Na, Detail: why},
			runner.Verdict{Name: "system_accounting", State: runner.Na, Detail: why},
		)
		return out
	}
	out = append(out, queueQuiesced(info), systemAccounting(info, len(s.enqueuedIDs())))
	return out
}

// noTaskLost: every task offered to the system ran. This reads the handler's record, which is the
// only source that sees a task the system accepted and then never handed to a worker.
func noTaskLost(enqueued []string, executed map[string]int) runner.Verdict {
	var missing []string
	for _, id := range enqueued {
		if executed[id] == 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return runner.Verdict{Name: "no_task_lost", State: runner.Pass}
	}
	return runner.Verdict{
		Name:   "no_task_lost",
		State:  runner.Fail,
		Detail: fmt.Sprintf("offered and never executed: %d %s", len(missing), sample(missing)),
	}
}

// noDuplicateExecution: no task ran twice.
func noDuplicateExecution(executed map[string]int) runner.Verdict {
	var twice []string
	for id, n := range executed {
		if n > 1 {
			twice = append(twice, fmt.Sprintf("%s x%d", id, n))
		}
	}
	if len(twice) == 0 {
		return runner.Verdict{Name: "no_duplicate_execution", State: runner.Pass}
	}
	sort.Strings(twice)
	return runner.Verdict{
		Name:   "no_duplicate_execution",
		State:  runner.Fail,
		Detail: fmt.Sprintf("executed more than once: %d %s", len(twice), sample(twice)),
	}
}

func queueQuiesced(info *asynq.QueueInfo) runner.Verdict {
	if outstanding(info) == 0 {
		return runner.Verdict{Name: "queue_quiesced", State: runner.Pass}
	}
	return runner.Verdict{
		Name:  "queue_quiesced",
		State: runner.Fail,
		Detail: fmt.Sprintf("still held at end: pending=%d active=%d scheduled=%d retry=%d archived=%d",
			info.Pending, info.Active, info.Scheduled, info.Retry, info.Archived),
	}
}

// outstanding is the queue's unfinished work: waiting, in flight, scheduled, awaiting retry, and
// still aggregating. Completed and archived work is finished, so it is not part of the count.
func outstanding(info *asynq.QueueInfo) int {
	return info.Pending + info.Active + info.Scheduled + info.Retry + info.Aggregating
}

// systemAccounting: the system's own completed count matches what was offered.
func systemAccounting(info *asynq.QueueInfo, offered int) runner.Verdict {
	if info.ProcessedTotal == offered {
		return runner.Verdict{Name: "system_accounting", State: runner.Pass}
	}
	return runner.Verdict{
		Name:   "system_accounting",
		State:  runner.Fail,
		Detail: fmt.Sprintf("the system processed %d of %d offered (failed=%d archived=%d)", info.ProcessedTotal, offered, info.FailedTotal, info.Archived),
	}
}

// snapshot copies the handler's record so the checks read one consistent view.
func (s *System) snapshot() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.executed))
	for k, v := range s.executed {
		out[k] = v
	}
	return out
}

// sample renders at most the first few entities, so a failure names its evidence without a dump.
func sample(xs []string) string {
	const show = 5
	head := xs
	suffix := ""
	if len(xs) > show {
		head = xs[:show]
		suffix = fmt.Sprintf(" (+%d more)", len(xs)-show)
	}
	return "[" + join(head, " ") + "]" + suffix
}

func join(xs []string, sep string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}
