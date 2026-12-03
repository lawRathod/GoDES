package fake

import (
	"testing"

	"github.com/lawRathod/GoDES/core"
)

// TestWindowPolicy: the inner policy applies only inside [from, until), and the window is keyed
// on the INJECTED clock — that is what makes a fault window virtual inside a bubble.
func TestWindowPolicy(t *testing.T) {
	now := core.SimTime(0)
	clock := func() core.SimTime { return now }
	drop := NewSimpleNetworkPolicy(nil2sim(t), SimpleNetworkConfig{Latency: 7, DropRate: 1.0})
	p := NewWindowPolicy(clock, 100, 200, drop)

	checks := []struct {
		at             core.SimTime
		wantLatency    core.SimTime
		wantShouldDrop bool
	}{
		{at: 99, wantLatency: 0, wantShouldDrop: false},
		{at: 100, wantLatency: 7, wantShouldDrop: true}, // window opens at `from`
		{at: 199, wantLatency: 7, wantShouldDrop: true},
		{at: 200, wantLatency: 0, wantShouldDrop: false}, // exclusive at `until`
	}
	for _, c := range checks {
		now = c.at
		if got := p.Latency("a", "b", nil); got != c.wantLatency {
			t.Fatalf("t=%d latency: want %v, got %v", c.at, c.wantLatency, got)
		}
		if got := p.ShouldDrop("a", "b", nil); got != c.wantShouldDrop {
			t.Fatalf("t=%d ShouldDrop: want %v, got %v", c.at, c.wantShouldDrop, got)
		}
	}

	// An open-ended window never closes.
	open := NewWindowPolicy(clock, 100, 0, drop)
	now = 1 << 40
	if !open.ShouldDrop("a", "b", nil) {
		t.Fatal("an open-ended window stopped applying")
	}
}

func nil2sim(t *testing.T) *core.Simulation {
	t.Helper()
	sim, err := core.NewSimulation(1, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("NewSimulation: %v", err)
	}
	return sim
}
