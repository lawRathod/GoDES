package temporal

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdkclient "go.temporal.io/sdk/client"
)

// defaultCallerGenerations is arm R5's total-executions-per-arrival bound when the world does not
// set one. Four is the arm's declared default, not a property of Temporal.
const defaultCallerGenerations = 4

// callerGenerations is the effective executions-per-arrival bound: the world's value, or the arm's
// default when it set none. Zero means the arm is off and no caller runs.
func (c Config) callerGenerations() int {
	if c.CallerTimeoutMs <= 0 {
		return 0
	}
	if c.CallerUncapped {
		return int(^uint(0) >> 1)
	}
	if c.CallerMaxGenerations > 0 {
		return c.CallerMaxGenerations
	}
	return defaultCallerGenerations
}

// callerExecutionID names one generation's execution for the arrival whose first execution is base.
func callerExecutionID(base string, generation int, reuseID bool) string {
	if generation <= 1 || reuseID {
		return base
	}
	return fmt.Sprintf("%s-a%d", base, generation)
}

// callerDecision is what the impatient caller does after one wait.
type callerDecision uint8

const (
	// callerObserved: the execution finished inside the caller's patience; record its outcome once.
	callerObserved callerDecision = iota
	// callerResubmit: the patience expired and another generation is allowed.
	callerResubmit
	// callerGiveUp: the patience expired and the chain ends here (the generation bound or the kill
	// switch), leaving the still-running execution to its background collector.
	callerGiveUp
)

// callerAfterWait is the impatient caller's whole decision rule, kept pure so the arm's four behaviours are testable without a server.
func callerAfterWait(completed bool, generation, maxGenerations int, atMs, killSwitchAtMs int64) callerDecision {
	switch {
	case completed:
		return callerObserved
	case generation >= maxGenerations:
		return callerGiveUp
	case killSwitchAtMs > 0 && atMs >= killSwitchAtMs:
		return callerGiveUp
	default:
		return callerResubmit
	}
}

// callerExec is one execution an impatient caller started: its workflow id and when it started in
// run-relative milliseconds.
type callerExec struct {
	ID      string
	StartMs int64
}

// callerRecord is arm R5's evidence block.
type callerRecord struct {
	TimeoutMs             int64   `json:"timeout_ms"`
	MaxGenerations        int     `json:"max_generations"`
	Uncapped              bool    `json:"uncapped,omitempty"`
	IDReuse               bool    `json:"id_reuse"`
	KillSwitchAtMs        int64   `json:"kill_switch_at_ms,omitempty"`
	ExecutionsStarted     int     `json:"executions_started"`
	ExecutionsDeleted     int     `json:"executions_deleted"`
	ChargesKnown          bool    `json:"charges_known"`
	K                     float64 `json:"k,omitempty"`
	DeletionsAfterRestore int     `json:"deletions_after_restore"`
	RestoreAtMs           int64   `json:"restore_at_ms,omitempty"`
	DeletionsPerS         float64 `json:"deletions_per_s,omitempty"`
	Resubmissions         int     `json:"resubmissions"`
	Rejected              int     `json:"rejected"`
	KillSwitchFired       bool    `json:"kill_switch_fired,omitempty"`
	ByGeneration          []int   `json:"by_generation"`
}

// callerEvidence renders the arm's record block, or nil when the arm is off. It is read after the
// drain, so a resubmitted execution that kept running has already been collected by then.
func (s *System) callerEvidence() any {
	if s.cfg.CallerTimeoutMs <= 0 {
		return nil
	}
	s.callerMu.Lock()
	started := s.callerStarted
	resubmissions := s.callerResubmissions
	rejected := s.callerRejected
	killed := s.callerKilled
	byGen := append([]int(nil), s.callerByGen...)
	execs := append([]callerExec(nil), s.callerExecs...)
	s.callerMu.Unlock()

	maxGen := s.cfg.callerGenerations()
	if s.cfg.CallerUncapped {
		maxGen = 0
	}
	rec := callerRecord{
		TimeoutMs:         s.cfg.CallerTimeoutMs,
		MaxGenerations:    maxGen,
		Uncapped:          s.cfg.CallerUncapped,
		IDReuse:           s.cfg.CallerIDReuse,
		KillSwitchAtMs:    s.cfg.KillSwitchAtMs,
		ExecutionsStarted: started,
		Resubmissions:     resubmissions,
		Rejected:          rejected,
		KillSwitchFired:   killed > 0,
		ByGeneration:      byGen,
	}
	if !callerChargesWork(s.behaviour.Name) {
		return rec
	}
	rec.ChargesKnown = true
	charges, _ := ledger.snapshot()
	restore := s.callerRestoreMs()
	rec.RestoreAtMs = restore
	for _, e := range execs {
		if charges[e.ID] == 0 {
			rec.ExecutionsDeleted++
			if e.StartMs >= restore {
				rec.DeletionsAfterRestore++
			}
		}
	}
	if rec.ExecutionsDeleted > 0 {
		rec.K = float64(started) / float64(rec.ExecutionsDeleted)
	}
	if window := s.runEndMs - restore; window > 0 {
		rec.DeletionsPerS = float64(rec.DeletionsAfterRestore) / (float64(window) / 1000)
	}
	return rec
}

// callerChargesWork reports whether a behaviour records a ledger charge per execution, which is the only witness of "the activity never applied".
func callerChargesWork(name string) bool {
	return name == "charge" || name == "heartbeat"
}

func (s *System) callerRestoreMs() int64 {
	var end int64
	for _, w := range s.cfg.CapacityWindows {
		if at := w.AtMs + w.DurMs; at > end {
			end = at
		}
	}
	return end
}

func (s *System) impatientCaller(ctx context.Context, arrival int, first sdkclient.WorkflowRun) {
	timeout := time.Duration(s.cfg.CallerTimeoutMs) * time.Millisecond
	maxGen := s.cfg.callerGenerations()
	base := first.GetID()
	run := first
	for gen := 1; ; gen++ {
		out, timedOut := s.awaitRun(ctx, run, timeout)
		now := time.Since(s.runStart).Milliseconds()
		switch callerAfterWait(!timedOut, gen, maxGen, now, s.cfg.KillSwitchAtMs) {
		case callerObserved:
			s.done <- out
			return
		case callerGiveUp:
			if timedOut {
				// The execution is still running after the caller stopped waiting. Collect it in the
				// background so its eventual fate still reaches the record.
				go s.collect(ctx, run)
				if kill := s.cfg.KillSwitchAtMs; kill > 0 && now >= kill && gen < maxGen {
					s.noteCallerKilled()
				}
			}
			return
		case callerResubmit:
			// The execution is still going, and the caller has stopped waiting for it. It is collected
			// in the background; the chain then starts the same logical work again.
			go s.collect(ctx, run)
			if ctx.Err() != nil {
				return // the run ended: never start work the bench would not collect
			}
			id := callerExecutionID(base, gen+1, s.cfg.CallerIDReuse)
			args := s.behaviour.Args(s.cfg, RunInfo{Seed: s.seed, Token: s.token}, arrival)
			s.noteCallerPending()
			startCtx, cancel := context.WithTimeout(ctx, startTimeoutMs*time.Millisecond)
			next, err := s.offerAs(startCtx, id, s.behaviour.Workflow, args)
			cancel()
			if err != nil {
				// A refused start ends the chain: for an id-reuse world this refusal is the evidence.
				s.noteCallerRejected()
				return
			}
			s.noteResubmitted(next, gen+1)
			run = next
		}
	}
}

// awaitRun waits for one execution's result with the caller's patience.
func (s *System) awaitRun(ctx context.Context, run sdkclient.WorkflowRun, timeout time.Duration) (runOutcome, bool) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var measured int64
	err := run.Get(waitCtx, &measured)
	if err != nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return runOutcome{id: run.GetID()}, true
	}
	out := runOutcome{id: run.GetID(), measured: measured}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		out.class = classCancelled
	default:
		out.class = classifyClientErr(err)
	}
	out.closedAtMs = time.Since(s.runStart).Milliseconds()
	return out, false
}

// addRun records one started execution for the drain and for reconcile.
func (s *System) addRun(run sdkclient.WorkflowRun) {
	s.callerMu.Lock()
	s.runs = append(s.runs, run)
	s.callerMu.Unlock()
}

// noteCallerStart records the arrival's own execution in the arm's counters.
func (s *System) noteCallerStart(run sdkclient.WorkflowRun, generation int) {
	s.callerMu.Lock()
	s.noteCallerStartLocked(run, generation)
	s.callerMu.Unlock()
}

// noteResubmitted records a successfully started resubmission and clears its pending-start marker in
// the same critical section, so inFlight can never under-count the work between the two.
func (s *System) noteResubmitted(run sdkclient.WorkflowRun, generation int) {
	s.callerMu.Lock()
	s.runs = append(s.runs, run)
	s.callerPending--
	s.noteCallerStartLocked(run, generation)
	s.callerMu.Unlock()
}

func (s *System) noteCallerStartLocked(run sdkclient.WorkflowRun, generation int) {
	for len(s.callerByGen) < generation {
		s.callerByGen = append(s.callerByGen, 0)
	}
	s.callerByGen[generation-1]++
	s.callerStarted++
	if generation > 1 {
		s.callerResubmissions++
	}
	s.callerExecs = append(s.callerExecs, callerExec{
		ID: run.GetID(), StartMs: time.Since(s.runStart).Milliseconds(),
	})
}

// noteCallerPending marks a resubmission start in progress, so the drain waits for it even when the
// timed-out execution's collector has already been folded.
func (s *System) noteCallerPending() {
	s.callerMu.Lock()
	s.callerPending++
	s.callerMu.Unlock()
}

// noteCallerRejected counts a start the bench could not complete and clears its pending marker.
func (s *System) noteCallerRejected() {
	s.callerMu.Lock()
	s.callerPending--
	s.callerRejected++
	s.callerMu.Unlock()
}

// noteCallerKilled counts a chain the kill switch stopped.
func (s *System) noteCallerKilled() {
	s.callerMu.Lock()
	s.callerKilled++
	s.callerMu.Unlock()
}

// runCount is the number of executions the bench has started, arrival and resubmission alike.
func (s *System) runCount() int {
	s.callerMu.Lock()
	n := len(s.runs)
	s.callerMu.Unlock()
	return n
}

// noteSuccess records one workflow that completed successfully, for the goodput series.
func (s *System) noteSuccess() {
	s.callerMu.Lock()
	s.successes++
	s.callerMu.Unlock()
}

// progress reads the two counters the offered and goodput buckets are differenced from in one
// critical section, so a start or completion cannot fall between them.
func (s *System) progress() (started, successes int) {
	s.callerMu.Lock()
	started, successes = len(s.runs), s.successes
	s.callerMu.Unlock()
	return started, successes
}

// runsSnapshot copies the started executions, so a reader can iterate without holding the lock.
func (s *System) runsSnapshot() []sdkclient.WorkflowRun {
	s.callerMu.Lock()
	out := append([]sdkclient.WorkflowRun(nil), s.runs...)
	s.callerMu.Unlock()
	return out
}
