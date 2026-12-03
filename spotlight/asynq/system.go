package asynq

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	asynq "github.com/hibiken/asynq"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TypeName is the task type the bench's handler serves.
const TypeName = "godes.bench"

// queue is the queue asynq uses when a config names none.
const queue = "default"

// drain is how much VIRTUAL time the run gives the system to finish the offered work before it stops waiting.
const drain = 60 * time.Second

// poll is the granularity of that wait.
const poll = time.Millisecond

// System is one asynq world: a fake redis behind the runner's simulated network, a real asynq server
// consuming it, and a real asynq client offering work to it.
type System struct {
	// runStart is the bubble's clock at run entry, for the run's own virtual duration.
	runStart time.Time
	cfg      Config
	addr     string
	redis    *miniredis.Miniredis
	srv      *asynq.Server
	cli      *asynq.Client
	insp     *asynq.Inspector

	mu       sync.Mutex
	enqueued []string
	executed map[string]int
	// depth is the queue's outstanding-work series, sampled at points the run already visits. Written
	// only by Drive, which runs before Checks and Samples in the runner's order.
	depth []runner.Sample
}

// Build is the ONE way this world comes up.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()
	if e.Net == nil {
		return nil, fmt.Errorf("asynq: no net seam in this build (needs -tags dstnet and the overlay)")
	}

	redis, err := miniredis.Run()
	if err != nil {
		return nil, fmt.Errorf("asynq: miniredis: %w", err)
	}

	s := &System{
		runStart: time.Now(),
		cfg:      cfg,
		addr:     redis.Addr(),
		redis:    redis,
		executed: map[string]int{},
	}

	mux := asynq.NewServeMux()
	mux.HandleFunc(TypeName, s.handle)

	s.srv = asynq.NewServer(asynq.RedisClientOpt{Addr: s.addr}, asynq.Config{Concurrency: cfg.Concurrency})
	if err := s.srv.Start(mux); err != nil {
		return nil, fmt.Errorf("asynq: server start: %w", err)
	}
	s.cli = asynq.NewClient(asynq.RedisClientOpt{Addr: s.addr})
	s.insp = asynq.NewInspector(asynq.RedisClientOpt{Addr: s.addr})
	return s, nil
}

// handle is the worker's action: it records which task ran, and how many times.
func (s *System) handle(ctx context.Context, _ *asynq.Task) error {
	id, ok := asynq.GetTaskID(ctx)
	if !ok {
		return fmt.Errorf("asynq bench: handler ran without a task id")
	}
	s.mu.Lock()
	s.executed[id]++
	s.mu.Unlock()
	return nil
}

// Offer is the ONE way this system is asked to do something: hand it a task.
func (s *System) Offer(id, payload string) error {
	_, err := s.cli.Enqueue(
		asynq.NewTask(TypeName, []byte(payload), asynq.TaskID(id), asynq.MaxRetry(s.cfg.Retries)),
	)
	if err != nil {
		return fmt.Errorf("asynq: enqueue %s: %w", id, err)
	}
	s.mu.Lock()
	s.enqueued = append(s.enqueued, id)
	s.mu.Unlock()
	return nil
}

// Drive offers the run's work and then waits on the virtual clock until either every task has run or the drain window expires.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	for i := 0; i < s.cfg.Tasks; i++ {
		id := fmt.Sprintf("task-%04d", i)
		if err := s.Offer(id, id); err != nil {
			return err
		}
		// One sample per arrival, at a point the run already visits: the growth half of the series.
		s.noteDepth()
	}
	for waited := time.Duration(0); waited < drain && !s.allExecuted(); waited += poll {
		time.Sleep(poll)
	}
	// The drain window's close: the point the series has to have come back to.
	s.noteDepth()
	return nil
}

// allExecuted reports whether every offered task has run at least once.
func (s *System) allExecuted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.enqueued {
		if s.executed[id] == 0 {
			return false
		}
	}
	return true
}

func (s *System) RegimeSamples() []runner.Sample { return s.depth }

// noteDepth appends one reading of the queue's outstanding work, on the run's own clock.
func (s *System) noteDepth() {
	info, err := s.insp.GetQueueInfo(queue)
	if err != nil {
		return
	}
	s.depth = append(s.depth, runner.Sample{
		AtMs:   time.Since(s.runStart).Milliseconds(),
		Values: map[string]float64{"queue_depth": float64(outstanding(info))},
	})
}

// Describe names the world this seed drew, for the run's line.
func (s *System) Describe() string { return s.cfg.String() + " redis=" + s.addr }

// Stop tears the world down explicitly, after the checks and before the settle.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	s.srv.Shutdown()
	_ = s.insp.Close()
	_ = s.cli.Close()
	s.redis.Close()
}

// enqueuedIDs copies the offered ids.
func (s *System) enqueuedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.enqueued...)
}

// Envelope is this bench's IDENTITY: what a run did, in canonical form, so two runs can be compared.
func (s *System) Envelope() string {
	var b strings.Builder
	fmt.Fprintf(&b, "world %s\n", s.cfg.String())
	executed := s.snapshot()
	fmt.Fprintf(&b, "offered %d executed %d\n", len(s.enqueuedIDs()), len(executed))
	// Ascending run-count, so the rendering is canonical without depending on map order.
	hist := map[int]int{}
	for _, n := range executed {
		hist[n]++
	}
	sizes := make([]int, 0, len(hist))
	for n := range hist {
		sizes = append(sizes, n)
	}
	sort.Ints(sizes)
	b.WriteString("runs")
	for _, n := range sizes {
		fmt.Fprintf(&b, " %dx%d", n, hist[n])
	}
	b.WriteString("\n")
	// The system's own account of the same run. Deliberately no error text in an identity: a message can
	// carry the address, and the check's own Detail carries the reason a reader needs.
	if s.insp == nil {
		return b.String()
	}
	info, err := s.insp.GetQueueInfo(queue)
	if err != nil {
		b.WriteString("queue unreadable\n")
		return b.String()
	}
	fmt.Fprintf(&b, "queue processed=%d outstanding=%d archived=%d failed=%d\n",
		info.ProcessedTotal, outstanding(info), info.Archived, info.FailedTotal)
	return b.String()
}

// Summary is what only this bench can read: its own counts.
func (s *System) Summary() map[string]any {
	executed := s.snapshot()
	return map[string]any{
		"virtual_ms": time.Since(s.runStart).Milliseconds(),
		"offered":    len(s.enqueuedIDs()),
		"executed":   len(executed),
	}
}
