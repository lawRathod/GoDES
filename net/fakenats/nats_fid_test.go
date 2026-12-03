//go:build integration

// Task WP3 (Phase 5r-NATS-FID): the three FULL-STACK fidelity claim tests.
package fakenats

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tasqueue "github.com/lawRathod/tasqueue"
	natsjs "github.com/lawRathod/tasqueue/brokers/nats-js"
	inmemres "github.com/lawRathod/tasqueue/results/in-memory"
)

// Claim virtual-time constants.
const (
	bubbleTask  = "fid.task"
	bubbleQueue = "fid.queue"

	// fidClaimRepeats is the N=3 repeat convention shared by the stall-class
	// repro tests (prereg: "Verdict repeats at N = 3").
	fidClaimRepeats = 3

	fidClaim2ServiceMs = 400

	fidClaim3ServiceMs = 800

	fidClaim4FirstServiceMs = 600
	fidClaim4LaterServiceMs = 50

	// fidClaim4AckWaitMs is the claim-4 fake AckWait (nats-server default is
	// 30 s; 350 ms makes the redelivery observable inside the scenario).
	fidClaim4AckWaitMs = 350

	fidEventMsSlack = 20
)

type fidEnv struct {
	fake    *fakeConn
	srv     *tasqueue.Server
	results *inmemres.Results
	ctx     context.Context
	cancel  context.CancelFunc
}

// newFIDEnv builds a fresh full-stack claim environment with the given fake config.
func newFIDEnv(cfg fakeConfig) (*fidEnv, error) {
	runtime.GOMAXPROCS(1)
	fake := newFakeConnWith(cfg)
	nb := natsjs.NewWithConn(natsjs.Options{}, fake,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	res := inmemres.New()
	srv, err := tasqueue.NewServer(tasqueue.ServerOpts{
		Broker:  nb,
		Results: res,
	})
	if err != nil {
		return nil, fmt.Errorf("fid: NewServer: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &fidEnv{fake: fake, srv: srv, results: res, ctx: ctx, cancel: cancel}, nil
}

func (e *fidEnv) registerTask(handler func([]byte, tasqueue.JobCtx) error) error {
	return e.srv.RegisterTask(bubbleTask, handler,
		tasqueue.TaskOpts{Concurrency: 1, Queue: bubbleQueue})
}

func (e *fidEnv) start() {
	go e.srv.Start(e.ctx)
	<-e.fake.Ready()
}

// enqueue writes one job through the real broker's Enqueue path (broker.go:115-120: conn.Publish).
func (e *fidEnv) enqueue(payload []byte) error {
	job, err := tasqueue.NewJob(bubbleTask, payload, tasqueue.JobOpts{Queue: bubbleQueue})
	if err != nil {
		return fmt.Errorf("fid: NewJob: %w", err)
	}
	if _, err := e.srv.Enqueue(e.ctx, job); err != nil {
		return fmt.Errorf("fid: Enqueue: %w", err)
	}
	return nil
}

func fidSleep(jctx tasqueue.JobCtx, ms int64) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-jctx.Done():
		return jctx.Err()
	case <-timer.C:
		return nil
	}
}

// fidWaitUntil blocks on a 1 ms virtual ticker until the bubble clock has reached until.
func fidWaitUntil(until time.Time) {
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(until) {
		<-ticker.C
	}
}

// fidCountKind counts events of one kind for one stream sequence.
func fidCountKind(evs []fakeEvent, seq uint64, kind fakeEventKind) int {
	n := 0
	for _, ev := range evs {
		if ev.Seq == seq && ev.Kind == kind {
			n++
		}
	}
	return n
}

// fidCountDelivery counts DELIVER events for one stream sequence at one
// delivery attempt.
func fidCountDelivery(evs []fakeEvent, seq uint64, delivery int) int {
	n := 0
	for _, ev := range evs {
		if ev.Seq == seq && ev.Kind == fakeEventDeliver && ev.Delivery == delivery {
			n++
		}
	}
	return n
}

// fidFirstAckMs returns the virtual ms of the first ack event for one stream
// sequence, or -1 if the log has none.
func fidFirstAckMs(evs []fakeEvent, seq uint64) int64 {
	for _, ev := range evs {
		if ev.Seq == seq && ev.Kind == fakeEventAck {
			return ev.Ms
		}
	}
	return -1
}

// fidSeqEvents returns the deliver/ack events for one stream sequence, in
// log order (the append-only event log is already chronologically ordered).
func fidSeqEvents(evs []fakeEvent, seq uint64) []fakeEvent {
	var out []fakeEvent
	for _, ev := range evs {
		if ev.Seq == seq && (ev.Kind == fakeEventDeliver || ev.Kind == fakeEventAck) {
			out = append(out, ev)
		}
	}
	return out
}

// fidPanicOut is one repeat's recovered-deadlock flag.
type fidPanicOut struct {
	panicked bool
}

// fidRepeats runs run once per repeat in a FRESH synctest bubble and recovers the deterministic deadlock panic of the Consume shutdown hang.
func fidRepeats(t *testing.T, repeats int, run func(bt *testing.T, i int) error) []fidPanicOut {
	t.Helper()
	reps := make([]fidPanicOut, repeats)
	for i := 1; i <= repeats; i++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					reps[i-1].panicked = true
					t.Logf("repeat %d/%d: recovered deadlock panic: %v", i, repeats, r)
				}
			}()
			synctest.Test(t, func(bt *testing.T) {
				if err := run(bt, i); err != nil {
					bt.Fatalf("repeat %d/%d: %v", i, repeats, err)
				}
			})
		}()
	}
	return reps
}

// fidClaim2Out is the claim-2 observable signature of one repeat.
type fidClaim2Out struct {
	ran          bool
	ackBeforeEnd bool
	ackMs        int64
	handlerEndMs int64
	ackCount     int
	deliverCount int
}

// fidClaim2Driver runs ONE claim-2 repeat inside the caller's synctest bubble: ONE job whose handler records start/end and sleeps 400 ms virtual.
func fidClaim2Driver(i int) (fidClaim2Out, error) {
	env, err := newFIDEnv(fakeConfig{})
	if err != nil {
		return fidClaim2Out{}, err
	}
	defer env.cancel()

	payload := []byte(fmt.Sprintf("c2-%d-job", i))
	started := make(chan struct{})
	ended := make(chan struct{})
	var firstSeen atomic.Bool
	handler := func(_ []byte, jctx tasqueue.JobCtx) error {
		if firstSeen.CompareAndSwap(false, true) {
			close(started)
			defer close(ended)
		}
		return fidSleep(jctx, fidClaim2ServiceMs)
	}
	if err := env.registerTask(handler); err != nil {
		return fidClaim2Out{}, err
	}
	env.start()
	if err := env.enqueue(payload); err != nil {
		return fidClaim2Out{}, err
	}

	<-started
	out := fidClaim2Out{ran: true}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	ackSeen := false
	handlerEnded := false
	deadline := time.Now().Add(1000 * time.Millisecond)
	for !ackSeen && !handlerEnded && time.Now().Before(deadline) {
		select {
		case <-ended:
			handlerEnded = true
		case <-ticker.C:
		}
		if !handlerEnded && fidCountKind(env.fake.Events(), 1, fakeEventAck) > 0 {
			ackSeen = true
		}
	}
	if ackSeen {
		// Phase 2: wait for the handler end (bounded by the same deadline).
		for !handlerEnded && time.Now().Before(deadline) {
			select {
			case <-ended:
				handlerEnded = true
			case <-ticker.C:
			}
		}
	}
	out.ackBeforeEnd = ackSeen && handlerEnded

	evs := env.fake.Events()
	out.deliverCount = fidCountKind(evs, 1, fakeEventDeliver)
	out.ackCount = fidCountKind(evs, 1, fakeEventAck)
	if ackSeen {
		out.ackMs = fidFirstAckMs(evs, 1)
	}
	if handlerEnded {
		out.handlerEndMs = time.Since(env.fake.born).Milliseconds()
	}

	env.fake.Close()
	<-env.fake.ReaperDone()
	if ackSeen {
		<-env.fake.SubDone(bubbleQueue)
	}
	return out, nil
}

func TestFakeConnAutoAckAtHandoffBeforeJobCompletion(t *testing.T) {
	outs := make([]fidClaim2Out, fidClaimRepeats)
	reps := fidRepeats(t, fidClaimRepeats, func(bt *testing.T, i int) error {
		out, err := fidClaim2Driver(i)
		outs[i-1] = out
		return err
	})

	for i, rep := range reps {
		out := outs[i]
		if !out.ran {
			t.Errorf("repeat %d: driver did not complete — result unreliable", i+1)
			continue
		}
		// (a) The ack was observed strictly before the handler ended.
		if !out.ackBeforeEnd {
			t.Errorf("repeat %d: ack must appear in Events() strictly BEFORE the handler ends (auto-ack at handoff, js.go:1921-1925; handler runs async after handoff, server.go:399-402) — got ackBeforeEnd=false", i+1)
		}
		// (b) The auto-ack wrapper recorded the ack exactly once.
		if out.ackCount != 1 {
			t.Errorf("repeat %d: auto-ack wrapper must record exactly ONE ack for the job, got %d", i+1, out.ackCount)
		}
		if out.deliverCount != 1 {
			t.Errorf("repeat %d: want exactly ONE deliver event for the job, got %d", i+1, out.deliverCount)
		}
		// (c) The 400 ms-class margin: ackMs ≈ 0 vs handlerEndMs ≈ 400.
		if margin := out.handlerEndMs - out.ackMs; margin < 300 {
			t.Errorf("repeat %d: ack-before-end margin must be 400 ms-class (>= 300 ms virtual), got %d ms (ackMs=%d handlerEndMs=%d)",
				i+1, margin, out.ackMs, out.handlerEndMs)
		}
		if !rep.panicked {
			t.Logf("repeat %d: note: no deadlock panic recovered — shutdown hang not observed (unexpected, see bug (b))", i+1)
		}
	}
}

// fidClaim3Out is the claim-3 observable signature of one repeat.
type fidClaim3Out struct {
	ran              bool
	sample400Deliver bool
	sample400AckFree bool
	sample750Deliver bool
	sample750AckFree bool
	ackAfterFree     bool
	ackMs            int64
	t0Ms             int64
	stallEndMs       int64
}

func fidClaim3Driver(i int) (fidClaim3Out, error) {
	env, err := newFIDEnv(fakeConfig{})
	if err != nil {
		return fidClaim3Out{}, err
	}
	defer env.cancel()

	payload1 := []byte(fmt.Sprintf("c3-%d-seed", i))
	payload2 := []byte(fmt.Sprintf("c3-%d-dup", i))
	started := make(chan struct{})
	var firstSeen atomic.Bool
	handler := func(_ []byte, jctx tasqueue.JobCtx) error {
		if firstSeen.CompareAndSwap(false, true) {
			select {
			case started <- struct{}{}:
			case <-jctx.Done():
				return jctx.Err()
			}
		}
		return fidSleep(jctx, fidClaim3ServiceMs)
	}
	if err := env.registerTask(handler); err != nil {
		return fidClaim3Out{}, err
	}
	env.start()

	// Job #1 first; once its handler signals `started`, the sole worker is
	// provably busy inside its 800 ms sleep (mirrors the N3b stall gate).
	if err := env.enqueue(payload1); err != nil {
		return fidClaim3Out{}, err
	}
	<-started
	t0 := time.Now()
	out := fidClaim3Out{ran: true, t0Ms: time.Since(env.fake.born).Milliseconds()}
	out.stallEndMs = out.t0Ms + fidClaim3ServiceMs

	// Job #2 enqueued mid-stall: its delivery callback parks at broker.go:141.
	if err := env.enqueue(payload2); err != nil {
		return fidClaim3Out{}, err
	}

	// Stall-window samples (both strictly inside the 800 ms stall): the
	// delivery for job #2 is in the log, and NO ack for job #2 has fired.
	fidWaitUntil(t0.Add(400 * time.Millisecond))
	evs := env.fake.Events()
	out.sample400Deliver = fidCountDelivery(evs, 2, 1) > 0
	out.sample400AckFree = fidCountKind(evs, 2, fakeEventAck) == 0
	fidWaitUntil(t0.Add(750 * time.Millisecond))
	evs = env.fake.Events()
	out.sample750Deliver = fidCountDelivery(evs, 2, 1) > 0
	out.sample750AckFree = fidCountKind(evs, 2, fakeEventAck) == 0

	deadline := t0.Add(2 * fidClaim3ServiceMs * time.Millisecond)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for !out.ackAfterFree && time.Now().Before(deadline) {
		<-ticker.C
		if fidCountKind(env.fake.Events(), 2, fakeEventAck) > 0 {
			out.ackAfterFree = true
		}
	}
	if out.ackAfterFree {
		out.ackMs = fidFirstAckMs(env.fake.Events(), 2)
	}
	return out, nil
}

func TestFakeConnNoAckWhileWorkerBusy(t *testing.T) {
	outs := make([]fidClaim3Out, fidClaimRepeats)
	reps := fidRepeats(t, fidClaimRepeats, func(bt *testing.T, i int) error {
		out, err := fidClaim3Driver(i)
		outs[i-1] = out
		return err
	})

	for i, rep := range reps {
		out := outs[i]
		if !out.ran {
			t.Errorf("repeat %d: driver did not complete — result unreliable", i+1)
			continue
		}
		// (a) Stall window (t0+400, inside the 800 ms busy window): the
		// delivery for job #2 is present and no ack has fired.
		if !out.sample400Deliver || !out.sample400AckFree {
			t.Errorf("repeat %d: stall sample @t0+400: want deliver(job2) present AND ack(job2) absent, got deliver=%v ackFree=%v",
				i+1, out.sample400Deliver, out.sample400AckFree)
		}
		// (b) Stall window (t0+750, still inside the busy window): same.
		if !out.sample750Deliver || !out.sample750AckFree {
			t.Errorf("repeat %d: stall sample @t0+750: want deliver(job2) present AND ack(job2) absent, got deliver=%v ackFree=%v",
				i+1, out.sample750Deliver, out.sample750AckFree)
		}
		// (c) After the worker frees at t0+800, the ack appears at the
		// handoff — never before it.
		if !out.ackAfterFree {
			t.Errorf("repeat %d: ack for job #2 must appear after the worker frees (bounded poll to t0+1600), got none", i+1)
		} else if out.ackMs < out.stallEndMs || out.ackMs > out.stallEndMs+fidEventMsSlack {
			t.Errorf("repeat %d: ack for job #2 must appear AT the worker-free handoff (t0+800), got ackMs=%d (t0=%d stallEnd=%d)",
				i+1, out.ackMs, out.t0Ms, out.stallEndMs)
		}
		if !rep.panicked {
			t.Errorf("repeat %d: expected deadlock panic (shutdown hang: delivery goroutine parked + process goroutine parked on never-closed work, Start WaitGroup never completes) but the bubble exited cleanly", i+1)
		}
	}
}

// fidClaim4Out is the claim-4 observable signature of one repeat.
type fidClaim4Out struct {
	ran           bool
	pending400    int
	noAck400      bool
	noDeliver2400 bool
	seq2          []fakeEvent
	execs         int
	t0Ms          int64
}

// fidClaim4Driver runs ONE claim-4 repeat inside the caller's synctest bubble.
func fidClaim4Driver(i int) (fidClaim4Out, error) {
	env, err := newFIDEnv(fakeConfig{AckWait: fidClaim4AckWaitMs * time.Millisecond, MaxDeliver: -1})
	if err != nil {
		return fidClaim4Out{}, err
	}
	defer env.cancel()

	payload1 := []byte(fmt.Sprintf("c4-%d-seed", i))
	payload2 := []byte(fmt.Sprintf("c4-%d-dup", i))
	started := make(chan struct{})
	var firstSeen atomic.Bool
	var mu sync.Mutex
	var invocations []string
	handler := func(payload []byte, jctx tasqueue.JobCtx) error {
		mu.Lock()
		invocations = append(invocations, string(payload))
		mu.Unlock()
		if firstSeen.CompareAndSwap(false, true) {
			select {
			case started <- struct{}{}:
			case <-jctx.Done():
				return jctx.Err()
			}
			// First invocation (the seed job): sleeps longer than AckWait so
			// the worker stays busy past the redelivery deadline.
			return fidSleep(jctx, fidClaim4FirstServiceMs)
		}
		// Later invocations (job #2's duplicate executions): short sleeps.
		return fidSleep(jctx, fidClaim4LaterServiceMs)
	}
	if err := env.registerTask(handler); err != nil {
		return fidClaim4Out{}, err
	}
	env.start()

	if err := env.enqueue(payload1); err != nil {
		return fidClaim4Out{}, err
	}
	<-started
	t0 := time.Now()
	out := fidClaim4Out{ran: true, t0Ms: time.Since(env.fake.born).Milliseconds()}
	if err := env.enqueue(payload2); err != nil {
		return fidClaim4Out{}, err
	}

	fidWaitUntil(t0.Add(400 * time.Millisecond))
	evs := env.fake.Events()
	out.pending400 = env.fake.Pending(bubbleQueue)
	out.noAck400 = fidCountKind(evs, 2, fakeEventAck) == 0
	out.noDeliver2400 = fidCountDelivery(evs, 2, 2) == 0

	// Completion poll (bounded): wait until job #2's second ack (delivery
	// attempt 2, at ~650) appears.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	ack2Seen := false
	deadline := t0.Add(2000 * time.Millisecond)
	for !ack2Seen && time.Now().Before(deadline) {
		<-ticker.C
		for _, ev := range env.fake.Events() {
			if ev.Seq == 2 && ev.Kind == fakeEventAck && ev.Delivery == 2 {
				ack2Seen = true
				break
			}
		}
	}

	fidWaitUntil(t0.Add(800 * time.Millisecond))
	final := env.fake.Events()
	out.seq2 = fidSeqEvents(final, 2)

	// Handler-invocation log: the duplicate observable. Job #2's payload must
	// appear exactly twice (once per delivery copy).
	mu.Lock()
	for _, p := range invocations {
		if p == string(payload2) {
			out.execs++
		}
	}
	mu.Unlock()
	return out, nil
}

// TestFakeConnAckWaitRedeliveryDuplicateExecution is the prereg claim-4 test (N=3): AckWait redelivery causes a DUPLICATE handler execution of the same job.
func TestFakeConnAckWaitRedeliveryDuplicateExecution(t *testing.T) {
	outs := make([]fidClaim4Out, fidClaimRepeats)
	reps := fidRepeats(t, fidClaimRepeats, func(bt *testing.T, i int) error {
		out, err := fidClaim4Driver(i)
		outs[i-1] = out
		return err
	})

	for i, rep := range reps {
		out := outs[i]
		if !out.ran {
			t.Errorf("repeat %d: driver did not complete — result unreliable", i+1)
			continue
		}
		want := []fakeEvent{
			{Kind: fakeEventDeliver, Delivery: 1},
			{Kind: fakeEventAck, Delivery: 1},
			{Kind: fakeEventDeliver, Delivery: 2},
			{Kind: fakeEventAck, Delivery: 2},
		}
		if len(out.seq2) != len(want) {
			t.Errorf("repeat %d: want exactly TWO deliveries AND TWO acks for job #2 (%d events), got %d: %+v",
				i+1, len(want), len(out.seq2), out.seq2)
			continue
		}
		for j := range want {
			if out.seq2[j].Kind != want[j].Kind || out.seq2[j].Delivery != want[j].Delivery {
				t.Errorf("repeat %d: job-2 event %d: want %s#%d, got %s#%d (log order %+v)",
					i+1, j, want[j].Kind, want[j].Delivery, out.seq2[j].Kind, out.seq2[j].Delivery, out.seq2)
			}
		}
		// Event-timestamp windows (timer-exact trace; slack absorbs ±1 ms
		// tick quantization).
		first := int64(fidClaim4FirstServiceMs) // 600
		second := first + fidClaim4LaterServiceMs
		if got := out.seq2[0].Ms; got > 10 {
			t.Errorf("repeat %d: original deliver for job #2 must be ~0 ms (got %d)", i+1, got)
		}
		if got := out.seq2[1].Ms; got < out.t0Ms+first || got > out.t0Ms+first+fidEventMsSlack {
			t.Errorf("repeat %d: ack #1 (handoff after the seed frees at t0+600) must be in [%d,%d], got %d",
				i+1, out.t0Ms+first, out.t0Ms+first+fidEventMsSlack, got)
		}
		if got := out.seq2[2].Ms; got < out.seq2[1].Ms || got > out.t0Ms+first+fidEventMsSlack {
			t.Errorf("repeat %d: deliver #2 (serial goroutine pops the copy) must follow ack #1 within the same instant, got %d (ack#1=%d)",
				i+1, got, out.seq2[1].Ms)
		}
		if got := out.seq2[3].Ms; got < out.t0Ms+second || got > out.t0Ms+second+fidEventMsSlack {
			t.Errorf("repeat %d: ack #2 (handoff after the 50 ms later invocation) must be in [%d,%d], got %d",
				i+1, out.t0Ms+second, out.t0Ms+second+fidEventMsSlack, got)
		}
		// (b) The duplicate observable: job #2 executed exactly TWICE.
		if out.execs != 2 {
			t.Errorf("repeat %d: handler-invocation log must show job #2 executed exactly TWICE (the observable duplicate), got %d",
				i+1, out.execs)
		}
		if !out.noAck400 {
			t.Errorf("repeat %d: NO ack for job #2 during (0,600) — but an ack exists at the t0+400 snapshot", i+1)
		}
		// Corroborating timeline: the reaper's copy #2 is queued by t0+400
		// (Pending == 1) but not yet popped (no deliver#2 event until ~600).
		if out.pending400 != 1 {
			t.Errorf("repeat %d: reaper must append copy #2 by t0+400 (Pending == 1 with the original callback in flight), got %d", i+1, out.pending400)
		}
		if !out.noDeliver2400 {
			t.Errorf("repeat %d: copy #2 must not be popped at t0+400 (serial delivery goroutine is inside the parked original callback), got a deliver#2 event", i+1)
		}
		// (d) Teardown proof: the duplicate path ends in the shutdown hang.
		if !rep.panicked {
			t.Errorf("repeat %d: expected deadlock panic (shutdown hang: process goroutine parked on never-closed work, Start WaitGroup never completes) but the bubble exited cleanly", i+1)
		}
	}
}
