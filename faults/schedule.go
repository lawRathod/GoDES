package faults

import (
	"fmt"
	"sync"

	"github.com/lawRathod/GoDES/core"
)

// window is a fault's resolved form. A non-anchored window resolves at New; an anchored one
// resolves against a mark at decision time (the mark may not exist yet).
type window struct {
	fault Fault
	// absStart/absEnd are absolute instants, valid when fault.Anchor == "".
	absStart core.SimTime
	absEnd   core.SimTime
}

// mark is an anchor the bench declared, recorded by Mark.
type mark struct {
	name string
	at   core.SimTime
}

// Schedule is a set of declared faults plus the marks and coverage they accrue. Its declared
// faults are immutable after New; mu guards the mutable state, so a schedule and the samplers
// taken from it may be shared by concurrent goroutines. A sampler decision holds mu from the
// count check through the draw and the fire, so a Count bound cannot be overrun by a race.
type Schedule struct {
	mu    sync.Mutex
	seed  uint64
	actor uint64
	t0    core.SimTime
	wins  []window
	marks []mark
	cov   []Coverage
	// counters is the per-(site, kind, key) decision ordinals, allocated on first sight of a
	// key. It is state, not randomness: the draw is a pure hash of it.
	counters []cnt
	// decisions counts the queries this schedule answered. Diagnostics: it draws nothing and
	// feeds no decision.
	decisions uint64
}

// New validates fs and returns the schedule they describe.
func New(seed uint64, t0 core.SimTime, fs ...Fault) (*Schedule, error) {
	s := &Schedule{
		seed:  seed,
		t0:    t0,
		wins:  make([]window, 0, len(fs)),
		cov:   make([]Coverage, 0, len(fs)),
		marks: make([]mark, 0, len(fs)),
	}
	for i, f := range fs {
		if err := f.Validate(); err != nil {
			return nil, fmt.Errorf("faults: fault %d (%s at %s): %w", i, f.Kind, f.Site, err)
		}
		s.wins = append(s.wins, window{
			fault:    f,
			absStart: t0.Add(f.Start.Int64()),
			// End is an offset too: an open-ended window keeps the zero instant.
			absEnd: endAt(t0, f.End),
		})
		s.cov = append(s.cov, Coverage{Fault: f})
	}
	return s, nil
}

// endAt resolves an End offset to an absolute instant; the zero offset stays zero, which is
// how "open-ended" is spelled.
func endAt(origin, off core.SimTime) core.SimTime {
	if off == 0 {
		return 0
	}
	return origin.Add(off.Int64())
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
func (s *Schedule) Mark(name string, now core.SimTime) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.marked(name) {
		return
	}
	s.marks = append(s.marks, mark{name: name, at: now})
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
		rw := ResolvedWindow{Site: w.fault.Site, Kind: w.fault.Kind, Resolved: true, Anchored: w.fault.Anchor != ""}
		if rw.Anchored {
			rw.Resolved = false
			for j := range s.marks {
				if s.marks[j].name != w.fault.Anchor {
					continue
				}
				rw.StartMs = s.marks[j].at.Int64() + w.fault.Start.Int64()
				rw.EndMs = endAt(s.marks[j].at, w.fault.End).Int64()
				rw.Resolved = true
				break
			}
		} else {
			rw.StartMs = w.absStart.Int64()
			rw.EndMs = w.absEnd.Int64()
		}
		out = append(out, rw)
	}
	return out
}
