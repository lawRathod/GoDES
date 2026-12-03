package etcd

import (
	"net"
	"testing"
	"time"

	"go.etcd.io/etcd/client/pkg/v3/transport"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/net/fake"
)

func TestEtcdServesASimulatedConnection(t *testing.T) {
	sim, err := core.NewSimulation(1, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("new simulation: %v", err)
	}
	dialer := fake.NewFakeDialer(sim, 0)
	pl := dialer.RegisterListener("127.0.0.1:40000")

	// The two wrappers etcd applies to its client listener, in the order it applies them.
	ka, err := transport.NewKeepAliveListener(transport.LimitListener(pl, 1024), "tcp", nil)
	if err != nil {
		t.Fatalf("NewKeepAliveListener: %v", err)
	}

	// A client connection through the transport, so the wrapper has something to accept.
	go func() {
		if c, err := dialer.DialContext(t.Context(), "127.0.0.1:40000"); err == nil {
			_ = c
		}
	}()

	done := make(chan net.Conn, 1)
	refused := make(chan error, 1)
	go func() {
		c, err := ka.Accept()
		if err != nil {
			refused <- err
			return
		}
		done <- c
	}()

	select {
	case c := <-done:
		_ = c.Close()
		t.Logf("ETCDBOUNDARY a simulated %T is accepted by etcd's wrappers (keepalive skipped, as patched)", c)
	case err := <-refused:
		t.Fatalf("etcd's listener wrappers refused a simulated connection (%v); the vendored client/pkg patch is not active", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Accept never returned on a simulated connection")
	}
}
