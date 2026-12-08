package workerpool

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// retryBackoffMs is the pause before a failed job is attempted again.
const retryBackoffMs = 1

// System is one worker pool: a bounded queue, Workers consumers, and the record the checks read.
type System struct {
	cfg   Config
	start time.Time
	jobs  chan int
	wg    sync.WaitGroup

	mu       sync.Mutex
	offered  []int
	attempts map[int]int
	ok       map[int]int
	failed   map[int]struct{}
	depth    int
	active   int
	peak     int
	closed   bool
	samples  []runner.Sample
}

// Build is the ONE way this pool comes up: start the workers, then return the live system.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()
	switch {
	case cfg.Workers < 1 || cfg.Jobs < 1 || cfg.QueueCap < 1:
		return nil, fmt.Errorf("workerpool: workers, jobs and queue must all be positive: %s", cfg)
	case cfg.ServiceMs < 0 || cfg.FailEvery < 1 || cfg.Retries < 0:
		return nil, fmt.Errorf("workerpool: service_ms and retries must be >= 0 and fail_every >= 1: %s", cfg)
	}
	s := &System{
		cfg:      cfg,
		start:    time.Now(),
		jobs:     make(chan int, cfg.QueueCap),
		attempts: map[int]int{},
		ok:       map[int]int{},
		failed:   map[int]struct{}{},
	}
	for i := 0; i < cfg.Workers; i++ {
		s.wg.Add(1)
		go s.worker()
	}
	return s, nil
}

// Offer is the ONE way this system is asked to do something: put a job on the queue. It blocks
// while the queue is full, which is what makes the pool bounded.
func (s *System) Offer(id int) {
	s.mu.Lock()
	s.offered = append(s.offered, id)
	s.depth++
	if s.depth > s.peak {
		s.peak = s.depth
	}
	s.noteDepthLocked()
	s.mu.Unlock()
	s.jobs <- id
}

// Drive offers the run's jobs and waits for the pool to empty or the derived drain bound to
// expire. It polls with a sleep rather than selecting on a completion channel, so the wait uses
// only the bubble's clock.
func (s *System) Drive() error {
	for i := 0; i < s.cfg.Jobs; i++ {
		if s.cfg.ArrivalEveryMs > 0 {
			time.Sleep(time.Duration(s.cfg.ArrivalEveryMs) * time.Millisecond)
		}
		s.Offer(i)
	}
	for waited := 0; waited < s.cfg.DrainMs(); waited++ {
		if s.quiescent() {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// The end snapshot is taken even when the pool did not empty: the checks need to judge that
	// case, not have the evidence disappear with it.
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// worker consumes until the queue is closed. Stop runs after the checks, so the pool is still
// live while its invariants are read.
func (s *System) worker() {
	defer s.wg.Done()
	for id := range s.jobs {
		s.mu.Lock()
		s.depth--
		s.active++
		s.noteDepthLocked()
		s.mu.Unlock()

		s.run(id)

		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}
}

// run is one job's attempts. A job that exhausts its budget ends failed, which is a terminal
// outcome: a failure and a loss are different things.
func (s *System) run(id int) {
	budget := s.cfg.Retries + 1
	for attempt := 1; attempt <= budget; attempt++ {
		s.mu.Lock()
		s.attempts[id] = attempt
		s.mu.Unlock()

		time.Sleep(time.Duration(s.cfg.ServiceMs) * time.Millisecond)

		if !s.failsFirstAttempt(id, attempt) {
			s.mu.Lock()
			s.ok[id]++
			s.mu.Unlock()
			return
		}
		if attempt < budget {
			time.Sleep(retryBackoffMs * time.Millisecond)
		}
	}
	s.mu.Lock()
	s.failed[id] = struct{}{}
	s.mu.Unlock()
}

// failsFirstAttempt is the workload's own failure shape: every FailEvery-th job fails once.
func (s *System) failsFirstAttempt(id, attempt int) bool {
	return attempt == 1 && id%s.cfg.FailEvery == 0
}

func (s *System) quiescent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.depth == 0 && s.active == 0
}

// noteDepthLocked appends one reading of the queue depth at a point the run already visits: an
// offer's enqueue and a worker's take. It adds no timer and no goroutine. The caller holds mu.
func (s *System) noteDepthLocked() {
	s.samples = append(s.samples, runner.Sample{
		AtMs:   time.Since(s.start).Milliseconds(),
		Values: map[string]float64{"queue_depth": float64(s.depth)},
	})
}

// Samples is the pool's plot-shaped number: queue depth over virtual time. The runner writes it
// into the row's series, labelled by Units.
func (s *System) Samples() []runner.Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]runner.Sample(nil), s.samples...)
}

// Stop closes the queue and waits for every worker to leave. No goroutine outlives the bubble.
func (s *System) Stop() {
	close(s.jobs)
	s.wg.Wait()
}

// Describe names the world this seed drew, for the run's line.
func (s *System) Describe() string { return s.cfg.String() }

// Details is the bench's own measurement, not a restatement of the verdicts.
func (s *System) Details() map[string]any {
	snap := s.snapshot()
	succeeded, failed, retries := 0, 0, 0
	for _, id := range snap.Offered {
		if snap.OK[id] > 0 {
			succeeded++
		}
		if _, bad := snap.Failed[id]; bad {
			failed++
		}
		if snap.Attempts[id] > 0 {
			retries += snap.Attempts[id] - 1
		}
	}
	return map[string]any{
		"virtual_ms": time.Since(s.start).Milliseconds(),
		"workers":    s.cfg.Workers,
		"offered":    len(snap.Offered),
		"succeeded":  succeeded,
		"failed":     failed,
		"retries":    retries,
		"peak_depth": snap.Peak,
	}
}

// Envelope is this bench's identity: the world and what each job did, in offered order. It
// carries no clock reading and no completion order, because neither is a promise the pool makes.
func (s *System) Envelope() string {
	snap := s.snapshot()
	var b strings.Builder
	fmt.Fprintf(&b, "world %s\n", s.cfg)
	for _, id := range snap.Offered {
		_, failed := snap.Failed[id]
		outcome := "open"
		switch {
		case failed && snap.OK[id] == 0:
			outcome = "failed"
		case snap.OK[id] > 0:
			outcome = fmt.Sprintf("ok=%d", snap.OK[id])
			if failed {
				outcome += ",failed"
			}
		}
		fmt.Fprintf(&b, "job %d attempts=%d %s\n", id, snap.Attempts[id], outcome)
	}
	return b.String()
}

// snapshot is one consistent view of the pool, copied so a check cannot read a moving target.
type snapshot struct {
	Offered  []int
	Attempts map[int]int
	OK       map[int]int
	Failed   map[int]struct{}
	Depth    int
	Active   int
	Peak     int
	Closed   bool
}

func (s *System) snapshot() snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := snapshot{
		Offered:  append([]int(nil), s.offered...),
		Attempts: make(map[int]int, len(s.attempts)),
		OK:       make(map[int]int, len(s.ok)),
		Failed:   make(map[int]struct{}, len(s.failed)),
		Depth:    s.depth,
		Active:   s.active,
		Peak:     s.peak,
		Closed:   s.closed,
	}
	for k, v := range s.attempts {
		snap.Attempts[k] = v
	}
	for k, v := range s.ok {
		snap.OK[k] = v
	}
	for k := range s.failed {
		snap.Failed[k] = struct{}{}
	}
	return snap
}
