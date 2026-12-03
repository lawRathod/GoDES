package tasqueue

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	tasq "github.com/kalbhor/tasqueue/v2"
	inmembrok "github.com/kalbhor/tasqueue/v2/brokers/in-memory"
	inmemres "github.com/kalbhor/tasqueue/v2/results/in-memory"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// queueCapacity is the in-memory broker's channel capacity (Tasqueue/brokers/in-memory/broker.go:63, make(chan []byte, 100)).
const queueCapacity = 100

const (
	// quiescencePollMs is the virtual cadence at which the terminal counts are re-read while waiting
	// for quiescence.
	quiescencePollMs = 10
	// drainSlackMs is extra virtual drain past the longest handler sleep, so handler goroutines that
	// outlive quiescence have finished before the measurement is taken.
	drainSlackMs    = 50
	teardownDrainMs = 2000
	// noRoomPollMs is the cadence at which the arrival driver looks for room on a full queue.
	noRoomPollMs = 1
	// driveBoundMs bounds the whole arrival phase, so a producer blocked on a queue that never drains
	// ends the run instead of hanging it.
	driveBoundMs = 120_000
)

// System is one Tasqueue world: the real server, its in-memory broker and results backend, and one
// registered task.
type System struct {
	cfg Config
	rec *recorder
	res tasq.Results
	srv *tasq.Server

	cancel    context.CancelFunc
	startDone chan struct{}

	runStart     time.Time
	ran          bool
	offered      int
	declared     []string
	chains       [][]string
	unroutable   []string
	backpressure int
	quiesced     bool
	obs          *Observation
}

// Build is the ONE way this world comes up. The runner owns the bubble; this owns the server, its
// queue and the arrival shape.
func Build(t *testing.T, e runner.Env, cfg Config) (*System, error) {
	t.Helper()

	rec := newRecorder()
	res := &resultRecorder{Results: inmemres.New(), rec: rec}
	broker := &dispatchBroker{Broker: inmembrok.New(), rec: rec}

	srv, err := tasq.NewServer(tasq.ServerOpts{
		Broker:  broker,
		Results: res,
		Logger:  slog.NewTextHandler(io.Discard, nil),
	})
	if err != nil {
		return nil, fmt.Errorf("tasqueue: NewServer: %w", err)
	}
	if err := srv.RegisterTask(TaskName, handler(e.Seed, cfg, rec), tasq.TaskOpts{
		Concurrency: uint32(cfg.Concurrency),
	}); err != nil {
		return nil, fmt.Errorf("tasqueue: RegisterTask: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &System{
		cfg:       cfg,
		rec:       rec,
		res:       res,
		srv:       srv,
		cancel:    cancel,
		startDone: make(chan struct{}),
		runStart:  time.Now(),
	}
	// Start blocks until the broker closes the work channel, so it runs on its own goroutine and is
	// joined by Stop.
	go func() {
		defer close(s.startDone)
		srv.Start(ctx)
	}()
	return s, nil
}

// Offer is the ONE way this system is asked to do something: put one ARRIVAL on its queue.
func (s *System) Offer(ctx context.Context, i int) error {
	if i < s.cfg.Unroutable {
		job, err := s.job(i, -1, UnroutableTaskName)
		if err != nil {
			return err
		}
		if _, err := s.srv.Enqueue(ctx, job); err != nil {
			return fmt.Errorf("tasqueue: Enqueue (unroutable): %w", err)
		}
		s.notePlaced([]string{job.Opts.ID}, false, true)
		return nil
	}

	if s.cfg.ChainSteps > 1 {
		jobs := make([]tasq.Job, 0, s.cfg.ChainSteps)
		for step := 0; step < s.cfg.ChainSteps; step++ {
			job, err := s.job(i, step, TaskName)
			if err != nil {
				return err
			}
			jobs = append(jobs, job)
		}
		chain, err := tasq.NewChain(jobs, tasq.ChainOpts{ID: fmt.Sprintf("CH%03d", i)})
		if err != nil {
			return fmt.Errorf("tasqueue: NewChain: %w", err)
		}
		if _, err := s.srv.EnqueueChain(ctx, chain); err != nil {
			return fmt.Errorf("tasqueue: EnqueueChain: %w", err)
		}
		ids := make([]string, 0, len(jobs))
		for _, j := range jobs {
			ids = append(ids, j.Opts.ID)
		}
		s.notePlaced(ids, true, false)
		return nil
	}

	job, err := s.job(i, -1, TaskName)
	if err != nil {
		return err
	}
	if _, err := s.srv.Enqueue(ctx, job); err != nil {
		return fmt.Errorf("tasqueue: Enqueue: %w", err)
	}
	s.notePlaced([]string{job.Opts.ID}, false, false)
	return nil
}

// job builds one arrival's job under a bench-chosen ID: `J00007` for a plain (or unroutable) job, and
// `C007S1` for step 1 of chain 7, so a red row names the chain AND the step that stalled.
func (s *System) job(i, step int, task string) (tasq.Job, error) {
	id := fmt.Sprintf("J%05d", i)
	if step >= 0 {
		id = fmt.Sprintf("C%03dS%d", i, step)
	}
	job, err := tasq.NewJob(task, []byte(fmt.Sprintf("job-%d", i)), tasq.JobOpts{
		ID:         id,
		MaxRetries: uint32(s.cfg.MaxRetries),
		Timeout:    time.Duration(s.cfg.TimeoutMs) * time.Millisecond,
	})
	if err != nil {
		return tasq.Job{}, fmt.Errorf("tasqueue: NewJob: %w", err)
	}
	return job, nil
}

func (s *System) notePlaced(ids []string, chain bool, unroutable bool) {
	s.declared = append(s.declared, ids...)
	if chain {
		s.chains = append(s.chains, ids)
	}
	if unroutable {
		s.unroutable = append(s.unroutable, ids...)
	}
	s.offered++
}

// Drive places the run's arrivals and waits for the work to finish.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()

	var pace *time.Ticker
	if s.cfg.EveryMs > 0 {
		pace = time.NewTicker(time.Duration(s.cfg.EveryMs) * time.Millisecond)
		defer pace.Stop()
	}
	for i := 0; i < s.cfg.Jobs; i++ {
		if i > 0 && pace != nil {
			// A plain receive on the ticker, never a select over it: a select mixing a bubble timer
			// with anything else is not a durable block, so the clock would stop advancing.
			<-pace.C
		}
		if !s.waitForRoom(ctx) {
			s.backpressure++
			break
		}
		if err := s.Offer(ctx, i); err != nil {
			return err
		}
		if pending, err := s.srv.GetPending(ctx, tasq.DefaultQueue); err == nil {
			s.rec.noteDepthAt(time.Since(s.runStart).Milliseconds(), len(pending))
		}
	}

	s.quiesced = s.waitQuiescence(ctx)
	time.Sleep(time.Duration(s.cfg.ServiceMs+drainSlackMs) * time.Millisecond)
	s.assemble(ctx)
	s.ran = true
	return nil
}

func (s *System) RegimeSamples() []runner.Sample {
	series := s.rec.depthSeries()
	out := make([]runner.Sample, 0, len(series))
	for _, d := range series {
		out = append(out, runner.Sample{AtMs: d.AtMs, Values: map[string]float64{"queue_depth": float64(d.Depth)}})
	}
	return out
}

// waitForRoom reports whether the queue can accept one more job without the producer entering the broker's uninterruptible send.
func (s *System) waitForRoom(ctx context.Context) bool {
	deadline := driveBoundMs / noRoomPollMs
	for i := 0; i < deadline; i++ {
		pending, err := s.srv.GetPending(ctx, tasq.DefaultQueue)
		if err != nil {
			// Cannot tell: let the broker make the call rather than invent a verdict.
			return true
		}
		s.rec.noteDepthAt(time.Since(s.runStart).Milliseconds(), len(pending))
		if len(pending) < queueCapacity {
			return true
		}
		time.Sleep(noRoomPollMs * time.Millisecond)
	}
	return false
}

// waitQuiescence polls until every job the SERVER ADMITTED has reached a terminal row, reporting false if the bound fires first.
func (s *System) waitQuiescence(ctx context.Context) bool {
	bound := driveBoundMs
	if s.cfg.DrainBoundMs > 0 {
		bound = s.cfg.DrainBoundMs
	}
	deadline := bound / quiescencePollMs
	for i := 0; i < deadline; i++ {
		completed, _ := s.res.GetSuccess(ctx)
		failed, _ := s.res.GetFailed(ctx)
		if pending, err := s.srv.GetPending(ctx, tasq.DefaultQueue); err == nil {
			// The drain half of the series, on a poll the loop already makes.
			s.rec.noteDepthAt(time.Since(s.runStart).Milliseconds(), len(pending))
		}
		// At least one job must have been admitted: `resolved >= admitted` would otherwise hold
		// trivially at the first poll and report a run that never started as finished.
		if admitted := s.rec.admittedCount(); admitted > 0 &&
			len(nonEmpty(completed))+len(nonEmpty(failed)) >= admitted {
			return true
		}
		time.Sleep(quiescencePollMs * time.Millisecond)
	}
	return false
}

func (s *System) assemble(ctx context.Context) {
	completed, _ := s.res.GetSuccess(ctx)
	failed, _ := s.res.GetFailed(ctx)
	rawQueued, queuedErr := s.srv.GetPending(ctx, tasq.DefaultQueue)
	queued := make([]string, 0, len(rawQueued))
	for _, m := range rawQueued {
		if m.Meta.ID != "" {
			queued = append(queued, m.Meta.ID)
		}
	}
	s.obs = s.rec.observation(completed, failed, queued, s.backpressure, queuedErr == nil)
}

// Describe names the world this seed drew, and — once the run has happened — what it did.
func (s *System) Describe() string {
	out := s.cfg.String()
	if !s.ran {
		return out
	}
	queued := -1
	pending := "unknown"
	if s.obs != nil {
		queued = len(s.obs.QueuedAtEnd)
		if s.obs.PendingReported {
			pending = fmt.Sprint(queued)
		}
	}
	return fmt.Sprintf("%s offered=%d resolved=%d queued=%s backpressure=%d max_depth=%d quiesced=%v "+
		"virtual_ms=%d",
		out, s.offered, resolvedCount(s.obs), pending, s.backpressure, s.maxDepth(), s.quiesced,
		time.Since(s.runStart).Milliseconds())
}

// resolvedCount is admitted∧(terminal) from the record, or -1 before the record exists.
func resolvedCount(obs *Observation) int {
	if obs == nil {
		return -1
	}
	return len(obs.Resolved())
}

// maxDepth is the deepest the queue got.
func (s *System) maxDepth() int64 {
	if s.obs == nil {
		return 0
	}
	return s.obs.MaxDepth
}

// Stop tears the world down explicitly, after the checks and before the settle: cancel, then bound the
// wait for Start to return.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	s.cancel()
	timer := time.NewTimer(time.Duration(teardownDrainMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-s.startDone:
	case <-timer.C:
		t.Logf("TASQUEUE the server did not return from Start within %dms of cancel", teardownDrainMs)
	}
}

// Envelope is this bench's IDENTITY: the canonical rendering of what a run did, for one run to be compared with another.
func (s *System) Envelope() string {
	var b strings.Builder
	fmt.Fprintf(&b, "world %s\n", s.cfg.String())
	obs := s.obs
	if obs == nil {
		return b.String()
	}
	fmt.Fprintf(&b, "outcome admitted=%d success=%d failed=%d queued=%d vanished=%d\n",
		len(obs.Admitted), len(obs.Completed), len(obs.Failed), len(obs.QueuedAtEnd), len(obs.Vanished()))
	// The attempt histogram, in ascending attempt count: canonical without iterating the attempts map,
	// and blind to which job the retry landed on.
	hist := map[int]int{}
	for _, n := range obs.Attempts {
		hist[n]++
	}
	sizes := make([]int, 0, len(hist))
	for n := range hist {
		sizes = append(sizes, n)
	}
	sort.Ints(sizes)
	b.WriteString("attempts")
	for _, n := range sizes {
		fmt.Fprintf(&b, " %dx%d", n, hist[n])
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "inflight_max %d\n", obs.InFlightMax)
	return b.String()
}

// Summary is what only this bench can read: its own counts.
func (s *System) Summary() map[string]any {
	out := map[string]any{
		"offered":      s.offered,
		"backpressure": s.backpressure,
		"quiesced":     s.quiesced,
		"virtual_ms":   time.Since(s.runStart).Milliseconds(),
	}
	if s.obs != nil {
		out["admitted"] = len(s.obs.Admitted)
		out["resolved"] = len(s.obs.Resolved())
		out["queued"] = len(s.obs.QueuedAtEnd)
		out["max_depth"] = s.obs.MaxDepth
		out["entered"] = len(s.obs.Attempts)
		out["inflight_max"] = s.obs.InFlightMax
	}
	return out
}
