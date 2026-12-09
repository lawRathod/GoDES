package fake

import (
	"fmt"
	"testing"
	"time"
)

func newPartTest(t *testing.T) (*time.Duration, *PartitionPolicy) {
	t.Helper()
	now := time.Duration(0)
	return &now, NewPartitionPolicy(func() time.Duration { return now }, PartitionConfig{Start: 100 * time.Millisecond, End: 200 * time.Millisecond})
}

// TestPartitionWindow: cross-group traffic drops inside the window, flows
// outside (before and after — recovery).
func TestPartitionWindow(t *testing.T) {
	now, p := newPartTest(t)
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
	*now = 150 * time.Millisecond
	if !p.ShouldDrop(a, b, nil) {
		t.Fatal("did not drop cross-group inside window")
	}
	// Intra-group still flows inside the window.
	c := "worker-2"
	if p.groupFn(c) == p.groupFn(a) && p.ShouldDrop(a, c, nil) {
		t.Fatal("intra-group traffic dropped inside window")
	}
	// After the window (recovery): flows again.
	*now = 250 * time.Millisecond
	if p.ShouldDrop(a, b, nil) {
		t.Fatal("still dropping after window end (recovery failed)")
	}
}

// TestPartitionOff: no window → never drops (zero draws, byte-identical).
func TestPartitionOff(t *testing.T) {
	p := NewPartitionPolicy(func() time.Duration { return 0 }, PartitionConfig{})
	if p.ShouldDrop("a", "b", nil) {
		t.Fatal("off policy dropped a message")
	}
}

// TestPartitionGroupOverride: an explicit GroupFn splits exactly the peers the caller names, whether or not the address hash would have split them.
func TestPartitionGroupOverride(t *testing.T) {
	now := time.Duration(0)
	clock := func() time.Duration { return now }
	clientsFirst := func(host string) int {
		if len(host) >= 6 && host[:6] == "client" {
			return 0
		}
		return 1
	}
	p := NewPartitionPolicy(clock, PartitionConfig{
		Start: 100 * time.Millisecond, End: 200 * time.Millisecond, GroupFn: clientsFirst,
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
	now = 100 * time.Millisecond
	if !p.ShouldDrop(client, server, nil) {
		t.Fatal("inside the window the named peers were not severed")
	}
	if !p.ShouldDrop(server, client, nil) {
		t.Fatal("the partition is not symmetric")
	}
	now = 200 * time.Millisecond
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
