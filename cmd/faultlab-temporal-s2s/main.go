// Command faultlab-temporal-s2s is the workload for the k8s scenario `temporal-deadline-collapse`.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	temporalcommon "go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	enumspb "go.temporal.io/api/enums/v1"
	tlog "go.temporal.io/sdk/log"
)

const (
	workflowName = "ChargeWorkflow"
	activityName = "ChargeActivity"
)

// ledger is what the worker actually did, keyed by execution id so a redelivered activity cannot be counted twice.
type ledger struct {
	mu      sync.Mutex
	applied map[string]bool
	waits   []float64 // ms, one per applied activity
	// inFlight counts activities running at any instant, so a capacity claim can be checked against the
	// worker's own slots rather than against its configuration.
	inFlight, inFlightMax int
}

func (l *ledger) record(id string, waitMs float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.applied[id] {
		return
	}
	l.applied[id] = true
	l.waits = append(l.waits, waitMs)
}

func (l *ledger) enter() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inFlight++
	if l.inFlight > l.inFlightMax {
		l.inFlightMax = l.inFlight
	}
}

func (l *ledger) exit() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inFlight--
}

func (l *ledger) snapshot() (int, []float64, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ws := append([]float64(nil), l.waits...)
	return len(l.applied), ws, l.inFlightMax
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.SetPrefix("s2s: ")

	cfg := readEnv()
	if err := run(cfg); err != nil {
		log.Fatalf("failed: %v", err)
	}
}

type burstTask struct {
	Execution string `json:"execution"`
	// Generation is the server's workflow attempt (1 = first run). It is the inert-fault witness for arm R1:
	// a retried workflow is a NEW RUN of the same id, so its attempt is the only client-visible trace of it.
	Generation  int    `json:"generation"`
	ArrivedMs   int64  `json:"arrived_at_ms"`
	ScheduledMs int64  `json:"scheduled_at_ms"`
	StartedMs   int64  `json:"started_at_ms,omitempty"`
	TimedOutMs  int64  `json:"timed_out_at_ms,omitempty"`
	TimeoutKind string `json:"timeout_kind,omitempty"`
	Deferred    bool   `json:"deferred"`
}

// arrivalTime turns an arrival offset back into an instant, so the cohort test compares instants on one clock.
func arrivalTime(ms int64, wstart time.Time) time.Time {
	return wstart.Add(time.Duration(ms) * time.Millisecond)
}

func captureBurst(ctx context.Context, c client.Client, ids []string, wstart time.Time, cfg config) {
	outageStart := wstart.Add(time.Duration(cfg.outageAtS) * time.Second)
	outageEnd := outageStart.Add(time.Duration(cfg.outageS) * time.Second)
	var tasks []burstTask
	for _, id := range ids {
		iter := c.GetWorkflowHistory(ctx, id, "", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
		var arrived int64
		gen := 1
		schedOf := map[string]int64{}
		for iter.HasNext() {
			ev, err := iter.Next()
			if err != nil {
				break
			}
			at := ev.GetEventTime().AsTime()
			switch ev.GetEventType() {
			case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED:
				arrived = at.Sub(wstart).Milliseconds()
				if a := ev.GetWorkflowExecutionStartedEventAttributes(); a != nil {
					gen = int(a.GetAttempt())
				}
			case enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED:
				schedOf[strconv.FormatInt(ev.GetEventId(), 10)] = at.Sub(wstart).Milliseconds()
			case enumspb.EVENT_TYPE_ACTIVITY_TASK_STARTED:
				if a := ev.GetActivityTaskStartedEventAttributes(); a != nil {
					if s, ok := schedOf[strconv.FormatInt(a.GetScheduledEventId(), 10)]; ok {
						tasks = append(tasks, burstTask{Execution: id, Generation: gen, ArrivedMs: arrived, ScheduledMs: s,
							StartedMs: at.Sub(wstart).Milliseconds(),
							Deferred:  !arrivalTime(arrived, wstart).Before(outageStart) && arrivalTime(arrived, wstart).Before(outageEnd)})
					}
				}
			case enumspb.EVENT_TYPE_ACTIVITY_TASK_TIMED_OUT:
				if a := ev.GetActivityTaskTimedOutEventAttributes(); a != nil {
					if s, ok := schedOf[strconv.FormatInt(a.GetScheduledEventId(), 10)]; ok {
						kind := a.GetFailure().GetTimeoutFailureInfo().GetTimeoutType().String()
						tasks = append(tasks, burstTask{Execution: id, Generation: gen, ArrivedMs: arrived, ScheduledMs: s,
							TimedOutMs: at.Sub(wstart).Milliseconds(), TimeoutKind: kind,
							Deferred: !arrivalTime(arrived, wstart).Before(outageStart) && arrivalTime(arrived, wstart).Before(outageEnd)})
					}
				}
			}
		}
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].ScheduledMs != tasks[j].ScheduledMs {
			return tasks[i].ScheduledMs < tasks[j].ScheduledMs
		}
		return tasks[i].Execution < tasks[j].Execution
	})
	// peak queue: +1 at schedule, -1 at start-or-timeout, closes before opens at equal instants
	type ev2 struct{ at, d int64 }
	evs := make([]ev2, 0, 2*len(tasks))
	last := int64(0)
	for _, t := range tasks {
		close := t.StartedMs
		if t.TimedOutMs > 0 && (close == 0 || t.TimedOutMs < close) {
			close = t.TimedOutMs
		}
		if close == 0 {
			close = t.ScheduledMs
		}
		if close > last {
			last = close
		}
		evs = append(evs, ev2{t.ScheduledMs, +1}, ev2{close, -1})
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].at != evs[j].at {
			return evs[i].at < evs[j].at
		}
		return evs[i].d < evs[j].d
	})
	cur, peak := 0, 0
	for _, e := range evs {
		cur += int(e.d)
		if cur > peak {
			peak = cur
		}
	}
	retried := 0
	for _, t := range tasks {
		if t.Generation > 1 {
			retried++
		}
	}
	fmt.Printf("RETRIES attempts_gt1=%d\n", retried)
	deferred, neverApplied := 0, 0
	var rel []int64
	for _, t := range tasks {
		if t.Deferred {
			deferred++
			rel = append(rel, t.ScheduledMs)
		}
		if t.TimedOutMs > 0 && t.StartedMs == 0 {
			neverApplied++
		}
	}
	R, sigma := int64(0), 0.0
	if len(rel) > 1 {
		R = rel[len(rel)-1] - rel[0]
		if R > 0 {
			sigma = float64(len(rel)) / (float64(R) / 1000)
		}
	}
	for _, t := range tasks {
		b, _ := json.Marshal(t)
		fmt.Printf("BURSTTASK %s\n", b)
	}
	fmt.Printf("BURST_RESULT tasks=%d deferred=%d never_applied=%d R_ms=%d sigma_per_s=%.1f peak=%d "+
		"outage_ms=%d s2s_ms=%d slots=%d\n",
		len(tasks), deferred, neverApplied, R, sigma, peak, cfg.outageS*1000, cfg.s2sMs, cfg.activitySlots)
}

type config struct {
	hostPort, namespace, taskQueue string
	runS, ratePS                   int
	activityMs, s2sMs              int
	outageAtS, outageS             int
	activitySlots, pollers         int
	wftTimeoutMs, drainS           int
	// s2cMs is the ScheduleToCloseTimeout: the "no StS, a whole-operation deadline instead" remedy.
	s2cMs int
	// boostSlots, when > 0, is the activity concurrency the worker is restarted with AFTER the outage —
	// the post-recovery capacity boost, as a matched control.
	boostSlots int
	// wfRetry is arm R1: "maxAttempts/initialMs/backoff" on the SERVER's workflow RetryPolicy.
	wfRetry string
	// r2Attempts/r2SleepMs are arm R2: the workflow code re-schedules the activity after an error.
	r2Attempts, r2SleepMs int
	// clientRetries/clientRetryBackoffMs are arm R3: the caller resubmits failed executions, N rounds.
	clientRetries, clientRetryBackoffMs int
}

func readEnv() config {
	return config{
		hostPort:             envStr("TEMPORAL_HOSTPORT", "temporal-frontend.temporal.svc.cluster.local:7233"),
		namespace:            envStr("TEMPORAL_NAMESPACE", "default"),
		taskQueue:            envStr("TASK_QUEUE", "deadline-collapse"),
		runS:                 envInt("RUN_S", 20),
		ratePS:               envInt("RATE_PER_SEC", 10),
		activityMs:           envInt("ACTIVITY_MS", 200),
		s2sMs:                envInt("S2S_MS", 0),
		outageAtS:            envInt("OUTAGE_AT_S", 0),
		outageS:              envInt("OUTAGE_S", 0),
		activitySlots:        envInt("ACTIVITY_SLOTS", 5),
		pollers:              envInt("POLLERS", 4),
		wftTimeoutMs:         envInt("WFT_TIMEOUT_MS", 10000),
		drainS:               envInt("DRAIN_S", 60),
		s2cMs:                envInt("S2C_MS", 0),
		boostSlots:           envInt("BOOST_SLOTS", 0),
		wfRetry:              envStr("WF_RETRY", ""),
		r2Attempts:           envInt("R2_ATTEMPTS", 0),
		r2SleepMs:            envInt("R2_SLEEP_MS", 0),
		clientRetries:        envInt("CLIENT_RETRIES", 0),
		clientRetryBackoffMs: envInt("CLIENT_RETRY_BACKOFF_MS", 0),
	}
}

func (c config) String() string {
	return fmt.Sprintf("host=%s run_s=%d rate=%d/s activity_ms=%d s2s_ms=%d s2c_ms=%d outage=%ds_at_%ds slots=%d boost_slots=%d pollers=%d wf_retry=%q r2=%d/%dms client_retries=%d/%dms wft_timeout_ms=%d",
		c.hostPort, c.runS, c.ratePS, c.activityMs, c.s2sMs, c.s2cMs, c.outageS, c.outageAtS, c.activitySlots,
		c.boostSlots, c.pollers, c.wfRetry, c.r2Attempts, c.r2SleepMs, c.clientRetries, c.clientRetryBackoffMs,
		c.wftTimeoutMs)
}

// ChargeWorkflow is one business operation: one activity, one attempt by design.
func ChargeWorkflow(ctx workflow.Context, id string, s2sMs, s2cMs, r2Attempts, r2SleepMs int) error {
	opts := workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy:         &temporalcommon.RetryPolicy{MaximumAttempts: 1},
	}
	if s2sMs > 0 {
		opts.ScheduleToStartTimeout = time.Duration(s2sMs) * time.Millisecond
	}
	if s2cMs > 0 {
		// The whole-operation deadline: a task may wait as long as it likes, but the activity as a whole is
		// capped. This is the "no StS" remedy -- work is delayed, never deleted for queueing alone.
		opts.ScheduleToCloseTimeout = time.Duration(s2cMs) * time.Millisecond
	}
	ctx = workflow.WithActivityOptions(ctx, opts)
	if r2Attempts < 1 {
		return workflow.ExecuteActivity(ctx, activityName, id).Get(ctx, nil)
	}
	// Arm R2: the workflow code re-schedules the activity after an error, optionally after a sleep.
	var err error
	for attempt := 1; attempt <= r2Attempts; attempt++ {
		if attempt > 1 && r2SleepMs > 0 {
			_ = workflow.Sleep(ctx, time.Duration(r2SleepMs)*time.Millisecond)
		}
		if err = workflow.ExecuteActivity(ctx, activityName, id).Get(ctx, nil); err == nil {
			return nil
		}
	}
	return err
}

// ChargeActivity applies the side effect and records the queue wait it was charged. The wait is read from
// the server's own schedule instant, so it is the interval the ScheduleToStartTimeout times.
func ChargeActivity(ctx context.Context, id string) error {
	info := activity.GetInfo(ctx)
	L.enter()
	defer L.exit()
	L.record(id, float64(time.Since(info.ScheduledTime).Milliseconds()))
	if ms := envInt("ACTIVITY_MS", 200); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	return nil
}

var L = &ledger{applied: map[string]bool{}}

func run(cfg config) error {
	log.Printf("cell %s", cfg)

	c, err := client.Dial(client.Options{
		HostPort:  cfg.hostPort,
		Namespace: cfg.namespace,
		// WARN and above: the SDK's per-activity DEBUG lines are ~200 lines a cell and would bury the one
		// line that is the evidence.
		Logger: tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(os.Stderr,
			&slog.HandlerOptions{Level: slog.LevelWarn}))),
	})
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer c.Close()

	// One worker object per "capacity era". Stopping and restarting is the capacity collapse: the SDK's
	// worker owns the pollers, so Stop() is mu = 0 for this task queue without touching the process.
	var (
		w      worker.Worker
		mu     sync.Mutex
		wstart = time.Now()
	)
	newWorker := func(slots int) (worker.Worker, error) {
		if slots <= 0 {
			slots = cfg.activitySlots
		}
		nw := worker.New(c, cfg.taskQueue, worker.Options{
			MaxConcurrentActivityExecutionSize:     slots,
			MaxConcurrentActivityTaskPollers:       cfg.pollers,
			MaxConcurrentWorkflowTaskPollers:       cfg.pollers,
			MaxConcurrentWorkflowTaskExecutionSize: 8,
			WorkerStopTimeout:                      10 * time.Second,
		})
		nw.RegisterWorkflowWithOptions(ChargeWorkflow, workflow.RegisterOptions{Name: workflowName})
		nw.RegisterActivityWithOptions(ChargeActivity, activity.RegisterOptions{Name: activityName})
		return nw, nil
	}
	// RegisterActivityWithOptions wants activity.RegisterOptions; kept in a helper to keep the closure readable.
	w, err = newWorker(cfg.activitySlots)
	if err != nil {
		return err
	}
	if err := w.Start(); err != nil {
		return fmt.Errorf("worker start: %w", err)
	}
	mu.Lock()
	wstart = time.Now()
	mu.Unlock()
	log.Printf("worker started at +0ms")

	// The outage schedule, on its own goroutine, on the wall clock the client's submissions also use.
	outageDone := make(chan struct{})
	if cfg.outageS > 0 {
		go func() {
			defer close(outageDone)
			sleepUntil(wstart, cfg.outageAtS)
			mu.Lock()
			w.Stop()
			mu.Unlock()
			diedAt := time.Since(wstart).Round(time.Millisecond)
			log.Printf("outage start at +%s (capacity 0)", diedAt)
			time.Sleep(time.Duration(cfg.outageS) * time.Second)
			// The post-recovery capacity boost is applied HERE, at the restart: the worker comes back with
			// more slots than it went down with, which is the remedy an operator would apply.
			nw, werr := newWorker(cfg.boostSlots)
			if werr != nil {
				log.Printf("outage restart worker: %v", werr)
				return
			}
			if werr = nw.Start(); werr != nil {
				log.Printf("outage restart start: %v", werr)
				return
			}
			mu.Lock()
			w = nw
			mu.Unlock()
			log.Printf("outage end   at +%s (capacity restored)", time.Since(wstart).Round(time.Millisecond))
		}()
	} else {
		close(outageDone)
	}

	type pending struct {
		id string
		h  client.WorkflowRun
	}
	var all []pending
	period := time.Second / time.Duration(cfg.ratePS)
	deadline := wstart.Add(time.Duration(cfg.runS) * time.Second)
	for i := 0; ; i++ {
		at := wstart.Add(time.Duration(i) * period)
		if at.After(deadline) {
			break
		}
		if d := time.Until(at); d > 0 {
			time.Sleep(d)
		}
		id := fmt.Sprintf("dc-%05d-%s", i, strconv.FormatInt(time.Now().UnixNano(), 36))
		startOpts := client.StartWorkflowOptions{
			ID:                       id,
			TaskQueue:                cfg.taskQueue,
			WorkflowTaskTimeout:      time.Duration(cfg.wftTimeoutMs) * time.Millisecond,
			WorkflowExecutionTimeout: time.Duration(cfg.runS+cfg.drainS) * time.Second,
		}
		// Arm R1: the SERVER retries the failed run per this policy. MaximumAttempts 0 is Temporal's
		// "unlimited", so the arm is unbounded unless the caller caps it.
		if cfg.wfRetry != "" {
			parts := strings.Split(cfg.wfRetry, "/")
			if len(parts) != 3 {
				return fmt.Errorf("WF_RETRY=%q must be max_attempts/initial_ms/backoff", cfg.wfRetry)
			}
			maxA, _ := strconv.Atoi(parts[0])
			initial, _ := strconv.Atoi(parts[1])
			backoff, _ := strconv.ParseFloat(parts[2], 64)
			startOpts.RetryPolicy = &temporalcommon.RetryPolicy{
				MaximumAttempts:    int32(maxA),
				InitialInterval:    time.Duration(initial) * time.Millisecond,
				BackoffCoefficient: backoff,
				MaximumInterval:    60 * time.Second,
			}
		}
		h, err := c.ExecuteWorkflow(context.Background(), startOpts, workflowName, id,
			cfg.s2sMs, cfg.s2cMs, cfg.r2Attempts, cfg.r2SleepMs)
		if err != nil {
			log.Printf("submit %s: %v", id, err)
			continue
		}
		all = append(all, pending{id, h})
	}
	offeringEnd := time.Since(wstart).Round(time.Millisecond)
	log.Printf("offering ended at +%s: %d executions submitted", offeringEnd, len(all))

	if cfg.outageS > 0 {
		<-outageDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.drainS)*time.Second)
	defer cancel()
	var completed, failed, stalling int
	var retryable []string
	for _, p := range all {
		if err := p.h.Get(ctx, nil); err != nil {
			if ctx.Err() != nil {
				stalling++
				continue
			}
			failed++
			retryable = append(retryable, p.id)
			continue
		}
		completed++
	}
	for round := 1; round <= cfg.clientRetries && len(retryable) > 0; round++ {
		if cfg.clientRetryBackoffMs > 0 {
			time.Sleep(time.Duration(cfg.clientRetryBackoffMs) * time.Millisecond)
		}
		log.Printf("retry round %d: re-offering %d execution(s)", round, len(retryable))
		var next []string
		for _, id := range retryable {
			nid := fmt.Sprintf("%s-r%d", id, round)
			h, err := c.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{
				ID:                  nid,
				TaskQueue:           cfg.taskQueue,
				WorkflowTaskTimeout: time.Duration(cfg.wftTimeoutMs) * time.Millisecond,
			}, workflowName, nid, cfg.s2sMs, cfg.s2cMs, cfg.r2Attempts, cfg.r2SleepMs)
			if err != nil {
				next = append(next, id)
				continue
			}
			if err := h.Get(ctx, nil); err != nil {
				next = append(next, id)
				continue
			}
			completed++
			failed--
		}
		retryable = next
	}
	tailEnd := time.Since(wstart).Round(time.Millisecond)
	ids := make([]string, 0, len(all))
	for _, p := range all {
		ids = append(ids, p.id)
	}
	captureBurst(context.Background(), c, ids, wstart, cfg)

	charges, waits, inFlightMax := L.snapshot()
	sort.Float64s(waits)
	quant := func(q float64) float64 {
		if len(waits) == 0 {
			return 0
		}
		i := int(q * float64(len(waits)-1))
		return waits[i]
	}
	// One line: the evidence. The pod's log is the artifact; nothing has to be interpreted to read it.
	fmt.Printf("S2S_RESULT s2s_ms=%d outage_ms=%d offered=%d completed=%d failed=%d open=%d "+
		"charges=%d never_applied=%d wait_p50_ms=%.0f wait_mean_ms=%.0f wait_max_ms=%.0f "+
		"inflight_max=%d offering_ended_ms=%d tail_end_ms=%d\n",
		cfg.s2sMs, cfg.outageS*1000, len(all), completed, failed, stalling,
		charges, len(all)-charges, quant(0.50), mean(waits), quant(1.0),
		inFlightMax, offeringEnd.Milliseconds(), tailEnd.Milliseconds())

	mu.Lock()
	w.Stop()
	mu.Unlock()
	return nil
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func sleepUntil(start time.Time, s int) {
	d := time.Until(start.Add(time.Duration(s) * time.Second))
	if d > 0 {
		time.Sleep(d)
	}
}

func envStr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		log.Fatalf("%s=%q is not an integer", k, v)
	}
	return def
}
