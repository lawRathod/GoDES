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
	// Reset ends the established connections on a link at the window's start: both ends
	// see ECONNRESET. A later dial is a new connection and succeeds unless another fault
	// stops it.
	Reset Kind = "reset"
	// Bandwidth serializes a link at a fixed byte rate: bytes per second, queued in
	// virtual time, FIFO per connection. A Bandwidth fault carries the rate in Fault.Bandwidth.
	Bandwidth Kind = "bandwidth"
	// CrashProcess stops one node's process for its window and restarts it at the
	// window's end. The operating system's page cache survives a process crash, so
	// the node's unsynced writes are still there when it comes back, and peers see
	// ECONNRESET on every established connection.
	CrashProcess Kind = "crash.process"
	// CrashHost loses one node's host for its window and restarts it at the window's
	// end. The disk rolls back to the durable image, and peers hear nothing on old
	// connections (no FIN, no RST) until their own timeouts expire.
	CrashHost Kind = "crash.host"
	// Pause freezes one node's goroutines for its window with no restart: the run
	// queue does not run them, and a timer that fires for them waits until the
	// window ends. Other nodes keep running and virtual time keeps advancing.
	Pause Kind = "pause"
)

// Kinds returns the primitives in a fixed order — for validation messages, tests and docs.
func Kinds() []Kind {
	return []Kind{Delay, Drop, Fail, Torn, NoSpace, Duplicate, Reorder, Stall, Skew, Collapse, Overload, Reset, Bandwidth, CrashProcess, CrashHost, Pause}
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

	// SiteNode is one simulated node's process or host: crash.process, crash.host
	// and pause. It is served by the runner's node director, with the runtime
	// holding a paused node's goroutines.
	SiteNode Site = "node"

	// SiteDial is connection establishment.
	SiteDial Site = "transport.dial"
	// SiteWrite is a message on an established connection.
	SiteWrite Site = "transport.write"
	// SiteAccept is listener acceptance.
	SiteAccept Site = "transport.accept"
	// SiteConn is the lifetime of an established connection: an instantaneous link event
	// rather than a message. It carries Reset.
	SiteConn Site = "transport.conn"

	SiteMessage Site = "message.rpc"
)

// IsMachine reports whether this site is served by the MACHINE plane (the patched runtime) rather than by the transport.
func (s Site) IsMachine() bool { return strings.HasPrefix(string(s), "machine.") }

// IsDisk reports whether this site is served by the VFS plane (the simulated disk).
func (s Site) IsDisk() bool { return s == SiteDisk }

// IsNode reports whether this site is served by the node plane (one node's
// process or host), not by a runtime slot or the transport.
func (s Site) IsNode() bool { return s == SiteNode }

// IsLink reports whether this site has two ends: a sender and a destination. Only a
// link site may name a Peer.
func (s Site) IsLink() bool {
	switch s {
	case SiteDial, SiteWrite, SiteAccept, SiteConn, SiteMessage:
		return true
	}
	return false
}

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

// Dist names the shape of a Delay's drawn jitter.
type Dist string

const (
	// DistUniform spreads the extra delay evenly over [0, Jitter]. It is the
	// zero value, so every declaration written before Dist existed keeps the
	// shape it had.
	DistUniform Dist = ""
	// DistExp draws the extra delay from an exponential distribution with mean
	// Jitter, in whole milliseconds, capped at ExpJitterCap times the mean.
	DistExp Dist = "exp"
)

// ExpJitterCap bounds one exponential Jitter draw at this multiple of its mean, so a
// single unlucky draw cannot park a message for minutes behind a 5 ms jitter.
const ExpJitterCap = 20

// uniformName is the explicit spelling of DistUniform, accepted where a
// declaration is parsed so "uniform" and the absent field mean the same draw.
const uniformName = "uniform"

// knownDist reports whether d names a draw shape. The empty value and the
// explicit "uniform" are the same shape.
func knownDist(d Dist) bool {
	return d == DistUniform || d == uniformName || d == DistExp
}

// String names the distribution, so a validation message and the profile dump
// say "uniform" instead of an empty field.
func (d Dist) String() string {
	if d == DistUniform {
		return uniformName
	}
	return string(d)
}

// Fault is one declared fault: a primitive at a site, over a window, drawn from a seed.
type Fault struct {
	// Site is where the fault is injected. Required, and not restricted to the universal
	// names: a bench may declare its own site.
	Site Site
	// Kind is the primitive. Required.
	Kind Kind
	Key  string

	// Node names the simulated node this fault targets. Empty means the whole run,
	// which is the behaviour every fault had before targeting existed. A machine
	// site judges the calling goroutine's node; a transport site judges the
	// sender's node and the transport's destination label. A targeted fault whose
	// site cannot carry the target is refused at schedule construction, and so is
	// a name the schedule's run did not declare.
	Node string
	// Peer names the destination node for a link site (dial, write, accept,
	// message). Empty means every destination. Peer is refused at a non-link
	// site, because only a link has two ends.
	Peer string

	Start  time.Duration
	End    time.Duration
	Anchor string

	// Rate is the share of eligible events the fault takes, in permille: 0 is never, 1000 is
	// always (and draws nothing, being certain).
	Rate  uint64
	Count uint64
	// Scale is the magnitude in permille for Delay (500 halves, 2000 doubles). 0 means
	// identity, i.e. 1000. A Scale on an event primitive is refused.
	Scale uint64
	// Bandwidth is a link's serialization rate in bytes per second. It is set only on a
	// Bandwidth fault and must be positive.
	Bandwidth uint64
	Offset    time.Duration
	// Jitter is the spread a Delay draws per event: the upper bound of a
	// uniform draw, or the mean of an exponential one (see Dist). It is zero
	// for every other kind.
	Jitter time.Duration
	// Dist selects the shape of the drawn Jitter: DistUniform (the zero value)
	// spreads evenly over [0, Jitter], DistExp draws an exponential with mean
	// Jitter. It is valid only on a Delay with Jitter > 0.
	Dist Dist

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
	// Jitter is elapsed time, forward only: the extra delay DRAWN for this event, already resolved
	// (a value in [0, the declared Jitter], or up to ExpJitterCap times it when the declaration
	// asked for DistExp). A site adds it to its delay; a site that cannot jitter reads nothing here.
	Jitter time.Duration
}

// NodeHash is the stable 64-bit name hash the machine plane hands the runtime.
// The runtime has only a node index, so the seam binds each index's name hash
// once, and a window compares that hash instead of a string. FNV-1a is small
// and needs no table; the arithmetic is pinned by a contract because both sides
// compute it.
func NodeHash(name string) uint64 {
	const (
		offset = uint64(0xcbf29ce484222325)
		prime  = uint64(0x100000001b3)
	)
	h := offset
	for i := 0; i < len(name); i++ {
		h = (h ^ uint64(name[i])) * prime
	}
	return h
}

// ClockStep is one forward jump of a node's wall clock: at At, the reading
// advances by Offset. A step at 0 is a constant offset for the whole run.
type ClockStep struct {
	At     time.Duration
	Offset time.Duration
}

// ClockDrift is one window in which a node's clock runs at Scale permille of
// the bubble's rate. End == 0 is open-ended. A drifting node's wall clock and
// its monotonic reading both follow the rate; its timers armed in the window
// are stretched by the same factor.
type ClockDrift struct {
	Start time.Duration
	End   time.Duration
	Scale uint64
}

// NodeClock is the declared clock of one node: the steps its wall clock takes
// and the windows in which it drifts. The zero value is the shared clock.
type NodeClock struct {
	Node  string
	Steps []ClockStep
	Drift []ClockDrift
}

// InitialOffset is the constant wall-clock offset the node starts with: every
// step declared at instant 0, added together.
func (c NodeClock) InitialOffset() time.Duration {
	var out time.Duration
	for _, s := range c.Steps {
		if s.At == 0 {
			out += s.Offset
		}
	}
	return out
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
	ErrBadDist     = errors.New("faults: Dist must be uniform or exp, only on a Delay with Jitter > 0")
	ErrBadDraw     = errors.New("faults: unknown Draw mode")
	// ErrUnknownNode is a fault that names a node the run did not declare. The
	// schedule's caller supplies the declared names, so the refusal happens when
	// the fault is armed rather than when the targeted goroutine first runs.
	ErrUnknownNode = errors.New("faults: fault targets a node the run did not declare")
	// ErrBadPeer is a Peer on a site that has no destination.
	ErrBadPeer = errors.New("faults: Peer is a link site's destination node")
	// ErrBadClockTarget is a clock fault whose shape the per-node clock model
	// cannot express: a drawing or counted clock fault, an anchored one, or a
	// drift window that overlaps another on the same node.
	ErrBadClockTarget = errors.New("faults: targeted clock fault is not a well-formed offset, step or drift")
	// ErrBadKindSite is a primitive declared at a site that cannot express it. It is
	// refused at construction rather than armed and silently inert.
	ErrBadKindSite = errors.New("faults: kind is not expressible at this site")
	// ErrBadBandwidth is a bandwidth fault without a positive rate, or a rate on a kind
	// that has no byte-rate dimension.
	ErrBadBandwidth = errors.New("faults: Bandwidth is a positive bytes-per-second rate, for the bandwidth kind only")
	// ErrBadReset is a reset fault whose shape is not the one instantaneous event it
	// expresses: a drawing, counted, scaled or anchored reset.
	ErrBadReset = errors.New("faults: reset is one unanchored instant at its window's start, Rate 1000")
	// ErrBadNodeFault is a node fault whose shape the node plane cannot express:
	// a missing node, a drawing or counted window, or no finite end to restart at.
	ErrBadNodeFault = errors.New("faults: a node fault names one node and one finite window")
)

// checkKindSite keeps a primitive at the site that can express it, and refuses a
// shape the site cannot honour. A kind with no site that serves it would be
// armed and silently inert, which is the failure this rule exists to prevent.
func checkKindSite(f Fault) error {
	if f.Site == SiteNode {
		switch f.Kind {
		case CrashProcess, CrashHost, Pause:
		default:
			return fmt.Errorf("%w: %s is not a node event", ErrBadNodeFault, f.Kind)
		}
		if f.Node == "" {
			return fmt.Errorf("%w: %s names no node", ErrBadNodeFault, f.Kind)
		}
		if f.End == 0 {
			return fmt.Errorf("%w: %s needs an End to restart or resume at", ErrBadNodeFault, f.Kind)
		}
		if f.Rate != 1000 || f.Count != 0 || f.Scale != 0 || f.Offset != 0 || f.Jitter != 0 || f.Dist != DistUniform || f.Draw != DrawEvent || f.Repeat != 0 {
			return fmt.Errorf("%w: %s must take its whole window (Rate 1000, Count 0, DrawEvent, no Scale/Offset/Jitter/Dist/Repeat): got rate=%d count=%d scale=%d offset=%v jitter=%v dist=%s draw=%v repeat=%d",
				ErrBadNodeFault, f.Kind, f.Rate, f.Count, f.Scale, f.Offset, f.Jitter, f.Dist, f.Draw, f.Repeat)
		}
	}
	switch f.Kind {
	case CrashProcess, CrashHost, Pause:
		if f.Site != SiteNode {
			return fmt.Errorf("%w: %s acts on a node, so declare it at %s, not %s", ErrBadNodeFault, f.Kind, SiteNode, f.Site)
		}
	case Reset:
		if f.Site != SiteConn {
			return fmt.Errorf("%w: %s ends a connection, so declare it at %s, not %s", ErrBadKindSite, f.Kind, SiteConn, f.Site)
		}
		if f.Start == 0 {
			return fmt.Errorf("%w: a reset at instant 0 precedes every connection, so it would take none", ErrBadReset)
		}
		if f.Rate != 1000 {
			return fmt.Errorf("%w: got Rate=%d", ErrBadReset, f.Rate)
		}
		if f.Count != 0 || f.Scale != 0 || f.Offset != 0 || f.Jitter != 0 || f.Dist != DistUniform || f.Draw != DrawEvent || f.Repeat != 0 || f.Anchor != "" {
			return fmt.Errorf("%w: got count=%d scale=%d offset=%v jitter=%v dist=%s draw=%v repeat=%d anchor=%q",
				ErrBadReset, f.Count, f.Scale, f.Offset, f.Jitter, f.Dist, f.Draw, f.Repeat, f.Anchor)
		}
	case Bandwidth:
		if f.Site != SiteWrite {
			return fmt.Errorf("%w: %s paces a link's writes, so declare it at %s, not %s", ErrBadKindSite, f.Kind, SiteWrite, f.Site)
		}
		if f.Bandwidth == 0 {
			return fmt.Errorf("%w: %s at %s declares no rate", ErrBadBandwidth, f.Kind, f.Site)
		}
		if f.Rate != 1000 || f.Count != 0 || f.Scale != 0 || f.Offset != 0 || f.Jitter != 0 || f.Dist != DistUniform || f.Draw != DrawEvent || f.Repeat != 0 {
			return fmt.Errorf("%w: %s must pace every message (Rate 1000, Count 0, DrawEvent, no Scale/Offset/Jitter/Dist); got rate=%d count=%d scale=%d offset=%v jitter=%v dist=%s draw=%v repeat=%d",
				ErrBadBandwidth, f.Kind, f.Rate, f.Count, f.Scale, f.Offset, f.Jitter, f.Dist, f.Draw, f.Repeat)
		}
	}
	if f.Site == SiteConn && f.Kind != Reset {
		return fmt.Errorf("%w: %s carries no connection event; %s is the only one", ErrBadKindSite, f.Site, Reset)
	}
	if f.Kind != Bandwidth && f.Bandwidth != 0 {
		return fmt.Errorf("%w: %s carries Bandwidth=%d", ErrBadBandwidth, f.Kind, f.Bandwidth)
	}
	return nil
}

// Validate reports whether f is a well-formed fault. It is the fail-closed rule set, callable
// without a schedule so a caller can check a fault before declaring it.
func (f Fault) Validate() error {
	if f.Site == "" {
		return ErrNoSite
	}
	if !knownKind(f.Kind) {
		return fmt.Errorf("%w: %q (want one of %s)", ErrUnknownKind, f.Kind, Kinds())
	}
	if f.Peer != "" && !f.Site.IsLink() {
		return fmt.Errorf("%w: %s at %s has no destination", ErrBadPeer, f.Kind, f.Site)
	}
	if err := checkKindSite(f); err != nil {
		return err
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
		// event primitive is a mistake worth refusing. A node's own clock may run
		// slow: only the shared bubble clock cannot, because the runner loop spins
		// without progress when it does.
		if f.Site == SiteClock && f.Node == "" && f.Scale != 0 && f.Scale < 1000 {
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
	if !knownDist(f.Dist) {
		return fmt.Errorf("%w: got %q, and only %q or %q are draws", ErrBadDist, string(f.Dist), uniformName, DistExp)
	}
	if f.Dist != DistUniform && f.Kind != Delay {
		return fmt.Errorf("%w: %s has Dist=%s, but only a Delay draws a jitter", ErrBadDist, f.Kind, f.Dist)
	}
	if f.Jitter < 0 {
		return fmt.Errorf("%w: %s Jitter=%v", ErrBadJitter, f.Kind, f.Jitter)
	}
	if f.Jitter != 0 && f.Kind != Delay {
		return fmt.Errorf("%w: %s has Jitter=%v, but only a Delay spreads a latency",
			ErrBadJitter, f.Kind, f.Jitter)
	}
	if f.Dist != DistUniform && f.Jitter <= 0 {
		return fmt.Errorf("%w: %s has Dist=%s but no Jitter mean to draw from", ErrBadDist, f.Kind, f.Dist)
	}
	if f.Draw != DrawEvent && f.Draw != DrawQuantum {
		return fmt.Errorf("%w: got %s", ErrBadDraw, f.Draw)
	}
	if f.Site == SiteClock && f.Node != "" {
		if err := validateTargetedClock(f); err != nil {
			return err
		}
	}
	return nil
}

// validateTargetedClock refuses a clock fault whose shape the per-node clock
// cannot express. A targeted clock is a declarative transform: a Delay is the
// node's rate over its window, a Skew is one forward jump at the window's
// start. Neither draws, counts or anchors, because the reading at an instant
// is a pure function of the declaration and the bubble's time.
func validateTargetedClock(f Fault) error {
	if f.Rate != 1000 || f.Count != 0 || f.Draw != DrawEvent || f.Anchor != "" || f.Jitter != 0 {
		return fmt.Errorf("%w: %s at %s on node %q must be an always-on, unanchored window "+
			"(Rate 1000, Count 0, DrawEvent, no Jitter): got rate=%d count=%d draw=%v anchor=%q jitter=%v",
			ErrBadClockTarget, f.Kind, f.Site, f.Node, f.Rate, f.Count, f.Draw, f.Anchor, f.Jitter)
	}
	switch f.Kind {
	case Delay:
		if f.Scale == 0 || f.Scale == 1000 {
			return fmt.Errorf("%w: node %q's drift Scale=%d changes no rate; declare a permille "+
				"other than 0 or 1000", ErrBadClockTarget, f.Node, f.Scale)
		}
		if f.Offset != 0 {
			return fmt.Errorf("%w: node %q's drift carries Offset=%v; an offset is a Skew step",
				ErrBadClockTarget, f.Node, f.Offset)
		}
	case Skew:
		if f.Offset <= 0 {
			return fmt.Errorf("%w: node %q's step Offset=%v is no jump; a step is forward only",
				ErrBadClockTarget, f.Node, f.Offset)
		}
		if f.Scale != 0 {
			return fmt.Errorf("%w: node %q's step carries Scale=%d; a step is an Offset",
				ErrBadClockTarget, f.Node, f.Scale)
		}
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
		if f.Node != "" {
			fmt.Fprintf(&d, " node=%s", f.Node)
		}
		if f.Peer != "" {
			fmt.Fprintf(&d, " peer=%s", f.Peer)
		}
		if f.Rate != 0 && f.Kind != Reset && f.Kind != Bandwidth {
			fmt.Fprintf(&d, " rate=%.1f%%", float64(f.Rate)/10)
		}
		if f.Scale != 0 {
			fmt.Fprintf(&d, " scale=%.3gx", float64(f.Scale)/1000)
		}
		if f.Bandwidth != 0 {
			fmt.Fprintf(&d, " bandwidth=%dB/s", f.Bandwidth)
		}
		if f.Offset != 0 {
			fmt.Fprintf(&d, " offset=%dms", f.Offset/time.Millisecond)
		}
		if f.Jitter != 0 {
			fmt.Fprintf(&d, " jitter=%dms", f.Jitter/time.Millisecond)
		}
		if f.Dist != DistUniform {
			fmt.Fprintf(&d, " dist=%s", f.Dist)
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
		// Node-targeted forms: a step at 0 is a constant offset, a later step is a
		// jump, a scale is a drift (slow is allowed on one node), and a link may
		// name both ends.
		{Site: SiteClock, Kind: Skew, Node: "n1", Offset: 250 * time.Millisecond, Rate: 1000},
		{Site: SiteClock, Kind: Skew, Node: "n1", Offset: 250 * time.Millisecond, Rate: 1000, Start: time.Second},
		{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 2000, Rate: 1000},
		{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 500, Rate: 1000},
		{Site: SiteWrite, Kind: Drop, Node: "n1", Peer: "n2", Rate: 1000},
		{Site: SiteWrite, Kind: Drop, Peer: "n2", Rate: 1000},
		{Site: SiteWrite, Kind: Delay, Rate: 1000, Offset: 5 * time.Millisecond},                     // absolute added latency
		{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 40 * time.Millisecond},                    // a spread, drawn per event
		{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 40 * time.Millisecond, Dist: DistExp},     // an exponential spread
		{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 40 * time.Millisecond, Dist: uniformName}, // the explicit uniform spelling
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
		// The link's connection and rate shapes.
		{Site: SiteConn, Kind: Reset, Node: "n1", Peer: "n2", Rate: 1000, Start: 250 * time.Millisecond},
		{Site: SiteWrite, Kind: Bandwidth, Node: "n1", Peer: "n2", Rate: 1000, Bandwidth: 1 << 20},
		{Site: SiteWrite, Kind: Bandwidth, Rate: 1000, Bandwidth: 4096, Start: 100 * time.Millisecond, End: 200 * time.Millisecond},
		// The node site's three events: two crash kinds and a pause, each a
		// whole finite window on one named node. An anchored node window is
		// allowed; the runner resolves it when the anchor is marked.
		{Site: SiteNode, Kind: CrashProcess, Node: "n1", Rate: 1000, Start: time.Second, End: 2 * time.Second},
		{Site: SiteNode, Kind: CrashHost, Node: "n1", Rate: 1000, Start: time.Second, End: 2 * time.Second},
		{Site: SiteNode, Kind: Pause, Node: "n1", Rate: 1000, Start: time.Second, End: 2 * time.Second},
		{Site: SiteNode, Kind: CrashHost, Node: "n1", Rate: 1000, Anchor: "arm", End: 2 * time.Second},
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
		// The draw shape: only a Delay's jitter has one, and exp needs a mean.
		{Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Dist: DistExp}, ErrBadDist},
		{Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Dist: DistExp}, ErrBadDist},
		{Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 5 * time.Millisecond, Dist: Dist("pareto")}, ErrBadDist},
		{Fault{Site: SiteWrite, Kind: Drop, Draw: DrawMode(7)}, ErrBadDraw},
		{Fault{Site: SiteTimer, Kind: Delay, Peer: "n2", Scale: 500, Rate: 1000}, ErrBadPeer}, // a timer has no destination
		{Fault{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 2000, Rate: 500}, ErrBadClockTarget},
		{Fault{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 1000, Rate: 1000}, ErrBadClockTarget},
		{Fault{Site: SiteClock, Kind: Skew, Node: "n1", Rate: 1000}, ErrBadClockTarget},
		{Fault{Site: SiteClock, Kind: Skew, Node: "n1", Offset: 5 * time.Millisecond, Scale: 2000, Rate: 1000}, ErrBadClockTarget},
		{Fault{Site: SiteClock, Kind: Delay, Node: "n1", Scale: 2000, Rate: 1000, Anchor: "x"}, ErrBadClockTarget},
		// The link's new shapes: a reset is a connection event, a bandwidth is a
		// write rate, and each refuses the other's site and a drawn shape.
		{Fault{Site: SiteWrite, Kind: Reset, Rate: 1000}, ErrBadKindSite},
		{Fault{Site: SiteConn, Kind: Drop, Rate: 1000}, ErrBadKindSite},
		{Fault{Site: SiteConn, Kind: Reset, Rate: 1000}, ErrBadReset},
		{Fault{Site: SiteConn, Kind: Reset, Rate: 500}, ErrBadReset},
		{Fault{Site: SiteConn, Kind: Reset, Rate: 1000, Anchor: "x"}, ErrBadReset},
		{Fault{Site: SiteConn, Kind: Reset, Rate: 1000, Count: 1}, ErrBadReset},
		{Fault{Site: SiteWrite, Kind: Bandwidth, Rate: 1000}, ErrBadBandwidth},
		{Fault{Site: SiteWrite, Kind: Bandwidth, Rate: 500, Bandwidth: 1 << 20}, ErrBadBandwidth},
		{Fault{Site: SiteConn, Kind: Bandwidth, Rate: 1000, Bandwidth: 1 << 20}, ErrBadKindSite},
		{Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Bandwidth: 1 << 20}, ErrBadBandwidth},
		// The node site's refusals: a missing target, a kind that is not a node
		// event, a window with no end, and a drawn or scaled node event.
		{Fault{Site: SiteNode, Kind: CrashHost, Rate: 1000, End: time.Second}, ErrBadNodeFault},
		{Fault{Site: SiteNode, Kind: Drop, Node: "n1", Rate: 1000, End: time.Second}, ErrBadNodeFault},
		{Fault{Site: SiteNode, Kind: CrashProcess, Node: "n1", Rate: 1000}, ErrBadNodeFault},
		{Fault{Site: SiteNode, Kind: Pause, Node: "n1", Rate: 500, End: time.Second}, ErrBadNodeFault},
		{Fault{Site: SiteNode, Kind: Pause, Node: "n1", Rate: 1000, Scale: 2000, End: time.Second}, ErrBadNodeFault},
		{Fault{Site: SiteNode, Kind: CrashProcess, Node: "n1", Rate: 1000, Start: time.Second, End: time.Second}, ErrBadWindow},
		{Fault{Site: SiteNode, Kind: CrashProcess, Node: "n1", Peer: "n2", Rate: 1000, End: time.Second}, ErrBadPeer},
		{Fault{Site: SiteTimer, Kind: Pause, Node: "n1", Rate: 1000, End: time.Second}, ErrBadNodeFault},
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
