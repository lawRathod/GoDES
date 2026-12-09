package temporal

import (
	"sync"
	"sync/atomic"
)

// Ledger is what the workloads did, as opposed to what the server reported.
type Ledger struct {
	token      string
	mu         sync.Mutex
	charges    map[string]int
	executions map[string]int
	spans      map[string][]Span
}

// Span is one activity execution: its attempt and the interval it occupied, in run-relative milliseconds.
type Span struct {
	Attempt int
	StartMs int64
	EndMs   int64
}

// ledger is the run's ledger.
var ledger = newLedger("")

func newLedger(token string) *Ledger {
	return &Ledger{token: token, charges: map[string]int{}, executions: map[string]int{}, spans: map[string][]Span{}}
}

// resetLedger starts a new run's ledger. Call it before anything can execute.
func resetLedger(token string) { ledger = newLedger(token) }

// charge records one application of the non-idempotent side effect, if the write belongs to
// the current run.
func (l *Ledger) charge(token, workflowID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if token != l.token {
		return
	}
	l.charges[workflowID]++
}

// execution records one activity execution, if the write belongs to the current run.
func (l *Ledger) execution(token, workflowID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if token != l.token {
		return
	}
	l.executions[workflowID]++
}

// span records one activity execution's interval, if the write belongs to the current run.
func (l *Ledger) span(token, workflowID string, attempt int, startMs, endMs int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if token != l.token {
		return
	}
	l.spans[workflowID] = append(l.spans[workflowID], Span{Attempt: attempt, StartMs: startMs, EndMs: endMs})
}

// maxOverlap reports the largest number of activity executions of ONE workflow that were live at the same instant, and which workflow it was.
func (l *Ledger) maxOverlap() (int, string, []Span) {
	l.mu.Lock()
	defer l.mu.Unlock()
	best, bestID := 0, ""
	var bestSpans []Span
	for id, spans := range l.spans {
		for i := range spans {
			live := 0
			for j := range spans {
				if spans[j].StartMs < spans[i].EndMs && spans[i].StartMs < spans[j].EndMs {
					live++
				}
			}
			if live > best {
				best, bestID, bestSpans = live, id, spans
			}
		}
	}
	return best, bestID, bestSpans
}

// FailOnceCalls counts every execution of FailOnceActivity in this process, and FailOnceFails every one that returned an error.
var (
	FailOnceCalls atomic.Int64
	FailOnceFails atomic.Int64
)

// snapshot copies the ledger's counts. A copy, so a check cannot hold the lock while it
// decides.
func (l *Ledger) snapshot() (charges, executions map[string]int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	charges = make(map[string]int, len(l.charges))
	for k, v := range l.charges {
		charges[k] = v
	}
	executions = make(map[string]int, len(l.executions))
	for k, v := range l.executions {
		executions[k] = v
	}
	return charges, executions
}
