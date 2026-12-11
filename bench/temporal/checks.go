package temporal

import (
	"fmt"
	"hash/fnv"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

type Result struct {
	// Started is how many workflows the server accepted a start for.
	Started             int
	Completed           int
	Failed              int
	Unobserved          int
	Unfinished          int
	Rejected            int
	UnsureStarts        int
	IndeterminateStarts int
	UnreadStarts        int
	// MaxOpMs is the slowest activity attempt any completed workflow reported.
	MaxOpMs int64
	// Samples is how many state samples the regime judgement saw.
	Samples int
	// ServerRead is how many runs the server could be asked about, and Mismatch how many of
	// those disagreed with the client's fate.
	ServerRead              int
	Mismatch                int
	StatusAtEnd             map[string]int
	OpenAtEnd               int
	OpenTaskStarted         int
	OpenTaskScheduled       int
	OpenNoTask              int
	OpenTaskStartedOldestMs int64
	OpenActivityStarted     int
	OpenActivityScheduled   int
	OpenActivityOldestMs    int64
	// RetryGenerations is the caller's-patience evidence: one row per round of resubmitting the workflows
	// that failed, in the order they ran. Empty when the world declares no retries.
	RetryGenerations []RetryGeneration
	// ClientErrors counts the classes of error the completion RPC returned, so an observation
	// failure can be read as itself instead of as a workflow failure.
	ClientErrors map[string]int
	OpenTraces   map[string]OpenTrace
}

// Checks evaluates this bench's verdicts.
func (s *System) Checks() []runner.Verdict {
	res := s.res
	if res == nil {
		na := "the run produced no result"
		return []runner.Verdict{
			{Name: "all_runs_finished", State: runner.Na, Detail: na},
			{Name: "no_rejected_start", State: runner.Na, Detail: na},
			{Name: "state_returned", State: runner.Na, Detail: na},
			{Name: "system_drained", State: runner.Na, Detail: na},
			{Name: "no_duplicate_charge", State: runner.Na, Detail: na},
			{Name: "no_duplicate_attempt", State: runner.Na, Detail: na},
			{Name: "client_server_agree", State: runner.Na, Detail: na},
			{Name: "client_observed_outcome", State: runner.Na, Detail: na},
			{Name: "no_execution_left_open", State: runner.Na, Detail: na},
			{Name: "op_within_declared", State: runner.Na, Detail: na},
			{Name: "no_activity_dropped_unstarted", State: runner.Na, Detail: na},
			{Name: "no_overlapping_executions", State: runner.Na, Detail: na},
		}
	}
	out := []runner.Verdict{
		s.finishedCheck(res),
		s.admissionCheck(res),
		s.stateCheck(),
		s.drainCheck(),
		s.duplicateCheck(),
		s.duplicateAttemptCheck(),
		s.agreementCheck(res),
		s.observedCheck(res),
		s.openCheck(res),
		s.opCheck(res),
		s.droppedCheck(),
		s.overlapCheck(),
	}
	if s.behaviour.Name == workloadDownstream {
		out = append(out, s.downstreamTriggerCheck())
	}
	return out
}

// finishedCheck is the drain's verdict: after offering stopped and the drain elapsed, nothing may still be running.
func (s *System) finishedCheck(res *Result) runner.Verdict {
	v := runner.Verdict{
		Name:  "all_runs_finished",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d started, %d completed, %d failed, %d unobserved, %d still running after the %dms drain",
			res.Started, res.Completed, res.Failed, res.Unobserved, res.Unfinished, s.cfg.drainWindowMs()),
	}
	switch {
	case res.Started == 0:
		v.State, v.Detail = runner.Na, "no workflow was started"
	case res.Unfinished > 0:
		v.State = runner.Fail
		if s.drainExhausted {
			v.Detail += " — the drain ended at its CEILING with work still in flight, so this says the run was not over, not that the system is stuck: size the drain against executions (a parent-and-children world makes five per arrival), and re-read with TEMPORAL_DRAIN_MS"
		}
	}
	return v
}

// admissionCheck is the client's view of whether the server accepted the work offered.
func (s *System) admissionCheck(res *Result) runner.Verdict {
	v := runner.Verdict{
		Name:  "no_rejected_start",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d of %d starts refused by the server (%d start(s) got no answer: %d were accepted anyway, %d unread)",
			res.Rejected, res.Started+res.IndeterminateStarts+res.Rejected,
			res.UnsureStarts, res.IndeterminateStarts, res.UnreadStarts),
	}
	switch {
	case res.Rejected > 0:
		v.State = runner.Fail
	case res.Started == 0 && res.Rejected == 0 && res.IndeterminateStarts == 0:
		v.State, v.Detail = runner.Na, "no start was attempted"
	}
	return v
}

// stateCheck is the series verdict: did the state the run sampled leave its baseline and come back before offering stopped.
func (s *System) stateCheck() runner.Verdict {
	regime := runner.SummarizeRegime(s.Samples(), s.window, runner.DefaultRegimeTolerance())
	v := runner.Verdict{
		Name:   "state_returned",
		State:  runner.Pass,
		Detail: regime.Line(""),
	}
	switch {
	case regime.Samples == 0 || len(regime.Metrics) == 0:
		v.State, v.Detail = runner.Na, "no state sample carried a value: the instrument could not see"
	case len(regime.Unjudged) == len(regime.Metrics):
		v.State, v.Detail = runner.Na, regime.Line("")+" (every metric was unjudged)"
	case len(regime.NotReturned) > 0:
		v.State = runner.Fail
	}
	return v
}

// drainCheck is the state's own answer to "did the world empty": after offering stopped, the MATCHING backlog must be gone by the last sample.
func (s *System) drainCheck() runner.Verdict {
	tail := s.drainTail()
	if len(tail) == 0 {
		return runner.Verdict{Name: "system_drained", State: runner.Na, Detail: "no sample was taken during the drain"}
	}
	backlog, pending := s.backlogLast, s.pendingLast
	if !s.backlogSeen {
		return runner.Verdict{Name: "system_drained", State: runner.Na,
			Detail: "the server never emitted its backlog gauge during this run, so no sample could say whether matching emptied"}
	}
	v := runner.Verdict{
		Name:  "system_drained",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d drain samples; the last one reads matching backlog=%.0f (history pending=%.0f, reported but not judged: it counts scheduled timers)",
			len(tail), backlog, pending),
	}
	if backlog > 1 {
		v.State = runner.Fail
	}
	return v
}

// duplicateCheck is the ledger's verdict: one workflow's non-idempotent charge must be applied exactly once.
func (s *System) duplicateCheck() runner.Verdict {
	if s.behaviour.Name == workloadBystander {
		return runner.Verdict{Name: "no_duplicate_charge", State: runner.Na,
			Detail: "the bystander arm's heartbeat branch records one ledger charge per attempt by design; bystander_loss is the verdict"}
	}
	if s.cfg.CallerTimeoutMs > 0 {
		return runner.Verdict{Name: "no_duplicate_charge", State: runner.Na,
			Detail: "arm R5 duplicates work by design; the duplicate count is the arm's evidence"}
	}
	charges, _ := ledger.snapshot()
	duplicates := duplicated(charges)
	v := runner.Verdict{
		Name:  "no_duplicate_charge",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d workflows charged, %d charged more than once",
			len(charges), len(duplicates)),
	}
	switch {
	case len(charges) == 0:
		v.State, v.Detail = runner.Na, "no charge activity ran: this world cannot testify"
	case len(duplicates) > 0:
		v.State = runner.Fail
		v.Detail += fmt.Sprintf(" (ids %v)", duplicates)
	}
	return v
}

// agreementCheck compares the two witnesses of each run's fate: the client's completion RPC and the server's own status.
func (s *System) agreementCheck(res *Result) runner.Verdict {
	v := runner.Verdict{
		Name:   "client_server_agree",
		State:  runner.Pass,
		Detail: fmt.Sprintf("%d of %d runs answered by the server disagreed with the client", res.Mismatch, res.ServerRead),
	}
	switch {
	case res.ServerRead == 0:
		v.State, v.Detail = runner.Na, "the server answered for no run: this world cannot testify"
	case res.Mismatch > 0:
		v.State = runner.Fail
	}
	return v
}

// observedCheck judges the client's own view: every run it started must yield a fate it could read.
func (s *System) observedCheck(res *Result) runner.Verdict {
	read := res.Started - res.Unobserved - res.Unfinished
	v := runner.Verdict{
		Name:  "client_observed_outcome",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d of %d started runs yielded a fate the client could read (%d unobserved %v, %d cut by the drain)",
			read, res.Started, res.Unobserved, res.ClientErrors, res.Unfinished),
	}
	switch {
	case res.Started == 0:
		v.State, v.Detail = runner.Na, "no workflow was started"
	case res.Unobserved > 0:
		v.State = runner.Fail
	case read == 0:
		// Every run either had no fate to read or was cut by the drain: this run owes no
		// answer about the client's view, and all_runs_finished is what names the cut ones.
		v.State, v.Detail = runner.Na, v.Detail+"; this run read no fate at all"
	}
	return v
}

// openCheck is the SERVER's answer to the question all_runs_finished asks the client.
func (s *System) openCheck(res *Result) runner.Verdict {
	v := runner.Verdict{
		Name:  "no_execution_left_open",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d of %d executions terminal on the server after the %dms drain (%v); open: %d with a workflow task dispatched and unanswered, %d with one scheduled, %d with none; their pending activities: %d started, %d scheduled%s%s",
			res.ServerRead-res.OpenAtEnd, res.ServerRead, s.cfg.drainWindowMs(), res.StatusAtEnd,
			res.OpenTaskStarted, res.OpenTaskScheduled, res.OpenNoTask,
			res.OpenActivityStarted, res.OpenActivityScheduled, oldestTaskNote(res), oldestActivityNote(res)),
	}
	switch {
	case res.ServerRead == 0:
		v.State, v.Detail = runner.Na, "the server answered for no run: this world cannot testify"
	case res.OpenAtEnd > 0:
		v.State = runner.Fail
	case res.ServerRead < res.Started:
		// Every execution we could ask about is terminal, but some could not be asked
		// about at all. Absence of a read is not a pass.
		v.State, v.Detail = runner.Na, v.Detail+fmt.Sprintf("; %d of %d started runs could not be read", res.Started-res.ServerRead, res.Started)
	}
	return v
}

// oldestTaskNote renders the age of the oldest dispatched-and-unanswered workflow task against
// Temporal's default workflow-task timeout, the deadline that should have reclaimed it.
func oldestTaskNote(res *Result) string {
	if res.OpenTaskStarted == 0 {
		return ""
	}
	return fmt.Sprintf("; the oldest dispatched workflow task is %dms old (Temporal's default workflow-task timeout is 10000ms)",
		res.OpenTaskStartedOldestMs)
}

// oldestActivityNote renders the same for the oldest activity the server has recorded as started.
func oldestActivityNote(res *Result) string {
	if res.OpenActivityStarted == 0 {
		return ""
	}
	return fmt.Sprintf("; the oldest started activity is %dms old", res.OpenActivityOldestMs)
}

// opCheck is the workload's own verdict: no activity attempt may take several times its declared duration.
func (s *System) opCheck(res *Result) runner.Verdict {
	bound := 5*s.cfg.ActivityMs + 100
	v := runner.Verdict{
		Name:   "op_within_declared",
		State:  runner.Pass,
		Detail: fmt.Sprintf("slowest activity attempt %dms against a declared %dms (bound %dms)", res.MaxOpMs, s.cfg.ActivityMs, bound),
	}
	switch {
	case !s.reportsOpMs():
		v.State, v.Detail = runner.Na, fmt.Sprintf(
			"the %q behaviour's return value is not an activity duration (fanout reports how many children it "+
				"completed), so this world cannot testify about operation time", s.behaviour.Name)
	case res.Completed == 0:
		v.State, v.Detail = runner.Na, "no completed workflow reported an operation duration"
	case res.MaxOpMs > bound:
		v.State = runner.Fail
	}
	return v
}

// duplicateAttemptCheck is the workload's own account of how many times each activity ATTEMPT ran.
func (s *System) duplicateAttemptCheck() runner.Verdict {
	_, executions := ledger.snapshot()
	repeated := duplicated(executions)
	v := runner.Verdict{
		Name:   "no_duplicate_attempt",
		State:  runner.Pass,
		Detail: fmt.Sprintf("%d activity attempts executed, none more than once", len(executions)),
	}
	switch {
	case len(executions) == 0:
		v.State, v.Detail = runner.Na, "no activity attempt recorded its execution: this world cannot testify"
	case len(repeated) > 0:
		v.State = runner.Fail
		v.Detail = fmt.Sprintf("%d activity attempt(s) executed more than once: %s",
			len(repeated), strings.Join(repeated, ", "))
	}
	return v
}

// droppedCheck is the verdict on work the queue destroyed before any worker saw it.
func (s *System) droppedCheck() runner.Verdict {
	h := s.history
	v := runner.Verdict{
		Name:  "no_activity_dropped_unstarted",
		State: runner.Pass,
		Detail: fmt.Sprintf("%d of %d scheduled activity tasks never started (%d carried a schedule-to-start timeout against the declared %dms deadline; %d activity timeouts in total)",
			h.ActivityNeverStarted, h.ActivityScheduled, h.ActivityS2STimeouts, s.cfg.ScheduleToStartMs, h.ActivityTaskTimeouts),
	}
	switch {
	case h.ActivityScheduled == 0:
		v.State, v.Detail = runner.Na, "no activity task was scheduled: this world cannot testify"
	case h.ActivityNeverStarted > h.ActivityS2STimeouts:
		v.State = runner.Fail
		v.Detail += fmt.Sprintf("; %d of them have NO schedule-to-start timeout, so nothing in the world explains them",
			h.ActivityNeverStarted-h.ActivityS2STimeouts)
	}
	return v
}

// maxOverlapField renders the largest number of live executions of one workflow, and which.
func maxOverlapField() map[string]any {
	best, id, spans := ledger.maxOverlap()
	return map[string]any{"max": best, "workflow": id, "executions": countSpans(spans)}
}

// meanWorkflowDuration is how long a completed execution took, averaged: the workflow's own latency, as
// opposed to one internal step's.
func meanWorkflowDuration(h HistoryCounts) int64 {
	if h.WorkflowDurationCount == 0 {
		return 0
	}
	return h.WorkflowDurationMsSum / int64(h.WorkflowDurationCount)
}

// meanWFTWait is the average workflow-task queue wait: the other queue in the system, which has no trimming
// deadline of its own.
func meanWFTWait(h HistoryCounts) int64 {
	if h.WFTWaitCount == 0 {
		return 0
	}
	return h.WFTWaitMsSum / int64(h.WFTWaitCount)
}

// histQuantile reads a quantile off the 100 ms wait histogram, in milliseconds. An empty histogram returns 0,
// which is "no observation" rather than "no wait".
func histQuantile(h [21]int, q float64) int64 {
	total := 0
	for _, v := range h {
		total += v
	}
	if total == 0 {
		return 0
	}
	// Ceil so a quantile with all mass in the first bucket reads 100 ms rather than 0.
	target := int((q / 100.0) * float64(total))
	if target < 1 {
		target = 1
	}
	seen := 0
	for i, v := range h {
		seen += v
		if seen >= target {
			return int64(i+1) * 100
		}
	}
	return 2100
}

// meanWFTDeadline is the ENFORCED workflow-task timeout, averaged.
func meanWFTDeadline(h HistoryCounts) int64 {
	if h.WFTDeadlineCount == 0 {
		return 0
	}
	return h.WFTDeadlineMsSum / int64(h.WFTDeadlineCount)
}

// meanStartLatency is the average queue wait: how long a scheduled activity task waited for a worker.
func meanStartLatency(h HistoryCounts) int64 {
	if h.StartLatencyCount == 0 {
		return 0
	}
	return h.StartLatencyMsSum / int64(h.StartLatencyCount)
}

// meanS2SDeadline is the ENFORCED schedule-to-start deadline, averaged: the configured value is what an
// operator believes, this is what actually fires.
func meanS2SDeadline(h HistoryCounts) int64 {
	if h.S2SDeadlineCount == 0 {
		return 0
	}
	return h.S2SDeadlineMsSum / int64(h.S2SDeadlineCount)
}

func meanLateness(h HistoryCounts) int64 {
	if h.TimerLatenessSamples == 0 {
		return 0
	}
	return h.TimerLatenessMsSum / int64(h.TimerLatenessSamples)
}

// overlapCheck is the at-least-once guarantee made concrete: two executions of the same activity that were LIVE at the same instant.
func (s *System) overlapCheck() runner.Verdict {
	if s.behaviour.Name == workloadBystander {
		return runner.Verdict{Name: "no_overlapping_executions", State: runner.Na,
			Detail: "overlapping attempts are the mechanism under test; bystander_loss reads the cohort outcome"}
	}
	best, id, spans := ledger.maxOverlap()
	v := runner.Verdict{
		Name:   "no_overlapping_executions",
		State:  runner.Pass,
		Detail: fmt.Sprintf("%d executions of the same activity never overlapped (max concurrent: %d)", countSpans(spans), best),
	}
	switch {
	case len(spans) < 2:
		v.State, v.Detail = runner.Na, "fewer than two activity executions were recorded: this world cannot testify"
	case best > 1:
		v.State = runner.Fail
		v.Detail = fmt.Sprintf("%d executions of workflow %s were LIVE at once (attempts %s): a duplicate that ran beside the original, not a retry",
			best, id, attemptList(spans))
	}
	return v
}

// countSpans is how many executions the ledger recorded for the workflow with the widest spread.
func countSpans(spans []Span) int { return len(spans) }

// attemptList names the attempts of the spans, in order, so a failure says which two ran together.
func attemptList(spans []Span) string {
	out := make([]string, 0, len(spans))
	for _, sp := range spans {
		out = append(out, fmt.Sprintf("#%d@%d-%d", sp.Attempt, sp.StartMs, sp.EndMs))
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// reportsOpMs says whether the world's behaviour returns an activity duration, which is what op_within_declared
// judges. A behaviour that returns something else must recuse rather than have a count compared to a duration.
func (s *System) reportsOpMs() bool { return s.behaviour.ReportsOpMs }

// duplicated returns the workflow IDs charged more than once, sorted, so the detail names
// the evidence rather than only counting it.
func duplicated(charges map[string]int) []string {
	var out []string
	for id, n := range charges {
		if n > 1 {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// Summary is what this bench writes into the run's record.
func (s *System) bystanderEvidence() map[string]any {
	if s.cfg.Workload != workloadBystander {
		return nil
	}
	hb := s.cfg.BystanderHeartbeats
	if hb < 0 {
		hb = 0
	}
	counts := map[string]int{
		"heartbeat_completed": 0, "heartbeat_failed": 0, "heartbeat_unfinished": 0, "heartbeat_unobserved": 0,
		"simple_completed": 0, "simple_failed": 0, "simple_unfinished": 0, "simple_unobserved": 0,
	}
	for id, o := range s.outcomes {
		n, ok := arrivalIndex(id)
		if !ok {
			continue
		}
		kind := "simple"
		if n < hb {
			kind = "heartbeat"
		}
		state := "completed"
		switch o.class {
		case "":
		case "workflow":
			state = "failed"
		case "cancelled":
			state = "unfinished"
		default:
			state = "unobserved"
		}
		counts[kind+"_"+state]++
	}
	return map[string]any{
		"heartbeat_count": hb,
		"counts":          counts,
		"arrivals":        len(s.outcomes),
	}
}

func arrivalIndex(id string) (int, bool) {
	if !strings.HasPrefix(id, "tn-") {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(id, "tn-"))
	return n, err == nil
}

// bystanderCheck is the verdict the mixed arm exists for: the heartbeating cohort recovers, and
// the simple cohort loses work that no fault of its own touched.
func (s *System) bystanderCheck() runner.Verdict {
	v := runner.Verdict{Name: "bystander_loss", State: runner.Na,
		Detail: "not the bystander workload: this world cannot testify"}
	if s.cfg.Workload != workloadBystander {
		return v
	}
	ev := s.bystanderEvidence()
	if ev == nil || ev["arrivals"].(int) == 0 {
		v.Detail = "no workflow produced an outcome: this world cannot testify"
		return v
	}
	counts := ev["counts"].(map[string]int)
	hb := ev["heartbeat_count"].(int)
	v.Detail = fmt.Sprintf("heartbeat: %d completed, %d failed, %d unfinished, %d unobserved; simple: %d completed, %d failed, %d unfinished, %d unobserved",
		counts["heartbeat_completed"], counts["heartbeat_failed"], counts["heartbeat_unfinished"], counts["heartbeat_unobserved"],
		counts["simple_completed"], counts["simple_failed"], counts["simple_unfinished"], counts["simple_unobserved"])
	armed := s.cfg.HeartbeatBlackoutMs > 0
	switch {
	case hb <= 0:
		v.Detail = "bystander_hb=0: no heartbeating cohort"
	case counts["heartbeat_completed"] < hb:
		v.State = runner.Fail
		v.Detail += "; a heartbeating workflow did not recover, so the arm did not establish its premise"
	case armed && counts["simple_failed"] == 0:
		v.State = runner.Fail
		v.Detail += "; no simple workflow was lost, so the bystander effect did not appear"
	case !armed && counts["simple_failed"] > 0:
		v.State = runner.Fail
		v.Detail += "; the control lost simple work, so the effect is not attributable to the blackout"
	default:
		v.State = runner.Pass
		if armed {
			v.Detail += fmt.Sprintf("; %d simple workflow(s) lost while the heartbeating cohort recovered", counts["simple_failed"])
		} else {
			v.Detail += "; control: the heartbeating cohort and all simple workflows completed"
		}
	}
	return v
}

func (s *System) Summary() map[string]any {
	if s.res == nil {
		return map[string]any{}
	}
	regime := runner.SummarizeRegime(s.Samples(), s.window, runner.DefaultRegimeTolerance())
	charges, executions := ledger.snapshot()
	out := map[string]any{
		"workload":             s.behaviour.Name,
		"started":              s.res.Started,
		"completed":            s.res.Completed,
		"failed":               s.res.Failed,
		"unobserved":           s.res.Unobserved,
		"unfinished":           s.res.Unfinished,
		"drain_exhausted":      s.drainExhausted,
		"rejected":             s.res.Rejected,
		"unsure_starts":        s.res.UnsureStarts,
		"indeterminate_starts": s.res.IndeterminateStarts,
		"unread_starts":        s.res.UnreadStarts,
		"gap_observed":         len(s.subGap) > 0,
		"max_op_ms":            s.res.MaxOpMs,
		"declared_ms":          s.cfg.ActivityMs,
		"samples":              s.res.Samples,
		"backlog_seen":         s.backlogSeen,
		"backlog_peak":         s.backlogPeak,
		"backlog_at_end":       s.backlogLast,
		"server_read":          s.res.ServerRead,
		"mismatch":             s.res.Mismatch,
		"status_at_end":        s.res.StatusAtEnd,
		"open_at_end":          s.res.OpenAtEnd,
		"open_tasks":           openTasksOf(s.res),
		"open_traces":          s.res.OpenTraces,
		"client_errors":        s.res.ClientErrors,
		"charges":              charges,
		"executions":           executions,
		"duplicates":           duplicated(charges),
		"max_overlap":          maxOverlapField(),
		"server_counters":      s.serverCounters(),
		"service":              s.serviceCounts(),
		"metric_series":        s.metricSeries(),
		"recovery_tail":        s.recoveryTail(),
		"history":              historyEvidence(s.history),
		"burst":                s.burstEvidence(),
		"work":                 s.workEvidence(),
		"schedule":             s.schedule,
		"slowest_executions":   s.slowestSorted(),
		"store":                storeEvidence(s.store),
		"store_mid":            storeEvidence(s.storeMid),
		"store_at_stop":        storeEvidence(s.storeAtStop),
		"store_settled":        settledEvidence(s),
		"restarts":             restartEvidence(s.cfg.Restarts, s.restarts, s.stopAt, s.runStart),
		"server_restart":       serverRestartEvidence(s),
		"pending_at_end":       pendingAtEnd(s),
		"retry_generations":    s.res.RetryGenerations,
		"regime":               regime.Detail(),
		"drain_samples":        len(s.drainTail()),
		// The drain's own series, decimated: the window in which a mid-run treatment (a lifted limit) acts.
		"drain_series": s.drainSeries(240),
		// The arrival process, so a cell can never be read as one process when it offered another: the
		// mode, the realised count and rate, and the drawn gaps (hash and series).
		"arrivals": s.arrivalEvidence(),
	}
	// The arm's block is present only when the arm is armed, so a world that never asked for an
	// impatient caller keeps the record it had.
	if ev := s.callerEvidence(); ev != nil {
		out["caller"] = ev
	}
	if ev := s.bystanderEvidence(); ev != nil {
		out["bystander"] = ev
	}
	if ev := s.downstreamEvidence(); ev != nil {
		out["downstream"] = ev
	}
	return out
}

func (s *System) arrivalEvidence() map[string]any {
	mode := s.cfg.Arrivals
	if mode == "" {
		mode = ArrivalConst
	}
	count := len(s.arrivalAt)
	if count == 0 {
		return map[string]any{"mode": mode, "count": 0}
	}
	out := map[string]any{
		"mode":        mode,
		"count":       count,
		"window_ms":   s.stopAt.Sub(s.runStart).Milliseconds(),
		"gap_hash":    hashInt64s(s.arrivalGaps),
		"first_at_ms": s.arrivalAt[0],
		"last_at_ms":  s.arrivalAt[count-1],
		"gaps_ms":     capInt64s(s.arrivalGaps, 5000),
	}
	if ms := s.stopAt.Sub(s.runStart).Milliseconds(); ms > 0 {
		out["rate_per_s"] = float64(count) / (float64(ms) / 1000)
	}
	if n := len(s.arrivalGaps); n > 0 {
		var sum int64
		for _, g := range s.arrivalGaps {
			sum += g
		}
		out["mean_gap_ms"] = float64(sum) / float64(n)
	}
	if len(s.cfg.Restarts) > 0 {
		r := s.cfg.Restarts[0]
		in := 0
		for _, at := range s.arrivalAt {
			if at >= r.AtMs && at < r.AtMs+r.PauseMs {
				in++
			}
		}
		out["in_outage"] = in
		out["outage_from_ms"] = r.AtMs
		out["outage_to_ms"] = r.AtMs + r.PauseMs
	}
	return out
}

// hashInt64s is a stable content hash of a gap sequence: FNV-1a over little-endian words, so two records
// that draw the same arrivals share a hash and nothing else does.
func hashInt64s(v []int64) string {
	h := fnv.New64a()
	var b [8]byte
	for _, x := range v {
		u := uint64(x)
		for i := 0; i < 8; i++ {
			b[i] = byte(u >> (8 * i))
		}
		h.Write(b[:])
	}
	return fmt.Sprintf("%016x", h.Sum64())
}

// capInt64s truncates the series a record carries, so one long run cannot make the corpus quadratic:
// the hash is over the WHOLE sequence, so a truncated list is still verifiable at its length.
func capInt64s(v []int64, max int) []int64 {
	if len(v) <= max {
		return v
	}
	return v[:max]
}

// rootExecution strips the caller-retry generation suffix (-r<g>) so every retry of one arrival groups together.
func rootExecution(id string) string {
	for {
		k := strings.LastIndex(id, "-r")
		if k < 0 {
			return id
		}
		if _, err := strconv.Atoi(id[k+2:]); err != nil {
			return id
		}
		id = id[:k] // a retry of a retry is "tn-00042-r1-r2": strip until the root
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// workEvidence renders the retry-arm instruments: work amplification, the re-entry witness, and the deferred cohort's outcome BY A HORIZON (t_restore + 10·D).
func (s *System) workEvidence() map[string]any {
	tasks := s.history.ActivityTasks
	if len(tasks) == 0 {
		return nil
	}
	gen := map[int]int{}
	servedGen := map[int]int{}
	perExec := map[string]int{}
	served, reentries := 0, 0
	for _, t := range tasks {
		gen[t.Generation]++
		perExec[t.Execution]++
		if t.Generation > 0 {
			reentries++
		}
		if t.StartedMs > 0 {
			served++
			servedGen[t.Generation]++
		}
	}
	gens := make([]int, 0, len(gen))
	for g := range gen {
		gens = append(gens, g)
	}
	sort.Ints(gens)
	byGen := make([]map[string]any, 0, len(gens))
	for _, g := range gens {
		byGen = append(byGen, map[string]any{"generation": g, "scheduled": gen[g], "served": servedGen[g]})
	}
	echoFirst := int64(-1)
	buckets := map[int]map[int64]int{}
	for _, t := range tasks {
		if echoFirst < 0 || t.ScheduledMs < echoFirst {
			echoFirst = t.ScheduledMs
		}
	}
	for _, t := range tasks {
		if buckets[t.Generation] == nil {
			buckets[t.Generation] = map[int64]int{}
		}
		buckets[t.Generation][(t.ScheduledMs-echoFirst)/1000]++
	}
	echo := make([]map[string]any, 0, len(buckets))
	for _, g := range gens {
		sec := buckets[g]
		span := 0
		for b := range sec {
			if int(b)+1 > span {
				span = int(b) + 1
			}
		}
		per := make([]int, span)
		for b, n := range sec {
			per[b] = n
		}
		echo = append(echo, map[string]any{"generation": g, "per_second": per})
	}
	attempts := len(tasks)
	execs := len(perExec)
	amplification := 0.0
	if execs > 0 {
		amplification = float64(attempts) / float64(execs)
	}

	start, end, hasWindow := s.degradationWindowMs()
	attemptsEstimated := s.history.WorkflowAttemptSum
	if attemptsEstimated < attempts {
		attemptsEstimated = attempts
	}
	out := map[string]any{
		"attempts":           attempts,
		"attempts_estimated": attemptsEstimated,
		"workflow_retries":   s.history.WorkflowAttemptSum - execs,
		"partial_history":    s.history.WorkflowAttemptSum > execs,
		"executions":         execs,
		"served":             served,
		"never_applied":      attempts - served,
		"reentries":          reentries,
		"amplification":      amplification,
		"amplification_all":  float64(attemptsEstimated) / float64(maxInt(execs, 1)),
		"by_generation":      byGen,
		"echo_series":        echo,
		"horizon_rule":       "t_restore + 10*D",
	}
	if hasWindow {
		d := end - start
		horizon := end + 10*d
		type group struct {
			arrived int64
			served  int64 // earliest start, 0 = never
		}
		groups := map[string]*group{}
		for _, t := range tasks {
			root := rootExecution(t.Execution)
			g := groups[root]
			if g == nil {
				g = &group{arrived: t.ArrivedMs}
				groups[root] = g
			}
			if t.ArrivedMs < g.arrived {
				g.arrived = t.ArrivedMs
			}
			if t.StartedMs > 0 && (g.served == 0 || t.StartedMs < g.served) {
				g.served = t.StartedMs
			}
		}
		deferred, servedBy := 0, 0
		for _, g := range groups {
			if g.arrived < start || g.arrived >= end {
				continue
			}
			deferred++
			if g.served > 0 && g.served <= horizon {
				servedBy++
			}
		}
		ratio := 0.0
		if deferred > 0 {
			ratio = float64(servedBy) / float64(deferred)
		}
		out["cohort"] = map[string]any{
			"deferred": deferred, "served_by_horizon": servedBy,
			"never_applied_by_horizon": deferred - servedBy, "completion_ratio": ratio,
			"arrivals": len(groups),
		}
		// amplification is work per ORIGINAL arrival: retries add tasks, they do not add arrivals.
		if len(groups) > 0 {
			out["amplification"] = float64(attempts) / float64(len(groups))
		}
		// goodput tail: closes in [horizon-10s, horizon]
		from := horizon - 10_000
		closed := 0
		for _, c := range s.history.Closes {
			if c >= from && c <= horizon {
				closed++
			}
		}
		// kept as a rate for context, not as the persistence test (see below)
		ratePerSec := float64(closed) / 10.0
		// A horizon the run never reached cannot say whether the system was still degraded: a censored cell is
		// reported as censored, not as "persisting".
		last := int64(0)
		for _, t := range tasks {
			if t.StartedMs > last {
				last = t.StartedMs
			}
			if t.TimedOutMs > last {
				last = t.TimedOutMs
			}
		}
		for _, c := range s.history.Closes {
			if c > last {
				last = c
			}
		}
		if s.runEndMs > last {
			last = s.runEndMs
		}
		reached := last >= horizon
		// A caller-retry generation that hit its own ceiling while work was still in flight is the R3 analogue of
		// a drain that hit its ceiling: the retries were still running when the arm's patience ran out.
		retryCeilingHit := false
		for _, g := range s.res.RetryGenerations {
			if g.Unobserved > 0 {
				retryCeilingHit = true
			}
		}
		tail := map[string]any{
			"from_ms": from, "to_ms": horizon, "closes": closed, "rate_per_s": ratePerSec,
			"reached_horizon": reached, "last_activity_or_close_ms": last,
			"drain_exhausted": s.drainExhausted,
		}
		switch {
		case retryCeilingHit && reached:
			tail["persisting"] = true
			tail["persisted_by"] = "retry generation hit its ceiling with work in flight"
		case s.drainExhausted && reached:
			tail["persisting"] = true
			tail["persisted_by"] = "drain hit its ceiling with work in flight"
		case s.drainExhausted:
			tail["persisting"] = nil
			tail["censored"] = true // the drain gave up before the horizon: cannot say either way
		default:
			tail["persisting"] = false // the run went idle: the deferred work was served
		}
		out["goodput_tail"] = tail
		// T_rec of the cohort: the instant its last member was SERVED, minus t_restore.
		lastServed := int64(0)
		for _, g := range groups {
			if g.arrived >= start && g.arrived < end && g.served > lastServed {
				lastServed = g.served
			}
		}
		rec := map[string]any{"t_restore_ms": end, "last_cohort_start_ms": lastServed}
		if lastServed > 0 {
			rec["T_rec_ms"] = lastServed - end
			rec["T_rec_over_D"] = float64(lastServed-end) / float64(d)
		}
		out["recovery"] = rec
	}
	return out
}

func (s *System) burstEvidence() map[string]any {
	tasks := s.history.ActivityTasks
	if len(tasks) == 0 {
		return nil
	}
	const bucketMs = 100
	const buckets = 60 // 6 s of release window, plus an overflow bucket
	profile := make([]int, buckets+1)
	deferred, fresh, beforeRecovery, censored := 0, 0, 0, 0

	startMs, endMs, hasOutage := s.degradationWindowMs()
	_ = startMs
	for _, t := range tasks {
		if t.Deferred {
			deferred++
		} else {
			fresh++
		}
		if t.StartedMs == 0 && t.TimedOutMs == 0 {
			censored++ // still queued when the run ended: open interval, counted as queued to the last event
		}
		if !hasOutage || !t.Deferred {
			continue
		}
		if t.ScheduledMs < endMs {
			beforeRecovery++ // would mean the cohort is misclassified, or that a worker was still polling
			continue
		}
		b := int((t.ScheduledMs - endMs) / bucketMs)
		if b < 0 {
			b = 0
		}
		if b > buckets {
			b = buckets
		}
		profile[b]++
	}

	quantile := func(q float64) int64 {
		total := 0
		for _, v := range profile {
			total += v
		}
		if total == 0 {
			return 0
		}
		want := int(q * float64(total))
		seen := 0
		for i, v := range profile {
			seen += v
			if seen > want {
				return int64(i * bucketMs)
			}
		}
		return int64(buckets * bucketMs)
	}

	peak, peakAt, peakDeferred := queuePeak(tasks)

	out := map[string]any{
		"n":                                 len(tasks),
		"deferred":                          deferred,
		"fresh":                             fresh,
		"censored":                          censored,
		"release_profile_ms":                profile,
		"release_p50_ms":                    quantile(0.50),
		"release_p90_ms":                    quantile(0.90),
		"release_scheduled_before_recovery": beforeRecovery,
		"queue_peak":                        peak,
		"queue_peak_at_ms":                  peakAt,
		"queue_peak_deferred":               peakDeferred,
	}
	if hasOutage {
		out["degradation_start_ms"] = startMs
		out["degradation_end_ms"] = endMs
	}
	return out
}

func queuePeak(tasks []ActivityTaskTiming) (int, int64, int) {
	type event struct {
		at     int64
		delta  int
		cohort bool
	}
	last := int64(0)
	for _, t := range tasks {
		if t.StartedMs > last {
			last = t.StartedMs
		}
		if t.TimedOutMs > last {
			last = t.TimedOutMs
		}
	}
	events := make([]event, 0, 2*len(tasks))
	for _, t := range tasks {
		closeAt := t.StartedMs
		if t.TimedOutMs > 0 && (closeAt == 0 || t.TimedOutMs < closeAt) {
			closeAt = t.TimedOutMs
		}
		if closeAt == 0 {
			closeAt = last
		}
		events = append(events, event{at: t.ScheduledMs, delta: +1, cohort: t.Deferred})
		events = append(events, event{at: closeAt, delta: -1, cohort: t.Deferred})
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].at != events[j].at {
			return events[i].at < events[j].at
		}
		return events[i].delta < events[j].delta // -1 before +1
	})
	cur, curDeferred, peak, peakAt, peakDeferred := 0, 0, 0, int64(0), 0
	for _, e := range events {
		cur += e.delta
		if e.cohort {
			curDeferred += e.delta
		}
		if cur > peak {
			peak, peakAt = cur, e.at
		}
		if curDeferred > peakDeferred {
			peakDeferred = curDeferred
		}
	}
	return peak, peakAt, peakDeferred
}

func pendingAtEnd(s *System) float64 { return s.pendingLast }

// recoveryTail summarizes when the runs actually finished, in milliseconds from the start of the run.
func (s *System) recoveryTail() map[string]any {
	if len(s.closeMs) == 0 {
		return nil
	}
	stopMs := s.stopAt.Sub(s.runStart).Milliseconds()
	after := 0
	for _, ms := range s.closeMs {
		if ms > stopMs {
			after++
		}
	}
	return map[string]any{
		"n":                 len(s.closeMs),
		"p50":               percentile(s.closeMs, 50),
		"p90":               percentile(s.closeMs, 90),
		"p99":               percentile(s.closeMs, 99),
		"max":               s.closeMs[len(s.closeMs)-1],
		"after_stop":        after,
		"offering_ended_ms": stopMs,
	}
}

// settledEvidence renders the store read taken after the settle, when one was asked for.
func settledEvidence(s *System) map[string]any {
	if !s.settleUsed {
		return nil
	}
	ev := storeEvidence(s.storeSettled)
	ev["settle_ms"] = s.cfg.storeSettleMs()
	return ev
}

// serverRestartEvidence records what the server restart asked for and what the run saw.
func serverRestartEvidence(s *System) map[string]any {
	if s.cfg.ServerRestart == nil {
		return nil
	}
	return map[string]any{
		"planned_at_ms":     s.cfg.ServerRestart.AtMs,
		"planned_pause_ms":  s.cfg.ServerRestart.PauseMs,
		"died_at_ms":        s.serverRec.DiedAtMs,
		"back_at_ms":        s.serverRec.BackAtMs,
		"back":              s.serverRec.Done,
		"error":             s.serverRec.Err,
		"offering_ended_ms": s.stopAt.Sub(s.runStart).Milliseconds(),
	}
}

// storeEvidence renders what the durable store still held when the run ended.
func storeEvidence(sc StoreCounts) map[string]any {
	out := map[string]any{
		"matching_tasks":     sc.MatchingTasks,
		"matching_tasks_v2":  sc.MatchingTasksV2,
		"task_queues":        sc.TaskQueues,
		"task_queues_v2":     sc.TaskQueuesV2,
		"current_executions": sc.CurrentExecutions,
		"residual_rows":      sc.ResidualRows,
		"residual_below_ack": sc.BelowAck,
		"residual_above_ack": sc.AboveAck,
		"residual_expired":   sc.Expired,
		"residual_orphan":    sc.OrphanRows,
		"residual_live":      sc.LiveRows,
		"queues":             sc.Queues,
		"residual_sample":    sc.ResidualSample,
		"decoded":            sc.Decoded,
	}
	if sc.DecodeErr != "" {
		out["decode_error"] = sc.DecodeErr
	}
	if sc.Err != "" {
		out["error"] = sc.Err
	}
	return out
}

func historyEvidence(h HistoryCounts) map[string]any {
	if h.WorkflowTaskStarts == 0 && h.ActivityTaskStarts == 0 && h.Unread == 0 {
		return nil
	}
	return map[string]any{
		"workflow_task_starts":              h.WorkflowTaskStarts,
		"workflow_task_timeouts":            h.WorkflowTaskTimeouts,
		"activity_task_scheduled":           h.ActivityScheduled,
		"activity_task_failed":              h.ActivityFailed,
		"opfail_calls":                      FailOnceCalls.Load(),
		"opfail_errors":                     FailOnceFails.Load(),
		"activity_s2s_timeouts":             h.ActivityS2STimeouts,
		"s2s_timeouts_after_offering":       h.S2STimeoutsAfterOffering,
		"activity_never_started":            h.ActivityNeverStarted,
		"workflow_duration_ms_min":          h.WorkflowDurationMsMin,
		"workflow_duration_ms_max":          h.WorkflowDurationMsMax,
		"workflow_duration_ms_mean":         meanWorkflowDuration(h),
		"wft_timeouts_never_started":        h.WFTNeverStarted,
		"wft_deadline_ms_min":               h.WFTDeadlineMsMin,
		"wft_deadline_ms_max":               h.WFTDeadlineMsMax,
		"wft_deadline_ms_mean":              meanWFTDeadline(h),
		"activity_starts_parked_over_5s":    h.ActivityStartsParked,
		"activity_starts_parked_over_3s":    h.ActivityStartsParked3s,
		"wft_wait_ms_min":                   h.WFTWaitMsMin,
		"wft_wait_ms_max":                   h.WFTWaitMsMax,
		"wft_wait_ms_mean":                  meanWFTWait(h),
		"activity_start_latency_hist":       h.StartLatencyHist,
		"activity_start_latency_p50":        histQuantile(h.StartLatencyHist, 50),
		"activity_start_latency_p90":        histQuantile(h.StartLatencyHist, 90),
		"activity_start_latency_p99":        histQuantile(h.StartLatencyHist, 99),
		"activity_starts_parked_over_500ms": h.ActivityStartsParked500,
		"activity_start_latency_ms_min":     h.StartLatencyMsMin,
		"activity_start_latency_ms_max":     h.StartLatencyMsMax,
		"activity_start_latency_ms_mean":    meanStartLatency(h),
		"s2s_deadline_ms_min":               h.S2SDeadlineMsMin,
		"s2s_deadline_ms_max":               h.S2SDeadlineMsMax,
		"s2s_deadline_ms_mean":              meanS2SDeadline(h),
		"timer_lateness_ms_max":             h.TimerLatenessMsMax,
		"timer_lateness_ms_mean":            meanLateness(h),
		"activity_task_starts":              h.ActivityTaskStarts,
		"activity_task_timeouts":            h.ActivityTaskTimeouts,
		"max_workflow_task_attempt":         h.MaxWorkflowTaskAttempt,
		"max_workflow_task_timeout_ms":      h.MaxWorkflowTaskTimeoutMs,
		"unread":                            h.Unread,
	}
}

// percentile reads the p-th percentile of a sorted slice.
func percentile(sorted []int64, p int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	i := (p*len(sorted) + 99) / 100 // nearest rank, rounded up
	if i > 0 {
		i--
	}
	return sorted[i]
}

// restartEvidence records what the world asked for and what the run saw, so a run that never got its
// worker back says so instead of leaving a reader to infer it from a failure count.
func restartEvidence(cfg []Restart, recs []RestartRecord, stopAt, runStart time.Time) map[string]any {
	if len(cfg) == 0 {
		return nil
	}
	episodes := make([]map[string]any, 0, len(cfg))
	for i, r := range cfg {
		ep := map[string]any{"planned_at_ms": r.AtMs, "planned_pause_ms": r.PauseMs}
		if i < len(recs) {
			ep["died_at_ms"] = recs[i].DiedAtMs
			ep["back_at_ms"] = recs[i].BackAtMs
			ep["back"] = recs[i].Done
			ep["attempts"] = recs[i].Attempts
			if recs[i].Err != "" {
				ep["error"] = recs[i].Err
			}
		}
		episodes = append(episodes, ep)
	}
	return map[string]any{
		"episodes":          episodes,
		"planned":           len(cfg),
		"observed":          len(recs),
		"offering_ended_ms": stopAt.Sub(runStart).Milliseconds(),
	}
}

// openTasksOf renders what the server is waiting for on the open executions.
func openTasksOf(res *Result) map[string]any {
	if res.OpenAtEnd == 0 {
		return nil
	}
	return map[string]any{
		"dispatched_unanswered": res.OpenTaskStarted,
		"scheduled":             res.OpenTaskScheduled,
		"none":                  res.OpenNoTask,
		"oldest_dispatched_ms":  res.OpenTaskStartedOldestMs,
		"activity_started":      res.OpenActivityStarted,
		"activity_scheduled":    res.OpenActivityScheduled,
		"activity_oldest_ms":    res.OpenActivityOldestMs,
	}
}

// metricSeries reports, for the few metrics the bench's state series is built from, how many recordings the capture holds and what the LAST one says.
func (s *System) metricSeries() map[string]any {
	if s.captured == nil {
		return nil
	}
	snap := s.captured.Snapshot()
	if os.Getenv("TEMPORAL_DUMP_METRICS") != "" && !s.metricsDumped {
		s.metricsDumped = true
		names := make([]string, 0, len(snap))
		for name, recs := range snap {
			if len(recs) > 0 {
				// series = distinct tag SETS seen (a partition, a priority, a service), which is how much of the
				// node is emitting; recordings = how often. Both are what tell "idle node" from "busy node".
				series := map[string]struct{}{}
				var nonZero int
				for _, r := range recs {
					key := fmt.Sprint(r.Tags)
					series[key] = struct{}{}
					if metricFloat(r.Value) != 0 {
						nonZero++
					}
				}
				names = append(names, fmt.Sprintf("%s(%T) series=%d recordings=%d nonzero=%d",
					name, recs[len(recs)-1].Value, len(series), len(recs), nonZero))
			}
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Printf("METRIC %s\n", n)
		}
		for name, recs := range snap {
			if strings.Contains(name, "persistence_latency") && len(recs) > 0 {
				fmt.Printf("METRICVAL %s n=%d last=%v tags=%v\n", name, len(recs), recs[len(recs)-1].Value, recs[len(recs)-1].Tags)
			}
		}
	}
	out := make(map[string]any, 4)
	for _, name := range []string{"approximate_backlog_count", "pending_tasks", "task_count", "poll_success",
		// The persistence path (Q4). Requests and errors are meaningful; `persistence_latency` is recorded and
		// reads 0s in the bubble on purpose -- see the series note in state.go.
		"persistence_requests", "persistence_errors", "persistence_latency"} {
		recs := snap[name]
		if len(recs) == 0 {
			out[name] = "absent"
			continue
		}
		last := recs[len(recs)-1]
		out[name] = map[string]any{"recordings": len(recs), "last": metricFloat(last.Value), "tags": last.Tags}
	}
	return out
}

// serviceCounts is the frontend's own account of which operations it ATTEMPTED and which it refused for want of a namespace rate-limit token, per operation name.
func (s *System) serviceCounts() map[string]map[string]int64 {
	if s.captured == nil {
		return nil
	}
	snap := s.captured.Snapshot()
	out := map[string]map[string]int64{}
	for _, pair := range []struct{ metric, field string }{
		{"service_requests", "attempted"},
		{"service_errors_resource_exhausted", "refused"},
	} {
		for _, rec := range snap[pair.metric] {
			op := rec.Tags["operation"]
			if op == "" {
				op = "unknown"
			}
			if name := rec.Tags["service_name"]; name != "" {
				op = name + "/" + op
			}
			row := out[op]
			if row == nil {
				row = map[string]int64{}
				out[op] = row
			}
			// Every recording is one increment of a counter, so the sum per series is the count.
			row[pair.field] += int64(metricFloat(rec.Value))
		}
	}
	return out
}

var mechanismCounters = []string{
	"poll_success",
	"poll_success_sync",
	"poll_timeouts",
	"task_count",
	"activity_task_timeout",
	"activity_task_fail",
	"failed_workflow_tasks",
	"workflow_task_heartbeat_timeout_count",
}

// serverCounters sums each named counter across the whole run.
func (s *System) serverCounters() map[string]int64 {
	out := make(map[string]int64, len(mechanismCounters))
	if s.captured == nil {
		return out
	}
	snap := s.captured.Snapshot()
	for _, name := range mechanismCounters {
		if _, ok := snap[name]; !ok {
			continue
		}
		out[name] = int64(sumRecordings(snap, name))
	}
	return out
}
