package overlaycheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// startEcho brings up a real loopback listener that echoes what it receives and
// returns its address.
func startEcho(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	addr := ln.Addr().String()
	if addr == "" {
		t.Fatal("listener reported no address")
	}
	return addr
}

// roundTrip writes "ping" to addr and returns what comes back.
func roundTrip(t *testing.T, addr string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatalf("write to %s: %v", addr, err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read from %s: %v", addr, err)
	}
	return string(buf)
}

// TestNetSeamNeutral runs in both arms.
func TestNetSeamNeutral(t *testing.T) {
	addr := startEcho(t)
	if got := roundTrip(t, addr); got != "ping" {
		t.Fatalf("loopback round trip through the seam: want %q, got %q", "ping", got)
	}
	fmt.Printf("NETSEAM neutral=ok addr=%s\n", addr)
}

type stubAddr string

func (a stubAddr) Network() string { return "sim" }
func (a stubAddr) String() string  { return string(a) }

// stubListener stands in for a simulated endpoint.
type stubListener struct{ addr net.Addr }

func (l *stubListener) Accept() (net.Conn, error) {
	return nil, errors.New("stubListener: Accept is not implemented")
}
func (l *stubListener) Close() error   { return nil }
func (l *stubListener) Addr() net.Addr { return l.addr }

// TestNetSeamRoutes is the claim that registration reaches both sites, that a real address still takes the kernel path, and that the re-entrancy guard holds.
func TestNetSeamRoutes(t *testing.T) {
	if !netSeamPresent {
		t.Skip("net seam absent (stock build)")
	}
	real := startEcho(t)

	const (
		dialSentinel    = "sim-dial:1"
		listenSentinel  = "sim-listen:1"
		reenterSentinel = "sim-reenter:1"
		errSentinel     = "sim-err:1"
	)

	var peer net.Conn // the far end of the pipe handed to the caller
	netSeamRegister(
		func(_ context.Context, network, address string) (net.Conn, error, bool) {
			switch address {
			case dialSentinel:
				near, far := net.Pipe()
				peer = far
				return near, nil, true
			case reenterSentinel:
				// The hook itself dials a REAL address. Without the guard this
				// recurses until the stack dies.
				c, err := net.Dial("tcp", real)
				return c, err, true
			case errSentinel:
				// ok=true with an error: the seam must report this as a transport
				// failure rather than fall back to a real socket.
				return nil, errors.New("simulated endpoint unavailable"), true
			}
			return nil, nil, false
		},
		func(_ context.Context, network, address string) (net.Listener, error, bool) {
			if address != listenSentinel {
				return nil, nil, false
			}
			return &stubListener{addr: stubAddr(listenSentinel)}, nil, true
		},
	)
	t.Cleanup(func() { netSeamRegister(nil, nil) })

	c, err := net.Dial("tcp", dialSentinel)
	if err != nil {
		t.Fatalf("dial %s: %v", dialSentinel, err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	go func() { _, _ = peer.Write([]byte("sim")) }()
	buf := make([]byte, 3)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read intercepted conn: %v", err)
	}
	if string(buf) != "sim" {
		t.Fatalf("intercepted dial carried %q, want %q", buf, "sim")
	}

	// 2. listen interception: the hook's listener is returned, and it reports the
	//    simulated address -- the shape a virtual endpoint space needs.
	ln, err := net.Listen("tcp", listenSentinel)
	if err != nil {
		t.Fatalf("listen %s: %v", listenSentinel, err)
	}
	defer ln.Close()
	if got := ln.Addr().String(); got != listenSentinel {
		t.Fatalf("intercepted listen reported addr %q, want %q", got, listenSentinel)
	}

	// 3. coexistence: an address the hooks decline still goes to the kernel.
	if got := roundTrip(t, real); got != "ping" {
		t.Fatalf("real address through a registered seam: got %q, want %q", got, "ping")
	}

	// 4. re-entrancy: a hook that dials a real address must not re-enter itself.
	//    If the guard were missing this would not return at all.
	if got := roundTrip(t, reenterSentinel); got != "ping" {
		t.Fatalf("re-entrant dial: got %q, want %q", got, "ping")
	}

	if _, err := net.Dial("tcp", errSentinel); err == nil {
		t.Fatal("dial to a failing simulated endpoint returned no error")
	} else if !strings.Contains(err.Error(), "simulated endpoint unavailable") {
		t.Fatalf("dial error %q is not the hook's: the seam swallowed it", err)
	}

	fmt.Printf("NETSEAM routes=ok dial=1 listen=1 coexistence=1 reentry=1 errprop=1\n")
}
