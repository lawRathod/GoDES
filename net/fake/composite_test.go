package fake

import (
	"testing"

	"github.com/lawRathod/GoDES/core"
)

// TestCompositePolicy: a bench combines a latency model with a partition or a drop rate,
// and the combination must not lose either half -- the delay is the sum, the drop is any.
func TestCompositePolicy(t *testing.T) {
	sim, err := core.NewSimulation(1, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("NewSimulation: %v", err)
	}
	latency := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{Latency: 5})
	partition := NewPartitionPolicy(func() core.SimTime { return 0 }, PartitionConfig{
		StartMs: 10, EndMs: 20,
		GroupFn: func(host string) int {
			if host == "a" {
				return 0
			}
			return 1
		},
	})
	p := NewCompositePolicy(latency, partition, nil /* ignored */)

	if got := p.Latency("a", "b", nil); got != 5 {
		t.Fatalf("latency: want the members' sum (5 from the latency member), got %v", got)
	}
	if p.ShouldDrop("a", "b", nil) {
		t.Fatal("dropped outside the partition window (the partition member is off, the latency member never drops)")
	}
	alwaysDrop := NewPartitionPolicy(func() core.SimTime { return 15 }, PartitionConfig{
		StartMs: 10, EndMs: 20,
		GroupFn: func(host string) int {
			if host == "a" {
				return 0
			}
			return 1
		},
	})
	p2 := NewCompositePolicy(latency, alwaysDrop)
	if !p2.ShouldDrop("a", "b", nil) {
		t.Fatal("inside the partition window the composite did not drop")
	}
	if got := p2.Latency("a", "b", nil); got != 5 {
		t.Fatalf("a drop member must not change the latency sum, got %v", got)
	}
}

// TestCompositePolicyPrewarmsMembers pins the determinism requirement: composing policies
// must not defer a member's substream creation to first use (wall-clock order).
func TestCompositePolicyPrewarmsMembers(t *testing.T) {
	sim, err := core.NewSimulation(2, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("NewSimulation: %v", err)
	}
	m := NewSimpleNetworkPolicy(sim, SimpleNetworkConfig{Latency: 1, LatencyJitter: 1})
	NewCompositePolicy(m).PrewarmRNGs() // must not panic, and must reach the member
}
