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

func refuseAddr(addr string) error {
	return &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: fmt.Errorf("fake: connect to %q refused: %w", addr, syscall.ECONNREFUSED),
	}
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
	clients   map[string][]*FakeConn
	// conns is every endpoint created by DialContext, both sides, so CloseNode can cut one
	// node's connections. Closed endpoints are pruned on each dial.
	conns     []*FakeConn
	dialCount atomic.Int64
}

// NewFakeDialer creates a FakeDialer. latency is the base delivery delay
// for all connections created through this dialer.
func NewFakeDialer(latency time.Duration) *FakeDialer {
	return &FakeDialer{
		latency:   latency,
		deliver:   bubbleDeliver,
		registry:  make(map[string]*FakeConn),
		listeners: make(map[string]*FakeListener),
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
	l.SetCloseHook(func() {
		d.mu.Lock()
		if d.listeners[addr] == l {
			delete(d.listeners, addr)
		}
		d.mu.Unlock()
	})
	return l
}

func (d *FakeDialer) DialContext(ctx context.Context, addr string) (net.Conn, error) {
	d.dialCount.Add(1)
	if d.policy != nil {
		if fp, ok := d.policy.(FailingPolicy); ok && fp.ShouldFail("", serverLabel(addr), nil) {
			return nil, refuseAddr(addr)
		}
	}
	d.mu.Lock()
	obs := d.observer

	// Listener-based path: deliver to registered listener.
	if listener, ok := d.listeners[addr]; ok {
		d.mu.Unlock()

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
		// The client belongs to the goroutine that dialled; the server belongs to the node
		// that registered the listener. A node crash closes either endpoint and the pair
		// with it.
		client.node, server.node = rtseam.NodeName(), listener.Owner()
		if !listener.sendConn(server) {
			_ = client.Close()
			return nil, fmt.Errorf("fake: listener for %q is closed", addr)
		}
		d.mu.Lock()
		d.trackLocked(clientLabel, client)
		d.trackPairLocked(client, server)
		d.mu.Unlock()
		return client, nil
	}

	// Legacy registry path.
	if _, exists := d.registry[addr]; exists {
		d.mu.Unlock()
		return nil, fmt.Errorf("fake: address %q already has a pending connection", addr)
	}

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

	if obs != nil {
		client.observer = obs
		server.observer = obs
	}
	// Read under the lock this path already holds: streamDropEnabled would take it again and wedge.
	if d.streamDrop {
		client.streamDrop, server.streamDrop = true, true
	}
	client.node, server.node = rtseam.NodeName(), ""
	d.registry[addr] = server
	d.trackLocked(clientLabel, client)
	d.trackPairLocked(client, server)
	d.mu.Unlock()
	return client, nil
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
		if c.node == node && !c.closedState() {
			conns = append(conns, c)
		}
	}
	d.mu.Unlock()
	for _, l := range listeners {
		_ = l.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	return len(listeners) + len(conns)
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
