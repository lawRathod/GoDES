package faults

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Kind is a fault primitive — a mechanism, deliberately not any system's name for a
// failure. What a system calls a fault is a composition of a Kind with a Site and a window.
type Kind string

// The primitives. Nothing else is admitted: another would be a composition or a load shape,
// and load is not a fault. Torn and NoSpace are the two storage shapes a generic Drop or Fail
// cannot express: a write whose suffix never reaches the disk, and a refusal for lack of space.
const (
	// Delay adds or scales latency: a slow dependency, congestion, a GC pause.
	Delay Kind = "delay"
	// Drop loses the event: packet loss, a lost wakeup, a dropped request, a lost fsync.
	Drop Kind = "drop"
	// Fail completes the event with an error: a transient failure, a saturation refusal.
	Fail Kind = "fail"
	// Torn applies only a prefix of a write and still reports the whole write: the tear a
	// crash between two sectors leaves.
	Torn Kind = "torn"
	// NoSpace refuses a write for lack of space: ENOSPC, the capacity limit of a disk.
	NoSpace Kind = "enospc"
	// Duplicate delivers the event twice: at-least-once re-delivery.
	Duplicate Kind = "duplicate"
	// Reorder delivers the event out of order: multipath, queue inversion.
	Reorder Kind = "reorder"
	Stall   Kind = "stall"
	// Skew offsets one participant's clock forward by Offset: clock skew between nodes.
	Skew Kind = "skew"
	// Collapse makes independent jitter sources identical: synchronised retries, the
	// thundering herd that exponential backoff exists to prevent.
	Collapse Kind = "collapse"
	// Overload turns a capacity or queue limit into refusals under load: brownout, pool
	// exhaustion.
	Overload Kind = "overload"
)

// Kinds returns the primitives in a fixed order — for validation messages, tests and docs.
func Kinds() []Kind {
	return []Kind{Delay, Drop, Fail, Torn, NoSpace, Duplicate, Reorder, Stall, Skew, Collapse, Overload}
}

// knownKind reports whether k is one of the primitives.
func knownKind(k Kind) bool {
	for _, have := range Kinds() {
		if have == k {
			return true
		}
	}
	return false
}

// magnitude reports whether k is honoured as a magnitude (Scale, and Offset for Skew) rather than as an event decision.
func magnitude(k Kind) bool { return k == Delay || k == Skew }

// Site names where a fault is injected.
type Site string

// The universal sites. The machine sites are installed with the bubble; the
// transport sites are installed by net/seam.
const (
	// SiteClock is the program-visible clock. Delay with Scale >= 1000 is a speed-up, which
	// is the only clock transform the runner loop permits.
	SiteClock Site = "machine.clock"
	// SiteTimer is timer and sleep arming: deadline scaling, lost timeouts.
	SiteTimer Site = "machine.timer"
	// SiteSched is goroutine scheduling: lost wakeups, stranded goroutines, stalls.
	SiteSched Site = "machine.sched"
	// SiteIO is storage and syscall I/O: delay, fail, overload.
	SiteIO Site = "machine.io"
	// SiteDisk is the simulated disk's durability and space boundary: drop on fsync, torn on
	// write, enospc on write. It is served by the VFS plane (package vfs), not by the patched
	// runtime: these faults change what reaches the durable image, not what a syscall returns.
	SiteDisk Site = "vfs.disk"
	// SiteRand is entropy: collapse makes independent sources identical.
	SiteRand Site = "machine.rand"

	// SiteDial is connection establishment.
	SiteDial Site = "transport.dial"
	// SiteWrite is a message on an established connection.
	SiteWrite Site = "transport.write"
	// SiteAccept is listener acceptance.
	SiteAccept Site = "transport.accept"

	SiteMessage Site = "message.rpc"
)

// IsMachine reports whether this site is served by the MACHINE plane (the patched runtime) rather than by the transport.
func (s Site) IsMachine() bool { return strings.HasPrefix(string(s), "machine.") }

// IsDisk reports whether this site is served by the VFS plane (the simulated disk).
func (s Site) IsDisk() bool { return s == SiteDisk }

// DrawMode says how often a fault decides. The two modes are genuinely different dynamics,
// and the difference is the reason this field exists rather than being assumed.
type DrawMode int

const (
	DrawEvent   DrawMode = 0
	DrawQuantum DrawMode = 1
)

// String names the mode, so a validation message says which one was meant.
func (d DrawMode) String() string {
	switch d {
	case DrawEvent:
		return "DrawEvent"
	case DrawQuantum:
		return "DrawQuantum"
	default:
		return "DrawMode(" + itoa(int64(d)) + ")"
	}
}

// itoa is a small integer formatter, so this package keeps its imports to errors and fmt.
func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// Quantum is the decision grid: one hundred milliseconds, which matches the monitor cadence
// the harness schedule already samples on.
const Quantum = 100 * time.Millisecond

// Fault is one declared fault: a primitive at a site, over a window, drawn from a seed.
type Fault struct {
	// Site is where the fault is injected. Required, and not restricted to the universal
	// names: a bench may declare its own site.
	Site Site
	// Kind is the primitive. Required.
	Kind Kind
	Key  string

	Start  time.Duration
	End    time.Duration
	Anchor string

	// Rate is the share of eligible events the fault takes, in permille: 0 is never, 1000 is
	// always (and draws nothing, being certain).
	Rate  uint64
	Count uint64
	// Scale is the magnitude in permille for Delay (500 halves, 2000 doubles). 0 means
	// identity, i.e. 1000. A Scale on an event primitive is refused.
	Scale  uint64
	Offset time.Duration
	Jitter time.Duration

	Repeat uint64

	// Draw selects the decision cadence. The zero value is DrawEvent.
	Draw DrawMode
}

// Mag is what a magnitude site applies: a permille scale and a forward offset, plus the jitter the event carries.
type Mag struct {
	// Scale is permille, already normalised: 1000 is identity.
	Scale uint64
	// Offset is elapsed time, forward only.
	Offset time.Duration
	// Jitter is elapsed time, forward only: the extra delay DRAWN for this event, already resolved (a value in
	// [0, the declared Jitter]). A site adds it to its delay; a site that cannot jitter reads nothing here.
	Jitter time.Duration
}

// Coverage is one declared fault's engagement record — the armed-versus-engaged distinction kept explicit,
// because a fault that was armed and never reached is not the same as one that bit.
type Coverage struct {
	// Fault is the declaration this row is about.
	Fault Fault
	// Reached is true once the window was observed open at a decision.
	Reached bool
	// Fired counts the decisions the fault took, for event faults. A magnitude fault records
	// the runs it transformed here too, since "did it engage" is the same question.
	Fired uint64
	// Recovered is the instant the window was first observed closed after being reached.
	Recovered time.Duration
	// Healed is true once Recovered has been recorded.
	Healed bool
}

// Sentinel errors.
var (
	ErrNoSite      = errors.New("faults: fault has no site")
	ErrUnknownKind = errors.New("faults: unknown fault kind")
	ErrBadWindow   = errors.New("faults: bad window (want 0 <= Start < End, or End == 0 open-ended)")
	ErrBadRate     = errors.New("faults: Rate is permille and must be <= 1000")
	ErrBadScale    = errors.New("faults: Scale is meaningful only for magnitude kinds, and >= 1000 for the clock")
	ErrBadOffset   = errors.New("faults: Offset is Skew only, and forward (>= 0)")
	ErrBadJitter   = errors.New("faults: Jitter is Delay only, and forward (>= 0)")
	ErrBadDraw     = errors.New("faults: unknown Draw mode")
)

// Validate reports whether f is a well-formed fault. It is the fail-closed rule set, callable
// without a schedule so a caller can check a fault before declaring it.
func (f Fault) Validate() error {
	if f.Site == "" {
		return ErrNoSite
	}
	if !knownKind(f.Kind) {
		return fmt.Errorf("%w: %q (want one of %s)", ErrUnknownKind, f.Kind, Kinds())
	}
	if f.Start < 0 || f.End < 0 || (f.End != 0 && f.End <= f.Start) {
		return fmt.Errorf("%w: got Start=%v End=%v", ErrBadWindow, f.Start, f.End)
	}
	if f.Rate > 1000 {
		return fmt.Errorf("%w: got %d", ErrBadRate, f.Rate)
	}
	if f.Repeat > 1 && f.Kind != Duplicate {
		return fmt.Errorf("%w: Repeat %d is only meaningful for %s", ErrUnknownKind, f.Repeat, Duplicate)
	}
	if f.Count > 0 && f.Rate == 0 && !magnitude(f.Kind) {
		// A counted fault that can never fire: "the first three of nothing". Refused for the same
		// reason a magnitude with Rate 0 is -- it would be armed and inject nothing.
		return fmt.Errorf("%w: Count %d with Rate 0 would never fire", ErrBadRate, f.Count)
	}
	if magnitude(f.Kind) {
		if f.Rate == 0 {
			return fmt.Errorf("%w: %s is a magnitude and Rate 0 would inject nothing; "+
				"use 1000 to apply to every event", ErrBadRate, f.Kind)
		}
		// Scale 0 means identity (1000), which is allowed but pointless; a Scale on an
		// event primitive is a mistake worth refusing.
		if f.Site == SiteClock && f.Scale != 0 && f.Scale < 1000 {
			return fmt.Errorf("%w: clock Scale %d would slow the clock; only speed-up is "+
				"expressible because the runner loop spins without progress", ErrBadScale, f.Scale)
		}
	} else if f.Scale != 0 {
		return fmt.Errorf("%w: %s is an event primitive but Scale=%d was set (use Rate)",
			ErrBadScale, f.Kind, f.Scale)
	}
	if magnitude(f.Kind) {
		if f.Offset < 0 {
			return fmt.Errorf("%w: %s Offset=%v", ErrBadOffset, f.Kind, f.Offset)
		}
	} else if f.Offset != 0 {
		return fmt.Errorf("%w: %s has Offset=%v", ErrBadOffset, f.Kind, f.Offset)
	}
	if f.Jitter < 0 {
		return fmt.Errorf("%w: %s Jitter=%v", ErrBadJitter, f.Kind, f.Jitter)
	}
	if f.Jitter != 0 && f.Kind != Delay {
		return fmt.Errorf("%w: %s has Jitter=%v, but only a Delay spreads a latency",
			ErrBadJitter, f.Kind, f.Jitter)
	}
	if f.Draw != DrawEvent && f.Draw != DrawQuantum {
		return fmt.Errorf("%w: got %s", ErrBadDraw, f.Draw)
	}
	return nil
}

// Describe renders faults so a reader can see what was armed, DOSE INCLUDED: "site/kind", its key, its rate, its magnitude, and its window.
func Describe(fs []Fault) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		var d strings.Builder
		fmt.Fprintf(&d, "%s/%s", f.Site, f.Kind)
		if f.Key != "" {
			fmt.Fprintf(&d, "(key=%s)", f.Key)
		}
		if f.Rate != 0 {
			fmt.Fprintf(&d, " rate=%.1f%%", float64(f.Rate)/10)
		}
		if f.Scale != 0 {
			fmt.Fprintf(&d, " scale=%.3gx", float64(f.Scale)/1000)
		}
		if f.Offset != 0 {
			fmt.Fprintf(&d, " offset=%dms", f.Offset/time.Millisecond)
		}
		if f.Jitter != 0 {
			fmt.Fprintf(&d, " jitter=%dms", f.Jitter/time.Millisecond)
		}
		if f.Count != 0 {
			fmt.Fprintf(&d, " count=%d", f.Count)
		}
		if f.Repeat != 0 {
			fmt.Fprintf(&d, " repeat=%d", f.Repeat)
		}
		if f.Draw != 0 {
			fmt.Fprintf(&d, " draw=%v", f.Draw)
		}
		if f.Anchor != "" {
			fmt.Fprintf(&d, " anchor=%s", f.Anchor)
		}
		if f.Start != 0 || f.End != 0 {
			fmt.Fprintf(&d, " [%d,%d)ms", f.Start/time.Millisecond, f.End/time.Millisecond)
		}
		out = append(out, d.String())
	}
	return out
}

// Selftest checks the validation rules against a table of well- and ill-formed faults.
func Selftest() error {
	valid := []Fault{
		{Site: SiteTimer, Kind: Delay, Scale: 500, Rate: 1000},
		{Site: SiteClock, Kind: Delay, Scale: 2000, Rate: 1000},
		{Site: SiteClock, Kind: Skew, Offset: 250 * time.Millisecond, Rate: 1000},
		{Site: SiteWrite, Kind: Delay, Rate: 1000, Offset: 5 * time.Millisecond},  // absolute added latency
		{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 40 * time.Millisecond}, // a spread, drawn per event
		{Site: SiteWrite, Kind: Drop, Rate: 50},
		{Site: SiteWrite, Kind: Drop, Rate: 1000, Draw: DrawQuantum},
		{Site: SiteWrite, Kind: Drop, Start: 100 * time.Millisecond, End: 200 * time.Millisecond, Anchor: "first-write", Key: "peer"},
		{Site: SiteIO, Kind: Overload, Rate: 200},
		// The simulated disk's shapes.
		{Site: SiteDisk, Kind: Drop, Key: "fsync", Rate: 1000, Count: 1},
		{Site: SiteDisk, Kind: Torn, Key: "write", Rate: 1000, Count: 1},
		{Site: SiteDisk, Kind: NoSpace, Key: "write", Rate: 1000, Count: 1},
		// The count dimension: rafts' DropFirst (the first N) and FailCount (fail N, then let
		// them through).
		{Site: SiteWrite, Kind: Drop, Rate: 1000, Count: 3},
		{Site: SiteIO, Kind: Fail, Rate: 1000, Count: 1},
		{Site: SiteSched, Kind: Stall, Start: 0, Rate: 1000},
		{Site: SiteRand, Kind: Collapse, Rate: 1000},
		{Site: "rpc.AddActivityTask", Kind: Fail, Rate: 10}, // a bench's own site
	}
	invalid := []struct {
		f   Fault
		why error
	}{
		{Fault{Kind: Drop}, ErrNoSite},
		{Fault{Site: SiteWrite}, ErrUnknownKind},
		{Fault{Site: SiteWrite, Kind: Kind("partition")}, ErrUnknownKind},                                              // a composition, not a primitive
		{Fault{Site: SiteWrite, Kind: Drop, Start: 200 * time.Millisecond, End: 100 * time.Millisecond}, ErrBadWindow}, // End before Start
		{Fault{Site: SiteWrite, Kind: Drop, Start: 100 * time.Millisecond, End: 100 * time.Millisecond}, ErrBadWindow}, // empty window
		{Fault{Site: SiteWrite, Kind: Drop, Rate: 1001}, ErrBadRate},
		{Fault{Site: SiteWrite, Kind: Drop, Count: 3}, ErrBadRate},                        // counted and unable to fire
		{Fault{Site: SiteTimer, Kind: Delay, Scale: 500}, ErrBadRate},                     // magnitude with no rate injects nothing
		{Fault{Site: SiteWrite, Kind: Drop, Scale: 500}, ErrBadScale},                     // Scale on an event primitive
		{Fault{Site: SiteDisk, Kind: Torn, Scale: 500, Rate: 1000}, ErrBadScale},          // a tear is not a magnitude
		{Fault{Site: SiteClock, Kind: Delay, Scale: 500, Rate: 1000}, ErrBadScale},        // would slow the clock
		{Fault{Site: SiteWrite, Kind: Drop, Offset: 10 * time.Millisecond}, ErrBadOffset}, // Offset is magnitude-only
		{Fault{Site: SiteClock, Kind: Skew, Offset: -time.Millisecond, Rate: 1000}, ErrBadOffset},
		{Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Jitter: 5 * time.Millisecond}, ErrBadJitter}, // only a Delay spreads
		{Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: -time.Millisecond}, ErrBadJitter},   // forward only
		{Fault{Site: SiteWrite, Kind: Drop, Draw: DrawMode(7)}, ErrBadDraw},
	}
	var failures []string
	for i, f := range valid {
		if err := f.Validate(); err != nil {
			failures = append(failures, fmt.Sprintf("valid[%d] %s at %s refused: %v", i, f.Kind, f.Site, err))
		}
	}
	for i, c := range invalid {
		err := c.f.Validate()
		if err == nil {
			failures = append(failures, fmt.Sprintf("invalid[%d] %s at %s was accepted", i, c.f.Kind, c.f.Site))
			continue
		}
		if !errors.Is(err, c.why) {
			failures = append(failures, fmt.Sprintf("invalid[%d] got %v, want %v", i, err, c.why))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("faults: selftest failed: %s", join(failures))
	}
	return nil
}

// join keeps the selftest message readable without pulling in strings for one call.
func join(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "; "
		}
		out += p
	}
	return out
}
