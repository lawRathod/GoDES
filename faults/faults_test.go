package faults

import (
	"errors"
	"testing"

	"github.com/lawRathod/GoDES/core"
)

// TestSelftest: the fail-closed rules are the contract, so a wrong rule must be detectable
// without a bench, a bubble or a runtime.
func TestSelftest(t *testing.T) {
	if err := Selftest(); err != nil {
		t.Fatal(err)
	}
}

// TestNewRejectsMalformed: a malformed fault is refused with the index that caused it, and the
// sentinel is reachable through errors.Is (the callers that must distinguish rely on it).
func TestNewRejectsMalformed(t *testing.T) {
	good := Fault{Site: SiteTimer, Kind: Delay, Scale: 500, Rate: 1000}
	_, err := New(1, 0, good, Fault{Site: SiteWrite, Kind: Drop, Rate: 2000})
	if err == nil {
		t.Fatal("an out-of-range Rate was accepted")
	}
	if !errors.Is(err, ErrBadRate) {
		t.Fatalf("want ErrBadRate, got %v", err)
	}
	if _, err := New(1, 0, good); err != nil {
		t.Fatalf("a valid fault was refused: %v", err)
	}
}

// TestWindowEdges: half-open [Start, End), and End == 0 open-ended. Off-by-one here would make
// a fault that never fires or one that never stops, both silent.
func TestWindowEdges(t *testing.T) {
	s, err := New(7, 0, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 100, End: 200})
	if err != nil {
		t.Fatal(err)
	}
	w := s.At(SiteWrite)
	cases := []struct {
		at   core.SimTime
		want bool
	}{
		{99, false}, {100, true}, {199, true}, {200, false}, {10_000, false},
	}
	for _, c := range cases {
		if _, ok := w.Hit(c.at, "p"); ok != c.want {
			t.Fatalf("at %d: want %v, got %v", c.at, c.want, ok)
		}
	}

	open, err := New(7, 0, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := open.At(SiteWrite).Hit(core.NewSimTime(1<<40), "p"); !ok {
		t.Fatal("an open-ended window closed")
	}
	if _, ok := open.At(SiteWrite).Hit(50, "p"); ok {
		t.Fatal("an open-ended window was active before its start")
	}
}

// TestAnchoredWindowAndUnmarked: a window anchored to a mark the bench never made must be
// reported, not silently dropped -- that is the failure state.
func TestAnchoredWindowAndUnmarked(t *testing.T) {
	f := Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Anchor: "first-write", Start: 10, End: 20}
	s, err := New(7, 0, f)
	if err != nil {
		t.Fatal(err)
	}
	w := s.At(SiteWrite)
	if _, ok := w.Hit(500, "p"); ok {
		t.Fatal("an unmarked anchored window was active")
	}
	if got := s.Unmarked(); len(got) != 1 || got[0] != "first-write" {
		t.Fatalf("want [first-write] unmarked, got %v", got)
	}
	s.Mark("first-write", 500)
	if got := s.Unmarked(); len(got) != 0 {
		t.Fatalf("want no unmarked anchors after Mark, got %v", got)
	}
	for _, c := range []struct {
		at   core.SimTime
		want bool
	}{{509, false}, {510, true}, {519, true}, {520, false}} {
		if _, ok := w.Hit(c.at, "p"); ok != c.want {
			t.Fatalf("anchored at %d: want %v, got %v", c.at, c.want, ok)
		}
	}
	// A second mark must not move a window that already ran.
	s.Mark("first-write", 9000)
	if _, ok := w.Hit(515, "p"); !ok {
		t.Fatal("a repeated Mark moved the window")
	}
}

// TestLastWindowWins: overlapping windows of the same site resolve to the last declared,
// mirroring the harness schedule's rule.
func TestLastWindowWins(t *testing.T) {
	s, err := New(7, 0,
		Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Key: "a"},
		Fault{Site: SiteWrite, Kind: Fail, Rate: 1000, Key: "a"},
	)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := s.At(SiteWrite).Hit(0, "a")
	if !ok || f.Kind != Fail {
		t.Fatalf("want the last declared (fail), got %v ok=%v", f.Kind, ok)
	}
}
