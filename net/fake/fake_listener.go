package fake

import (
	"net"
	"sync"
)

// FakeListener implements net.Listener for the deterministic transport layer.
type FakeListener struct {
	addr     FakeAddr
	reported net.Addr
	acceptCh chan net.Conn // server-side conns delivered here
	closeCh  chan struct{} // signals close
	closed   bool
	// owner is the simulated node whose goroutine registered the listener; "" is the
	// unlabelled harness. CloseNode uses it to cut one node's endpoints without touching
	// another's.
	owner   string
	onClose func()
	mu      sync.Mutex
}

// newFakeListener creates a FakeListener for the given address.
// It is not exported; callers obtain listeners via FakeDialer.RegisterListener.
func newFakeListener(addr string) *FakeListener {
	return &FakeListener{
		addr:     NewFakeAddr(addr),
		reported: AddrFor(addr),
		acceptCh: make(chan net.Conn, 16),
		closeCh:  make(chan struct{}),
	}
}

// Accept blocks until a connection is dialed to this listener's address
// or the listener is closed.
func (l *FakeListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, net.ErrClosed
	}
	l.mu.Unlock()

	select {
	case conn := <-l.acceptCh:
		if conn == nil {
			return nil, net.ErrClosed
		}
		return conn, nil
	case <-l.closeCh:
		return nil, net.ErrClosed
	}
}

// Close marks the listener as closed, signals any blocked Accept calls, and drains the accept channel.
func (l *FakeListener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	close(l.closeCh)

	// Drain the accept channel to unblock any sender.
	select {
	case conn := <-l.acceptCh:
		if conn != nil {
			_ = conn.Close()
		}
	default:
	}

	hook := l.onClose
	l.onClose = nil
	l.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// SetOwner names the simulated node that owns this listener. It must be set before the
// listener is used by a node.
func (l *FakeListener) SetOwner(node string) {
	l.mu.Lock()
	l.owner = node
	l.mu.Unlock()
}

// Owner is the simulated node that registered this listener; "" is the unlabelled harness.
func (l *FakeListener) Owner() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.owner
}

// SetCloseHook installs the function Close calls once the listener has released its address. It must
// be set before the listener is used; a later call replaces the hook.
func (l *FakeListener) SetCloseHook(fn func()) {
	l.mu.Lock()
	l.onClose = fn
	l.mu.Unlock()
}

// Addr returns the listener's network address: a real *net.TCPAddr for an IP:port endpoint, so a
// target that inspects its own listener sees what the kernel would have given it.
func (l *FakeListener) Addr() net.Addr {
	return l.reported
}

// sendConn attempts to deliver a server-side connection to the listener.
func (l *FakeListener) sendConn(conn net.Conn) bool {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = conn.Close()
		return false
	}
	l.mu.Unlock()

	select {
	case l.acceptCh <- conn:
		return true
	case <-l.closeCh:
		_ = conn.Close()
		return false
	}
}
