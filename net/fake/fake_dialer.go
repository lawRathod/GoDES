package fake

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

func serverLabel(addr string) string { return "server-" + addr }

// refuseAddr is a connect that reached the destination and was refused.
func refuseAddr(addr string) error {
	return &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: fmt.Errorf("fake: connect to %q refused: %w", addr, syscall.ECONNREFUSED),
	}
}

// blackholedAddr is a connect whose SYN was dropped and which therefore ran
// out its context: the timeout a target sees on a partitioned link, not the
// refusal it sees from a closed port.
func blackholedAddr(addr string, err error) error {
	return &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: fmt.Errorf("fake: connect to %q blackholed: %w", addr, err),
	}
}

// shouldFail is the dial refusal, with the link's nodes when the policy knows
// how to use them.
func (d *FakeDialer) shouldFail(l Link) bool {
	if lp, ok := d.policy.(LinkPolicy); ok {
		return lp.ShouldFailLink(l, nil)
	}
	fp, ok := d.policy.(FailingPolicy)
	return ok && fp.ShouldFail(l.Src, l.Dst, nil)
}

// shouldBlackhole reports whether this connect's SYN is dropped. The dial then
// waits for its context instead of reaching the listener.
func (d *FakeDialer) shouldBlackhole(l Link) bool {
	bp, ok := d.policy.(BlackholePolicy)
	return ok && bp.ShouldBlackhole(l, nil)
}

// FakeDialer implements a gRPC-compatible context dialer that returns FakeConn instances instead of real TCP connections.
type FakeDialer struct {
	latency time.Duration
	policy  NetworkPolicy
	// deliver realizes a message's delay. The default uses the program's own
	// timer, which is the synctest bubble's virtual clock inside a run.
	deliver func(delay time.Duration, fn func())

	// observer is propagated to every connection created after
	// SetTransportObserver; nil = tracing off.
	observer TransportObserver

	// streamDrop is propagated to every connection this dialer creates: a dropped write tears the
	// connection down instead of deleting bytes from the stream. See FakeConn.streamDrop.
	streamDrop bool

	mu        sync.Mutex
	registry  map[string]*FakeConn     // addr → server-side FakeConn
	listeners map[string]*FakeListener // addr → registered listener
	// closed names addresses whose listener was closed. A dial that resolves
	// after the close must be refused, not fall through to the legacy pending-
	// connection path and come back with a live pair no one owns.
	closed  map[string]bool
	clients map[string][]*FakeConn
	// conns is every endpoint created by DialContext, both sides, so CloseNode can cut one
	// node's connections. Closed endpoints are pruned on each dial.
	conns     []*FakeConn
	dialCount atomic.Int64

	// serials is one shared wire per directional link, so every connection
	// between the same two ends queues behind the same bandwidth window.
	serialMu sync.Mutex
	serials  map[string]*serialQueue
}

// NewFakeDialer creates a FakeDialer. latency is the base delivery delay
// for all connections created through this dialer.
func NewFakeDialer(latency time.Duration) *FakeDialer {
	return &FakeDialer{
		latency:   latency,
		deliver:   bubbleDeliver,
		registry:  make(map[string]*FakeConn),
		listeners: make(map[string]*FakeListener),
		closed:    make(map[string]bool),
		clients:   make(map[string][]*FakeConn),
	}
}

// NewFakeDialerWithPolicy creates a FakeDialer driven by a NetworkPolicy.
func NewFakeDialerWithPolicy(policy NetworkPolicy) *FakeDialer {
	if policy == nil {
		panic("fake: nil policy in NewFakeDialerWithPolicy")
	}
	return &FakeDialer{
		policy:    policy,
		deliver:   bubbleDeliver,
		registry:  make(map[string]*FakeConn),
		listeners: make(map[string]*FakeListener),
		closed:    make(map[string]bool),
		clients:   make(map[string][]*FakeConn),
	}
}

// bubbleDeliver is the transport's only delivery primitive: a timer on the
// program's clock, which is virtual inside a synctest bubble.
func bubbleDeliver(delay time.Duration, fn func()) {
	time.AfterFunc(delay, fn)
}

// RegisterListener creates and registers a FakeListener for the given address.
func (d *FakeDialer) SetStreamDrop(on bool) {
	d.mu.Lock()
	d.streamDrop = on
	d.mu.Unlock()
}

// streamDropEnabled reports the dialer's stream-drop declaration.
func (d *FakeDialer) streamDropEnabled() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.streamDrop
}

func (d *FakeDialer) RegisterListener(addr string) *FakeListener {
	d.mu.Lock()
	defer d.mu.Unlock()

	l := newFakeListener(addr)
	d.listeners[addr] = l
	delete(d.closed, addr)
	l.SetCloseHook(func() {
		d.mu.Lock()
		if d.listeners[addr] == l {
			delete(d.listeners, addr)
			d.closed[addr] = true
		}
		d.mu.Unlock()
	})
	return l
}

func (d *FakeDialer) DialContext(ctx context.Context, addr string) (net.Conn, error) {
	d.dialCount.Add(1)
	d.mu.Lock()
	obs := d.observer
	listener, hasListener := d.listeners[addr]
	wasClosed := d.closed[addr]
	d.mu.Unlock()
	if wasClosed {
		return nil, refuseAddr(addr)
	}
	if o, ok := obs.(DialObserver); ok {
		o.OnDial(DialObs{Node: rtseam.NodeName(), Peer: addr, TsMs: time.Now().UnixMilli()})
	}

	// Listener-based path: deliver to registered listener. The dialing
	// goroutine is the source node; the listener's owner is the destination,
	// which is how a link fault reaches a real host:port.
	if hasListener {
		clientNode := rtseam.NodeName()
		link := Link{Src: "", Dst: serverLabel(addr), From: clientNode, To: listener.Owner()}
		if d.shouldFail(link) {
			return nil, refuseAddr(addr)
		}
		if d.shouldBlackhole(link) {
			<-ctx.Done()
			err := ctx.Err()
			if err == nil {
				err = context.Canceled
			}
			return nil, blackholedAddr(addr, err)
		}

		client, server := d.pair(addr, obs)
		client.setNode(clientNode)
		server.setNode(listener.Owner())
		d.attachSerials(client, server)
		client.armReset()
		server.armReset()
		if !listener.sendConn(server) {
			_ = client.Close()
			return nil, fmt.Errorf("fake: listener for %q is closed", addr)
		}
		d.mu.Lock()
		d.trackLocked(client.LocalAddr().String(), client)
		d.trackPairLocked(client, server)
		d.mu.Unlock()
		return client, nil
	}

	// Legacy registry path.
	link := Link{Src: "", Dst: serverLabel(addr)}
	if d.shouldFail(link) {
		return nil, refuseAddr(addr)
	}
	d.mu.Lock()
	_, pending := d.registry[addr]
	d.mu.Unlock()
	if pending {
		return nil, fmt.Errorf("fake: address %q already has a pending connection", addr)
	}

	client, server := d.pair(addr, obs)
	client.setNode(rtseam.NodeName())
	d.attachSerials(client, server)
	client.armReset()
	server.armReset()

	d.mu.Lock()
	if _, exists := d.registry[addr]; exists {
		d.mu.Unlock()
		_ = client.Close()
		return nil, fmt.Errorf("fake: address %q already has a pending connection", addr)
	}
	d.registry[addr] = server
	d.trackLocked(client.LocalAddr().String(), client)
	d.trackPairLocked(client, server)
	d.mu.Unlock()
	return client, nil
}

// pair builds the two endpoints of one dial with this dialer's policy,
// delivery, stream-drop declaration and observer.
func (d *FakeDialer) pair(addr string, obs TransportObserver) (*FakeConn, *FakeConn) {
	clientLabel := fmt.Sprintf("client-to-%s", addr)
	serverLabel := fmt.Sprintf("server-%s", addr)
	var client, server *FakeConn
	if d.policy != nil {
		client, server = NewFakeConnPairWithPolicy(clientLabel, serverLabel, d.policy)
	} else {
		client, server = NewFakeConnPair(clientLabel, serverLabel, d.latency)
	}
	client.deliver = d.deliver
	server.deliver = d.deliver
	if d.streamDropEnabled() {
		client.streamDrop, server.streamDrop = true, true
	}
	if obs != nil {
		client.observer = obs
		server.observer = obs
	}
	return client, server
}

// attachSerials gives both endpoints the shared wire for their direction, so
// every connection between the same two link ends queues behind the same
// bytes. A link with no node labels falls back to the endpoint labels.
func (d *FakeDialer) attachSerials(client, server *FakeConn) {
	client.serial = d.serialFor(serialKey(client.linkFor()))
	server.serial = d.serialFor(serialKey(server.linkFor()))
}

func (d *FakeDialer) serialFor(key string) *serialQueue {
	d.serialMu.Lock()
	defer d.serialMu.Unlock()
	if d.serials == nil {
		d.serials = map[string]*serialQueue{}
	}
	q, ok := d.serials[key]
	if !ok {
		q = &serialQueue{}
		d.serials[key] = q
	}
	return q
}

func serialKey(l Link) string {
	from, to := l.From, l.To
	if from == "" {
		from = l.Src
	}
	if to == "" {
		to = l.Dst
	}
	return from + "\x00" + to
}

// SetBubbleDelivery installs the primitive that realizes a message's delay.
func (d *FakeDialer) SetBubbleDelivery(fn func(delay time.Duration, fn func())) {
	d.deliver = fn
}

// SetTransportObserver attaches a TransportObserver to every connection created after the call (both endpoints of each pair).
func (d *FakeDialer) SetTransportObserver(obs TransportObserver) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.observer = obs
}

// maxTrackedConns bounds how many client-side conns one dialer remembers at once, per address AND in total.
const (
	maxTrackedConns      = 4096
	maxTrackedConnsPerID = 128
)

// trackLocked is track with d.mu already held (both dial paths hold it when they reach here).
func (d *FakeDialer) trackLocked(label string, c *FakeConn) {
	live := d.clients[label][:0]
	for _, old := range d.clients[label] {
		if old.closedState() {
			continue
		}
		live = append(live, old)
	}
	d.clients[label] = live
	if len(live) >= maxTrackedConnsPerID || d.tracked() >= maxTrackedConns {
		// Refused rather than silently untracked: the target sees a dead conn, which is what a server out
		// of descriptors gives it, instead of a leak that only Close would ever find.
		go func() { _ = c.Close() }() // never call Close while holding the dialer's lock
		return
	}
	d.clients[label] = append(d.clients[label], c)
}

// trackPairLocked remembers both endpoints of a dial so CloseNode can cut them. It prunes
// endpoints that are already closed, keeping the list proportional to live connections.
func (d *FakeDialer) trackPairLocked(cs ...*FakeConn) {
	live := d.conns[:0]
	for _, c := range d.conns {
		if !c.closedState() {
			live = append(live, c)
		}
	}
	d.conns = append(live, cs...)
}

// CloseNode closes every endpoint owned by node: its listeners and both sides of every
// connection in which either endpoint belongs to it. It is how a simulated crash makes a
// node unreachable without a graceful shutdown. The count is the number of listeners and
// endpoints closed.
func (d *FakeDialer) CloseNode(node string) int {
	d.mu.Lock()
	var listeners []*FakeListener
	for _, l := range d.listeners {
		if l.Owner() == node {
			listeners = append(listeners, l)
		}
	}
	var conns []*FakeConn
	for _, c := range d.conns {
		if c.nodeName() == node && !c.closedState() {
			conns = append(conns, c)
		}
	}
	d.mu.Unlock()
	for _, l := range listeners {
		_ = l.Close()
	}
	for _, c := range conns {
		c.abort() // a crash is not a graceful close: queued bytes do not cross
	}
	return len(listeners) + len(conns)
}

// ResetNode cuts one node's established connections with ECONNRESET at both
// ends: every connection in which either endpoint belongs to node is reset,
// and the node's listeners are closed so its addresses are released. It is the
// transport half of crash.process; readers and writers wake with the reset
// error rather than EOF. The count is the number of listeners and endpoints
// touched.
func (d *FakeDialer) ResetNode(node string) int {
	d.mu.Lock()
	var listeners []*FakeListener
	for _, l := range d.listeners {
		if l.Owner() == node {
			listeners = append(listeners, l)
		}
	}
	var conns []*FakeConn
	for _, c := range d.conns {
		if c.involvesNode(node) && !c.closedState() {
			conns = append(conns, c)
		}
	}
	d.mu.Unlock()
	for _, l := range listeners {
		_ = l.Close()
	}
	for _, c := range conns {
		c.resetPair()
	}
	return len(listeners) + len(conns)
}

// SilenceNode makes one node unreachable the way a dead host is: its listeners
// are closed, and every connection in which either endpoint belongs to it
// becomes silent. A peer's reads wait until their own deadline, writes are
// accepted but never arrive, and no FIN or RST is delivered. A restart makes
// new connections; old ones stay dead. The count is the number of listeners
// and endpoints touched.
func (d *FakeDialer) SilenceNode(node string) int {
	d.mu.Lock()
	var listeners []*FakeListener
	for _, l := range d.listeners {
		if l.Owner() == node {
			listeners = append(listeners, l)
		}
	}
	var conns []*FakeConn
	for _, c := range d.conns {
		if c.involvesNode(node) && !c.closedState() {
			conns = append(conns, c)
		}
	}
	d.mu.Unlock()
	for _, l := range listeners {
		_ = l.Close()
	}
	for _, c := range conns {
		c.markSilenced()
	}
	return len(listeners) + len(conns)
}

// CloseSilenced closes every endpoint of this node that a host crash
// silenced, without touching listeners or live connections. A restarted host's
// old connections are still dead; closing them here releases the peers' HTTP
// and probe goroutines at the restart instant instead of leaving them blocked
// forever on a socket no packet will ever reach.
func (d *FakeDialer) CloseSilenced(node string) int {
	d.mu.Lock()
	var conns []*FakeConn
	for _, c := range d.conns {
		if c.involvesNode(node) && !c.closedState() {
			c.mu.Lock()
			silent := c.silenced
			c.mu.Unlock()
			if silent {
				conns = append(conns, c)
			}
		}
	}
	d.mu.Unlock()
	for _, c := range conns {
		c.abort() // a lost host never delivers the bytes it had queued
	}
	return len(conns)
}

// tracked counts the conns currently remembered (caller holds d.mu).
func (d *FakeDialer) tracked() int {
	n := 0
	for _, cs := range d.clients {
		n += len(cs)
	}
	return n
}

// Close closes every tracked client-side connection.
func (d *FakeDialer) Close() error {
	d.mu.Lock()
	conns := make([]*FakeConn, 0, len(d.clients))
	for _, cs := range d.clients {
		conns = append(conns, cs...)
	}
	d.clients = make(map[string][]*FakeConn)
	d.mu.Unlock()
	var errs []error
	for _, c := range conns {
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// DialCount returns the total number of DialContext calls made on this dialer.
func (d *FakeDialer) DialCount() int64 {
	return d.dialCount.Load()
}

// Accept retrieves and removes the server-side FakeConn for the given
// address. Returns nil if no pending connection exists for that address.
func (d *FakeDialer) Accept(addr string) *FakeConn {
	d.mu.Lock()
	defer d.mu.Unlock()

	conn, ok := d.registry[addr]
	if !ok {
		return nil
	}
	delete(d.registry, addr)
	return conn
}
