package fake

import (
	"bytes"
	"io"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lawRathod/GoDES/core"
)

type deadlineError struct{}

func (deadlineError) Error() string   { return "fake: i/o deadline exceeded" }
func (deadlineError) Timeout() bool   { return true }
func (deadlineError) Temporary() bool { return false }

// ErrDeadlineExceeded is returned when a SimTime deadline is exceeded.
var ErrDeadlineExceeded error = deadlineError{}

// FakeConn implements net.Conn for the deterministic transport layer.
type FakeConn struct {
	deliver func(delay core.SimTime, fn func())

	deliverMu    sync.Mutex
	deliverQueue []func()
	pumpStarted  bool
	pumpStopped  bool
	// pumpWake tells a parked pump that the queue is non-empty again; pumpStop ends it. Cap 1, so
	// a wake sent while the pump is still running is folded into the next drain rather than lost.
	pumpWake      chan struct{}
	pumpStop      chan struct{}
	mu            sync.Mutex
	sim           *core.Simulation
	localAddr     FakeAddr
	remoteAddr    FakeAddr
	readBuf       bytes.Buffer
	readCh        chan struct{} // cap 1, non-blocking signal for data/close
	writeCh       chan struct{}
	inflightBytes int64
	peer          *FakeConn
	latency       core.SimTime
	policy        NetworkPolicy // nil means direct delivery (no fault injection)
	closed        bool

	readDeadline  time.Time // zero = no read deadline
	writeDeadline time.Time // zero = no write deadline

	readDeadlineTick int64

	observer TransportObserver
	// writeSeq is the per-connection monotonic write counter, incremented
	// under mu at Write start so every observed write has a unique seq.
	writeSeq uint64

	streamMu sync.Mutex
	pending  []*streamSlot

	streamDrop bool
}

// streamSlot is one write waiting for its turn in the stream: its delivery closure, and whether its
// own deadline has passed.
type streamSlot struct {
	fn      func()
	arrived bool
}

// NewFakeConnPair creates two connected FakeConns.  Data written to one
// becomes readable on the other after latency ticks of simulation time.
func NewFakeConnPair(sim *core.Simulation, localA, localB string, latency core.SimTime) (*FakeConn, *FakeConn) {
	a := &FakeConn{
		sim:              sim,
		localAddr:        NewFakeAddr(localA),
		remoteAddr:       NewFakeAddr(localB),
		readCh:           make(chan struct{}, 1),
		writeCh:          make(chan struct{}, 1),
		latency:          latency,
		readDeadlineTick: -1,
	}
	b := &FakeConn{
		sim:              sim,
		localAddr:        NewFakeAddr(localB),
		remoteAddr:       NewFakeAddr(localA),
		readCh:           make(chan struct{}, 1),
		writeCh:          make(chan struct{}, 1),
		latency:          latency,
		readDeadlineTick: -1,
	}
	a.peer = b
	b.peer = a
	return a, b
}

// newFakeConnWithPolicy creates a single FakeConn with a NetworkPolicy.
func newFakeConnWithPolicy(sim *core.Simulation, local, remote string, policy NetworkPolicy) *FakeConn {
	return &FakeConn{
		sim:              sim,
		localAddr:        NewFakeAddr(local),
		remoteAddr:       NewFakeAddr(remote),
		readCh:           make(chan struct{}, 1),
		writeCh:          make(chan struct{}, 1),
		policy:           policy,
		readDeadlineTick: -1,
	}
}

// NewFakeConnPairWithPolicy creates a pair of connected FakeConns that
// use a NetworkPolicy for delivery decisions (delay, drop, etc.).
func NewFakeConnPairWithPolicy(sim *core.Simulation, localA, localB string, policy NetworkPolicy) (*FakeConn, *FakeConn) {
	a := newFakeConnWithPolicy(sim, localA, localB, policy)
	b := newFakeConnWithPolicy(sim, localB, localA, policy)
	a.peer = b
	b.peer = a
	return a, b
}

// Read reads data from the connection.
func (c *FakeConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	for {
		if c.readBuf.Len() > 0 {
			n, err := c.readBuf.Read(b)
			c.mu.Unlock()
			// We consumed bytes the peer had accepted: let its writer proceed (backpressure release).
			c.signalPeerWritable()
			return n, err
		}
		if c.closed {
			c.mu.Unlock()
			return 0, io.EOF
		}
		if err := c.checkReadDeadline(); err != nil {
			c.mu.Unlock()
			return 0, err
		}
		c.mu.Unlock()
		<-c.readCh
		c.mu.Lock()
	}
}

// Write copies b and schedules a delivery event on the peer after latency ticks.
func (c *FakeConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.writeSeq++
	seq := c.writeSeq
	if c.closed {
		c.mu.Unlock()
		return 0, io.EOF
	}
	if err := c.checkWriteDeadline(); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	data := make([]byte, len(b))
	n := copy(data, b)
	c.mu.Unlock()

	off, queued := 0, 0
	for off < len(data) {
		avail := c.sendWindow()
		if avail <= 0 {
			if err := c.waitWritable(); err != nil {
				return off, err
			}
			continue
		}
		if rem := int64(len(data) - off); rem < avail {
			avail = rem
		}
		chunk := data[off : off+int(avail)]
		atomic.AddInt64(&c.inflightBytes, avail)
		if q := c.acceptChunk(chunk); q > queued {
			queued = q
		}
		off += int(avail)
	}
	c.notifyObserver(seq, data, queued)
	return n, nil
}

func (c *FakeConn) acceptChunk(data []byte) (queued int) {
	delay := c.latency
	if c.policy != nil {
		delay = 0 // policy decides timing at delivery
	}
	if c.deliver != nil {
		// FIFO: preserve write order (the bubble fires same-deadline timers
		// in non-creation order, corrupting the HTTP/2 handshake).
		c.deliverMu.Lock()
		queued = len(c.deliverQueue)
		c.deliverQueue = append(c.deliverQueue, func() {
			if c.policy == nil {
				c.deliverInOrder(delay, func() {
					atomic.AddInt64(&c.inflightBytes, -int64(len(data)))
					c.peer.deliverData(data)
				})
				return
			}
			src := c.localAddr.String()
			dst := c.remoteAddr.String()
			if c.policy.ShouldDrop(src, dst, data) {
				c.notifyDrop(src, dst, len(data))
				atomic.AddInt64(&c.inflightBytes, -int64(len(data))) // dropped: the window frees up
				c.signalPeerWritable()
				if c.streamDrop {
					c.tearDown()
				}
				return // dropped
			}
			lat := c.policy.Latency(src, dst, data)
			if lat > 0 {
				c.notifyLatency(src, dst, lat)
			}
			c.deliverInOrder(lat, func() {
				atomic.AddInt64(&c.inflightBytes, -int64(len(data)))
				c.deliverMaybeDuplicate(data, src, dst)
			})
		})
		c.ensurePumpLocked()
		if c.pumpStarted {
			select {
			case c.pumpWake <- struct{}{}:
			default:
			}
		} else {
			c.pumpStarted = true
			pumpSpawns.Add(1)
			go c.bubbleDeliverLoop()
		}
		c.deliverMu.Unlock()
		return queued
	}
	c.sim.ScheduleIn(delay.Int64(), func(s *core.Simulation) {
		atomic.AddInt64(&c.inflightBytes, -int64(len(data)))
		if c.policy == nil {
			c.peer.deliverData(data)
			return
		}
		src := c.localAddr.String()
		dst := c.remoteAddr.String()
		if c.policy.ShouldDrop(src, dst, data) {
			c.notifyDrop(src, dst, len(data))
			if c.streamDrop {
				c.tearDown()
			}
			return // dropped
		}
		lat := c.policy.Latency(src, dst, data)
		if lat > 0 {
			c.notifyLatency(src, dst, lat)
		}
		c.deliverInOrder(lat, func() { c.deliverMaybeDuplicate(data, src, dst) })
	})
	return 0
}

// deliverInOrder hands one message to this connection's delivery primitive and guarantees the peer sees writes in the order they were written.
func (c *FakeConn) deliverInOrder(lat core.SimTime, fn func()) {
	c.streamMu.Lock()
	if lat <= 0 && len(c.pending) == 0 {
		c.streamMu.Unlock()
		fn()
		return
	}
	slot := &streamSlot{fn: fn}
	c.pending = append(c.pending, slot)
	c.streamMu.Unlock()

	arrive := func() {
		c.streamMu.Lock()
		slot.arrived = true
		ready := make([]func(), 0, len(c.pending))
		for len(c.pending) > 0 && c.pending[0].arrived {
			ready = append(ready, c.pending[0].fn)
			c.pending = c.pending[1:]
		}
		c.streamMu.Unlock()
		for _, f := range ready {
			f()
		}
	}
	if c.deliver != nil {
		c.deliver(lat, arrive)
		return
	}
	c.sim.ScheduleIn(lat.Int64(), func(*core.Simulation) { arrive() })
}

// tearDown closes BOTH ends of the connection: a stream that lost bytes cannot be resumed, and the only thing a peer can do with it is start over.
func (c *FakeConn) tearDown() {
	_ = c.Close()
	if c.peer != nil {
		_ = c.peer.Close()
	}
}

// deliverMaybeDuplicate delivers data to the peer and, if the policy implements DuplicatingPolicy and says yes for this message, delivers it a second time.
func (c *FakeConn) deliverMaybeDuplicate(data []byte, src, dst string) {
	c.peer.deliverData(data)
	d, ok := c.policy.(DuplicatingPolicy)
	if !ok || !d.ShouldDuplicate(src, dst, data) {
		return
	}
	dup := make([]byte, len(data))
	copy(dup, data)
	c.peer.deliverData(dup)
}

// notifyLatency reports the latency a message's delivery carries, to an observer that asked for it.
func (c *FakeConn) notifyLatency(src, dst string, delay core.SimTime) {
	o, ok := c.observer.(LatencyObserver)
	if !ok {
		return
	}
	o.OnLatency(LatencyObs{
		Conn:    src,
		Peer:    dst,
		DelayMs: delay.Int64(),
		TsMs:    0,
	})
}

func (c *FakeConn) notifyDrop(src, dst string, n int) {
	o, ok := c.observer.(DropObserver)
	if !ok {
		return
	}
	o.OnDrop(DropObs{Conn: src, Peer: dst, Len: n, TsMs: time.Now().UnixMilli()})
}

// notifyObserver emits a WriteObs for a completed write.
func (c *FakeConn) notifyObserver(seq uint64, payload []byte, queued int) {
	if c.observer == nil {
		return
	}
	var ts int64
	if c.deliver != nil {
		ts = time.Now().UnixMilli()
	} else {
		ts = c.sim.Now().Int64()
	}
	c.observer.OnWrite(WriteObs{
		Conn:    c.localAddr.String(),
		Peer:    c.remoteAddr.String(),
		ConnSeq: seq,
		Len:     len(payload),
		Queued:  queued,
		TsMs:    ts,
		Frame:   sniffFrame(payload),
	})
}

// SetTransportObserver attaches a TransportObserver to this connection.
func (c *FakeConn) SetTransportObserver(obs TransportObserver) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observer = obs
}

// bubbleDeliverLoop drains deliverQueue one item at a time. Waiting for each delivery to finish
// before starting the next is what keeps writes in order: synctest fires timers with equal deadlines
// in arbitrary order, and this handoff means the pump never has two delivery timers pending at once.
// It must not pace itself with a timer between items -- that adds virtual time to every hop. When the
// queue is empty the pump parks on pumpWake, which synctest sees as durably blocked.
func (c *FakeConn) bubbleDeliverLoop() {
	for {
		c.deliverMu.Lock()
		if len(c.deliverQueue) == 0 {
			c.deliverMu.Unlock()
			select {
			case <-c.pumpWake:
				continue
			case <-c.pumpStop:
				return
			}
		}
		fn := c.deliverQueue[0]
		c.deliverQueue = c.deliverQueue[1:]
		c.deliverMu.Unlock()
		done := make(chan struct{})
		c.deliver(0, func() {
			fn()
			close(done)
		})
		select {
		case <-done:
		case <-c.pumpStop:
			return // a closed conn needs no delivery; the armed one still completes on its own timer
		}
	}
}

// pumpSpawns counts delivery-pump goroutines started by this process: one per connection that ever
// carries a delivery. Assertable rather than merely described (see TestBubblePumpIsSpawnedOncePerConn...).
var pumpSpawns atomic.Int64

// PumpSpawns reports how many delivery-pump goroutines this process has started.
func PumpSpawns() int64 { return pumpSpawns.Load() }

// ensurePumpLocked creates the pump's channels on demand, so every constructor (and a conn built by
// hand) gets them without a new mandatory field init. Caller holds deliverMu.
func (c *FakeConn) ensurePumpLocked() {
	if c.pumpWake == nil {
		c.pumpWake = make(chan struct{}, 1)
		c.pumpStop = make(chan struct{})
	}
}

// stopPump ends this connection's pump goroutine. Idempotent, and safe on a conn whose pump never
// started: the pump exits on its next iteration (a delivery in flight completes first).
func (c *FakeConn) stopPump() {
	c.deliverMu.Lock()
	defer c.deliverMu.Unlock()
	c.ensurePumpLocked()
	if !c.pumpStopped {
		c.pumpStopped = true
		close(c.pumpStop)
	}
}

func (c *FakeConn) Close() error {

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.signalWakeup() // unblock our own blocked readers
	c.mu.Unlock()
	// Unblock a writer parked on THIS conn for buffer space: its wakeup source is its peer's reader, and
	// after this close there will not be one.
	select {
	case c.writeCh <- struct{}{}:
	default:
	}

	// Notify peer: mark it closed and wake any blocked reader, and wake the peer's writer (a writer parked
	// for buffer space must observe the close rather than wait for a reader that will never come).
	c.signalPeerWritable()
	if c.peer != nil {
		c.peer.mu.Lock()
		c.peer.closed = true
		c.peer.signalWakeup()
		c.peer.mu.Unlock()
		// Both pumps end here: a closed conn takes no more deliveries, and a parked pump left behind
		// would keep a synctest bubble from draining.
		c.peer.stopPump()
	}
	c.stopPump()

	return nil
}

// deliverData is called from a scheduled DES event. It appends data to
// the read buffer and signals any blocked reader via readCh.
func (c *FakeConn) deliverData(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readBuf.Write(data)
	c.signalWakeup()
}

// LocalAddr returns the local endpoint address.
func (c *FakeConn) LocalAddr() net.Addr {
	return c.localAddr
}

// RemoteAddr returns the remote endpoint address.
func (c *FakeConn) RemoteAddr() net.Addr {
	return c.remoteAddr
}

// SetDeadline sets both read and write deadlines to the wall-clock time t.
func (c *FakeConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	_ = c.SetWriteDeadline(t)
	return nil
}

// SetReadDeadline sets the read deadline to the wall-clock time t.
func (c *FakeConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline = t
	past := false
	if c.deliver == nil {
		c.readDeadlineTick = -1
		if !t.IsZero() {
			remaining := time.Until(t).Milliseconds()
			if remaining < 0 {
				remaining = 0
			}
			c.readDeadlineTick = c.sim.Now().Int64() + remaining
			past = c.readDeadlineTick <= c.sim.Now().Int64()
		}
	} else {
		c.readDeadlineTick = -1
		past = !t.IsZero() && time.Now().After(t)
	}
	c.mu.Unlock()
	if past {
		c.signalWakeup()
		return nil
	}
	if !t.IsZero() {
		c.armDeadlineWakeup(t)
	}
	return nil
}

func (c *FakeConn) armDeadlineWakeup(t time.Time) {
	wake := func() { c.wakeExpiredReader(t) }
	if c.deliver != nil {
		remaining := time.Until(t)
		if remaining <= 0 {
			c.signalWakeup()
			return
		}
		time.AfterFunc(remaining, wake)
		return
	}
	c.mu.Lock()
	tick := c.readDeadlineTick
	c.mu.Unlock()
	if tick < 0 {
		return
	}
	c.sim.ScheduleAt(core.NewSimTime(tick), func(*core.Simulation) { wake() })
}

// wakeExpiredReader signals a blocked reader when an armed deadline fires.
// A stale arm (the deadline was cleared or reset since arming) is a no-op.
func (c *FakeConn) wakeExpiredReader(deadline time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readDeadline != deadline {
		return
	}
	c.signalWakeup()
}

// SetWriteDeadline sets the write deadline to the wall-clock time t.
// A zero time clears the deadline.
func (c *FakeConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDeadline = t
	c.mu.Unlock()
	return nil
}

// signalWakeup sends a non-blocking signal on readCh to wake a blocked reader.
func (c *FakeConn) signalWakeup() {
	select {
	case c.readCh <- struct{}{}:
	default:
	}
}

// signalPeerWritable wakes the PEER's blocked writer: it is called when this conn consumes bytes from
// its read buffer, and when either side closes.
func (c *FakeConn) signalPeerWritable() {
	if c.peer == nil {
		return
	}
	select {
	case c.peer.writeCh <- struct{}{}:
	default:
	}
}

// socketBufferBytes is how many bytes this transport lets a writer get ahead of its peer before it parks.
const socketBufferBytes = 256 << 10

func (c *FakeConn) sendWindow() int64 {
	if c.peer == nil || c.deliver == nil {
		return math.MaxInt64
	}
	c.peer.mu.Lock()
	buflen := int64(c.peer.readBuf.Len())
	closed := c.peer.closed || c.closed
	c.peer.mu.Unlock()
	if closed {
		return 0 // the caller's next wakeup observes the close and returns EOF
	}
	return socketBufferBytes - (atomic.LoadInt64(&c.inflightBytes) + buflen)
}

// waitWritable parks until writeSpace says yes, the conn closes, or the write deadline fires.
func (c *FakeConn) waitWritable() error {
	for {
		if c.sendWindow() > 0 {
			return nil
		}
		if c.closedEither() {
			return io.EOF // a socket write to a dead peer fails; it does not wait for a reader that is gone
		}
		var timeout <-chan time.Time
		c.mu.Lock()
		deadline := c.writeDeadline
		c.mu.Unlock()
		if !deadline.IsZero() {
			d := time.Until(deadline)
			if d <= 0 {
				return ErrDeadlineExceeded
			}
			t := time.NewTimer(d)
			defer t.Stop()
			timeout = t.C
		}
		select {
		case <-c.writeCh:
		case <-timeout:
			return ErrDeadlineExceeded
		}
	}
}

// closedState reports whether this conn has closed (used by the dialer's tracking pruner).
func (c *FakeConn) closedState() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// closedEither reports whether this conn or its peer has closed.
func (c *FakeConn) closedEither() bool {
	c.mu.Lock()
	mine := c.closed
	c.mu.Unlock()
	if mine {
		return true
	}
	if c.peer == nil {
		return false
	}
	c.peer.mu.Lock()
	theirs := c.peer.closed
	c.peer.mu.Unlock()
	return theirs
}

// checkReadDeadline returns ErrDeadlineExceeded if a read deadline is set and has expired.
func (c *FakeConn) checkReadDeadline() error {
	if c.deliver == nil {
		if c.readDeadlineTick >= 0 && c.sim.Now().Int64() >= c.readDeadlineTick {
			return ErrDeadlineExceeded
		}
		return nil
	}
	if !c.readDeadline.IsZero() && !time.Now().Before(c.readDeadline) {
		return ErrDeadlineExceeded
	}
	return nil
}

// checkWriteDeadline returns ErrDeadlineExceeded if a write deadline is set
// and the current wall-clock time is past it.
func (c *FakeConn) checkWriteDeadline() error {
	if !c.writeDeadline.IsZero() && time.Now().After(c.writeDeadline) {
		return ErrDeadlineExceeded
	}
	return nil
}
