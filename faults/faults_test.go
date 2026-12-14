package faults

import (
	"errors"
	"strings"
	"testing"
	"time"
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
	s, err := New(7, 0, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 100 * time.Millisecond, End: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	w := s.At(SiteWrite)
	cases := []struct {
		at   time.Duration
		want bool
	}{
		{99 * time.Millisecond, false}, {100 * time.Millisecond, true}, {199 * time.Millisecond, true}, {200 * time.Millisecond, false}, {10_000 * time.Millisecond, false},
	}
	for _, c := range cases {
		if _, ok := w.Hit(c.at, "p"); ok != c.want {
			t.Fatalf("at %d: want %v, got %v", c.at, c.want, ok)
		}
	}

	open, err := New(7, 0, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := open.At(SiteWrite).Hit(time.Duration(1<<40)*time.Millisecond, "p"); !ok {
		t.Fatal("an open-ended window closed")
	}
	if _, ok := open.At(SiteWrite).Hit(50*time.Millisecond, "p"); ok {
		t.Fatal("an open-ended window was active before its start")
	}
}

// TestAnchoredWindowAndUnmarked: a window anchored to a mark the bench never made must be
// reported, not silently dropped -- that is the failure state.
func TestAnchoredWindowAndUnmarked(t *testing.T) {
	f := Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Anchor: "first-write", Start: 10 * time.Millisecond, End: 20 * time.Millisecond}
	s, err := New(7, 0, f)
	if err != nil {
		t.Fatal(err)
	}
	w := s.At(SiteWrite)
	if _, ok := w.Hit(500*time.Millisecond, "p"); ok {
		t.Fatal("an unmarked anchored window was active")
	}
	if got := s.Unmarked(); len(got) != 1 || got[0] != "first-write" {
		t.Fatalf("want [first-write] unmarked, got %v", got)
	}
	s.Mark("first-write", 500*time.Millisecond)
	if got := s.Unmarked(); len(got) != 0 {
		t.Fatalf("want no unmarked anchors after Mark, got %v", got)
	}
	for _, c := range []struct {
		at   time.Duration
		want bool
	}{{509 * time.Millisecond, false}, {510 * time.Millisecond, true}, {519 * time.Millisecond, true}, {520 * time.Millisecond, false}} {
		if _, ok := w.Hit(c.at, "p"); ok != c.want {
			t.Fatalf("anchored at %d: want %v, got %v", c.at, c.want, ok)
		}
	}
	// A second mark must not move a window that already ran.
	s.Mark("first-write", 9000*time.Millisecond)
	if _, ok := w.Hit(515*time.Millisecond, "p"); !ok {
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

// TestDistValidation pins the shape rule: a draw shape belongs to a Delay with
// a mean, and the error names the field so a declaration can be fixed.
func TestDistValidation(t *testing.T) {
	for _, c := range []struct {
		name string
		f    Fault
	}{
		{"dist on a non-delay", Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Dist: DistExp}},
		{"exp with no mean", Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Dist: DistExp}},
		{"unknown dist", Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 5 * time.Millisecond, Dist: Dist("pareto")}},
	} {
		err := c.f.Validate()
		if !errors.Is(err, ErrBadDist) {
			t.Errorf("%s: err = %v, want ErrBadDist", c.name, err)
			continue
		}
		if !strings.Contains(err.Error(), "Dist") {
			t.Errorf("%s: %q does not name Dist", c.name, err)
		}
	}
	if err := (Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 5 * time.Millisecond, Dist: DistExp}).Validate(); err != nil {
		t.Errorf("exp with a mean was refused: %v", err)
	}
	if err := (Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 5 * time.Millisecond, Dist: "uniform"}).Validate(); err != nil {
		t.Errorf("the explicit uniform spelling was refused: %v", err)
	}
}
