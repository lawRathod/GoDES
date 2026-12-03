package fake

import (
	"errors"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"
)

// Compile-time interface checks.
var _ NetworkPolicy = (*SimpleNetworkPolicy)(nil)

func TestSimpleNetworkPolicyNoFaults(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
		Latency:  core.NewSimTime(5),
		DropRate: 0.0,
	})

	if policy.ShouldDrop("a", "b", []byte("msg")) {
		t.Fatal("expected no drop with 0.0 rate")
	}
	if got := policy.Latency("a", "b", []byte("msg")); got != core.NewSimTime(5) {
		t.Fatalf("expected latency 5, got %d", got)
	}
}

func TestSimpleNetworkPolicyAlwaysDrop(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
		Latency:  core.NewSimTime(1),
		DropRate: 1.0,
	})

	if !policy.ShouldDrop("a", "b", []byte("x")) {
		t.Fatal("expected drop with 1.0 rate")
	}
}

func TestSimpleNetworkPolicyClampsNegativeDropRate(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
		Latency:  core.NewSimTime(1),
		DropRate: -0.5,
	})
	for i := 0; i < 10; i++ {
		if policy.ShouldDrop("a", "b", []byte{byte(i)}) {
			t.Fatal("expected no drop with negative clamped drop rate")
		}
	}
}

func TestSimpleNetworkPolicyClampsExcessiveDropRate(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
		Latency:  core.NewSimTime(1),
		DropRate: 2.0,
	})
	for i := 0; i < 10; i++ {
		if !policy.ShouldDrop("a", "b", []byte{byte(i)}) {
			t.Fatal("expected drop with excessive clamped drop rate")
		}
	}
}

func TestNetworkPolicyDeterminism(t *testing.T) {
	run := func(seed int64) []bool {
		sim, _ := core.NewSimulation(seed, core.FIFOPolicy{})
		policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
			Latency:  core.NewSimTime(3),
			DropRate: 0.5,
		})
		results := make([]bool, 20)
		for i := 0; i < 20; i++ {
			results[i] = policy.ShouldDrop("a", "b", []byte{byte(i)})
		}
		return results
	}
	r1 := run(77)
	r2 := run(77)
	for i := 0; i < 20; i++ {
		if r1[i] != r2[i] {
			t.Fatalf("non-deterministic drop at i=%d: %v vs %v", i, r1[i], r2[i])
		}
	}
}

func TestFakeConnWithNetworkPolicyDrop(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
		Latency:  core.NewSimTime(1),
		DropRate: 1.0,
	})

	client, server := NewFakeConnPairWithPolicy(sim, "c:1", "s:1", policy)

	n, err := client.Write([]byte("hello"))
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	if n != 5 {
		t.Fatalf("Write short: got %d, want 5", n)
	}

	// Message was dropped — no events scheduled.
	sim.Run()

	// Set a read deadline that's already past.
	server.SetReadDeadline(time.Now().Add(-time.Second))

	// Read should fail — message was dropped, nothing arrived.
	buf := make([]byte, 1024)
	_, err = server.Read(buf)
	if err == nil {
		t.Fatal("expected error reading from conn with dropped data")
	}
	if !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expected ErrDeadlineExceeded, got %v", err)
	}
}

func TestFakeConnWithNetworkPolicyDelivers(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	policy := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{
		Latency:  core.NewSimTime(1),
		DropRate: 0.0,
	})

	client, server := NewFakeConnPairWithPolicy(sim, "c:1", "s:1", policy)

	client.Write([]byte("hello"))

	sim.Run() // deliver scheduled events

	buf := make([]byte, 1024)
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("got %q, want hello", string(buf[:n]))
	}
}
