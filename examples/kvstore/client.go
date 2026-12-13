package kvstore

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lawRathod/GoDES/seed"
)

type outcome uint8

const (
	open outcome = iota
	succeeded
	failed
)

// request is one client write. The tracker owns the exactly-once outcome;
// duplicate attempts are allowed to finish concurrently on purpose, because
// that is the window the race bug lives in.
type request struct {
	id        uint64
	key       string
	value     string
	offeredAt time.Time
	deadline  time.Time

	// The correct finish path serializes on the client's finishMu. The buggy
	// path reads and writes these fields without it: a check-then-act race.
	outcome  outcome
	outcomes int
	done     chan struct{}

	attempts int
	retry    chan struct{}
}

func (r *request) terminal() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

type outcomeEvent struct {
	id uint64
	ok bool
	at time.Time
}

// client is the open-loop workload. It offers requests on a seeded exponential
// schedule and runs each request's attempts with a per-attempt timeout, a
// retry discipline and a terminal TTL. It never sends more than
// MaxInFlightAttempts at once, so a no-backoff arm is a storm, not a fork bomb.
type client struct {
	cfg  Config
	sys  *System
	root uint64

	offered  atomic.Int64
	ok       atomic.Int64
	goodput  atomic.Int64
	failed   atomic.Int64
	attempts atomic.Int64
	retries  atomic.Int64

	leaderMu sync.Mutex
	leader   string

	ackedMu sync.Mutex
	acked   map[uint64]ackedWrite

	jobs      chan *request
	active    sync.WaitGroup
	workers   sync.WaitGroup
	attemptWG sync.WaitGroup

	events     chan outcomeEvent
	eventsDone chan struct{}
	eventMu    sync.Mutex
	eventTail  []outcomeEvent

	latMu sync.Mutex
	lats  []int64

	backoffMu sync.Mutex
	backoff   seed.RNG

	finishMu sync.Mutex
	nextID   atomic.Uint64
	nextNode atomic.Uint64

	reqsMu sync.Mutex
	reqs   []*request

	begin      time.Time
	cancel     chan struct{}
	cancelOnce sync.Once
}

type ackedWrite struct {
	Key   string
	Value string
}

func newClient(sys *System) *client {
	c := &client{
		cfg:        sys.cfg,
		sys:        sys,
		root:       uint64(sys.seed),
		jobs:       make(chan *request, 8192),
		events:     make(chan outcomeEvent, 4096),
		eventsDone: make(chan struct{}),
		cancel:     make(chan struct{}),
		acked:      map[uint64]ackedWrite{},
		backoff:    seed.NewSubstreamRNG(uint64(sys.seed), "kvstore.backoff"),
	}
	go c.collector()
	for i := 0; i < sys.cfg.MaxInFlightAttempts; i++ {
		c.workers.Add(1)
		go c.worker()
	}
	return c
}

func (c *client) collector() {
	defer close(c.eventsDone)
	for ev := range c.events {
		c.eventMu.Lock()
		c.eventTail = append(c.eventTail, ev)
		if len(c.eventTail) > 16 {
			c.eventTail = c.eventTail[len(c.eventTail)-16:]
		}
		c.eventMu.Unlock()
	}
}

// startPacer offers requests until OfferUntilMs. Arrivals are exponential,
// paced independently of completion: that is what makes the workload open
// loop and lets a backlog build.
func (c *client) startPacer() {
	rng := seed.NewSubstreamRNG(c.root, "kvstore.arrivals")
	meanMs := 1000.0 / float64(c.cfg.RatePerSec)
	for {
		u := rng.Float64()
		if u >= 1 {
			u = 1 - 1e-12
		}
		wait := -math.Log(1-u) * meanMs
		at := time.Since(c.begin).Milliseconds() + int64(wait)
		if at >= int64(c.cfg.OfferUntilMs) {
			return
		}
		if wait > 0 {
			time.Sleep(time.Duration(wait * float64(time.Millisecond)))
		}
		c.offer()
	}
}

// startBurst adds a fixed number of arrivals in a declared window. It uses a
// separate substream, so changing the burst never shifts the baseline's draws.
func (c *client) startBurst() {
	if !c.cfg.BurstDeclared() {
		return
	}
	for time.Since(c.begin).Milliseconds() < int64(c.cfg.BurstAtMs) {
		time.Sleep(time.Millisecond)
	}
	gap := time.Duration(c.cfg.BurstForMs) * time.Millisecond / time.Duration(c.cfg.BurstRequests)
	for i := 0; i < c.cfg.BurstRequests; i++ {
		c.offer()
		if gap > 0 {
			time.Sleep(gap)
		}
	}
}

// startStorm is the no-backoff bug's second half: retries are re-presented
// without waiting for the previous answer and without a cap. One goroutine
// makes the flood's order and size a function of the seed; the server's bounded
// queue turns it into stale work for every other client.
func (c *client) startStorm() {
	n := c.cfg.StormWrites
	if c.cfg.StormPerBurst > 0 {
		n = c.cfg.StormPerBurst * c.cfg.BurstRequests
	}
	if n <= 0 {
		return
	}
	for time.Since(c.begin).Milliseconds() < int64(c.cfg.BurstAtMs) {
		select {
		case <-c.cancel:
			return
		case <-time.After(time.Millisecond):
		}
	}
	for i := 0; i < n; i++ {
		id := uint64(1)<<40 | uint64(i+1)
		c.sendStorm(id)
		select {
		case <-c.cancel:
			return
		case <-time.After(time.Duration(c.cfg.StormEveryMs) * time.Millisecond):
		}
	}
}

// sendStorm hands the request to the server and closes without reading the
// answer. The server still pays the apply service time; that is the stale work
// a retry storm creates.
func (c *client) sendStorm(id uint64) {
	target := c.target()
	if target == "" {
		return
	}
	timeout := time.Duration(c.cfg.AttemptTimeoutMs) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	req := rpcRequest{Op: "put", From: "storm", ID: id, Key: fmt.Sprintf("storm-%06d", id), Value: "storm", DeadlineMs: time.Now().Add(timeout).UnixMilli()}
	_ = json.NewEncoder(conn).Encode(req)
	_ = conn.Close()
}

func (c *client) offer() {
	id := c.nextID.Add(1)
	r := &request{
		id:        id,
		key:       fmt.Sprintf("key-%06d", id),
		value:     fmt.Sprintf("value-%06d", id),
		offeredAt: time.Now(),
		deadline:  time.Now().Add(time.Duration(c.cfg.RequestTTLMs) * time.Millisecond),
		done:      make(chan struct{}, 1),
		retry:     make(chan struct{}, 1),
	}

	c.reqsMu.Lock()
	c.reqs = append(c.reqs, r)
	c.reqsMu.Unlock()
	c.offered.Add(1)
	c.active.Add(1)
	c.jobs <- r
}

// worker is one client slot. Requests are served in the order they were
// offered, one attempt at a time, so the workload's event order is a function
// of the seed rather than of goroutine scheduling.
func (c *client) worker() {
	defer c.workers.Done()
	for {
		select {
		case <-c.cancel:
			return
		case r := <-c.jobs:
			c.drive(r)
			c.active.Done()
		}
	}
}

// drive is one request's lifetime: one attempt at a time, then the retry
// discipline decides when the next one starts.
func (c *client) drive(r *request) {
	if c.cfg.HedgeMs > 0 || c.cfg.BugRace {
		c.driveHedged(r)
		return
	}
	for {
		select {
		case <-c.cancel:
			if r.attempts == 0 {
				c.finish(r, false)
			}
			return
		default:
		}
		if r.terminal() {
			return
		}
		if !time.Now().Before(r.deadline) {
			c.finish(r, false)
			return
		}
		r.attempts++
		c.attempts.Add(1)
		ok := c.attempt(r)
		if ok {
			c.finish(r, true)
			return
		}
		c.retries.Add(1)
		delay := c.cfg.RetryDelay(r.attempts, c.drawBackoff)
		if c.cfg.BugRetryBackoff {
			// No exponential backoff. A small fixed floor keeps the retry
			// loop schedulable and gives each request a distinct timer, so the
			// storm's event order is a function of the seed.
			delay = 10*time.Millisecond + time.Duration(r.id%13)*time.Millisecond
		}
		if delay > 0 {
			select {
			case <-c.cancel:
				return
			case <-r.done:
				return
			case <-time.After(delay):
			}
		}
	}
}

// drawBackoff is one seeded full-jitter draw. The mutex is the RNG's, not the
// request's: the schedule stays a pure function of the seed.
func (c *client) drawBackoff() float64 {
	c.backoffMu.Lock()
	defer c.backoffMu.Unlock()
	return c.backoff.Float64()
}

// driveHedged is the race cell's driver: after HedgeMs it launches a second
// attempt for the same request while the first is still in flight. Two
// attempts can therefore finish concurrently, which is the check-then-act
// window the race bug lives in.
func (c *client) driveHedged(r *request) {
	for {
		select {
		case <-c.cancel:
			return
		default:
		}
		if r.terminal() {
			return
		}
		if !time.Now().Before(r.deadline) {
			c.finish(r, false)
			return
		}
		var wg sync.WaitGroup
		launch := func() {
			wg.Add(1)
			r.attempts++
			c.attempts.Add(1)
			go func() {
				defer wg.Done()
				if c.attempt(r) {
					c.finish(r, true)
				}
			}()
		}
		launch()
		if c.cfg.HedgeMs <= 0 {
			// The race cell wants both attempts in flight together; the handoff
			// window is only observable when their finishes overlap.
			if !r.terminal() {
				launch()
			}
		} else {
			select {
			case <-r.done:
				wg.Wait()
				return
			case <-c.cancel:
				wg.Wait()
				return
			case <-time.After(time.Duration(c.cfg.HedgeMs) * time.Millisecond):
				if !r.terminal() {
					launch()
				}
			}
		}
		select {
		case <-r.done:
			wg.Wait()
			return
		case <-c.cancel:
			wg.Wait()
			return
		case <-time.After(time.Duration(c.cfg.AttemptTimeoutMs) * time.Millisecond):
		}
		wg.Wait()
		if r.terminal() {
			return
		}
		delay := c.cfg.RetryDelay(r.attempts, c.drawBackoff)
		if delay > 0 {
			select {
			case <-r.done:
				return
			case <-c.cancel:
				return
			case <-time.After(delay):
			}
		}
	}
}

// attempt performs one put and reports whether it was acknowledged. The
// worker's single attempt is the admission unit; a refusal is cheap, so a
// retry storm is measured by how fast the client re-presents refused work.
func (c *client) attempt(r *request) bool {
	target := c.target()
	if target == "" {
		return false
	}
	timeout := time.Duration(c.cfg.AttemptTimeoutMs) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		c.noteTargetFailure(target)
		return false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	deadline := time.Now().Add(timeout)
	if r.deadline.Before(deadline) {
		deadline = r.deadline
	}
	req := rpcRequest{Op: "put", From: "client", ID: r.id, Key: r.key, Value: r.value, DeadlineMs: deadline.UnixMilli()}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return false
	}
	var resp rpcResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		c.noteTargetFailure(target)
		return false
	}
	if resp.Leader != "" {
		c.setLeader(resp.Leader)
	}
	if resp.Success {
		return true
	}
	return false
}

func (c *client) finish(r *request, ok bool) {
	if c.cfg.BugRace {
		// The planted bug: the check and the act are not one critical section.
		// The check reads open, then Gosched yields before the write. A hedged
		// pair whose attempts finish together can both pass the check. This is
		// a scheduling-sensitive demo, not a PCT-only proof; see the README.
		if r.outcome != open {
			return
		}
		c.events <- outcomeEvent{id: r.id, ok: ok, at: time.Now()}
		runtime.Gosched()
		r.outcome = succeeded
		if !ok {
			r.outcome = failed
		}
		r.outcomes++
		lat := time.Since(r.offeredAt).Milliseconds()
		c.recordOutcome(ok, lat)
		if ok {
			c.recordAck(r.id, r.key, r.value)
		}
		c.addLatency(lat)
		select {
		case r.done <- struct{}{}:
		default:
		}
		return
	}

	c.finishMu.Lock()
	defer c.finishMu.Unlock()
	if r.outcome != open {
		return
	}
	c.events <- outcomeEvent{id: r.id, ok: ok, at: time.Now()}
	if ok {
		r.outcome = succeeded
	} else {
		r.outcome = failed
	}
	r.outcomes = 1
	lat := time.Since(r.offeredAt).Milliseconds()
	c.recordOutcome(ok, lat)
	if ok {
		c.recordAck(r.id, r.key, r.value)
	}
	c.addLatency(lat)
	select {
	case r.done <- struct{}{}:
	default:
	}
}

// recordOutcome counts a terminal outcome. goodput is useful completions:
// a success slower than the SLO is still a success, but it does not count as
// recovered service.
func (c *client) recordOutcome(ok bool, latencyMs int64) {
	if !ok {
		c.failed.Add(1)
		return
	}
	c.ok.Add(1)
	if latencyMs <= int64(c.cfg.SLOMs) {
		c.goodput.Add(1)
	}
}

func (c *client) target() string {
	leader := c.leaderName()
	if leader != "" {
		if addr, ok := addrOf(leader); ok {
			return addr
		}
	}
	// No hint: spread discovery over the nodes deterministically.
	n := int(c.nextNode.Add(1)-1) % NodeCount
	return Addrs[n]
}

func (c *client) leaderName() string {
	c.leaderMu.Lock()
	defer c.leaderMu.Unlock()
	return c.leader
}

func (c *client) setLeader(name string) {
	if name == "" {
		return
	}
	if _, ok := addrOf(name); !ok {
		return
	}
	c.leaderMu.Lock()
	c.leader = name
	c.leaderMu.Unlock()
}

func (c *client) noteTargetFailure(target string) {
	c.leaderMu.Lock()
	if addr, ok := addrOf(c.leader); ok && addr == target {
		c.leader = ""
	}
	c.leaderMu.Unlock()
}

// discover asks each node, in order, whether it is a live leader. It is used
// for the final durability reads, which must not be confused with the load's
// own retries.
func (c *client) discover() (string, bool) {
	for _, name := range Names {
		resp, err := c.status(name)
		if err != nil {
			continue
		}
		if resp.IsLeader {
			c.setLeader(name)
			return name, true
		}
		if resp.Leader != "" {
			if _, ok := addrOf(resp.Leader); ok {
				c.setLeader(resp.Leader)
			}
		}
	}
	return "", false
}

func (c *client) status(name string) (rpcResponse, error) {
	addr, ok := addrOf(name)
	if !ok {
		return rpcResponse{}, fmt.Errorf("unknown node %q", name)
	}
	timeout := 20 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return rpcResponse{}, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(rpcRequest{Op: "status"}); err != nil {
		return rpcResponse{}, err
	}
	var resp rpcResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return rpcResponse{}, err
	}
	return resp, nil
}

// read asks the current leader for key, at most until deadline. It is the
// durability check's read path: missing is evidence, not an error.
func (c *client) read(key string, deadline time.Time) (value string, found bool, ok bool) {
	for time.Now().Before(deadline) {
		leader, has := c.discover()
		if has {
			addr, _ := addrOf(leader)
			timeout := 20 * time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			var d net.Dialer
			conn, err := d.DialContext(ctx, "tcp", addr)
			cancel()
			if err == nil {
				_ = conn.SetDeadline(time.Now().Add(timeout))
				_ = json.NewEncoder(conn).Encode(rpcRequest{Op: "get", Key: key})
				var resp rpcResponse
				if err := json.NewDecoder(conn).Decode(&resp); err == nil {
					_ = conn.Close()
					if resp.IsLeader || resp.Success {
						return resp.Value, resp.Found, true
					}
				} else {
					_ = conn.Close()
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return "", false, false
}

func (c *client) recordAck(id uint64, key, value string) {
	c.ackedMu.Lock()
	c.acked[id] = ackedWrite{Key: key, Value: value}
	c.ackedMu.Unlock()
}

func (c *client) ackedWrites() []struct {
	ID    uint64
	Key   string
	Value string
} {
	c.ackedMu.Lock()
	defer c.ackedMu.Unlock()
	out := make([]struct {
		ID    uint64
		Key   string
		Value string
	}, 0, len(c.acked))
	for id, w := range c.acked {
		out = append(out, struct {
			ID    uint64
			Key   string
			Value string
		}{id, w.Key, w.Value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (c *client) addLatency(ms int64) {
	c.latMu.Lock()
	c.lats = append(c.lats, ms)
	c.latMu.Unlock()
}

// takeLatencies drains the interval's samples and returns their p99.
func (c *client) takeLatencies() (int64, bool) {
	c.latMu.Lock()
	defer c.latMu.Unlock()
	if len(c.lats) == 0 {
		return 0, false
	}
	xs := append([]int64(nil), c.lats...)
	c.lats = c.lats[:0]
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	i := int(math.Ceil(0.99*float64(len(xs)))) - 1
	if i < 0 {
		i = 0
	}
	return xs[i], true
}

// cancelAll freezes the workload at the horizon. Workers exit, requests still
// queued get a terminal failure (they never had a chance), and a request with
// attempts but no outcome stays in flight rather than becoming a loss.
func (c *client) cancelAll() {
	c.cancelOnce.Do(func() {
		close(c.cancel)
		c.workers.Wait()
		close(c.jobs)
		for r := range c.jobs {
			c.finish(r, false)
			c.active.Done()
		}
		c.active.Wait()
		c.attemptWG.Wait()
	})
}

func (c *client) stop() {
	c.cancelAll()
	close(c.events)
	<-c.eventsDone
}

// snapshot is the consistent view the checks read after the load stops.
type clientSnapshot struct {
	Offered  int64
	OK       int64
	Goodput  int64
	Failed   int64
	Attempts int64
	Retries  int64
	Reqs     []requestView
	Acked    []struct {
		ID    uint64
		Key   string
		Value string
	}
}

type requestView struct {
	ID       uint64
	Outcome  outcome
	Outcomes int
	Attempts int
}

func (c *client) snapshot() clientSnapshot {
	c.reqsMu.Lock()
	reqs := append([]*request(nil), c.reqs...)
	c.reqsMu.Unlock()
	snap := clientSnapshot{
		Offered:  c.offered.Load(),
		OK:       c.ok.Load(),
		Goodput:  c.goodput.Load(),
		Failed:   c.failed.Load(),
		Attempts: c.attempts.Load(),
		Retries:  c.retries.Load(),
		Acked:    c.ackedWrites(),
	}
	for _, r := range reqs {
		snap.Reqs = append(snap.Reqs, requestView{ID: r.id, Outcome: r.outcome, Outcomes: r.outcomes, Attempts: r.attempts})
	}
	sort.Slice(snap.Reqs, func(i, j int) bool { return snap.Reqs[i].ID < snap.Reqs[j].ID })
	return snap
}
