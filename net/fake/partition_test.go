package fake

import (
	"fmt"
	"testing"

	"github.com/lawRathod/GoDES/core"
)

func newPartTest(t *testing.T) (*core.Simulation, *PartitionPolicy) {
	t.Helper()
	sim, err := core.NewSimulation(1, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("NewSimulation: %v", err)
	}
	// The policy reads the clock via Now; wire it to sim.Now for the unit
	// test (the harness uses SimTimeOf for bubble mode).
	return sim, NewPartitionPolicy(func() core.SimTime { return sim.Now() }, PartitionConfig{StartMs: 100, EndMs: 200})
}

// TestPartitionWindow: cross-group traffic drops inside the window, flows
// outside (before and after — recovery).
func TestPartitionWindow(t *testing.T) {
	sim, p := newPartTest(t)
	// Two hosts in opposite groups.
	a := "worker-1"
	b := "server-1"
	if p.groupFn(a) == p.groupFn(b) {
		t.Fatalf("test hosts landed in the same group — need opposite groups")
	}
	// Before the window: flows.
	if p.ShouldDrop(a, b, nil) {
		t.Fatal("dropped before window start")
	}
	// Inside the window: cross-group dropped.
	sim.Advance(150)
	if !p.ShouldDrop(a, b, nil) {
		t.Fatal("did not drop cross-group inside window")
	}
	// Intra-group still flows inside the window.
	c := "worker-2"
	if p.groupFn(c) == p.groupFn(a) && p.ShouldDrop(a, c, nil) {
		t.Fatal("intra-group traffic dropped inside window")
	}
	// After the window (recovery): flows again.
	sim.Advance(100)
	if p.ShouldDrop(a, b, nil) {
		t.Fatal("still dropping after window end (recovery failed)")
	}
}

// TestPartitionOff: no window → never drops (zero draws, byte-identical).
func TestPartitionOff(t *testing.T) {
	sim, _ := core.NewSimulation(1, core.FIFOPolicy{})
	p := NewPartitionPolicy(func() core.SimTime { return sim.Now() }, PartitionConfig{})
	if p.ShouldDrop("a", "b", nil) {
		t.Fatal("off policy dropped a message")
	}
}

// TestPartitionGroupOverride: an explicit GroupFn splits exactly the peers the caller names, whether or not the address hash would have split them.
func TestPartitionGroupOverride(t *testing.T) {
	sim, err := core.NewSimulation(1, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("NewSimulation: %v", err)
	}
	now := func() core.SimTime { return sim.Now() }
	clientsFirst := func(host string) int {
		if len(host) >= 6 && host[:6] == "client" {
			return 0
		}
		return 1
	}
	p := NewPartitionPolicy(now, PartitionConfig{
		StartMs: 100, EndMs: 200, GroupFn: clientsFirst,
	})

	// The pair the default lumps together.
	client, server := "client-to-127.0.0.1:40000", "server-127.0.0.1:40000"
	if p.Group(client) == p.Group(server) {
		t.Fatalf("override did not split %q and %q", client, server)
	}

	// Inside the window the pair is severed; outside it flows again.
	if p.ShouldDrop(client, server, nil) {
		t.Fatal("dropped before the window")
	}
	sim.Advance(100)
	if !p.ShouldDrop(client, server, nil) {
		t.Fatal("inside the window the named peers were not severed")
	}
	if !p.ShouldDrop(server, client, nil) {
		t.Fatal("the partition is not symmetric")
	}
	sim.Advance(100)
	if p.ShouldDrop(client, server, nil) {
		t.Fatal("the partition did not heal after the window")
	}
}

func TestDefaultGroupIsAddressDependent(t *testing.T) {
	same, diff := 0, 0
	for port := 40000; port < 40020; port++ {
		c := fmt.Sprintf("client-to-127.0.0.1:%d", port)
		s := fmt.Sprintf("server-127.0.0.1:%d", port)
		if defaultGroup(c) == defaultGroup(s) {
			same++
		} else {
			diff++
		}
	}
	if same == 0 || diff == 0 {
		t.Fatalf("expected the default to split some addresses and collapse others; got %d same, %d diff", same, diff)
	}
	t.Logf("default group over 20 ports: %d collapsed (no partition), %d split", same, diff)
}
