package fake

import (
	"bytes"
	"io"
	"math"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

type deadlineError struct{}

func (deadlineError) Error() string   { return "fake: i/o deadline exceeded" }
func (deadlineError) Timeout() bool   { return true }
func (deadlineError) Temporary() bool { return false }
func (deadlineError) Unwrap() error   { return os.ErrDeadlineExceeded }

// ErrDeadlineExceeded is returned when a deadline is exceeded.
var ErrDeadlineExceeded error = deadlineError{}

// resetError is what a reset connection reports on reads and writes: the
// syscall error a peer sees after an RST, wrapped in a *net.OpError so callers
// can use errors.Is/Timeout the way they do on a real socket.
func resetError(op string) error {
	return &net.OpError{Op: op, Net: "fake", Err: syscall.ECONNRESET}
}

// FakeConn implements net.Conn for the deterministic transport layer.
type FakeConn struct {
	deliver func(delay time.Duration, fn func())

	deliverMu    sync.Mutex
	deliverQueue []func()
	pumpStarted  bool
	pumpStopped  bool
	// pumpWake tells a parked pump that the queue is non-empty again; pumpStop ends it. Cap 1, so
	// a wake sent while the pump is still running is folded into the next drain rather than lost.
	pumpWake      chan struct{}
	pumpStop      chan struct{}
	mu            sync.Mutex
	localAddr     FakeAddr
	remoteAddr    FakeAddr
	readBuf       bytes.Buffer
	readCh        chan struct{} // cap 1, non-blocking signal for data/close
	writeCh       chan struct{}
	inflightBytes int64
	peer          *FakeConn
	latency       time.Duration
	policy        NetworkPolicy // nil means direct delivery (no fault injection)
	closed        bool
	// selfClosed marks the endpoint whose owner called Close. Reads and writes
	// on it report net.ErrClosed, as a closed socket does; the peer still sees
	// the buffered bytes and then EOF.
	selfClosed bool

	// aborted marks a crash or a torn stream: queued and in-flight data must
	// never reach this endpoint, unlike an orderly close whose bytes do.
	aborted bool

	readDeadline  time.Time // zero = no read deadline
	writeDeadline time.Time // zero = no write deadline

	observer TransportObserver
	// writeSeq is the per-connection monotonic write counter, incremented
	// under mu at Write start so every observed write has a unique seq.
	writeSeq uint64

	streamMu sync.Mutex
	pending  []*streamSlot

	streamDrop bool

	// node is the simulated node that owns this endpoint: the dialing goroutine for a client
	// connection, the listener's owner for a server connection. CloseNode uses it to cut one
	// node's connections without touching another's. "" is the unlabelled harness.
	node string

	// reset is set by a scheduled reset: reads and writes report ECONNRESET until the
	// connection is closed. resetArmed prevents a second timer for the same endpoint when
	// its node is named after construction.
	reset      bool
	resetArmed bool

	// silenced is a host crash: the endpoint's peer is gone without a FIN or
	// RST, so reads wait until their deadline and writes are accepted but
	// nothing crosses. It is cleared only by close; a restart makes new
	// connections, never revives an old one.
	silenced bool

	// serial is this direction's wire. Connections between the same two link
	// ends share it, so two flows cannot each claim the full rate; serialQueue
	// guards its clock.
	serial *serialQueue

	// arrivals counts the messages delivered into readBuf that no Read has
	// charged yet. The CPU ledger charges a delivery to the node that reads
	// it, so the receiver pays for its own deliveries.
	arrivals uint64
}

// serialQueue is one direction of a link's wire: when its next byte can start
// crossing, shared by every connection that uses that direction.
type serialQueue struct {
	mu   sync.Mutex
	free time.Time
}

// streamSlot is one write waiting for its turn in the stream: its delivery closure, and whether its
// own deadline has passed.
type streamSlot struct {
	fn      func()
	arrived bool
}

// NewFakeConnPair creates two connected FakeConns.  Data written to one
// becomes readable on the other after latency ticks of simulation time.
func NewFakeConnPair(localA, localB string, latency time.Duration) (*FakeConn, *FakeConn) {
	a := &FakeConn{
		deliver:    bubbleDeliver,
		localAddr:  NewFakeAddr(localA),
		remoteAddr: NewFakeAddr(localB),
		readCh:     make(chan struct{}, 1),
		writeCh:    make(chan struct{}, 1),
		latency:    latency,
		serial:     &serialQueue{},
	}
	b := &FakeConn{
		deliver:    bubbleDeliver,
		localAddr:  NewFakeAddr(localB),
		remoteAddr: NewFakeAddr(localA),
		readCh:     make(chan struct{}, 1),
		writeCh:    make(chan struct{}, 1),
		latency:    latency,
		serial:     &serialQueue{},
	}
	a.peer = b
	b.peer = a
	return a, b
}

// newFakeConnWithPolicy creates a single FakeConn with a NetworkPolicy.
func newFakeConnWithPolicy(local, remote string, policy NetworkPolicy) *FakeConn {
	return &FakeConn{
		deliver:    bubbleDeliver,
		localAddr:  NewFakeAddr(local),
		remoteAddr: NewFakeAddr(remote),
		readCh:     make(chan struct{}, 1),
		writeCh:    make(chan struct{}, 1),
		policy:     policy,
		serial:     &serialQueue{},
	}
}

// NewFakeConnPairWithPolicy creates a pair of connected FakeConns that
// use a NetworkPolicy for delivery decisions (delay, drop, etc.).
func NewFakeConnPairWithPolicy(localA, localB string, policy NetworkPolicy) (*FakeConn, *FakeConn) {
	a := newFakeConnWithPolicy(localA, localB, policy)
	b := newFakeConnWithPolicy(localB, localA, policy)
	a.peer = b
	b.peer = a
	return a, b
}

// Read reads data from the connection.
func (c *FakeConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	for {
		if c.reset {
			c.mu.Unlock()
			return 0, resetError("read")
		}
		if c.silenced {
			// A host crash is silence, not EOF and not a reset: the peer waits
			// until its own deadline fires. Waking on readCh only re-checks the
			// deadline, so a wake cannot turn silence into a readable event.
			if c.closed {
				c.mu.Unlock()
				return 0, io.EOF
			}
			if err := c.checkReadDeadline(); err != nil {
				c.mu.Unlock()
				return 0, err
			}
			c.mu.Unlock()
			rtseam.MarkWait(rtseam.WaitNet)
			<-c.readCh
			rtseam.ClearWait()
			c.mu.Lock()
			continue
		}
		if c.readBuf.Len() > 0 {
			if c.selfClosed {
				c.mu.Unlock()
				return 0, net.ErrClosed
			}
			n, err := c.readBuf.Read(b)
			arrivals := c.arrivals
			c.arrivals = 0
			c.mu.Unlock()
			rtseam.ChargeCPU(rtseam.CPUMessage, arrivals)
			rtseam.ChargeCPU(rtseam.CPUByte, uint64(n))
			// We consumed bytes the peer had accepted: let its writer proceed (backpressure release).
			c.signalPeerWritable()
			return n, err
		}
		if c.selfClosed {
			c.mu.Unlock()
			return 0, net.ErrClosed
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
		rtseam.MarkWait(rtseam.WaitNet)
		<-c.readCh
		rtseam.ClearWait()
		c.mu.Lock()
	}
}

// Write copies b and schedules a delivery event on the peer after latency ticks.
func (c *FakeConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.writeSeq++
	seq := c.writeSeq
	if c.selfClosed {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	if c.reset {
		c.mu.Unlock()
		return 0, resetError("write")
	}
	if c.closed {
		c.mu.Unlock()
		return 0, io.EOF
	}
	if c.silenced {
		// The bytes are accepted, as a kernel send buffer accepts them when the
		// peer host is gone, and never arrive.
		c.mu.Unlock()
		return len(b), nil
	}
	if err := c.checkWriteDeadline(); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	data := make([]byte, len(b))
	n := copy(data, b)
	c.mu.Unlock()
	// The sender pays for the bytes it hands the transport.
	rtseam.ChargeCPU(rtseam.CPUByte, uint64(n))

	off, queued := 0, 0
	for off < len(data) {
		if c.resetEither() {
			return off, resetError("write")
		}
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
	// Reserve the link's wire now, in write order: the delivery pump may run
	// later and on another goroutine, and a shared rate must queue the bytes
	// in the order the connections handed them over.
	link := c.linkFor()
	serial := c.reserveSerial(link, len(data))
	// FIFO: preserve write order (timers with the same deadline fire in
	// non-creation order, corrupting the HTTP/2 handshake).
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
		if c.shouldDrop(link, data) {
			c.notifyDrop(src, dst, len(data))
			atomic.AddInt64(&c.inflightBytes, -int64(len(data))) // dropped: the window frees up
			c.signalPeerWritable()
			if c.streamDrop {
				c.tearDown()
			}
			return // dropped
		}
		lat := c.latencyFor(link, data) + serial
		if lat > 0 {
			c.notifyLatency(src, dst, lat)
		}
		c.deliverInOrder(lat, func() {
			atomic.AddInt64(&c.inflightBytes, -int64(len(data)))
			c.deliverMaybeDuplicate(data, link)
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

// deliverInOrder hands one message to this connection's delivery primitive and guarantees the peer sees writes in the order they were written.
func (c *FakeConn) deliverInOrder(lat time.Duration, fn func()) {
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
	c.deliver(lat, arrive)
}

// shouldDrop is the policy's drop question. A policy that knows the link's
// nodes gets them; every other policy sees exactly the labels it always did.
func (c *FakeConn) shouldDrop(l Link, data []byte) bool {
	if lp, ok := c.policy.(LinkPolicy); ok {
		return lp.ShouldDropLink(l, data)
	}
	return c.policy.ShouldDrop(l.Src, l.Dst, data)
}

// latencyFor is the policy's latency for this message. A bandwidth delay is
// reserved separately, when the bytes are handed to the link.
func (c *FakeConn) latencyFor(l Link, data []byte) time.Duration {
	if lp, ok := c.policy.(LinkPolicy); ok {
		return lp.LatencyLink(l, data)
	}
	return c.policy.Latency(l.Src, l.Dst, data)
}

// reserveSerial takes this message's place on the link's shared wire and
// returns how long it waits, including its own serialization. A policy with no
// bandwidth window answers without asking the schedule, so an untargeted run's
// decision count does not move.
func (c *FakeConn) reserveSerial(l Link, n int) time.Duration {
	bp, ok := c.policy.(BandwidthPolicy)
	if !ok {
		return 0
	}
	bps := bp.LinkRate(l)
	if bps == 0 {
		return 0
	}
	return c.serialDelay(n, bps)
}

// serialDelay is when these bytes can finish crossing the link if the bytes
// already queued go first: a FIFO wire at bps bytes per second, shared by
// every connection on this direction of the link.
func (c *FakeConn) serialDelay(n int, bps uint64) time.Duration {
	if n <= 0 || bps == 0 || c.serial == nil {
		return 0
	}
	wire := time.Duration((uint64(n)*uint64(time.Second) + bps - 1) / bps)
	now := time.Now()
	c.serial.mu.Lock()
	start := c.serial.free
	if start.Before(now) {
		start = now
	}
	c.serial.free = start.Add(wire)
	c.serial.mu.Unlock()
	return start.Add(wire).Sub(now)
}

// tearDown closes BOTH ends of the connection: a stream that lost bytes cannot be resumed, and the only thing a peer can do with it is start over.
func (c *FakeConn) tearDown() {
	c.abort()
	if c.peer != nil {
		c.peer.abort()
	}
}

// deliverMaybeDuplicate delivers data to the peer and, if the policy says yes for this message, delivers it a second time.
func (c *FakeConn) deliverMaybeDuplicate(data []byte, l Link) {
	c.peer.deliverData(data)
	if !c.shouldDuplicate(l, data) {
		return
	}
	dup := make([]byte, len(data))
	copy(dup, data)
	c.peer.deliverData(dup)
}

// shouldDuplicate is the duplication question with the same link context the
// drop and latency questions use.
func (c *FakeConn) shouldDuplicate(l Link, data []byte) bool {
	if lp, ok := c.policy.(LinkPolicy); ok {
		return lp.ShouldDuplicateLink(l, data)
	}
	d, ok := c.policy.(DuplicatingPolicy)
	return ok && d.ShouldDuplicate(l.Src, l.Dst, data)
}

// notifyLatency reports the latency a message's delivery carries, to an observer that asked for it.
func (c *FakeConn) notifyLatency(src, dst string, delay time.Duration) {
	o, ok := c.observer.(LatencyObserver)
	if !ok {
		return
	}
	o.OnLatency(LatencyObs{
		Conn:    src,
		Peer:    dst,
		DelayMs: delay.Milliseconds(),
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
	c.observer.OnWrite(WriteObs{
		Conn:    c.localAddr.String(),
		Peer:    c.remoteAddr.String(),
		ConnSeq: seq,
		Len:     len(payload),
		Queued:  queued,
		TsMs:    time.Now().UnixMilli(),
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
	if c.selfClosed {
		c.mu.Unlock()
		return nil
	}
	// The peer's FIN may have arrived first. The local close is still real:
	// reads and writes from now on see net.ErrClosed, but there is no second
	// FIN to send.
	peerAlreadyClosed := c.closed
	c.closed = true
	c.selfClosed = true
	c.signalWakeup() // unblock our own blocked readers
	c.mu.Unlock()
	// Unblock a writer parked on THIS conn for buffer space: its wakeup source is its peer's reader, and
	// after this close there will not be one.
	select {
	case c.writeCh <- struct{}{}:
	default:
	}
	if peerAlreadyClosed {
		return nil
	}

	// Notify the peer behind every write already accepted: a socket's close
	// sends its buffered bytes and then the FIN. The FIN also wakes the peer's
	// blocked reader and writer.
	c.signalPeerWritable()
	c.deliverFIN()
	return nil
}

// abort closes both ends without delivering queued data, as a crash or a torn
// stream does. Close is the orderly path: it sends buffered bytes and then a
// FIN. An abort keeps the crash boundary, so a restarted peer cannot receive a
// message the old process had queued when its power was cut.
func (c *FakeConn) abort() {
	c.mu.Lock()
	c.closed = true
	c.aborted = true
	// Not selfClosed: a crash is not the owner's orderly close, so its old
	// goroutines see a dead transport (EOF), as they did before the close
	// semantics matched a socket.
	c.signalWakeup()
	c.mu.Unlock()
	select {
	case c.writeCh <- struct{}{}:
	default:
	}
	if c.peer != nil {
		c.peer.mu.Lock()
		c.peer.closed = true
		c.peer.aborted = true
		c.peer.signalWakeup()
		c.peer.mu.Unlock()
		select {
		case c.peer.writeCh <- struct{}{}:
		default:
		}
		c.peer.stopPump()
	}
	c.stopPump()
}

// deliverFIN queues the peer's FIN behind this connection's already-accepted
// writes, so an orderly close sends its data before EOF. It runs on the
// delivery pump; when nothing was ever queued there is no pump, and the FIN is
// delivered inline.
func (c *FakeConn) deliverFIN() {
	c.deliverMu.Lock()
	if c.pumpStopped {
		c.deliverMu.Unlock()
		c.finishPeer()
		return
	}
	c.deliverQueue = append(c.deliverQueue, func() {
		c.finishPeer()
		c.stopPump()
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
}

// finishPeer marks the peer's read side closed and ends both delivery pumps, as
// the old Close did immediately. It runs after the queued data, on the pump.
func (c *FakeConn) finishPeer() {
	if c.peer == nil {
		return
	}
	c.peer.mu.Lock()
	c.peer.closed = true
	c.peer.signalWakeup()
	c.peer.mu.Unlock()
	// A writer parked on the peer's side must observe the close and stop
	// waiting for a reader that is gone.
	select {
	case c.peer.writeCh <- struct{}{}:
	default:
	}
	// Both pumps end here: a closed conn takes no more deliveries, and a parked pump left behind
	// would keep a synctest bubble from draining.
	c.peer.stopPump()
}

// markSilenced makes this endpoint behave as though its peer's host vanished:
// buffered bytes are discarded, reads wait for their deadline or a close, and
// writes are accepted without crossing. It never reports EOF or ECONNRESET.
func (c *FakeConn) markSilenced() {
	c.mu.Lock()
	if c.silenced {
		c.mu.Unlock()
		return
	}
	c.silenced = true
	c.readBuf.Reset()
	c.arrivals = 0
	c.signalWakeup()
	c.mu.Unlock()
	select {
	case c.writeCh <- struct{}{}:
	default:
	}
}

// involvesNode reports whether either endpoint of this connection belongs to
// node.
func (c *FakeConn) involvesNode(node string) bool {
	if node == "" {
		return false
	}
	if c.nodeName() == node {
		return true
	}
	return c.peer != nil && c.peer.nodeName() == node
}

// deliverData is called when a delivery fires. It appends data to
// the read buffer and signals any blocked reader via readCh.
func (c *FakeConn) deliverData(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reset || c.silenced || c.aborted {
		return // the stream is gone; a message still in flight cannot revive it
	}
	c.readBuf.Write(data)
	c.arrivals++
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
	past := !t.IsZero() && time.Now().After(t)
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
	remaining := time.Until(t)
	if remaining <= 0 {
		c.signalWakeup()
		return
	}
	time.AfterFunc(remaining, func() { c.wakeExpiredReader(t) })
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
	if c.peer == nil {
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
		if c.resetEither() {
			return resetError("write")
		}
		if c.sendWindow() > 0 {
			return nil
		}
		if c.selfClosedState() {
			return net.ErrClosed // our own Close woke us: the socket is gone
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
		rtseam.MarkWait(rtseam.WaitNet)
		select {
		case <-c.writeCh:
		case <-timeout:
			rtseam.ClearWait()
			return ErrDeadlineExceeded
		}
		rtseam.ClearWait()
	}
}

// closedState reports whether this conn has closed (used by the dialer's tracking pruner).
func (c *FakeConn) closedState() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// selfClosedState reports whether the endpoint's owner closed it.
func (c *FakeConn) selfClosedState() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.selfClosed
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

// resetEither reports whether this conn or its peer was reset.
func (c *FakeConn) resetEither() bool {
	c.mu.Lock()
	mine := c.reset
	c.mu.Unlock()
	if mine {
		return true
	}
	if c.peer == nil {
		return false
	}
	c.peer.mu.Lock()
	theirs := c.peer.reset
	c.peer.mu.Unlock()
	return theirs
}

// SetNode names the simulated node this endpoint belongs to. The dialer sets
// it for connections it creates; a hand-built pair names its ends here. Naming
// an end also arms any scheduled reset for both ends, because a reset's route
// needs the far end's name too.
func (c *FakeConn) SetNode(node string) {
	c.mu.Lock()
	c.node = node
	c.mu.Unlock()
	c.armReset()
	if c.peer != nil {
		c.peer.armReset()
	}
}

// armReset schedules this endpoint's next reset instant, if a reset policy has
// one ahead on its outbound route. One timer per endpoint is enough: a reset
// takes the pair, and each direction's window arms its own sender.
func (c *FakeConn) armReset() {
	rp, ok := c.policy.(ResettingPolicy)
	if !ok {
		return
	}
	c.mu.Lock()
	armed := c.resetArmed || c.closed || c.reset
	c.mu.Unlock()
	if armed {
		return
	}
	link := c.linkFor()
	delay, ok := rp.NextReset(link)
	if !ok {
		return
	}
	c.mu.Lock()
	if c.resetArmed || c.closed || c.reset {
		c.mu.Unlock()
		return
	}
	c.resetArmed = true
	c.mu.Unlock()
	if delay < 0 {
		delay = 0
	}
	c.deliver(delay, func() {
		if c.closedEither() {
			return // the connection was gone before the instant: it is not one this reset takes
		}
		if rp.Reset(c.linkFor()) {
			c.resetPair()
		}
	})
}

// Reset makes both ends of the connection report ECONNRESET on reads and
// writes and wakes anything parked on either end, as a TCP RST does. The
// endpoints still have to be closed by their owners.
func (c *FakeConn) Reset() { c.resetPair() }

// resetPair marks both ends reset and wakes their blocked readers and writers.
// It is idempotent, so the two endpoints' timers may both fire; the observer is
// told once per pair, on the transition.
func (c *FakeConn) resetPair() {
	changed := c.markReset()
	if c.peer != nil {
		changed = c.peer.markReset() || changed
	}
	if !changed {
		return
	}
	if o, ok := c.observer.(ResetObserver); ok {
		l := c.linkFor()
		o.OnReset(ResetObs{Link: l.Src + " -> " + l.Dst, From: l.From, To: l.To, TsMs: time.Now().UnixMilli()})
	}
}

// markReset makes this endpoint's reads and writes report ECONNRESET and wakes
// anything parked on it. It reports whether this call made the change.
func (c *FakeConn) markReset() bool {
	c.mu.Lock()
	if c.reset {
		c.mu.Unlock()
		return false
	}
	c.reset = true
	c.signalWakeup()
	c.mu.Unlock()
	select {
	case c.writeCh <- struct{}{}:
	default:
	}
	return true
}

// checkReadDeadline returns ErrDeadlineExceeded if a read deadline is set and has expired.
func (c *FakeConn) checkReadDeadline() error {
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
