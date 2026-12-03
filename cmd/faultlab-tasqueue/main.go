package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-redis/redis/v8"
	tasqueue "github.com/kalbhor/tasqueue/v2"
	rb "github.com/kalbhor/tasqueue/v2/brokers/redis"
	rr "github.com/kalbhor/tasqueue/v2/results/redis"
)

// registeredTask is the task name the worker registers.
const (
	registeredTask = "email.send"
	unroutableTask = "email.send.v2"

	// submittedKey is a plain Redis SET of the job IDs this demo submitted. It lives beside the queue, not
	// inside the library: remembering what we asked for is the demo's job, because the library cannot.
	submittedKey = "tqdemo:submitted"
)

func main() {
	mode := flag.String("mode", "worker", "worker | driver | observe")
	redisAddr := flag.String("redis", envStr("REDIS_ADDR", "redis:6379"), "redis broker+results address")
	queue := flag.String("queue", tasqueue.DefaultQueue, "queue name")
	port := flag.Int("port", 2112, "/metrics and /healthz port")
	jobs := flag.Int("jobs", 6, "driver: how many jobs to submit")
	unroutable := flag.Int("unroutable", 1, "driver: how many of them name an unregistered task")
	settle := flag.Duration("settle", 30*time.Second, "driver: bound on waiting for the batch to stop changing")
	permanence := flag.Duration("permanence", 10*time.Second, "driver: pause before re-reading, to prove the loss is not 'eventually'")
	serviceMs := flag.Int("service-ms", 50, "worker: handler service time")
	timeoutMs := flag.Int("timeout-ms", 0, "driver/amplify: JobOpts.Timeout per job; 0 = none. Below the service time is the finding")
	retries := flag.Int("retries", 0, "driver/amplify: JobOpts.MaxRetries")
	workerURL := flag.String("worker-metrics", "http://tasqueue-worker.tasqueue.svc.cluster.local:2112/metrics",
		"amplify: the worker's /metrics, read to obtain the overlap the library cannot report")
	flag.Parse()

	lo := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(lo) // the one line that would otherwise print in the default format
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	srv, results, rdb, err := connect(*redisAddr, lo)
	if err != nil {
		lo.Error("connect", "error", err)
		os.Exit(1)
	}
	defer rdb.Close()

	switch *mode {
	case "worker":
		serve(*port, lo)
		if err := runWorker(ctx, srv, *serviceMs, lo); err != nil {
			lo.Error("worker", "error", err)
			os.Exit(1)
		}
	case "driver":
		serve(*port, lo)
		if err := runDriver(ctx, srv, results, rdb, *queue, *jobs, *unroutable, *settle, *permanence); err != nil {
			lo.Error("driver", "error", err)
			os.Exit(1)
		}
	case "amplify":
		serve(*port, lo)
		if err := runAmplify(ctx, srv, results, rdb, *queue, *workerURL, *jobs, *retries, *timeoutMs); err != nil {
			lo.Error("amplify", "error", err)
			os.Exit(1)
		}
	case "observe":
		serve(*port, lo)
		runObserver(ctx, srv, results, rdb, *queue, lo)
	default:
		lo.Error("unknown mode", "mode", *mode)
		os.Exit(2)
	}
}

// connect builds the library's own broker and results over Redis, so the demo exercises the shipped
// backends rather than a shim.
func connect(addr string, lo *slog.Logger) (*tasqueue.Server, tasqueue.Results, *redis.Client, error) {
	results := rr.New(rr.Options{Addrs: []string{addr}}, lo)
	srv, err := tasqueue.NewServer(tasqueue.ServerOpts{
		Broker:  rb.New(rb.Options{Addrs: []string{addr}}, lo),
		Results: results,
		Logger:  lo.Handler(),
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("NewServer: %w", err)
	}
	return srv, results, redis.NewClient(&redis.Options{Addr: addr}), nil
}

// runWorker is the system's half: what a deployed consumer of this library looks like.
func runWorker(ctx context.Context, srv *tasqueue.Server, serviceMs int, lo *slog.Logger) error {
	handler := func(_ []byte, jctx tasqueue.JobCtx) error {
		workerAttempts.Add(1)
		overlap.enter(jctx.Meta.ID)
		defer overlap.exit(jctx.Meta.ID)
		time.Sleep(time.Duration(serviceMs) * time.Millisecond)
		return nil
	}
	err := retry(ctx, lo, "RegisterTask", func() error {
		return srv.RegisterTask(registeredTask, handler, tasqueue.TaskOpts{Concurrency: 2})
	})
	if err != nil {
		return err
	}
	lo.Info("worker registered", "task", registeredTask)

	done := make(chan struct{})
	go func() {
		srv.Start(ctx)
		close(done)
	}()
	<-ctx.Done()
	// Start returns once the broker closes the work channel; the redis broker does that on ctx.Done, so this
	// is a bounded wait rather than a hope.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		lo.Warn("Start did not return within 5s of cancel")
	}
	return nil
}

// retry runs fn until it succeeds, the context is done, or a minute has passed.
func retry(ctx context.Context, lo *slog.Logger, what string, fn func() error) error {
	deadline := time.Now().Add(time.Minute)
	for {
		err := fn()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: %w (gave up after 1m)", what, err)
		}
		lo.Warn("retrying", "what", what, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w (cancelled)", what, err)
		case <-time.After(2 * time.Second):
		}
	}
}

// runDriver submits a batch, waits for it to stop changing, and asserts on the gap.
func runDriver(ctx context.Context, srv *tasqueue.Server, results tasqueue.Results, rdb *redis.Client,
	queue string, jobs, unroutable int, settle, permanence time.Duration) error {
	if jobs < 1 || unroutable < 0 || unroutable > jobs {
		return fmt.Errorf("jobs=%d unroutable=%d: unroutable must be within [0, jobs]", jobs, unroutable)
	}
	// One attempt at a time: the submitted set is cleared so the counts are this run's, not the last one's.
	if err := rdb.Del(ctx, submittedKey).Err(); err != nil {
		return fmt.Errorf("clear %s: %w", submittedKey, err)
	}
	prefix := runPrefix()

	ids := make([]string, 0, jobs)
	wantLost := make(map[string]struct{}, unroutable)
	for i := 0; i < jobs; i++ {
		task := registeredTask
		if i >= jobs-unroutable {
			task = unroutableTask
		}
		id := fmt.Sprintf("%s-%05d", prefix, i)
		job, err := tasqueue.NewJob(task, []byte(fmt.Sprintf(`{"n":%d}`, i)), tasqueue.JobOpts{
			ID: id,
			// Zero retries: the drop happens BEFORE any retry decision exists, so a retry budget would only
			// add noise to the count.
			MaxRetries: 0,
		})
		if err != nil {
			return fmt.Errorf("NewJob %s: %w", id, err)
		}
		if _, err := srv.Enqueue(ctx, job); err != nil {
			return fmt.Errorf("Enqueue %s: %w", id, err)
		}
		ids = append(ids, id)
		if task == unroutableTask {
			wantLost[id] = struct{}{}
		}
	}
	if err := rdb.SAdd(ctx, submittedKey, toAny(ids)...).Err(); err != nil {
		return fmt.Errorf("record submitted ids: %w", err)
	}
	slog.Info("submitted", "jobs", jobs, "unroutable", unroutable, "queue", queue,
		"registered_task", registeredTask, "unroutable_task", unroutableTask)

	// Wait for the batch to stop changing: two consecutive polls with the same classification. The worker is a
	// separate pod, so this is the only synchronisation the demo has besides the bound.
	last := ""
	deadline := time.Now().Add(settle)
	var b batch
	for time.Now().Before(deadline) {
		var err error
		b, err = classify(ctx, srv, results, queue, ids)
		if err != nil {
			return err
		}
		sig := b.signature()
		if sig == last {
			break
		}
		last = sig
		time.Sleep(500 * time.Millisecond)
	}

	time.Sleep(permanence)
	after, err := classify(ctx, srv, results, queue, ids)
	if err != nil {
		return err
	}

	// What the system itself says about the lost jobs: a reader finds this hardest to believe, so it is
	// printed rather than described.
	statuses := make([]string, 0, len(b.vanished))
	for _, id := range b.vanished {
		jm, err := srv.GetJob(ctx, id)
		switch {
		case err != nil:
			statuses = append(statuses, fmt.Sprintf("%s=<no row: %v>", id, err))
		default:
			statuses = append(statuses, fmt.Sprintf("%s=%s", id, jm.Status))
		}
	}

	reproduced := len(b.vanished) == unroutable && after.signature() == b.signature() &&
		sameSet(b.vanished, wantLost)
	fmt.Printf("FINDING tasqueue-unknown-task reproduced=%v submitted=%d terminal=%d pending=%d "+
		"vanished=%d lost_ids=[%s] stored_status=[%s] stable_for=%s queue=%s\n",
		reproduced, len(ids), b.success+b.failed, b.pending, len(b.vanished),
		strings.Join(b.vanished, ","), strings.Join(statuses, ","), permanence, queue)

	if !reproduced {
		return fmt.Errorf("the unregistered task did not vanish exactly as expected "+
			"(vanished=[%s] want=[%s], after=[%s])",
			strings.Join(b.vanished, ","), strings.Join(keys(wantLost), ","), after.signature())
	}
	return nil
}

// overlap is the worker's own view of a job running beside itself: executions of one job id that are in the handler at the same instant.
type overlapTracker struct {
	mu       sync.Mutex
	inflight map[string]int
	max      int
}

var overlap = &overlapTracker{inflight: map[string]int{}}

func (o *overlapTracker) enter(id string) {
	o.mu.Lock()
	o.inflight[id]++
	if o.inflight[id] > o.max {
		o.max = o.inflight[id]
	}
	o.mu.Unlock()
}

func (o *overlapTracker) exit(id string) {
	o.mu.Lock()
	o.inflight[id]--
	o.mu.Unlock()
}

func (o *overlapTracker) peak() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.max
}

// runAmplify is the perf/metastability colleague of runDriver.
func runAmplify(ctx context.Context, srv *tasqueue.Server, results tasqueue.Results, rdb *redis.Client,
	queue, workerURL string, jobs, retries, timeoutMs int) error {
	if jobs < 1 || timeoutMs <= 0 || retries < 1 {
		return fmt.Errorf("amplify needs -jobs>=1, -timeout-ms>0 and -retries>=1 (got jobs=%d timeout_ms=%d retries=%d)",
			jobs, timeoutMs, retries)
	}
	if err := rdb.Del(ctx, submittedKey).Err(); err != nil {
		return fmt.Errorf("clear %s: %w", submittedKey, err)
	}
	prefix := runPrefix()

	// Read the worker's high-water marks BEFORE this run, so the overlap it reports afterwards can be
	// attributed: a peak that did not move means an earlier attempt in the same worker produced it.
	peakBefore, attemptsBefore, err := readWorkerMetrics(ctx, workerURL)
	if err != nil {
		return err
	}

	ids := make([]string, 0, jobs)
	for i := 0; i < jobs; i++ {
		id := fmt.Sprintf("%s-%05d", prefix, i)
		job, err := tasqueue.NewJob(registeredTask, []byte(fmt.Sprintf(`{"n":%d}`, i)), tasqueue.JobOpts{
			ID:         id,
			MaxRetries: uint32(retries),
			Timeout:    time.Duration(timeoutMs) * time.Millisecond,
		})
		if err != nil {
			return fmt.Errorf("NewJob %s: %w", id, err)
		}
		if _, err := srv.Enqueue(ctx, job); err != nil {
			return fmt.Errorf("Enqueue %s: %w", id, err)
		}
		ids = append(ids, id)
	}
	if err := rdb.SAdd(ctx, submittedKey, toAny(ids)...).Err(); err != nil {
		return fmt.Errorf("record submitted ids: %w", err)
	}
	slog.Info("submitted", "jobs", jobs, "retries", retries, "timeout_ms", timeoutMs, "queue", queue)

	// Wait for the batch to settle: every job burned its budget and is terminal.
	deadline := time.Now().Add(90 * time.Second)
	var b batch
	for time.Now().Before(deadline) {
		var err error
		b, err = classify(ctx, srv, results, queue, ids)
		if err != nil {
			return err
		}
		if b.success+b.failed >= jobs {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	// The two numbers the library cannot report, read from the worker's own /metrics after the batch settled.
	peakAfter, attemptsAfter, err := readWorkerMetrics(ctx, workerURL)
	if err != nil {
		return err
	}
	attemptsThisRun := attemptsAfter - attemptsBefore
	wantAttempts := jobs * (retries + 1)

	reproduced := peakAfter >= 2 && attemptsThisRun == wantAttempts && b.success == 0 && b.failed == jobs
	fmt.Printf("FINDING tasqueue-retry-overlap reproduced=%v submitted=%d success=%d failed=%d "+
		"max_inflight_per_job=%d (was %d before this run) attempts_this_run=%d (budget %d) "+
		"retries=%d timeout_ms=%d queue=%s\n",
		reproduced, jobs, b.success, b.failed, peakAfter, peakBefore, attemptsThisRun, wantAttempts,
		retries, timeoutMs, queue)
	if !reproduced {
		return fmt.Errorf("overlap not demonstrated: max_inflight=%d (>=2?), attempts_this_run=%d (want %d), "+
			"success=%d (want 0), failed=%d (want %d)",
			peakAfter, attemptsThisRun, wantAttempts, b.success, b.failed, jobs)
	}
	return nil
}

// readWorkerMetrics scrapes the two numbers the claim needs from the worker's own /metrics.
func readWorkerMetrics(ctx context.Context, url string) (maxInflight, attempts int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, 0, err
	}
	maxInflight, attempts = -1, -1
	for _, line := range strings.Split(string(body), "\n") {
		switch {
		case strings.HasPrefix(line, "tasqueue_worker_max_inflight_per_job "):
			maxInflight = atoi(strings.TrimPrefix(line, "tasqueue_worker_max_inflight_per_job "))
		case strings.HasPrefix(line, "tasqueue_worker_attempts_total "):
			attempts = atoi(strings.TrimPrefix(line, "tasqueue_worker_attempts_total "))
		}
	}
	if maxInflight < 0 || attempts < 0 {
		return 0, 0, fmt.Errorf("the worker's /metrics did not carry both counters (max_inflight=%d attempts=%d); "+
			"is the image running the amplify-capable build?", maxInflight, attempts)
	}
	return maxInflight, attempts, nil
}

// runPrefix is this attempt's id prefix: milliseconds since the epoch, so a rerun against a shared results
// backend cannot mistake the earlier attempt's terminal rows for its own.
func runPrefix() string { return fmt.Sprintf("J%d", time.Now().UnixNano()/int64(time.Millisecond)) }

// atoi parses a non-negative decimal and returns -1 for anything else, INCLUDING an empty or blank value: a
// missing number must not read as zero, because zero is a real reading here ("no overlap", "no work").
func atoi(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return -1
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// runObserver exports the gap for the dashboard. It is a *client-side* view by necessity: the library has no
// metric for a dropped message, and inventing one in the worker would hide the fact that nothing reports it.
func runObserver(ctx context.Context, srv *tasqueue.Server, results tasqueue.Results, rdb *redis.Client,
	queue string, lo *slog.Logger) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			members, err := rdb.SMembers(ctx, submittedKey).Result()
			if err != nil {
				lo.Error("read submitted set", "error", err)
				continue
			}
			if len(members) == 0 {
				continue // nothing submitted yet: exporting zeros would look like a healthy run
			}
			b, err := classify(ctx, srv, results, queue, members)
			if err != nil {
				lo.Error("classify", "error", err)
				continue
			}
			gSubmitted.Store(int64(len(members)))
			gTerminal.Store(int64(b.success + b.failed))
			gPending.Store(int64(b.pending))
			gVanished.Store(int64(len(b.vanished)))
		}
	}
}

// batch is one run's classification, over the ids that run submitted.
type batch struct {
	success, failed, pending int
	vanished                 []string
}

func (b batch) signature() string {
	return fmt.Sprintf("%d/%d/%d/%s", b.success, b.failed, b.pending, strings.Join(b.vanished, ","))
}

func classify(ctx context.Context, srv *tasqueue.Server, results tasqueue.Results, queue string, ids []string) (batch, error) {
	successIDs, err := results.GetSuccess(ctx)
	if err != nil {
		return batch{}, fmt.Errorf("GetSuccess: %w", err)
	}
	failedIDs, err := results.GetFailed(ctx)
	if err != nil {
		return batch{}, fmt.Errorf("GetFailed: %w", err)
	}
	pendingMsgs, err := srv.GetPending(ctx, queue)
	if err != nil {
		return batch{}, fmt.Errorf("GetPending: %w", err)
	}
	succ, fail, pend := set(nonEmpty(successIDs)), set(nonEmpty(failedIDs)), map[string]struct{}{}
	for _, m := range pendingMsgs {
		pend[m.Meta.ID] = struct{}{}
	}

	var b batch
	for _, id := range ids {
		switch {
		case has(succ, id):
			b.success++
		case has(fail, id):
			b.failed++
		case has(pend, id):
			b.pending++
		default:
			b.vanished = append(b.vanished, id)
		}
	}
	return b, nil
}

// serve starts /metrics and /healthz. Every mode serves the same set; a mode that never writes a gauge leaves
// it at zero, which is the honest answer ("this process did not measure it") rather than an absent series.
func serve(port int, lo *slog.Logger) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		writeGauge(w, "tasqueue_worker_attempts_total", "counter",
			"handler entries, counted by the demo's own handler", workerAttempts.Load())
		writeGauge(w, "tasqueue_worker_max_inflight_per_job", "gauge",
			"the most handler executions of ONE job id that were in the handler at the same instant",
			int64(overlap.peak()))
		writeGauge(w, "tasqueue_demo_submitted", "gauge",
			"jobs this demo submitted", gSubmitted.Load())
		writeGauge(w, "tasqueue_demo_terminal", "gauge",
			"of those, in the results backend's success+failed sets", gTerminal.Load())
		writeGauge(w, "tasqueue_demo_pending", "gauge",
			"of those, still in the broker's queue", gPending.Load())
		writeGauge(w, "tasqueue_demo_vanished", "gauge",
			"of those, in NO bucket: accepted and then lost", gVanished.Load())
	})
	go func() {
		if err := http.ListenAndServe(fmt.Sprintf(":%d", port), mux); err != nil && !errors.Is(err, http.ErrServerClosed) {
			lo.Error("http", "error", err)
		}
	}()
}

func writeGauge(w http.ResponseWriter, name, kind, help string, v int64) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %d\n", name, help, name, kind, name, v)
}

var (
	workerAttempts atomic.Int64
	gSubmitted     atomic.Int64
	gTerminal      atomic.Int64
	gPending       atomic.Int64
	gVanished      atomic.Int64
)

// nonEmpty drops the empty strings the in-memory results backend leaves at the head of every returned slice.
func nonEmpty(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

func set(ids []string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

func has(m map[string]struct{}, id string) bool {
	_, ok := m[id]
	return ok
}

func sameSet(got []string, want map[string]struct{}) bool {
	if len(got) != len(want) {
		return false
	}
	for _, id := range got {
		if !has(want, id) {
			return false
		}
	}
	return true
}

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func toAny(ids []string) []interface{} {
	out := make([]interface{}, 0, len(ids))
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

func envStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
