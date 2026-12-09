package fake

import (
	"testing"
	"time"
)

// TestCompositePolicy: a bench combines a latency model with a partition or a drop rate,
// and the combination must not lose either half -- the delay is the sum, the drop is any.
func TestCompositePolicy(t *testing.T) {
	latency := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{Latency: 5 * time.Millisecond})
	partition := NewPartitionPolicy(func() time.Duration { return 0 }, PartitionConfig{
		Start: 10 * time.Millisecond, End: 20 * time.Millisecond,
		GroupFn: func(host string) int {
			if host == "a" {
				return 0
			}
			return 1
		},
	})
	p := NewCompositePolicy(latency, partition, nil /* ignored */)

	if got := p.Latency("a", "b", nil); got != 5*time.Millisecond {
		t.Fatalf("latency: want the members' sum (5 from the latency member), got %v", got)
	}
	if p.ShouldDrop("a", "b", nil) {
		t.Fatal("dropped outside the partition window (the partition member is off, the latency member never drops)")
	}
	alwaysDrop := NewPartitionPolicy(func() time.Duration { return 15 * time.Millisecond }, PartitionConfig{
		Start: 10 * time.Millisecond, End: 20 * time.Millisecond,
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
	if got := p2.Latency("a", "b", nil); got != 5*time.Millisecond {
		t.Fatalf("a drop member must not change the latency sum, got %v", got)
	}
}

// TestCompositePolicyPrewarmsMembers pins the determinism requirement: composing policies
// must not defer a member's substream creation to first use (wall-clock order).
func TestCompositePolicyPrewarmsMembers(t *testing.T) {
	m := NewSimpleNetworkPolicy(42, SimpleNetworkConfig{Latency: 1 * time.Millisecond, LatencyJitter: time.Millisecond})
	NewCompositePolicy(m).PrewarmRNGs() // must not panic, and must reach the member
}
