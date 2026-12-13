package temporal

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
	"go.temporal.io/sdk/activity"
	sdktemporal "go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// The two activity variants. `zombie` is a client that does not observe cancellation, which is what every
// blocking HTTP/SQL client does; `aware` passes the activity context down and returns when it is cancelled.
const (
	variantZombie = "zombie"
	variantAware  = "aware"
	// workloadDownstream is the registry key and the arm's name.
	workloadDownstream = "downstream"
	// The service-time models. fixed is the default: a call lasts exactly latency. exp draws the
	// call's service time from an exponential whose mean is that latency.
	serviceFixed = "fixed"
	serviceExp   = "exp"
	// defaultDownstreamStcMs is the arm's StartToClose when the world pins none: 1.3 x L0, so a healthy
	// control's attempt (one service time) is below its deadline with margin.
	defaultDownstreamStcMs = 10_400
	// downstreamLatencyWindow is how many recent service times the percentiles are read from.
	downstreamLatencyWindow = 512
	// downstreamWindowMs is the bucket the arm's own summary reports.
	downstreamWindowMs = 10_000
)

// DownstreamWorld is the service the behaviour calls, and the trigger it is subjected to. Every field is a
// world axis: it is pinned per cell, recorded in the row's `world`, and printed in the run's identity.
type DownstreamWorld struct {
	// Concurrency is c: how many requests the service serves at its base latency. Above it, latency grows
	// with the number of requests in flight -- which is the queue in front of the service.
	Concurrency int `json:"concurrency"`
	// LatencyMs is L0, the base service time, in milliseconds.
	LatencyMs  int64   `json:"latency_ms"`
	Growth     float64 `json:"growth"`
	SlowAtMs   int64   `json:"slow_at_ms,omitempty"`
	SlowMs     int64   `json:"slow_ms,omitempty"`
	SlowFactor float64 `json:"slow_factor,omitempty"`
	// Variant names the activity variant: zombie or aware.
	Variant string `json:"variant"`
	// Service is the service-time model: fixed (the default) makes the call last exactly latency,
	// exp draws it from an exponential whose mean is latency, from the run seed's own substream.
	Service string `json:"service,omitempty"`
	// MaxAttempts is the activity RetryPolicy's MaximumAttempts, and zero leaves the policy to the server's
	// default (unlimited: common/retrypolicy/retry_policy.go:76-81). One is the P6 remedy.
	MaxAttempts int32 `json:"max_attempts,omitempty"`
	KillAtMs    int64 `json:"kill_at_ms,omitempty"`
}

// withDefaults fills the arm's declared world where the pins left a field zero.
func (w DownstreamWorld) withDefaults() DownstreamWorld {
	if w.Concurrency <= 0 {
		w.Concurrency = 3
	}
	if w.LatencyMs <= 0 {
		w.LatencyMs = 8000
	}
	if w.Growth <= 0 {
		w.Growth = 3
	}
	if w.SlowFactor <= 0 {
		w.SlowFactor = 3
	}
	if w.Variant == "" {
		w.Variant = variantZombie
	}
	if w.Service == "" {
		w.Service = serviceFixed
	}
	if w.SlowAtMs > 0 && w.SlowMs <= 0 {
		w.SlowMs = 15_000
	}
	return w
}

// String renders the world, so it travels in the run's identity.
func (w DownstreamWorld) String() string {
	out := fmt.Sprintf("ds=%s/c%d/l0_%dms/growth_%.1f", w.Variant, w.Concurrency, w.LatencyMs, w.Growth)
	if w.Service == serviceExp {
		// Only when non-default, so every envelope recorded before this axis existed stays
		// byte-identical.
		out += "/service=exp"
	}
	if w.MaxAttempts > 0 {
		out += fmt.Sprintf("/max_attempts=%d", w.MaxAttempts)
	}
	if w.SlowAtMs > 0 {
		out += fmt.Sprintf("/slow_at_%dms_for_%dms_x%.1f", w.SlowAtMs, w.SlowMs, w.SlowFactor)
	} else {
		out += "/no_trigger"
	}
	if w.KillAtMs > 0 {
		out += fmt.Sprintf("/kill_at_%dms", w.KillAtMs)
	}
	return out
}

// latency is the service time this many requests in flight buys, at run-relative instant atMs. It is a pure
// function of the world and the in-flight count, so two runs of one world cannot disagree about it.
func (w DownstreamWorld) latency(atMs int64, inFlight int) int64 {
	if w.KillAtMs > 0 && atMs >= w.KillAtMs {
		// The switch's whole point: the call answers at once, so the attempt returns inside its deadline.
		return 0
	}
	l := float64(w.LatencyMs)
	if inFlight > w.Concurrency && w.Concurrency > 0 {
		l *= math.Pow(float64(inFlight)/float64(w.Concurrency), w.Growth)
	}
	if w.triggerArmed(atMs) {
		l *= w.SlowFactor
	}
	return int64(l)
}

// triggerArmed reports whether the trigger window covers atMs.
func (w DownstreamWorld) triggerArmed(atMs int64) bool {
	return w.SlowAtMs > 0 && atMs >= w.SlowAtMs && atMs < w.SlowAtMs+w.SlowMs
}

// downstreamPoint is one sampling instant of the arm's own series, in run-relative milliseconds.
type downstreamPoint struct {
	AtMs        int64 `json:"at_ms"`
	Attempts    int   `json:"attempts"`
	Goodput     int   `json:"goodput"`
	Throughput  int   `json:"throughput"`
	ZombieSlots int   `json:"zombie_slots"`
	InFlight    int   `json:"in_flight"`
	P50Ms       int64 `json:"p50_ms"`
	P99Ms       int64 `json:"p99_ms"`
	Delayed     int   `json:"requests_delayed"`
}

// downstreamSnapshot is the gauge read at a sampling instant.
type downstreamSnapshot struct {
	Attempts    int
	Goodput     int
	Throughput  int
	ZombieSlots int
	InFlight    int
	P50Ms       int64
	P99Ms       int64
}

// downstreamSim is one run's model of the service, plus the counts that separate throughput from goodput.
type downstreamSim struct {
	token string
	world DownstreamWorld
	// remote says the service runs on its own node, so each call is a request
	// over the simulated network instead of an in-process function call.
	remote bool

	mu          sync.Mutex
	inFlight    int
	peak        int
	requests    int
	delayed     int
	completions int

	live      map[uint64]time.Time
	nextID    uint64
	attempts  int
	accepted  int
	discarded int
	retries   int
	policy    string
	// rng is the service-time substream. Draws happen under mu, in call order, so the sequence is a
	// pure function of the run seed and the number of calls before it.
	rng          seed.RNG
	lastAttempts int

	latencies []float64
	points    []downstreamPoint
}

// downstreamHub is this process's service, reset per run in Build beside the ledger. One bubble per process
// means one live run per process, and the token keeps a previous run's late activity out of this run's counts.
var downstreamHub *downstreamSim

func newDownstreamSim(token string, w DownstreamWorld, runSeed int64) *downstreamSim {
	return &downstreamSim{
		token: token,
		world: w,
		live:  map[uint64]time.Time{},
		rng:   seed.NewSubstreamRNG(uint64(runSeed), "temporal.downstream.service"),
	}
}

// downstreamFor is the hub this run's activities may write to, or nil for a token that is not the current run.
func downstreamFor(token string) *downstreamSim {
	d := downstreamHub
	if d == nil || token != d.token {
		return nil
	}
	return d
}

// begin registers one attempt, keyed by its deadline: an attempt whose deadline has passed but which has not
// returned is a ZOMBIE SLOT, and the gauge is read from this map.
func (d *downstreamSim) begin(deadline time.Time, info activity.Info) uint64 {
	policy := ""
	if info.RetryPolicy != nil {
		p := info.RetryPolicy
		policy = fmt.Sprintf("initial=%s/backoff=%.2f/max_interval=%s/max_attempts=%d",
			p.InitialInterval, p.BackoffCoefficient, p.MaximumInterval, p.MaximumAttempts)
	}
	return d.beginAt(deadline, int32(info.Attempt), policy)
}

// beginAt is begin with the attempt's facts already in their wire form: the
// downstream service on its own node receives them from the worker, and has
// no activity.Info to read.
func (d *downstreamSim) beginAt(deadline time.Time, attempt int32, policy string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nextID++
	id := d.nextID
	d.live[id] = deadline
	d.attempts++
	if attempt > 1 {
		d.retries++
	}
	if d.policy == "" && policy != "" {
		d.policy = policy
	}
	return id
}

// end closes one attempt. discarded means its result will not be accepted: the deadline had already passed
// when the function returned, which is exactly the test the SDK itself applies before responding.
func (d *downstreamSim) end(id uint64, discarded bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.live, id)
	if discarded {
		d.discarded++
		return
	}
	d.accepted++
}

// call spends the service time and returns the observed latency in milliseconds.
func (d *downstreamSim) call(obey bool, ctx context.Context, atMs int64) int64 {
	wait := d.spend(atMs)
	start := time.Now()
	if obey {
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
		}
	} else {
		time.Sleep(wait)
	}
	took := time.Since(start).Milliseconds()
	d.spent(took)
	return took
}

// spend admits one request to the service and draws the time it will take. It
// is the half of call that must happen on the service's own node in the
// multi-node layout: the in-flight count, the trigger and the seeded draw.
func (d *downstreamSim) spend(atMs int64) time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inFlight++
	if d.inFlight > d.peak {
		d.peak = d.inFlight
	}
	d.requests++
	if d.world.triggerArmed(atMs) {
		d.delayed++
	}
	meanMs := d.world.latency(atMs, d.inFlight)
	wait := time.Duration(meanMs) * time.Millisecond
	if d.world.Service == serviceExp {
		wait = d.exponential(meanMs)
	}
	return wait
}

// spent closes one admitted request, recording the latency it observed.
func (d *downstreamSim) spent(took int64) {
	d.mu.Lock()
	d.inFlight--
	d.completions++
	d.latencies = append(d.latencies, float64(took))
	if len(d.latencies) > downstreamLatencyWindow {
		d.latencies = d.latencies[len(d.latencies)-downstreamLatencyWindow:]
	}
	d.mu.Unlock()
}

// exponential draws one service time with the given mean. The caller holds d.mu, so the draw is in call
// order. It reports milliseconds, floored at one so a draw cannot be a busy-loop's zero.
func (d *downstreamSim) exponential(meanMs int64) time.Duration {
	if meanMs <= 0 || d.rng == nil {
		return 0
	}
	ms := -math.Log(1-d.rng.Float64()) * float64(meanMs)
	if ms < 1 {
		ms = 1
	}
	return time.Duration(ms) * time.Millisecond
}

// observe records one sampling instant: the run's own 1 s gauge, read at the bench's own cadence (100 ms, so
// finer than the brief asks) and kept as a series so a reader never has to take a number on trust.
func (d *downstreamSim) observe(atMs int64) {
	snap := d.gauge()
	d.mu.Lock()
	attempts := snap.Attempts - d.lastAttempts
	d.lastAttempts = snap.Attempts
	d.points = append(d.points, downstreamPoint{
		AtMs: atMs, Attempts: attempts, Goodput: snap.Goodput, Throughput: snap.Throughput,
		ZombieSlots: snap.ZombieSlots, InFlight: snap.InFlight, P50Ms: snap.P50Ms, P99Ms: snap.P99Ms,
		Delayed: d.delayed,
	})
	d.mu.Unlock()
}

// gauge is the instant's reading: the two counters, and the slots held by attempts the server has already
// timed out.
func (d *downstreamSim) gauge() downstreamSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	zombies := 0
	for _, deadline := range d.live {
		if !deadline.IsZero() && now.After(deadline) {
			zombies++
		}
	}
	p50, p99 := percentiles(d.latencies)
	return downstreamSnapshot{
		Attempts: d.attempts, Goodput: d.accepted, Throughput: d.accepted + d.discarded,
		ZombieSlots: zombies, InFlight: d.inFlight, P50Ms: p50, P99Ms: p99,
	}
}

// percentiles returns the 50th and 99th of the recent service times, in milliseconds.
func percentiles(v []float64) (int64, int64) {
	if len(v) == 0 {
		return 0, 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	at := func(q float64) int64 {
		i := int(q * float64(len(s)-1))
		return int64(s[i])
	}
	return at(0.50), at(0.99)
}

// DownstreamActivity is the one body both variants share: call the service once, and report how long it took.
// The variant changes only the CONTEXT the call is made with, which is the whole mechanism under test.
func DownstreamActivity(ctx context.Context, token, variant string) (int64, error) {
	info := activity.GetInfo(ctx)
	d := downstreamFor(token)
	if d == nil {
		// A previous run's attempt, finishing late. It must not touch this run's counters.
		return 0, nil
	}
	if d.remote {
		return d.callRemote(ctx, token, variant, info)
	}
	id := d.begin(info.Deadline, info)
	obey := variant == variantAware
	callCtx := ctx
	if !obey {
		// NOT derived from the activity context: a blocking client that never learned the call could be
		// cancelled. context.WithoutCancel has no Done channel at all, so nothing can cut the wait short.
		callCtx = context.WithoutCancel(ctx)
	}
	took := d.call(obey, callCtx, time.Since(runEpoch).Milliseconds())
	// The same test the SDK applies after the function returns: a cancelled-or-expired context means the
	// result is discarded and no response is sent.
	d.end(id, ctx.Err() != nil)
	return took, nil
}

// downstreamRequest is one call to the downstream service over the simulated
// network. DeadlineMs is the time left on the attempt's deadline, measured on
// the caller's clock, so a node clock offset cannot stretch or shrink it.
type downstreamRequest struct {
	Token      string `json:"token"`
	Variant    string `json:"variant"`
	Attempt    int32  `json:"attempt"`
	DeadlineMs int64  `json:"deadline_ms"`
	Policy     string `json:"policy,omitempty"`
}

type downstreamResponse struct {
	TookMs int64 `json:"took_ms"`
}

// startDownstreamService brings the downstream service up on its own node and
// returns the listener Stop closes. The accept loop and every connection's
// handler run labelled nodeDownstream, so the service's waits are the
// downstream node's waits in the timeline and a fault aimed at it reaches it.
func startDownstreamService() (net.Listener, error) {
	type ready struct {
		ln  net.Listener
		err error
	}
	up := make(chan ready, 1)
	go runner.WithNode(nodeDownstream, func() {
		ln, err := net.Listen("tcp", DownstreamAddress)
		if err != nil {
			up <- ready{err: err}
			return
		}
		up <- ready{ln: ln}
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveDownstream(conn)
		}
	})
	r := <-up
	if r.err != nil {
		return nil, fmt.Errorf("temporal: start downstream service: %w", r.err)
	}
	return r.ln, nil
}

// serveDownstream answers one attempt. The aware variant holds the connection
// open only while the activity context lives: closing it is the client giving
// up, which the handler sees as EOF and answers by aborting the service time.
// The zombie variant never closes early, so it holds its slot to the end --
// the behaviour the arm exists to measure.
func serveDownstream(conn net.Conn) {
	defer conn.Close()
	var req downstreamRequest
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	d := downstreamFor(req.Token)
	if d == nil {
		return
	}
	deadline := time.Now().Add(time.Duration(req.DeadlineMs) * time.Millisecond)
	id := d.beginAt(deadline, req.Attempt, req.Policy)
	obey := req.Variant == variantAware
	gone := make(chan struct{})
	if obey {
		go func() {
			var b [1]byte
			_, _ = conn.Read(b[:])
			close(gone)
		}()
	}
	wait := d.spend(time.Since(runEpoch).Milliseconds())
	start := time.Now()
	disconnected := false
	if obey {
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-gone:
			t.Stop()
			disconnected = true
		}
	} else {
		time.Sleep(wait)
	}
	took := time.Since(start).Milliseconds()
	d.spent(took)
	d.end(id, disconnected || time.Now().After(deadline))
	if disconnected {
		return
	}
	_ = json.NewEncoder(conn).Encode(downstreamResponse{TookMs: took})
}

// callRemote is the activity's half of a call to the downstream node. It sends
// the attempt's facts, waits for the service time, and for the aware variant
// hangs up when its context ends.
func (d *downstreamSim) callRemote(ctx context.Context, token, variant string, info activity.Info) (int64, error) {
	conn, err := net.Dial("tcp", DownstreamAddress)
	if err != nil {
		return 0, fmt.Errorf("downstream: dial %s: %w", DownstreamAddress, err)
	}
	defer conn.Close()
	policy := ""
	if info.RetryPolicy != nil {
		p := info.RetryPolicy
		policy = fmt.Sprintf("initial=%s/backoff=%.2f/max_interval=%s/max_attempts=%d",
			p.InitialInterval, p.BackoffCoefficient, p.MaximumInterval, p.MaximumAttempts)
	}
	req := downstreamRequest{
		Token:      token,
		Variant:    variant,
		Attempt:    int32(info.Attempt),
		DeadlineMs: time.Until(info.Deadline).Milliseconds(),
		Policy:     policy,
	}
	if err := json.NewEncoder(conn).Encode(&req); err != nil {
		return 0, fmt.Errorf("downstream: send: %w", err)
	}
	type reply struct {
		resp downstreamResponse
		err  error
	}
	got := make(chan reply, 1)
	go func() {
		var resp downstreamResponse
		err := json.NewDecoder(conn).Decode(&resp)
		got <- reply{resp: resp, err: err}
	}()
	start := time.Now()
	var r reply
	if variant == variantAware {
		select {
		case r = <-got:
		case <-ctx.Done():
			// The caller gave up. Closing the connection is what tells the
			// service to stop spending on an attempt nobody will accept.
			_ = conn.Close()
			<-got
			return time.Since(start).Milliseconds(), nil
		}
	} else {
		r = <-got
	}
	if r.err != nil {
		return 0, fmt.Errorf("downstream: reply: %w", r.err)
	}
	return r.resp.TookMs, nil
}

// DownstreamWorkflow runs exactly one downstream activity per workflow. The retry policy is left to the
// server's default unless the world pins MaximumAttempts, so the arm measures the deployed default.
func DownstreamWorkflow(ctx workflow.Context, token, variant string, stcMs int64, maxAttempts int32) (int64, error) {
	opts := workflow.ActivityOptions{StartToCloseTimeout: time.Duration(stcMs) * time.Millisecond}
	if maxAttempts > 0 {
		opts.RetryPolicy = &sdktemporal.RetryPolicy{MaximumAttempts: maxAttempts}
	}
	ctx = workflow.WithActivityOptions(ctx, opts)
	var op int64
	err := workflow.ExecuteActivity(ctx, DownstreamActivity, token, variant).Get(ctx, &op)
	return op, err
}

// registerDownstream registers the behaviour.
func registerDownstream(r worker.Registry) {
	r.RegisterWorkflow(DownstreamWorkflow)
	r.RegisterActivity(DownstreamActivity)
}

// downstreamStcMs is this world's StartToClose for the arm: the pin, or the arm's own default.
func (c Config) downstreamStcMs() int64 {
	if c.StartToCloseMs > 0 {
		return c.StartToCloseMs
	}
	return defaultDownstreamStcMs
}

// downstreamWindow is one bucket of the arm's summary: the counters' growth over the window, and the worst
// reading of each gauge in it.
type downstreamWindow struct {
	StartMs     int64 `json:"start_ms"`
	Goodput     int   `json:"goodput"`
	Throughput  int   `json:"throughput"`
	Discarded   int   `json:"discarded"`
	ZombieMax   int   `json:"zombie_slots_max"`
	InFlightMax int   `json:"in_flight_max"`
	P99MaxMs    int64 `json:"p99_max_ms"`
	Delayed     int   `json:"requests_delayed"`
}

// windowed folds the arm's series into fixed buckets, so the reply's per-window table is the record's own
// arithmetic rather than a reader's re-derivation.
func windowed(points []downstreamPoint, fromMs, toMs int64) []downstreamWindow {
	var out []downstreamWindow
	for start := fromMs; start < toMs; start += downstreamWindowMs {
		w := downstreamWindow{StartMs: start}
		var first, last *downstreamPoint
		for i := range points {
			p := &points[i]
			if p.AtMs < start || p.AtMs >= start+downstreamWindowMs {
				continue
			}
			if first == nil {
				first = p
			}
			last = p
			if p.ZombieSlots > w.ZombieMax {
				w.ZombieMax = p.ZombieSlots
			}
			if p.InFlight > w.InFlightMax {
				w.InFlightMax = p.InFlight
			}
			if p.P99Ms > w.P99MaxMs {
				w.P99MaxMs = p.P99Ms
			}
			w.Delayed = last.Delayed - first.Delayed
		}
		if first == nil || last == nil {
			continue
		}
		w.Goodput = last.Goodput - first.Goodput
		w.Throughput = last.Throughput - first.Throughput
		w.Discarded = w.Throughput - w.Goodput
		out = append(out, w)
	}
	return out
}

// downstreamEvidence is the arm's block of the run's record. It is present only for the arm that asked for it.
func (s *System) downstreamEvidence() any {
	d := downstreamHub
	if d == nil || s.behaviour.Name != workloadDownstream {
		return nil
	}
	d.mu.Lock()
	world := d.world
	attempts, accepted, discarded, retries, policy := d.attempts, d.accepted, d.discarded, d.retries, d.policy
	requests, delayed, completions, peak := d.requests, d.delayed, d.completions, d.peak
	points := append([]downstreamPoint(nil), d.points...)
	d.mu.Unlock()

	return map[string]any{
		"world":               world.String(),
		"concurrency":         world.Concurrency,
		"latency_ms":          world.LatencyMs,
		"growth":              world.Growth,
		"trigger_at_ms":       world.SlowAtMs,
		"trigger_ms":          world.SlowMs,
		"trigger_factor":      world.SlowFactor,
		"kill_at_ms":          world.KillAtMs,
		"variant":             world.Variant,
		"service":             world.Service,
		"max_attempts":        world.MaxAttempts,
		"server_retry_policy": policy,
		"start_to_close_ms":   s.cfg.downstreamStcMs(),
		"slots":               s.cfg.ActivityConcurrency,
		"attempts":            attempts,
		"goodput":             accepted,
		"discarded":           discarded,
		"throughput":          accepted + discarded,
		"retries":             retries,
		"requests":            requests,
		"requests_delayed":    delayed,
		"requests_completed":  completions,
		"peak_in_flight":      peak,
		"windows":             windowed(points, 0, s.runEndMs),
		"points":              decimate(points, 600),
	}
}

// decimate keeps at most n of the series' points, evenly spaced, so a 700 s horizon does not write 7 000 rows.
func decimate(points []downstreamPoint, n int) []downstreamPoint {
	if len(points) <= n {
		return points
	}
	step := float64(len(points)) / float64(n)
	out := make([]downstreamPoint, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, points[int(float64(i)*step)])
	}
	return out
}

// downstreamTriggerCheck is the inert-fault rule, as a check: a world that declares a trigger must show it
// reached the service. A cell whose trigger never delayed a request is void, not negative.
func (s *System) downstreamTriggerCheck() runner.Verdict {
	const name = "downstream_trigger_engaged"
	d := downstreamHub
	if d == nil || s.behaviour.Name != workloadDownstream {
		return runner.Verdict{Name: name, State: runner.Na, Detail: "this world runs no downstream service"}
	}
	d.mu.Lock()
	world, delayed := d.world, d.delayed
	d.mu.Unlock()
	if world.SlowAtMs <= 0 {
		return runner.Verdict{Name: name, State: runner.Na, Detail: "the world declares no trigger (control)"}
	}
	if delayed > 0 {
		return runner.Verdict{Name: name, State: runner.Pass,
			Detail: fmt.Sprintf("the trigger delayed %d requests over [%d ms, %d ms)", delayed, world.SlowAtMs, world.SlowAtMs+world.SlowMs)}
	}
	return runner.Verdict{Name: name, State: runner.Fail,
		Detail: fmt.Sprintf("the world declares a trigger at %d ms for %d ms and no request was delayed: the trigger is INERT, so this cell is void", world.SlowAtMs, world.SlowMs)}
}
