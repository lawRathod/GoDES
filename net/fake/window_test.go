package fake

import (
	"testing"
	"time"
)

// TestWindowPolicy: the inner policy applies only inside [from, until), and the window is keyed
// on the INJECTED clock — that is what makes a fault window virtual inside a bubble.
func TestWindowPolicy(t *testing.T) {
	now := time.Duration(0)
	clock := func() time.Duration { return now }
	drop := NewSimpleNetworkPolicy(nil2sim(t), SimpleNetworkConfig{Latency: 7 * time.Millisecond, DropRate: 1.0})
	p := NewWindowPolicy(clock, 100*time.Millisecond, 200*time.Millisecond, drop)

	checks := []struct {
		at             time.Duration
		wantLatency    time.Duration
		wantShouldDrop bool
	}{
		{at: 99 * time.Millisecond, wantLatency: 0 * time.Millisecond, wantShouldDrop: false},
		{at: 100 * time.Millisecond, wantLatency: 7 * time.Millisecond, wantShouldDrop: true}, // window opens at `from`
		{at: 199 * time.Millisecond, wantLatency: 7 * time.Millisecond, wantShouldDrop: true},
		{at: 200 * time.Millisecond, wantLatency: 0 * time.Millisecond, wantShouldDrop: false}, // exclusive at `until`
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
	open := NewWindowPolicy(clock, 100*time.Millisecond, 0, drop)
	now = 1 << 40 * time.Millisecond
	if !open.ShouldDrop("a", "b", nil) {
		t.Fatal("an open-ended window stopped applying")
	}
}

func nil2sim(t *testing.T) uint64 {
	t.Helper()
	return 1
}
