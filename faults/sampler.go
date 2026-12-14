package faults

import (
	"math"
	"time"
)

// Sampler is one site's view of a schedule: the only thing a fault site ever talks to.
type Sampler struct {
	sched *Schedule
	site  Site
}

// cnt is one per-(site, kind, key) decision ordinal.
type cnt struct {
	site Site
	kind Kind
	key  string
	ord  uint64
}

// At returns the view of the schedule for one site. It allocates nothing and touches nothing,
// so it can be called once at setup and kept.
func (s *Schedule) At(site Site) Sampler { return Sampler{sched: s, site: site} }

func instant(now time.Duration, mode DrawMode) time.Duration {
	if mode != DrawQuantum {
		return now
	}
	return now / Quantum * Quantum
}

// windowAt resolves a window's absolute start and end. An anchored window whose mark has not
// arrived is not resolved yet, so it is inactive by definition.
func (s *Schedule) windowAt(w *window) (start, end time.Duration, ok bool) {
	if name := w.fault.Anchor; name != "" {
		for i := range s.marks {
			if s.marks[i].name == name {
				return s.marks[i].at + w.fault.Start, endAt(s.marks[i].at, w.fault.End), true
			}
		}
		return 0, 0, false
	}
	return w.absStart, w.absEnd, true
}

// decideAt resolves a fault's window at at, reporting whether at is inside it. An anchored
// window whose mark has not arrived is not active: it has not happened yet. The caller holds mu.
func (s *Schedule) decideAt(w *window, at time.Duration) bool {
	start, end, ok := s.windowAt(w)
	if !ok || at < start {
		return false
	}
	return end == 0 || at < end
}

// observe updates the engagement record for one window at one instant. It draws nothing and
// feeds nothing: Reached and Healed are read by reporting, never by a decision. The caller
// holds mu.
func (s *Schedule) observe(i int, active bool, now time.Duration) {
	switch {
	case active:
		s.cov[i].Reached = true
	case s.cov[i].Reached && !s.cov[i].Healed:
		s.cov[i].Healed = true
		s.cov[i].Recovered = now
	}
}

// match reports whether window i belongs to this site and its key selector admits key.
// A targeted window also needs the event's route: Node is the sender or the machine
// goroutine's node, Peer is the link's destination. An empty route is "no node context",
// so a targeted window never matches a caller that did not supply one.
func match(w *window, site Site, key, from, to string) bool {
	if w.fault.Site != site {
		return false
	}
	if w.fault.Key != "" && w.fault.Key != key {
		return false
	}
	if w.fault.Node != "" && w.fault.Node != from {
		return false
	}
	if w.fault.Peer != "" && w.fault.Peer != to {
		return false
	}
	return true
}

func (s Sampler) Active(now time.Duration) (Fault, bool) {
	if s.sched == nil {
		return Fault{}, false
	}
	s.sched.mu.Lock()
	defer s.sched.mu.Unlock()
	s.sched.decisions++
	var hit Fault
	found := false
	for i := range s.sched.wins {
		w := &s.sched.wins[i]
		if w.fault.Site != s.site {
			continue
		}
		active := s.sched.decideAt(w, instant(now, w.fault.Draw))
		s.sched.observe(i, active, now)
		if active {
			hit, found = w.fault, true // last-declared wins, mirroring the harness schedule
		}
	}
	return hit, found
}

// Hit reports whether this event is taken by an event primitive, and which one.
// It carries no route: a targeted window is skipped. The planes that know the
// event's nodes call HitKindFrom.
func (s Sampler) Hit(now time.Duration, key string) (Fault, bool) {
	return s.hit(now, key, "", "", "")
}

func (s Sampler) HitKind(now time.Duration, key string, kind Kind) (Fault, bool) {
	return s.hit(now, key, kind, "", "")
}

// HitFrom is Hit with the event's route: from is the sender or the calling
// goroutine's node, to is a link's destination. A window with no target ignores
// both, so an untargeted fault behaves exactly as before.
func (s Sampler) HitFrom(now time.Duration, key, from, to string) (Fault, bool) {
	return s.hit(now, key, "", from, to)
}

// HitKindFrom is HitKind with the event's route.
func (s Sampler) HitKindFrom(now time.Duration, key string, kind Kind, from, to string) (Fault, bool) {
	return s.hit(now, key, kind, from, to)
}

// hit is the shared body; kind == "" admits every event primitive.
func (s Sampler) hit(now time.Duration, key string, kind Kind, from, to string) (Fault, bool) {
	if s.sched == nil {
		return Fault{}, false
	}
	// One lock covers the count check, the draw and the fire: a fire cannot slip between
	// another goroutine's check and its own, so Count is a hard bound under concurrency.
	s.sched.mu.Lock()
	defer s.sched.mu.Unlock()
	s.sched.decisions++
	var (
		win    *window
		winIdx int
	)
	for i := range s.sched.wins {
		w := &s.sched.wins[i]
		if !match(w, s.site, key, from, to) || (kind != "" && w.fault.Kind != kind) {
			continue
		}
		active := s.sched.decideAt(w, instant(now, w.fault.Draw))
		s.sched.observe(i, active, now)
		if active && !magnitude(w.fault.Kind) {
			win, winIdx = w, i // last-declared wins
		}
	}
	if win == nil || win.fault.Rate == 0 {
		return Fault{}, false
	}
	// The count bound, before the draw: a fault that has already applied N times does not apply
	// again, so a counted drop is "the first N" rather than "N at random".
	if s.sched.exhausted(winIdx) {
		return Fault{}, false
	}
	if win.fault.Rate < 1000 && !s.take(win, now, key) {
		return Fault{}, false
	}
	s.sched.fire(win)
	return win.fault, true
}

// BandwidthFrom is the bytes-per-second limit a Bandwidth window declares for
// this message's link, if the window is open. It records the message as the
// window's firing: a rate that paced no byte did not engage. A policy that has
// no bandwidth window must not call it, so an untargeted run asks no extra
// question and its decisions count is unchanged.
func (s Sampler) BandwidthFrom(now time.Duration, key, from, to string) (uint64, bool) {
	f, ok := s.hit(now, key, Bandwidth, from, to)
	if !ok {
		return 0, false
	}
	return f.Bandwidth, true
}

// NextResetFrom returns the next absolute instant at which a Reset window
// takes a connection on this route, if one is still ahead. A reset at or
// before the connection's creation is not returned: it ended the connections
// that existed then, and a connection made now is a new one. It draws nothing
// and records nothing; FireResetFrom does that when the instant arrives.
func (s Sampler) NextResetFrom(now time.Duration, key, from, to string) (time.Duration, bool) {
	if s.sched == nil {
		return 0, false
	}
	s.sched.mu.Lock()
	defer s.sched.mu.Unlock()
	var (
		best  time.Duration
		found bool
	)
	for i := range s.sched.wins {
		w := &s.sched.wins[i]
		if w.fault.Site != s.site || w.fault.Kind != Reset || !match(w, s.site, key, from, to) {
			continue
		}
		start, _, ok := s.sched.windowAt(w)
		if !ok || start <= now {
			continue
		}
		if !found || start < best {
			best, found = start, true
		}
	}
	return best, found
}

// FireResetFrom records the reset instant that has arrived and reports whether
// it takes this route. The windows were already found by NextResetFrom; this
// call is what makes the fault reached and fired.
func (s Sampler) FireResetFrom(now time.Duration, key, from, to string) (Fault, bool) {
	return s.hit(now, key, Reset, from, to)
}

// Magnitude reports the magnitude this event carries: Delay scales, Skew offsets.
// It carries no route, so a targeted window is skipped.
func (s Sampler) Magnitude(now time.Duration, key string) (Mag, bool) {
	return s.magnitude(now, key, "", "")
}

// MagnitudeFrom is Magnitude with the event's route. The disk, I/O and
// transport planes use it so a fault declared for one node cannot act on
// another.
func (s Sampler) MagnitudeFrom(now time.Duration, key, from, to string) (Mag, bool) {
	return s.magnitude(now, key, from, to)
}

func (s Sampler) magnitude(now time.Duration, key, from, to string) (Mag, bool) {
	if s.sched == nil {
		return Mag{}, false
	}
	s.sched.mu.Lock()
	defer s.sched.mu.Unlock()
	s.sched.decisions++
	out := Mag{Scale: 1000}
	found := false
	for i := range s.sched.wins {
		w := &s.sched.wins[i]
		if !match(w, s.site, key, from, to) || !magnitude(w.fault.Kind) {
			continue
		}
		active := s.sched.decideAt(w, instant(now, w.fault.Draw))
		s.sched.observe(i, active, now)
		if !active {
			continue
		}
		if s.sched.exhausted(i) {
			continue // its count is spent
		}
		if w.fault.Rate < 1000 && !s.take(w, now, key) {
			continue
		}
		found = true
		scale := w.fault.Scale
		if scale == 0 {
			scale = 1000
		}
		out.Scale = out.Scale * scale / 1000
		out.Offset += w.fault.Offset
		out.Jitter += s.spread(w, key)
		s.sched.fire(w)
	}
	if !found {
		return Mag{}, false
	}
	return out, true
}

// spread draws this window's jittered extra delay for one event, in [0, Jitter] for a uniform
// draw and in [0, ExpJitterCap*Jitter] for an exponential one. The draw is keyed on whole
// milliseconds, the unit the fault vocabulary declared it in, so the values a seed produces do
// not change with the clock's representation. The caller holds mu.
func (s Sampler) spread(w *window, key string) time.Duration {
	j := w.fault.Jitter / time.Millisecond
	if j <= 0 {
		return 0
	}
	ord := s.sched.nextOrdinal(w.fault.Site, w.fault.Kind, key)
	c := coin(s.sched.seed, w.fault.Site, w.fault.Kind, key, ord)
	if w.fault.Dist == DistExp {
		return expJitter(int64(j), c)
	}
	return time.Duration(c%uint64(j+1)) * time.Millisecond
}

// expJitter turns one coin into an exponential draw with mean meanMs milliseconds, rounded to
// whole milliseconds and capped at ExpJitterCap means. The coin's 64 bits are mapped to
// u in (0,1], so the logarithm is finite and the inverse CDF is -mean*ln(u); u == 1 is a
// zero draw, and u's largest values are the rare long tail the cap bounds.
func expJitter(meanMs int64, c uint64) time.Duration {
	const twoTo64 = float64(1 << 64)
	u := (float64(c) + 1) / twoTo64
	ms := math.Round(-float64(meanMs) * math.Log(u))
	if ms < 0 {
		ms = 0 // u == 1 is a zero draw; a negative latency is not a draw
	}
	if capMs := float64(ExpJitterCap) * float64(meanMs); ms > capMs {
		ms = capMs
	}
	return time.Duration(ms) * time.Millisecond
}

// exhausted reports whether a window's count bound is spent. Zero means unbounded. The caller
// holds mu.
func (s *Schedule) exhausted(i int) bool {
	n := s.wins[i].fault.Count
	return n > 0 && s.cov[i].Fired >= n
}

// take performs the draw for one window: false when this event is not taken. The caller holds mu.
func (s Sampler) take(w *window, now time.Duration, key string) bool {
	if w.fault.Draw == DrawQuantum {
		q := uint64(instant(now, DrawQuantum) / Quantum)
		return coin(s.sched.seed, w.fault.Site, w.fault.Kind, "", q)%1000 < w.fault.Rate
	}
	ord := s.sched.nextOrdinal(w.fault.Site, w.fault.Kind, key)
	return coin(s.sched.seed, w.fault.Site, w.fault.Kind, key, ord)%1000 < w.fault.Rate
}

// fire records one taken decision. Diagnostics only. The caller holds mu.
func (s *Schedule) fire(w *window) {
	for i := range s.wins {
		if &s.wins[i] == w {
			s.cov[i].Fired++
			return
		}
	}
}

// nextOrdinal advances the per-(site, kind, key) decision counter. The caller holds mu.
func (s *Schedule) nextOrdinal(site Site, kind Kind, key string) uint64 {
	for i := range s.counters {
		c := &s.counters[i]
		if c.site == site && c.kind == kind && c.key == key {
			c.ord++
			return c.ord - 1
		}
	}
	s.counters = append(s.counters, cnt{site: site, kind: kind, key: key, ord: 1})
	return 0
}

//go:nosplit
func CoinName(site Site, kind Kind, key string) uint64 {
	const (
		h0    = uint64(0xcbf29ce484222325)
		prime = uint64(0x100000001b3)
	)
	h := h0
	for i := 0; i < len(site); i++ {
		h = (h ^ uint64(site[i])) * prime
	}
	h = (h ^ 0x2f) * prime // '/' between name segments
	for i := 0; i < len(kind); i++ {
		h = (h ^ uint64(kind[i])) * prime
	}
	h = (h ^ 0x2f) * prime
	for i := 0; i < len(key); i++ {
		h = (h ^ uint64(key[i])) * prime
	}
	return h
}

//go:nosplit
func CoinFrom(name, seed, ord uint64) uint64 {
	const prime = uint64(0x100000001b3)
	h := (name ^ 0x23) * prime // '#' before the ordinal
	for i := 0; i < 8; i++ {
		h = (h ^ (ord >> (8 * i) & 0xff)) * prime
	}
	for i := 0; i < 8; i++ {
		h = (h ^ (seed >> (8 * i) & 0xff)) * prime
	}
	// FNV's low bits are poorly distributed, and this draw compares against the low bits.
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

//go:nosplit
func coin(seed uint64, site Site, kind Kind, key string, ord uint64) uint64 {
	return CoinFrom(CoinName(site, kind, key), seed, ord)
}
