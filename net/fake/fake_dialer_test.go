package fake

import (
	"context"
	"testing"

	"github.com/lawRathod/GoDES/core"
)

func TestFakeDialerImplementsSignature(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(1))

	fn := dialer.DialContext
	_ = fn
}

func TestFakeDialerDialContextCreatesConn(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(1))

	conn, err := dialer.DialContext(context.Background(), "target:1")
	if err != nil {
		t.Fatalf("DialContext error: %v", err)
	}
	if conn == nil {
		t.Fatal("expected non-nil conn")
	}

	serverConn := dialer.Accept("target:1")
	if serverConn == nil {
		t.Fatal("expected server conn in registry")
	}

	conn.Write([]byte("ping"))
	sim.Run()

	buf := make([]byte, 10)
	n, err := serverConn.Read(buf)
	if err != nil {
		t.Fatalf("server Read error: %v", err)
	}
	if string(buf[:n]) != "ping" {
		t.Fatalf("got %q, want %q", string(buf[:n]), "ping")
	}
}

// TestFakeDialerAcceptRemovesFromRegistry verifies that Accept removes the
// server-side connection from the registry, so a second Accept returns nil.
func TestFakeDialerAcceptRemovesFromRegistry(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))

	conn, _ := dialer.DialContext(context.Background(), "svc:1")
	_ = conn

	srv := dialer.Accept("svc:1")
	if srv == nil {
		t.Fatal("expected server conn on first Accept")
	}

	srv2 := dialer.Accept("svc:1")
	if srv2 != nil {
		t.Fatal("expected nil on second Accept")
	}
}

// TestFakeDialerDuplicateDialErrors verifies that DialContext returns an
// error when called twice for the same address before Accept.
func TestFakeDialerDuplicateDialErrors(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))

	_, err := dialer.DialContext(context.Background(), "dup:1")
	if err != nil {
		t.Fatalf("first DialContext error: %v", err)
	}

	_, err = dialer.DialContext(context.Background(), "dup:1")
	if err == nil {
		t.Fatal("expected error on duplicate DialContext")
	}
}

// TestFakeDialerAcceptReturnsNilForNoDialer verifies that Accept on an
// address that was never dialed returns nil.
func TestFakeDialerAcceptReturnsNilForNoDialer(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))

	srv := dialer.Accept("never:dialed")
	if srv != nil {
		t.Fatal("expected nil for undialed address")
	}
}

// TestFakeDialerDeterminism verifies that a given seed produces identical
// traces across multiple runs.
func TestFakeDialerDeterminism(t *testing.T) {
	run := func(seed int64) []string {
		sim, _ := core.NewSimulation(seed, core.FIFOPolicy{})
		dialer := NewFakeDialer(sim, core.NewSimTime(1))

		c1, _ := dialer.DialContext(context.Background(), "a:1")
		c2, _ := dialer.DialContext(context.Background(), "b:1")

		c1.Write([]byte("m1"))
		c2.Write([]byte("m2"))
		sim.Run()

		s1 := dialer.Accept("a:1")
		s2 := dialer.Accept("b:1")

		results := make([]string, 0, 2)
		buf := make([]byte, 10)
		n, _ := s1.Read(buf)
		results = append(results, string(buf[:n]))
		n, _ = s2.Read(buf)
		results = append(results, string(buf[:n]))
		return results
	}

	r1 := run(99)
	r2 := run(99)
	if r1[0] != r2[0] || r1[1] != r2[1] {
		t.Fatalf("non-deterministic: %v vs %v", r1, r2)
	}
}
