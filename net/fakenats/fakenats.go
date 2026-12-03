// Package fakenats is a deterministic, network-free implementation of the nats-js Conn seam (Tasqueue/brokers/nats-js.Conn).
package fakenats

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	natsjs "github.com/lawRathod/tasqueue/brokers/nats-js"
	natsio "github.com/nats-io/nats.go"
)

// errFakeNoSubscription is returned by fakeConn.Publish when no Subscribe callback has been registered for the subject.
var errFakeNoSubscription = errors.New("fakeConn: no subscription registered for subject")

// Faithful defaults for fakeConfig (Phase 5r-NATS-FID WP1).
const (
	fakeDefaultPendingMsgsLimit = 500_000
	fakeDefaultAckWait          = 30 * time.Second
	fakeReaperTick              = 1 * time.Millisecond
)

type fakeConfig struct {
	// PendingMsgsLimit is the client-side pending-message bound that trips
	// the nats.go slow-consumer drop path (nats.go:3789-3791).
	PendingMsgsLimit int
	// AckWait is the server-side redelivery deadline for an unacked message.
	AckWait time.Duration
	// MaxDeliver is the server-side delivery cap; -1 (or 0) means unlimited.
	MaxDeliver int
}

// effective resolves the faithful defaults into the values the fake enforces.
func (c fakeConfig) effective() fakeConfig {
	switch {
	case c.PendingMsgsLimit == 0:
		c.PendingMsgsLimit = fakeDefaultPendingMsgsLimit
	case c.PendingMsgsLimit < 0:
		c.PendingMsgsLimit = -1 // internal sentinel: unlimited
	}
	if c.AckWait <= 0 {
		c.AckWait = fakeDefaultAckWait
	}
	if c.MaxDeliver == 0 || c.MaxDeliver < -1 {
		c.MaxDeliver = -1
	}
	return c
}

// fakeEventKind enumerates the observable events the fake logs.
type fakeEventKind uint8

const (
	fakeEventDeliver fakeEventKind = iota
	fakeEventAck
	fakeEventDrop
)

func (k fakeEventKind) String() string {
	switch k {
	case fakeEventDeliver:
		return "deliver"
	case fakeEventAck:
		return "ack"
	case fakeEventDrop:
		return "drop"
	}
	return fmt.Sprintf("fakeEventKind(%d)", k)
}

// fakeEvent is one immutable entry of the fake's ordered, append-only event log.
type fakeEvent struct {
	Ms       int64
	Kind     fakeEventKind
	Subj     string
	Seq      uint64
	Delivery int
	Data     []byte
}

// fakeMsg is one logical (stream) message received on a subscription subject: the redelivery-tracked unit.
type fakeMsg struct {
	seq           uint64 // stream sequence, in publish order (1-based)
	data          []byte // immutable copy of the payload
	deliveries    int    // delivery copies enqueued so far (1 = original publish)
	redeliverAtMs int64  // virtual ms deadline for the next redelivery while unacked
	acked         bool   // an ack has been recorded (server pending cleared)
	maxed         bool   // MaxDeliver exhausted: no further redelivery
}

// fakeDelivery is one FIFO entry of the per-subscription pending queue: one delivery attempt of a logical message.
type fakeDelivery struct {
	msg        *fakeMsg
	deliveryNo int
	next       *fakeDelivery
}

type fakeSub struct {
	f    *fakeConn
	subj string

	ocb natsio.MsgHandler // the caller's raw callback (js.go:1921 `ocb`)
	mcb natsio.MsgHandler // wrapped: ocb then recordAck (js.go:1924 `cb`)

	cond *sync.Cond

	closed bool
	// pHead/pTail is the async FIFO (nats.go:740-742).
	pHead, pTail *fakeDelivery

	pMsgs      int
	pMsgsMax   int
	pMsgsLimit int // resolved; <= 0 means unlimited (nats.go:3789 guard)
	dropped    int
	// decrementPending defers the pMsgs-- until the loop's next top, exactly
	// like waitForMsgs's msgLen handoff (nats.go:3575-3576, 3582-3586).
	decrementPending bool

	msgs []*fakeMsg

	nextSeq uint64 // next stream sequence for this subject's publishes

	done chan struct{}
}

type fakeConn struct {
	mu     sync.Mutex
	cfg    fakeConfig // resolved effective config (faithful defaults applied)
	born   time.Time  // bubble-virtual construction instant; event ms are relative to it
	subs   map[string]*fakeSub
	ready  chan struct{}
	once   sync.Once
	closed bool

	reaperStop    chan struct{}
	reaperOnce    sync.Once
	reaperStarted bool
	// reaperDone is closed by reapLoop when the reaper goroutine exits.
	reaperDone chan struct{}

	events []fakeEvent // ordered, append-only event log
}

// newFakeConn returns a fakeConn with the FAITHFUL REAL DEFAULTS (zero fakeConfig).
type Conn = fakeConn

// NewConn returns a Conn with the default fake configuration: the seam a project
// injects into nats-js.NewWithConn instead of dialing a real server.
func NewConn() *fakeConn { return newFakeConn() }

func newFakeConn() *fakeConn {
	return newFakeConnWith(fakeConfig{})
}

// newFakeConnWith returns a fakeConn enforcing cfg, with zero fields resolved to the faithful real defaults (see fakeConfig).
func newFakeConnWith(cfg fakeConfig) *fakeConn {
	cfg = cfg.effective()
	return &fakeConn{
		cfg:        cfg,
		born:       time.Now(),
		subs:       make(map[string]*fakeSub),
		ready:      make(chan struct{}),
		reaperStop: make(chan struct{}),
		reaperDone: make(chan struct{}),
	}
}

// Ready returns a channel that is closed as soon as at least one Subscribe has registered a callback.
func (f *fakeConn) Ready() <-chan struct{} {
	return f.ready
}

// Config returns the resolved effective config (faithful defaults applied).
func (f *fakeConn) Config() fakeConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg
}

// Events returns a copy of the ordered, append-only event log. Each entry's
// Data is deep-copied so callers cannot mutate the log's payloads.
func (f *fakeConn) Events() []fakeEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeEvent, len(f.events))
	for i, ev := range f.events {
		ev.Data = append([]byte(nil), ev.Data...)
		out[i] = ev
	}
	return out
}

func (f *fakeConn) Pending(subj string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.subs[subj]
	if !ok {
		return 0
	}
	n := 0
	for d := s.pHead; d != nil; d = d.next {
		n++
	}
	return n
}

func (f *fakeConn) Dropped(subj string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.subs[subj]; ok {
		return s.dropped
	}
	return 0
}

// Close stops the fake's server-half reaper and requests every delivery goroutine to exit once its FIFO is empty.
func (f *fakeConn) Close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	close(f.reaperStop) // reaper select wakes and exits (idempotent post-check below)
	// Wake every parked delivery goroutine in deterministic (sorted) order;
	// each re-checks `pHead == nil && closed` and exits once drained.
	for _, subj := range f.sortedSubjectsLocked() {
		s := f.subs[subj]
		s.closed = true
		s.cond.Broadcast()
	}
	f.mu.Unlock()
}

// SubDone returns a channel that is closed once the CURRENT subscription on subj's serial delivery goroutine has exited (after Close or re-Subscribe drained it).
func (f *fakeConn) SubDone(subj string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.subs[subj]; ok {
		return s.done
	}
	closed := make(chan struct{})
	close(closed)
	return closed
}

// ReaperDone returns a channel that is closed once the fake's server-half reaper goroutine has exited after Close.
func (f *fakeConn) ReaperDone() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.reaperStarted {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return f.reaperDone
}

func (f *fakeConn) Subscribe(subj string, cb natsio.MsgHandler, opts ...natsio.SubOpt) (*natsio.Subscription, error) {
	f.mu.Lock()
	if old, ok := f.subs[subj]; ok {
		old.closed = true
		old.cond.Broadcast()
		delete(f.subs, subj)
	}
	s := &fakeSub{
		f:          f,
		subj:       subj,
		ocb:        cb,
		pMsgsLimit: f.pendingLimitLocked(),
		nextSeq:    1,
		done:       make(chan struct{}),
	}
	s.cond = sync.NewCond(&f.mu)
	s.mcb = func(m *natsio.Msg) {
		s.ocb(m)
		s.recordAck(m)
	}
	f.subs[subj] = s
	// reaperStarted is set under the same mutex that guards reaperDone's
	// readers, exactly when reaperOnce below starts the reaper goroutine.
	if !f.reaperStarted {
		f.reaperStarted = true
	}
	f.mu.Unlock()

	f.once.Do(func() { close(f.ready) })
	f.reaperOnce.Do(func() { go f.reapLoop() })
	// One serial delivery goroutine per subscription (nats.go:4931-4935
	// async-subscription setup, `go nc.waitForMsgs(sub)` at nats.go:4955).
	go s.deliverLoop()
	return &natsio.Subscription{}, nil
}

func (f *fakeConn) Publish(subj string, data []byte, opts ...natsio.PubOpt) (*natsio.PubAck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.subs[subj]
	if !ok {
		return nil, errFakeNoSubscription
	}
	now := f.msNowLocked()
	msg := &fakeMsg{
		seq:           s.nextSeq,
		data:          append([]byte(nil), data...),
		deliveries:    1,
		redeliverAtMs: now + int64(f.cfg.AckWait/time.Millisecond),
	}
	s.nextSeq++
	s.msgs = append(s.msgs, msg)
	s.appendDeliveryLocked(now, &fakeDelivery{msg: msg, deliveryNo: 1})
	return &natsio.PubAck{}, nil
}

// msNowLocked returns bubble-virtual milliseconds since fake construction.
func (f *fakeConn) msNowLocked() int64 {
	return time.Since(f.born).Milliseconds()
}

func (f *fakeConn) pendingLimitLocked() int {
	if f.cfg.PendingMsgsLimit < 0 {
		return 0 // unlimited
	}
	return f.cfg.PendingMsgsLimit
}

// logEventLocked appends one immutable event to the fake's ordered log.
func (f *fakeConn) logEventLocked(ms int64, kind fakeEventKind, subj string, seq uint64, delivery int, data []byte) {
	f.events = append(f.events, fakeEvent{
		Ms:       ms,
		Kind:     kind,
		Subj:     subj,
		Seq:      seq,
		Delivery: delivery,
		Data:     data, // aliases the immutable msg.data; Events() deep-copies
	})
}

// appendDeliveryLocked mirrors nats.go processMsg's async pending-queue handoff plus the slow-consumer drop path.
func (s *fakeSub) appendDeliveryLocked(now int64, d *fakeDelivery) bool {
	s.pMsgs++
	if s.pMsgs > s.pMsgsMax {
		s.pMsgsMax = s.pMsgs
	}
	if s.pMsgsLimit > 0 && s.pMsgs > s.pMsgsLimit {
		// Slow consumer: undo the accounting and drop (nats.go:3880-3888).
		s.pMsgs--
		s.dropped++
		s.f.logEventLocked(now, fakeEventDrop, s.subj, d.msg.seq, d.deliveryNo, d.msg.data)
		return false
	}
	if s.pHead == nil {
		s.pHead = d
		s.pTail = d
		s.cond.Signal() // nats.go:3814-3816: wake the parked delivery goroutine
	} else {
		s.pTail.next = d
		s.pTail = d
	}
	return true
}

// fakeAckPrefix opens every per-delivery ack subject the fake builds.
const fakeAckPrefix = "$JS.ACK.fake."

// ackReply builds the per-delivery ack subject for a delivery.
func ackReply(subj string, seq uint64, deliveryNo int) string {
	return fakeAckPrefix + strconv.FormatUint(seq, 10) + "." + strconv.Itoa(deliveryNo) + "." + subj
}

// parseAckReply inverts ackReply.
func parseAckReply(reply string) (subj string, seq uint64, deliveryNo int, ok bool) {
	rest, found := strings.CutPrefix(reply, fakeAckPrefix)
	if !found {
		return "", 0, 0, false
	}
	parts := strings.SplitN(rest, ".", 3)
	if len(parts) != 3 {
		return "", 0, 0, false
	}
	u, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return "", 0, 0, false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil {
		return "", 0, 0, false
	}
	return parts[2], u, n, true
}

// recordAck is the auto-ack wrapper's deterministic LOCAL "+ACK" record (js.go:1924 `m.Ack()`; the +ACK body is js.go:3836).
func (s *fakeSub) recordAck(m *natsio.Msg) {
	subj, seq, deliveryNo, ok := parseAckReply(m.Reply)
	if !ok {
		panic(fmt.Sprintf("fakeConn: recordAck on a message without a fake ack reply (Subject=%q Reply=%q): the auto-ack wrapper only ever receives fake-built deliveries", m.Subject, m.Reply))
	}
	f := s.f
	f.mu.Lock()
	defer f.mu.Unlock()
	var msg *fakeMsg
	for i := range s.msgs {
		if s.msgs[i].seq == seq {
			msg = s.msgs[i]
			break
		}
	}
	if msg == nil {
		panic(fmt.Sprintf("fakeConn: recordAck for unknown stream seq %d on %q", seq, s.subj))
	}
	if !msg.acked {
		msg.acked = true
	}
	f.logEventLocked(f.msNowLocked(), fakeEventAck, subj, seq, deliveryNo, msg.data)
}

// deliverLoop is the subscription's ONE serial delivery goroutine, spawned at Subscribe (nats.go:4955).
func (s *fakeSub) deliverLoop() {
	defer close(s.done)
	for {
		f := s.f
		f.mu.Lock()
		if s.decrementPending { // nats.go:3582-3586: AFTER the callback returned
			s.pMsgs--
			s.decrementPending = false
		}
		for s.pHead == nil && !s.closed { // nats.go:3588-3590: cond-wait when empty
			s.cond.Wait()
		}
		if s.pHead == nil && s.closed {
			f.mu.Unlock()
			return
		}
		d := s.pHead
		s.pHead = d.next
		if s.pHead == nil {
			s.pTail = nil
		}
		d.next = nil
		s.decrementPending = true
		// The per-delivery ack subject (server/consumer.go:5689 ackReply).
		m := &natsio.Msg{
			Subject: s.subj,
			Data:    d.msg.data,
			Reply:   ackReply(s.subj, d.msg.seq, d.deliveryNo),
		}
		f.logEventLocked(f.msNowLocked(), fakeEventDeliver, s.subj, d.msg.seq, d.deliveryNo, d.msg.data)
		f.mu.Unlock()
		s.mcb(m)
	}
}

// reapLoop is the fake's server-half redelivery reaper (ONE per fakeConn), started on the first Subscribe.
func (f *fakeConn) reapLoop() {
	defer close(f.reaperDone)
	ticker := time.NewTicker(fakeReaperTick)
	defer ticker.Stop()
	for {
		select {
		case <-f.reaperStop:
			return
		case <-ticker.C:
		}
		f.mu.Lock()
		if f.closed { // idempotent post-check: stop and tick both lead here
			f.mu.Unlock()
			return
		}
		f.reapOnceLocked(f.msNowLocked())
		f.mu.Unlock()
	}
}

func (f *fakeConn) reapOnceLocked(now int64) {
	ackWaitMs := int64(f.cfg.AckWait / time.Millisecond)
	for _, subj := range f.sortedSubjectsLocked() {
		s := f.subs[subj]
		for i := range s.msgs {
			m := s.msgs[i]
			if m.acked || m.maxed || now < m.redeliverAtMs {
				continue
			}
			// Deadline passed while unacked (server/consumer.go:6052, 6072).
			if f.cfg.MaxDeliver > 0 && m.deliveries >= f.cfg.MaxDeliver {
				// Delivery cap reached: drop from pending, never redeliver
				// (server/consumer.go:2372-2401 hasMaxDeliveries removal).
				m.maxed = true
				continue
			}
			m.deliveries++
			m.redeliverAtMs += ackWaitMs
			// Same append-with-limit path as Publish; the copy is dropped (and
			// counted/logged) when the client is over its pending limit.
			s.appendDeliveryLocked(now, &fakeDelivery{msg: m, deliveryNo: m.deliveries})
		}
	}
}

func (f *fakeConn) sortedSubjectsLocked() []string {
	keys := make([]string, 0, len(f.subs))
	for subj := range f.subs {
		keys = append(keys, subj)
	}
	sort.Strings(keys)
	return keys
}

// Compile-time assertion that fakeConn satisfies the broker's Conn seam.
var _ natsjs.Conn = (*fakeConn)(nil)
