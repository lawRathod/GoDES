package fake

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/lawRathod/GoDES/core"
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
	sim     *core.Simulation
	latency core.SimTime
	policy  NetworkPolicy
	// deliver replaces the DES delivery primitive in bubble (synctest)
	// mode; nil = DES heap events.
	deliver func(delay core.SimTime, fn func())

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
	dialCount atomic.Int64
}

// NewFakeDialer creates a FakeDialer. latency is the base delivery delay
// for all connections created through this dialer.
func NewFakeDialer(sim *core.Simulation, latency core.SimTime) *FakeDialer {
	if sim == nil {
		panic("fake: nil simulation in NewFakeDialer")
	}
	return &FakeDialer{
		sim:       sim,
		latency:   latency,
		registry:  make(map[string]*FakeConn),
		listeners: make(map[string]*FakeListener),
		clients:   make(map[string][]*FakeConn),
	}
}

// NewFakeDialerWithPolicy creates a FakeDialer driven by a NetworkPolicy.
func NewFakeDialerWithPolicy(sim *core.Simulation, policy NetworkPolicy) *FakeDialer {
	if sim == nil {
		panic("fake: nil simulation in NewFakeDialerWithPolicy")
	}
	if policy == nil {
		panic("fake: nil policy in NewFakeDialerWithPolicy")
	}
	return &FakeDialer{
		sim:       sim,
		policy:    policy,
		registry:  make(map[string]*FakeConn),
		listeners: make(map[string]*FakeListener),
		clients:   make(map[string][]*FakeConn),
	}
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
			client, server = NewFakeConnPairWithPolicy(d.sim, clientLabel, serverLabel, d.policy)
		} else {
			client, server = NewFakeConnPair(d.sim, clientLabel, serverLabel, d.latency)
		}

		if d.deliver != nil {
			client.deliver = d.deliver
			server.deliver = d.deliver
		}
		if d.streamDropEnabled() {
			client.streamDrop, server.streamDrop = true, true
		}
		if obs != nil {
			client.observer = obs
			server.observer = obs
		}
		if !listener.sendConn(server) {
			_ = client.Close()
			return nil, fmt.Errorf("fake: listener for %q is closed", addr)
		}
		d.mu.Lock()
		d.trackLocked(clientLabel, client)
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
		client, server = NewFakeConnPairWithPolicy(d.sim, clientLabel, serverLabel, d.policy)
	} else {
		client, server = NewFakeConnPair(d.sim, clientLabel, serverLabel, d.latency)
	}

	if obs != nil {
		client.observer = obs
		server.observer = obs
	}
	// Read under the lock this path already holds: streamDropEnabled would take it again and wedge.
	if d.streamDrop {
		client.streamDrop, server.streamDrop = true, true
	}
	d.registry[addr] = server
	d.trackLocked(clientLabel, client)
	d.mu.Unlock()
	if d.deliver != nil {
		client.deliver = d.deliver
		server.deliver = d.deliver
	}
	return client, nil
}

// SetBubbleDelivery replaces the DES delivery primitive with a caller- provided one (synctest virtual-time timer).
func (d *FakeDialer) SetBubbleDelivery(fn func(delay core.SimTime, fn func())) {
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
