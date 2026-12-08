package overlaycheck

import (
	"io"
	"net"
	"testing"
	"time"
)

// startEcho brings up a real loopback listener that echoes what it receives and
// returns its address. It exists in both the stock and overlay builds, so the
// neutrality contract runs against both.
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

// TestContractNetNeutral runs in both builds: with no hook registered, the net
// seam must be invisible and loopback must take the kernel path.
func TestContractNetNeutral(t *testing.T) {
	declareContract(t,
		"hooks/net/dial.hook:19",
		"hooks/net/dial.hook:23",
	)
	addr := startEcho(t)
	if got := roundTrip(t, addr); got != "ping" {
		t.Fatalf("loopback round trip: want %q, got %q", "ping", got)
	}
}
