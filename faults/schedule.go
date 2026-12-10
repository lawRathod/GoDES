package faults

import (
	"fmt"
	"sync"
	"time"
)

// window is a fault's resolved form. A non-anchored window resolves at New; an anchored one
// resolves against a mark at decision time (the mark may not exist yet).
type window struct {
	fault Fault
	// absStart/absEnd are absolute instants, valid when fault.Anchor == "".
	absStart time.Duration
	absEnd   time.Duration
}

// mark is an anchor the bench declared, recorded by Mark.
type mark struct {
	name string
	at   time.Duration
}

// Schedule is a set of declared faults plus the marks and coverage they accrue. Its declared
// faults are immutable after New; mu guards the mutable state, so a schedule and the samplers
// taken from it may be shared by concurrent goroutines. A sampler decision holds mu from the
// count check through the draw and the fire, so a Count bound cannot be overrun by a race.
type Schedule struct {
	mu    sync.Mutex
	seed  uint64
	actor uint64
	t0    time.Duration
	wins  []window
	marks []mark
	cov   []Coverage
	// counters is the per-(site, kind, key) decision ordinals, allocated on first sight of a
	// key. It is state, not randomness: the draw is a pure hash of it.
	counters []cnt
	// decisions counts the queries this schedule answered. Diagnostics: it draws nothing and
	// feeds no decision.
	decisions uint64
	// clocks is the declared per-node clock, in first-declaration order. It is a view of
	// the schedule's clock faults, kept so the record can state what a node's time read.
	clocks []NodeClock
	// markHooks are the callbacks a node director registers to resolve an
	// anchored window when its mark arrives.
	markHooks []func(name string, at time.Duration)
}

// New validates fs and returns the schedule they describe. A targeted fault is
// refused: no run's node names were declared, so no target can be resolved. An
// untargeted schedule is exactly the schedule this package built before node
// targeting existed.
func New(seed uint64, t0 time.Duration, fs ...Fault) (*Schedule, error) {
	return NewFor(seed, t0, nil, fs...)
}

// NewFor is New with the node names the run declares. A fault may target only
// one of those names; an unknown target is an error at construction, not a
// silent no-op when the target goroutine runs. Duplicate names are accepted (a
// caller may pass its table as it built it) and the empty name is not a target.
func NewFor(seed uint64, t0 time.Duration, nodes []string, fs ...Fault) (*Schedule, error) {
	s := &Schedule{
		seed:  seed,
		t0:    t0,
		wins:  make([]window, 0, len(fs)),
		cov:   make([]Coverage, 0, len(fs)),
		marks: make([]mark, 0, len(fs)),
	}
	known := make(map[string]bool, len(nodes))
	var names []string
	for _, name := range nodes {
		if name == "" || known[name] {
			continue
		}
		known[name] = true
		names = append(names, name)
	}
	for i, f := range fs {
		if err := f.Validate(); err != nil {
			return nil, fmt.Errorf("faults: fault %d (%s at %s): %w", i, f.Kind, f.Site, err)
		}
		if err := checkTarget(i, f, known, names); err != nil {
			return nil, err
		}
		s.wins = append(s.wins, window{
			fault:    f,
			absStart: t0 + f.Start,
			// End is an offset too: an open-ended window keeps the zero instant.
			absEnd: endAt(t0, f.End),
		})
		s.cov = append(s.cov, Coverage{Fault: f})
	}
	if err := s.checkClockWindows(); err != nil {
		return nil, err
	}
	if err := s.checkNodeWindows(); err != nil {
		return nil, err
	}
	s.clocks = s.nodeClocks()
	return s, nil
}

// checkTarget refuses a fault that names a node the run did not declare.
func checkTarget(i int, f Fault, known map[string]bool, names []string) error {
	for _, what := range []struct {
		field string
		name  string
	}{{"Node", f.Node}, {"Peer", f.Peer}} {
		if what.name == "" || known[what.name] {
			continue
		}
		return fmt.Errorf("faults: fault %d (%s at %s): %w: %s=%q (declared: %v)",
			i, f.Kind, f.Site, ErrUnknownNode, what.field, what.name, names)
	}
	return nil
}

// checkClockWindows refuses overlapping drift windows on one node: the rate at
// an instant would otherwise depend on declaration order, and the record would
// no longer be a statement of what the run's clocks did.
func (s *Schedule) checkClockWindows() error {
	byNode := map[string][]window{}
	for _, w := range s.wins {
		if w.fault.Site == SiteClock && w.fault.Kind == Delay && w.fault.Node != "" {
			byNode[w.fault.Node] = append(byNode[w.fault.Node], w)
		}
	}
	for node, ws := range byNode {
		for i := 0; i < len(ws); i++ {
			for j := i + 1; j < len(ws); j++ {
				if overlaps(ws[i], ws[j]) {
					return fmt.Errorf("faults: node %q has overlapping drift windows [%v,%v) and [%v,%v): "+
						"a node's rate must be one value at every instant (%w)",
						node, ws[i].fault.Start, ws[i].fault.End, ws[j].fault.Start, ws[j].fault.End, ErrBadClockTarget)
				}
			}
		}
	}
	return nil
}

// overlaps reports whether two windows share an instant. An open-ended window
// shares every instant after its start.
func overlaps(a, b window) bool {
	if a.fault.Start > b.fault.Start {
		a, b = b, a
	}
	if a.fault.End == 0 {
		return true
	}
	return a.fault.End > b.fault.Start
}

// checkNodeWindows refuses two node events that overlap on one node. A crash
// and a pause at the same instant would leave the node's state ambiguous: the
// restart and the resume would fight over the same goroutines.
func (s *Schedule) checkNodeWindows() error {
	byNode := map[string][]window{}
	for _, w := range s.wins {
		if w.fault.Site == SiteNode {
			byNode[w.fault.Node] = append(byNode[w.fault.Node], w)
		}
	}
	for node, ws := range byNode {
		for i := 0; i < len(ws); i++ {
			for j := i + 1; j < len(ws); j++ {
				if overlaps(ws[i], ws[j]) {
					return fmt.Errorf("faults: node %q has overlapping node windows [%v,%v) and [%v,%v): "+
						"a node can crash or pause once at a time (%w)",
						node, ws[i].fault.Start, ws[i].fault.End, ws[j].fault.Start, ws[j].fault.End, ErrBadNodeFault)
				}
			}
		}
	}
	return nil
}

// nodeClocks derives the declared clock of every targeted node, in the order
// each node's first clock fault appears. Steps and drift keep declaration order.
func (s *Schedule) nodeClocks() []NodeClock {
	var out []NodeClock
	at := map[string]int{}
	for _, w := range s.wins {
		f := w.fault
		if f.Site != SiteClock || f.Node == "" {
			continue
		}
		i, ok := at[f.Node]
		if !ok {
			i = len(out)
			at[f.Node] = i
			out = append(out, NodeClock{Node: f.Node})
		}
		switch f.Kind {
		case Skew:
			out[i].Steps = append(out[i].Steps, ClockStep{At: f.Start, Offset: f.Offset})
		case Delay:
			out[i].Drift = append(out[i].Drift, ClockDrift{Start: f.Start, End: f.End, Scale: f.Scale})
		}
	}
	return out
}

// NodeClocks returns the declared clocks of the nodes this schedule targets.
// An untargeted schedule returns nil: the shared clock has no settings of its
// own.
func (s *Schedule) NodeClocks() []NodeClock {
	if s == nil || len(s.clocks) == 0 {
		return nil
	}
	out := make([]NodeClock, len(s.clocks))
	for i, c := range s.clocks {
		out[i] = NodeClock{
			Node:  c.Node,
			Steps: append([]ClockStep(nil), c.Steps...),
			Drift: append([]ClockDrift(nil), c.Drift...),
		}
	}
	return out
}

// endAt resolves an End offset to an absolute instant; the zero offset stays zero, which is
// how "open-ended" is spelled.
func endAt(origin, off time.Duration) time.Duration {
	if off == 0 {
		return 0
	}
	return origin + off
}

// Faults returns the declared faults in declaration order.
func (s *Schedule) Faults() []Fault {
	if s == nil {
		return nil
	}
	out := make([]Fault, 0, len(s.wins))
	for i := range s.wins {
		out = append(out, s.wins[i].fault)
	}
	return out
}

// Seed is the fault seed. Exported because a site outside this package — the patched runtime,
// which cannot call the sampler — draws with the same seed through CoinFrom.
func (s *Schedule) Seed() uint64 {
	if s == nil {
		return 0
	}
	return s.seed
}

// Actor is the machine plane's participant filter: 0 means every participant is eligible, otherwise only the one whose identity seed matches.
func (s *Schedule) Actor() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.actor
}

// SetActor sets the participant filter.
func (s *Schedule) SetActor(actor uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actor = actor
}

// Mark records that the named anchor happened at now, resolving any window anchored to it.
func (s *Schedule) Mark(name string, now time.Duration) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	if s.marked(name) {
		s.mu.Unlock()
		return
	}
	s.marks = append(s.marks, mark{name: name, at: now})
	hooks := append([]func(string, time.Duration){}, s.markHooks...)
	s.mu.Unlock()
	for _, fn := range hooks {
		fn(name, now)
	}
}

// OnMark registers fn to run when an anchor is marked, once per mark, outside
// the schedule lock. A node director uses it to resolve an anchored window at
// the instant the bench marks it. fn must not block: the bench's Drive goroutine
// is usually the marker.
func (s *Schedule) OnMark(fn func(name string, at time.Duration)) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	for _, m := range s.marks {
		if m.name != "" {
			at := m.at
			s.mu.Unlock()
			fn(m.name, at)
			s.mu.Lock()
		}
	}
	s.markHooks = append(s.markHooks, fn)
	s.mu.Unlock()
}

// MarkNodeFired records that one declared node window began: the node plane's
// reached fact and one firing. index is the fault's declaration order, the same
// index Coverage uses. Other sites' rows are refused so a call cannot mark the
// wrong plane.
func (s *Schedule) MarkNodeFired(index int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if index < 0 || index >= len(s.cov) || s.cov[index].Fault.Site != SiteNode {
		return
	}
	s.cov[index].Reached = true
	s.cov[index].Fired++
}

// MarkNodeHealed records that one declared node window closed at now: the node
// was restarted or resumed.
func (s *Schedule) MarkNodeHealed(index int, now time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if index < 0 || index >= len(s.cov) || s.cov[index].Fault.Site != SiteNode {
		return
	}
	s.cov[index].Reached = true
	s.cov[index].Recovered = now
	s.cov[index].Healed = true
}

// marked reports whether name was marked. The caller holds s.mu.
func (s *Schedule) marked(name string) bool {
	for i := range s.marks {
		if s.marks[i].name == name {
			return true
		}
	}
	return false
}

// Marked reports whether an anchor has been marked — the query a bench uses to check its own
// obligation was met.
func (s *Schedule) Marked(name string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.marked(name)
}

// Unmarked returns the anchors this schedule needs and never received, in declaration order and deduplicated.
func (s *Schedule) Unmarked() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i := range s.wins {
		name := s.wins[i].fault.Anchor
		if name == "" || s.marked(name) {
			continue
		}
		seen := false
		for _, have := range out {
			if have == name {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, name)
		}
	}
	return out
}

// Coverage returns one row per declared fault, in declaration order. A row's existence is the
// "armed" fact; Reached distinguishes armed from engaged.
func (s *Schedule) Coverage() []Coverage {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Coverage, len(s.cov))
	copy(out, s.cov)
	return out
}

// Unreached returns the faults that were declared and never reached, in declaration order —
// the armed-but-not-demonstrated set that must be loud, not silent.
func (s *Schedule) Unreached() []Fault {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Fault
	for i := range s.cov {
		if !s.cov[i].Reached {
			out = append(out, s.cov[i].Fault)
		}
	}
	return out
}

// Decisions reports how many fault decisions this schedule has answered (diagnostics; it
// draws nothing and feeds nothing).
func (s *Schedule) Decisions() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decisions
}

type ResolvedWindow struct {
	Site    Site
	Kind    Kind
	StartMs int64
	// EndMs is 0 for an open-ended window, the same convention Fault uses.
	EndMs    int64
	Anchored bool
	Resolved bool
	// Node and Peer are the declared target, empty when the window is not targeted.
	Node string
	Peer string
}

// ResolvedWindows returns every declared window in absolute milliseconds, in declaration order.
func (s *Schedule) ResolvedWindows() []ResolvedWindow {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ResolvedWindow, 0, len(s.wins))
	for i := range s.wins {
		w := &s.wins[i]
		rw := ResolvedWindow{Site: w.fault.Site, Kind: w.fault.Kind, Resolved: true, Anchored: w.fault.Anchor != "",
			Node: w.fault.Node, Peer: w.fault.Peer}
		if rw.Anchored {
			rw.Resolved = false
			for j := range s.marks {
				if s.marks[j].name != w.fault.Anchor {
					continue
				}
				rw.StartMs = (s.marks[j].at + w.fault.Start).Milliseconds()
				rw.EndMs = endAt(s.marks[j].at, w.fault.End).Milliseconds()
				rw.Resolved = true
				break
			}
		} else {
			rw.StartMs = w.absStart.Milliseconds()
			rw.EndMs = w.absEnd.Milliseconds()
		}
		out = append(out, rw)
	}
	return out
}
