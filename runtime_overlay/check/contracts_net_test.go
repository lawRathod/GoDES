//go:build dstseed

package overlaycheck

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubAddr string

func (a stubAddr) Network() string { return "sim" }
func (a stubAddr) String() string  { return string(a) }

type stubListener struct{ addr net.Addr }

func (l *stubListener) Accept() (net.Conn, error) {
	return nil, errors.New("stubListener: Accept is not implemented")
}
func (l *stubListener) Close() error   { return nil }
func (l *stubListener) Addr() net.Addr { return l.addr }

// TestContractNetDialRoutes proves the dial hook is consulted, that its conn
// and error are returned when it claims an address, that a declined address
// still reaches the kernel, and that a hook which itself dials does not
// re-enter.
func TestContractNetDialRoutes(t *testing.T) {
	declareContract(t, "hooks/net/dial.hook:19")

	real := startEcho(t)
	const (
		dialSentinel    = "sim-dial:1"
		reenterSentinel = "sim-reenter:1"
		errSentinel     = "sim-err:1"
	)
	var peer net.Conn
	netSeamRegister(
		func(_ context.Context, network, address string) (net.Conn, error, bool) {
			switch address {
			case dialSentinel:
				near, far := net.Pipe()
				peer = far
				return near, nil, true
			case reenterSentinel:
				c, err := net.Dial("tcp", real)
				return c, err, true
			case errSentinel:
				return nil, errors.New("simulated endpoint unavailable"), true
			}
			return nil, nil, false
		}, nil)
	t.Cleanup(func() { netSeamRegister(nil, nil) })

	c, err := net.Dial("tcp", dialSentinel)
	if err != nil {
		t.Fatalf("dial %s: %v", dialSentinel, err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = peer.Write([]byte("sim")) }()
	buf := make([]byte, 3)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read intercepted conn: %v", err)
	}
	if string(buf) != "sim" {
		t.Fatalf("intercepted dial carried %q, want %q", buf, "sim")
	}

	// Coexistence: an address the hook declines still goes to the kernel.
	if got := roundTrip(t, real); got != "ping" {
		t.Fatalf("real address through a registered seam: got %q", got)
	}
	// Re-entrancy: the hook dials a real address from inside the hook.
	if got := roundTrip(t, reenterSentinel); got != "ping" {
		t.Fatalf("re-entrant dial: got %q", got)
	}
	// Error propagation: ok=true with an error must not fall back to the kernel.
	if _, err := net.Dial("tcp", errSentinel); err == nil {
		t.Fatal("dial to a failing simulated endpoint returned no error")
	} else if !strings.Contains(err.Error(), "simulated endpoint unavailable") {
		t.Fatalf("dial error %q is not the hook's", err)
	}
}

// TestContractNetDialConcurrent drives the hook from many goroutines at once.
// The re-entrancy guard and the skip counter are shared state in the generated
// hook; under -race this contract catches unsynchronised access (the 0F thread
// found exactly that on main).
func TestContractNetDialConcurrent(t *testing.T) {
	declareContract(t, "hooks/net/dial.hook:19")

	const sentinel = "sim-concurrent:1"
	netSeamRegister(
		func(_ context.Context, network, address string) (net.Conn, error, bool) {
			if address != sentinel {
				return nil, nil, false
			}
			near, far := net.Pipe()
			go func() { _ = far.Close() }()
			return near, nil, true
		}, nil)
	t.Cleanup(func() { netSeamRegister(nil, nil) })

	const n = 32
	errs := make(chan error, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			c, err := net.Dial("tcp", sentinel)
			if err != nil {
				errs <- err
				return
			}
			_ = c.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent dial: %v", err)
	}
}

// TestContractNetListenRoutes proves the listen hook is consulted and returns
// its listener, while real addresses still listen through the kernel.
func TestContractNetListenRoutes(t *testing.T) {
	declareContract(t, "hooks/net/dial.hook:23")

	real := startEcho(t)
	const listenSentinel = "sim-listen:1"
	netSeamRegister(nil,
		func(_ context.Context, network, address string) (net.Listener, error, bool) {
			if address != listenSentinel {
				return nil, nil, false
			}
			return &stubListener{addr: stubAddr(listenSentinel)}, nil, true
		})
	t.Cleanup(func() { netSeamRegister(nil, nil) })

	ln, err := net.Listen("tcp", listenSentinel)
	if err != nil {
		t.Fatalf("listen %s: %v", listenSentinel, err)
	}
	defer ln.Close()
	if got := ln.Addr().String(); got != listenSentinel {
		t.Fatalf("intercepted listen reported %q, want %q", got, listenSentinel)
	}
	if got := roundTrip(t, real); got != "ping" {
		t.Fatalf("real loopback after a registered listen seam: got %q", got)
	}
}
