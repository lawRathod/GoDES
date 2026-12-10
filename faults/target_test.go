package faults

import (
	"errors"
	"testing"
	"time"
)

// TestTargetNeedsADeclaredNode: a name that is not in the run's node table is
// refused when the schedule is built, not when the target goroutine runs.
func TestTargetNeedsADeclaredNode(t *testing.T) {
	step := Fault{Site: SiteClock, Kind: Skew, Node: "n1", Offset: 10 * time.Millisecond, Rate: 1000}
	if _, err := New(1, 0, step); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("New with a targeted fault = %v, want ErrUnknownNode (no names were declared)", err)
	}
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, step); err != nil {
		t.Fatalf("NewFor with n1 declared refused the fault: %v", err)
	}
	bad := step
	bad.Node = "n3"
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, bad); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("unknown node n3 = %v, want ErrUnknownNode", err)
	}
	link := Fault{Site: SiteWrite, Kind: Drop, Node: "n1", Peer: "n3", Rate: 1000}
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, link); !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("unknown peer n3 = %v, want ErrUnknownNode", err)
	}
	link.Peer = "n2"
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, link); err != nil {
		t.Fatal(err)
	}
}

// TestTargetedClockRefusesOverlappingDrift: one node cannot have two rates at
// one instant; overlapping windows are refused at construction, and abutting
// windows are two rates one after the other.
func TestTargetedClockRefusesOverlappingDrift(t *testing.T) {
	a := Fault{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 2000, Rate: 1000,
		Start: time.Second, End: 3 * time.Second}
	b := Fault{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 500, Rate: 1000,
		Start: 2 * time.Second, End: 4 * time.Second}
	if _, err := NewFor(1, 0, []string{"n1"}, a, b); !errors.Is(err, ErrBadClockTarget) {
		t.Fatalf("overlapping drift = %v, want ErrBadClockTarget", err)
	}
	b.Start, b.End = 3*time.Second, 4*time.Second
	if _, err := NewFor(1, 0, []string{"n1"}, a, b); err != nil {
		t.Fatalf("abutting drift windows were refused: %v", err)
	}
}

// TestNodeFaultWindows: a node can crash or pause once at a time. Overlapping
// windows on one node are refused at construction; abutting ones and the same
// kind on another node are allowed.
func TestNodeFaultWindows(t *testing.T) {
	a := Fault{Site: SiteNode, Kind: CrashHost, Node: "n1", Rate: 1000,
		Start: time.Second, End: 2 * time.Second}
	b := Fault{Site: SiteNode, Kind: Pause, Node: "n1", Rate: 1000,
		Start: 1500 * time.Millisecond, End: 3 * time.Second}
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, a, b); !errors.Is(err, ErrBadNodeFault) {
		t.Fatalf("overlapping node windows = %v, want ErrBadNodeFault", err)
	}
	b.Start, b.End = 2*time.Second, 3*time.Second
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, a, b); err != nil {
		t.Fatalf("abutting node windows were refused: %v", err)
	}
	b.Node = "n2"
	b.Start, b.End = 1500*time.Millisecond, 3*time.Second
	if _, err := NewFor(1, 0, []string{"n1", "n2"}, a, b); err != nil {
		t.Fatalf("the same instants on another node were refused: %v", err)
	}
	c := Fault{Site: SiteNode, Kind: CrashProcess, Node: "n1", Rate: 1000}
	if _, err := NewFor(1, 0, []string{"n1"}, c); !errors.Is(err, ErrBadNodeFault) {
		t.Fatalf("node fault without End = %v, want ErrBadNodeFault", err)
	}
}

// TestNodeClocksStatesTheDeclaration: the record's view is derived from the
// fault declarations, and a step at 0 is the node's constant offset.
func TestNodeClocksStatesTheDeclaration(t *testing.T) {
	s, err := NewFor(1, 0, []string{"n1", "n2"},
		Fault{Site: SiteClock, Kind: Skew, Node: "n1", Offset: 100 * time.Millisecond, Rate: 1000},
		Fault{Site: SiteClock, Kind: Skew, Node: "n1", Offset: 250 * time.Millisecond, Rate: 1000, Start: time.Second},
		Fault{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 2000, Rate: 1000, Start: 2 * time.Second, End: 4 * time.Second},
		Fault{Site: SiteClock, Kind: Delay, Node: "n2", Scale: 500, Rate: 1000, Start: time.Second},
	)
	if err != nil {
		t.Fatal(err)
	}
	got := s.NodeClocks()
	if len(got) != 2 || got[0].Node != "n1" || got[1].Node != "n2" {
		t.Fatalf("NodeClocks = %+v, want n1 then n2", got)
	}
	if off := got[0].InitialOffset(); off != 100*time.Millisecond {
		t.Fatalf("n1 initial offset = %v, want 100ms", off)
	}
	if len(got[0].Steps) != 2 || got[0].Steps[1].At != time.Second {
		t.Fatalf("n1 steps = %+v, want the two declared steps", got[0].Steps)
	}
	if len(got[0].Drift) != 1 || got[0].Drift[0].Scale != 2000 {
		t.Fatalf("n1 drift = %+v, want one 2000 permille window", got[0].Drift)
	}
	if got[1].Drift[0].End != 0 {
		t.Fatalf("n2 drift end = %v, want 0 (open-ended)", got[1].Drift[0].End)
	}
	if untargeted, err := New(1, 0, Fault{Site: SiteClock, Kind: Delay, Scale: 2000, Rate: 1000}); err != nil || untargeted.NodeClocks() != nil {
		t.Fatalf("an untargeted schedule reports clocks %+v (err %v), want none", untargeted, err)
	}
}

// TestSamplerRoutesTargets: an event at a site with no route skips a targeted
// window; a route admits only the window whose node and peer match.
func TestSamplerRoutesTargets(t *testing.T) {
	s, err := NewFor(7, 0, []string{"n1", "n2", "n3"},
		Fault{Site: SiteWrite, Kind: Drop, Node: "n1", Rate: 1000},
		Fault{Site: SiteWrite, Kind: Fail, Node: "n1", Peer: "n2", Rate: 1000},
	)
	if err != nil {
		t.Fatal(err)
	}
	view := s.At(SiteWrite)
	if _, ok := view.Hit(0, "peer"); ok {
		t.Fatal("an event with no route took a targeted fault")
	}
	if f, ok := view.HitKindFrom(0, "peer", Drop, "n1", ""); !ok || f.Node != "n1" {
		t.Fatalf("n1's drop = %+v, %v; want the n1 window", f, ok)
	}
	if _, ok := view.HitKindFrom(0, "peer", Drop, "n2", ""); ok {
		t.Fatal("n2 took n1's drop")
	}
	if _, ok := view.HitKindFrom(0, "peer", Fail, "n1", "n3"); ok {
		t.Fatal("the n1->n3 link took the n1->n2 failure")
	}
	if f, ok := view.HitKindFrom(0, "peer", Fail, "n1", "n2"); !ok || f.Peer != "n2" {
		t.Fatalf("n1->n2 = %+v, %v; want the link fault", f, ok)
	}
	cov := s.Coverage()
	if cov[0].Fired != 1 || cov[1].Fired != 1 {
		t.Fatalf("per-fault fires = %d and %d, want 1 each", cov[0].Fired, cov[1].Fired)
	}
}

// TestBandwidthAndResetRouting pins the two new link primitives' schedule
// behaviour: a bandwidth is a per-message rate on its own route, and a reset
// schedules its window's start once and fires at that instant.
func TestBandwidthAndResetRouting(t *testing.T) {
	s, err := NewFor(7, 0, []string{"n1", "n2", "n3"},
		Fault{Site: SiteWrite, Kind: Bandwidth, Node: "n1", Peer: "n2", Rate: 1000,
			Bandwidth: 8192, Start: 0, End: 100 * time.Millisecond},
		Fault{Site: SiteConn, Kind: Reset, Node: "n1", Peer: "n2", Rate: 1000,
			Start: 50 * time.Millisecond},
	)
	if err != nil {
		t.Fatal(err)
	}
	write := s.At(SiteWrite)
	if bps, ok := write.BandwidthFrom(10*time.Millisecond, "peer", "n1", "n2"); !ok || bps != 8192 {
		t.Fatalf("n1->n2 bandwidth = %d, %v; want 8192", bps, ok)
	}
	if bps, ok := write.BandwidthFrom(10*time.Millisecond, "peer", "n2", "n1"); ok || bps != 0 {
		t.Fatalf("n2->n1 took n1->n2's bandwidth: %d, %v", bps, ok)
	}
	if _, ok := write.BandwidthFrom(100*time.Millisecond, "peer", "n1", "n2"); ok {
		t.Fatal("the bandwidth window was still open at its end")
	}

	conn := s.At(SiteConn)
	if at, ok := conn.NextResetFrom(0, "peer", "n1", "n2"); !ok || at != 50*time.Millisecond {
		t.Fatalf("next reset = %v, %v; want 50ms", at, ok)
	}
	if _, ok := conn.NextResetFrom(50*time.Millisecond, "peer", "n1", "n2"); ok {
		t.Fatal("a reset whose instant has arrived was scheduled again")
	}
	if _, ok := conn.NextResetFrom(0, "peer", "n2", "n1"); ok {
		t.Fatal("n2->n1 took n1->n2's reset")
	}
	if _, ok := conn.FireResetFrom(49*time.Millisecond, "peer", "n1", "n2"); ok {
		t.Fatal("a reset fired before its instant")
	}
	if f, ok := conn.FireResetFrom(50*time.Millisecond, "peer", "n1", "n2"); !ok || f.Kind != Reset {
		t.Fatalf("reset at its instant = %+v, %v", f, ok)
	}

	cov := s.Coverage()
	if !cov[0].Reached || cov[0].Fired != 1 {
		t.Fatalf("bandwidth reached=%v fired=%d, want reached and one paced message", cov[0].Reached, cov[0].Fired)
	}
	if !cov[1].Reached || cov[1].Fired != 1 {
		t.Fatalf("reset reached=%v fired=%d, want reached and one instant", cov[1].Reached, cov[1].Fired)
	}
}

// TestUntargetedMatchIgnoresRoute: an untargeted window matches every route,
// and a route cannot narrow it. This is the compatibility rule the golden
// cells rely on.
func TestUntargetedMatchIgnoresRoute(t *testing.T) {
	s, err := New(7, 0, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000})
	if err != nil {
		t.Fatal(err)
	}
	view := s.At(SiteWrite)
	for _, route := range [][2]string{{"", ""}, {"n1", ""}, {"n1", "n2"}, {"n2", "n1"}} {
		if _, ok := view.HitKindFrom(0, "peer", Drop, route[0], route[1]); !ok {
			t.Fatalf("untargeted drop missed route %v", route)
		}
	}
}
