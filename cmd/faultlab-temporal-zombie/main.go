package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	temporalcommon "go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

const (
	workflowName = "ZombieWorkflow"
	activityName = "DownstreamActivity"
)

type cfg struct {
	hostport   string
	taskQueue  string
	runS       int
	drainS     int
	ratePS     float64
	holdN      int
	slots      int
	stcMs      int
	maxAttempt int32
	dsURL      string
	variant    string
	trigAtS    int
	trigS      int
	trigFactor float64
	killAtS    int
	arrivals   string
	seed       int64
}

func envStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func (c cfg) String() string {
	return fmt.Sprintf("variant=%s run_s=%d rate=%.2f/s arrivals=%s seed=%d slots=%d stc_ms=%d max_attempts=%d ds=%s trigger=%ds+%ds x%.1f",
		c.variant, c.runS, c.ratePS, c.arrivals, c.seed, c.slots, c.stcMs, c.maxAttempt, c.dsURL, c.trigAtS, c.trigS, c.trigFactor)
}

// counters is the worker-side ledger. accepted = the attempt returned before its deadline (the SDK sends the
// response); discarded = it returned after, and the response was dropped.
type counters struct {
	offered   atomic.Int64
	attempts  atomic.Int64
	accepted  atomic.Int64
	discarded atomic.Int64
	lastErr   sync.Mutex
	err       string
}

var ctr counters

func (c *counters) errf(format string, args ...any) {
	c.lastErr.Lock()
	c.err = fmt.Sprintf(format, args...)
	c.lastErr.Unlock()
}

func ZombieWorkflow(ctx workflow.Context, id string, stcMs int, maxAttempt int32) error {
	opts := workflow.ActivityOptions{StartToCloseTimeout: time.Duration(stcMs) * time.Millisecond}
	if maxAttempt > 0 {
		opts.RetryPolicy = &temporalcommon.RetryPolicy{MaximumAttempts: maxAttempt}
	}
	ctx = workflow.WithActivityOptions(ctx, opts)
	return workflow.ExecuteActivity(ctx, activityName, id).Get(ctx, nil)
}

// DownstreamActivity holds one HTTP request against the downstream for as long as the service takes.
func DownstreamActivity(ctx context.Context, id string) error {
	ctr.attempts.Add(1)
	variant := envStr("VARIANT", "zombie")
	callCtx := ctx
	if variant == "zombie" {
		// Not derived from the activity context: a blocking client that never learned the call could be cancelled.
		callCtx = context.WithoutCancel(ctx)
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, envStr("DOWNSTREAM_URL", "http://downstream:8080")+"/work?id="+id, nil)
	if err != nil {
		return err
	}
	cl := &http.Client{}
	resp, err := cl.Do(req)
	if err != nil {
		// A cancelled request is the aware variant's expected end, not a driver fault.
		if ctx.Err() != nil {
			ctr.discarded.Add(1)
			return nil
		}
		ctr.errf("request: %v", err)
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	// The SDK's own test: an expired context means the result is not reported.
	if ctx.Err() != nil {
		ctr.discarded.Add(1)
	} else {
		ctr.accepted.Add(1)
	}
	return nil
}

type dsStats struct {
	Inflight int     `json:"inflight"`
	Peak     int     `json:"peak"`
	Started  int     `json:"started"`
	Done     int     `json:"completed"`
	Cancel   int     `json:"cancelled"`
	P50      float64 `json:"p50_ms"`
	P99      float64 `json:"p99_ms"`
	Lat16    float64 `json:"latency_at_16"`
}

func getStats(url string) (dsStats, error) {
	var s dsStats
	resp, err := http.Get(url + "/stats")
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&s)
	return s, err
}

func post(url string) error {
	resp, err := http.Post(url, "text/plain", nil)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.SetPrefix("zombie: ")
	c := cfg{
		hostport:   envStr("TEMPORAL_HOSTPORT", "temporal-frontend.temporal.svc.cluster.local:7233"),
		taskQueue:  envStr("TASK_QUEUE", "zombie-cal"),
		runS:       envInt("RUN_S", 300),
		drainS:     envInt("DRAIN_S", 60),
		ratePS:     float64(envInt("RATE_PER_SEC_X100", 100)) / 100,
		holdN:      envInt("HOLD_N", 0),
		slots:      envInt("ACTIVITY_SLOTS", 16),
		stcMs:      envInt("STC_MS", 20800),
		maxAttempt: int32(envInt("MAX_ATTEMPTS", 0)),
		dsURL:      envStr("DOWNSTREAM_URL", "http://downstream:8080"),
		variant:    envStr("VARIANT", "zombie"),
		trigAtS:    envInt("TRIGGER_AT_S", 0),
		trigS:      envInt("TRIGGER_S", 0),
		trigFactor: float64(envInt("TRIGGER_FACTOR_X10", 30)) / 10,
		killAtS:    envInt("KILL_AT_S", 0),
		arrivals:   strings.ToLower(envStr("ARRIVALS", "const")),
		seed:       int64(envInt("SEED", 1)),
	}
	if c.arrivals != "const" && c.arrivals != "poisson" {
		log.Fatalf("ARRIVALS=%q must be const or poisson", c.arrivals)
	}
	if v := os.Getenv("RATE_PER_SEC"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			c.ratePS = f
		}
	}
	log.Printf("config %s", c)

	if err := run(c); err != nil {
		log.Fatalf("failed: %v", err)
	}
}

func run(c cfg) error {
	cl, err := client.Dial(client.Options{HostPort: c.hostport, Logger: quietLog{}})
	if err != nil {
		return fmt.Errorf("dial %s: %w", c.hostport, err)
	}
	defer cl.Close()

	w := worker.New(cl, c.taskQueue, worker.Options{
		MaxConcurrentActivityExecutionSize: c.slots,
	})
	w.RegisterWorkflowWithOptions(ZombieWorkflow, workflow.RegisterOptions{Name: workflowName})
	w.RegisterActivityWithOptions(DownstreamActivity, activity.RegisterOptions{Name: activityName})
	if err := w.Start(); err != nil {
		return fmt.Errorf("worker start: %w", err)
	}
	defer w.Stop()

	// The deployed function, read once before any load so L(16) is on the record even if the run never saturates.
	if s, err := getStats(c.dsURL); err == nil {
		fmt.Printf("ZOMBIE_PROBE latency_at_16_ms=%.0f latency_at_14_ms=%.0f upstream_before_run_started=%d\n",
			s.Lat16, func() float64 {
				resp, e := http.Get(c.dsURL + "/probe?n=14")
				if e != nil {
					resp.Body.Close()
					return 0
				}
				var m map[string]float64
				_ = json.NewDecoder(resp.Body).Decode(&m)
				resp.Body.Close()
				return m["latency_ms"]
			}(), s.Started)
	} else {
		log.Printf("probe failed (will still measure): %v", err)
	}

	if c.holdN > 0 {
		if err := post(fmt.Sprintf("%s/hold?n=%d&ms=%d", c.dsURL, c.holdN, envInt("HOLD_MS", 0))); err != nil {
			log.Printf("hold: %v", err)
		} else {
			fmt.Printf("ZOMBIE_HOLD n=%d\n", c.holdN)
			defer func() { _ = post(c.dsURL + "/hold?n=0") }()
		}
	}

	wstart := time.Now()
	// Trigger: arm the service for TRIGGER_S at TRIGGER_AT_S, then disarm.
	if c.trigAtS > 0 && c.trigS > 0 {
		go func() {
			time.Sleep(time.Until(wstart.Add(time.Duration(c.trigAtS) * time.Second)))
			if err := post(fmt.Sprintf("%s/trigger?on=1&ms=%d", c.dsURL, c.trigS*1000)); err != nil {
				log.Printf("trigger on: %v", err)
			} else {
				fmt.Printf("ZOMBIE_TRIGGER on at_s=%d for_s=%d\n", c.trigAtS, c.trigS)
			}
			time.Sleep(time.Duration(c.trigS) * time.Second)
			if err := post(c.dsURL + "/trigger?on=0"); err != nil {
				log.Printf("trigger off: %v", err)
			} else {
				fmt.Printf("ZOMBIE_TRIGGER off at_s=%d\n", c.trigAtS+c.trigS)
			}
		}()
	}

	// The kill switch: from KILL_AT_S the service answers instantly, so a latched cell's attempts complete inside
	// their deadline and the queue can drain. It is the bench's m-kill arm on the cluster.
	if c.killAtS > 0 {
		go func() {
			time.Sleep(time.Until(wstart.Add(time.Duration(c.killAtS) * time.Second)))
			if err := post(fmt.Sprintf("%s/kill?after_ms=1", c.dsURL)); err != nil {
				log.Printf("kill: %v", err)
			} else {
				fmt.Printf("ZOMBIE_KILL at_s=%d\n", c.killAtS)
			}
		}()
	}

	// Per-second series: the downstream's own numbers plus the worker's ledger, so a reader can see both the
	// service's latency and what the worker thought it was doing.
	stopSample := make(chan struct{})
	var samplerDone sync.WaitGroup
	samplerDone.Add(1)
	go func() {
		defer samplerDone.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopSample:
				return
			case <-t.C:
				s, err := getStats(c.dsURL)
				if err != nil {
					continue
				}
				fmt.Printf("SERIES t=%.0f inflight=%d lat50=%.0f lat99=%.0f ds_started=%d ds_done=%d ds_cancelled=%d offered=%d attempts=%d accepted=%d discarded=%d\n",
					time.Since(wstart).Seconds(), s.Inflight, s.P50, s.P99, s.Started, s.Done, s.Cancel,
					ctr.offered.Load(), ctr.attempts.Load(), ctr.accepted.Load(), ctr.discarded.Load())
			}
		}
	}()

	period := time.Duration(float64(time.Second) / c.ratePS)
	end := wstart.Add(time.Duration(c.runS) * time.Second)
	rng := rand.New(rand.NewSource(c.seed))
	next := wstart
	var gapN int
	var gapSum time.Duration
	for i := 0; ; i++ {
		if next.After(end) {
			break
		}
		if d := time.Until(next); d > 0 {
			time.Sleep(d)
		}
		id := fmt.Sprintf("zb-%06d-%d", i, time.Now().UnixNano())
		_, err := cl.ExecuteWorkflow(context.Background(), client.StartWorkflowOptions{
			ID: id, TaskQueue: c.taskQueue,
			WorkflowExecutionTimeout: time.Duration(c.runS+c.drainS) * time.Second,
		}, workflowName, id, c.stcMs, c.maxAttempt)
		if err != nil {
			log.Printf("start %s: %v", id, err)
			continue
		}
		ctr.offered.Add(1)
		gap := period
		if c.arrivals == "poisson" {
			gap = time.Duration(-math.Log(1-rng.Float64()) * float64(period))
			if gap < time.Millisecond {
				gap = time.Millisecond // two arrivals in one millisecond are not distinguishable to the service
			}
		}
		gapN++
		gapSum += gap
		next = next.Add(gap)
	}

	// Drain: wait for the in-flight work to finish or the drain window to close.
	time.Sleep(time.Duration(c.drainS) * time.Second)
	close(stopSample)
	samplerDone.Wait()

	fin, _ := getStats(c.dsURL)
	ctr.lastErr.Lock()
	lastErr := ctr.err
	ctr.lastErr.Unlock()
	meanGap := 0.0
	if gapN > 0 {
		meanGap = float64(gapSum.Milliseconds()) / float64(gapN)
	}
	fmt.Printf("ZOMBIE_RESULT %s offered=%d gaps=%d gap_mean_ms=%.0f attempts=%d accepted=%d discarded=%d drain_s=%d "+
		"ds_started=%d ds_done=%d ds_cancelled=%d ds_peak=%d ds_inflight_end=%d ds_p50_ms=%.0f ds_p99_ms=%.0f err=%q\n",
		c, ctr.offered.Load(), gapN, meanGap, ctr.attempts.Load(), ctr.accepted.Load(), ctr.discarded.Load(), c.drainS,
		fin.Started, fin.Done, fin.Cancel, fin.Peak, fin.Inflight, fin.P50, fin.P99, lastErr)
	return nil
}

type quietLog struct{}

func (quietLog) Debug(string, ...interface{}) {}
func (quietLog) Info(string, ...interface{})  {}
func (quietLog) Warn(string, ...interface{})  {}
func (quietLog) Error(string, ...interface{}) {}
