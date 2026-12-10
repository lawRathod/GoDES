package runtime

import _ "unsafe" // for go:linkname

const (
	dstFaultKindClock uint32 = iota + 1
	dstFaultKindDeadline
	dstFaultKindLostWake
	dstFaultKindStrand
	dstFaultKindTimerDrop
	dstFaultKindSeedCollapse
	dstFaultKindClockSkew
)

// dstFaultKindMax bounds the per-kind ordinal counters below, and is the register's kind check.
const dstFaultKindMax = 7

const (
	dstFaultWinCap = 16
	dstFaultRecCap = 32
	dstFaultMs     = 1e6 // ns per ms
	// dstFaultMaxScale bounds permille so the deadline multiply below cannot
	// overflow for any deadline a bubble can hold.
	dstFaultMaxScale  = 1 << 20
	dstFaultMaxJumpMs = 1 << 40
)

type dstFaultWindow struct {
	kind     uint32
	start    int64  // ms, relative to the bubble base (T0); see dstFaultWindowAt
	end      int64  // ms, relative to T0; 0 == open-ended
	scale    uint64 // magnitude permille (clock, deadline), a decision rate, or a SKEW's offset in ms
	nameHash uint64
	nodeHash uint64 // 0 == untargeted; else faults.NodeHash(node)
}

// dstFaultSlot is the layout the GoDES side fills and hands over.
type dstFaultSlot struct {
	kind     uint64 // dstFaultKind* -- the index contract below
	startMs  uint64
	endMs    uint64
	scale    uint64
	nameHash uint64
	nodeHash uint64
}

var (
	dstFaultInited   bool
	dstFaultSeed     uint64 // selects which decisions draw favourably
	dstFaultActor    uint64 // 0 == any actor; else only this actor is eligible
	dstFaultWins     [dstFaultWinCap]dstFaultWindow
	dstFaultNWins    uint32
	dstFaultMask     uint32 // bit i: window i active at the last advance
	dstFaultBase     int64  // unperturbed bubble time at first use (T0)
	dstFaultArmed    uint64
	dstFaultReached  uint64
	dstFaultFired    uint64
	dstFaultOrd      [dstFaultKindMax + 1]uint64
	dstFaultRecKind  [dstFaultRecCap]uint32
	dstFaultRecAt    [dstFaultRecCap]int64
	dstFaultRecActor [dstFaultRecCap]uint64
	dstFaultRecOrd   [dstFaultRecCap]uint64
	dstFaultRecN     uint64
	// Per-window engagement. dstFaultReached/dstFaultFired stay the aggregate
	// counters every plane has always reported; these say WHICH declared window
	// reached and fired, which a targeted fault needs and an untargeted one can
	// also use.
	dstFaultWinReached uint32
	dstFaultWinFired   [dstFaultWinCap]uint64
	// dstFaultNodeHashes is the seam's node index -> name hash table. A slot
	// carries a hash, never a string, because the runtime compares it on every
	// targeted hook and must not touch the heap there.
	dstFaultNodeHashes [dstFaultNodeCap]uint64
)

const dstFaultNodeCap = 1024

// dstFaultNameHash is the runtime's copy of faults.NodeHash: FNV-1a 64. The
// two must agree, so a contract checks a targeted fault lands on its node.
func dstFaultNameHash(name string) uint64 {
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

// dstFaultNodeNameSet binds one node index to its name's hash. internal/seam
// calls it when a node first registers, before any goroutine carries the index.
//
//go:linkname dstFaultNodeNameSet
func dstFaultNodeNameSet(index uint32, name string) {
	if index >= dstFaultNodeCap {
		return
	}
	if name == "" {
		dstFaultNodeHashes[index] = 0
		return
	}
	dstFaultNodeHashes[index] = dstFaultNameHash(name)
}

// dstFaultNodeHash is the calling goroutine's node name hash; 0 is the
// unlabelled harness (which cannot be targeted) and also "no node".
//
//go:nosplit
func dstFaultNodeHash() uint64 {
	g := getg()
	if g == nil {
		return 0
	}
	if g.dstNode < dstFaultNodeCap {
		if h := dstFaultNodeHashes[g.dstNode]; h != 0 {
			return h
		}
	}
	if g.bubble == nil && g.m != nil && g.m.curg != nil && g.m.curg.dstNode < dstFaultNodeCap {
		return dstFaultNodeHashes[g.m.curg.dstNode]
	}
	return 0
}

//go:nosplit
func dstFaultBubbleNow() int64 {
	g := getg()
	if g != nil {
		if b := g.bubble; b != nil {
			return b.now
		}
		// Runtime work on the system stack acts on behalf of whatever
		// goroutine the M is running, same as the nanotime fallback.
		if g.m != nil && g.m.curg != nil && g.m.curg.bubble != nil {
			return g.m.curg.bubble.now
		}
	}
	return 0
}

// dstFaultDrawFn is the library's draw (faults.CoinFrom), registered alongside the slots.
var dstFaultDrawFn func(nameHash, seed, ord uint64) uint64

//go:linkname dstFaultRegister
func dstFaultRegister(slots *[dstFaultWinCap]dstFaultSlot, n uint32, seed, actor uint64, draw func(nameHash, seed, ord uint64) uint64) {
	if n > dstFaultWinCap {
		throw("runtime: too many fault slots")
	}
	dstFaultNWins = 0
	dstFaultMask = 0
	dstFaultInited = false
	dstFaultReached, dstFaultFired, dstFaultRecN = 0, 0, 0
	dstFaultWinReached = 0
	for i := range dstFaultOrd {
		dstFaultOrd[i] = 0
	}
	for i := range dstFaultWinFired {
		dstFaultWinFired[i] = 0
	}
	dstFaultSeed, dstFaultActor, dstFaultDrawFn = seed, actor, draw
	if n == 0 {
		dstIOAction = nil
	}
	for i := uint32(0); i < n; i++ {
		sl := &slots[i]
		if sl.kind < uint64(dstFaultKindClock) || sl.kind > uint64(dstFaultKindMax) {
			throw("runtime: bad fault slot kind")
		}
		dstFaultWins[i] = dstFaultWindow{
			kind:     uint32(sl.kind),
			start:    int64(sl.startMs),
			end:      int64(sl.endMs),
			scale:    sl.scale,
			nameHash: sl.nameHash,
			nodeHash: sl.nodeHash,
		}
		dstFaultNWins++
	}
	dstFaultArmed = uint64(dstFaultNWins)
}

// dstFaultNow is the clock the window gate is judged against.
func dstFaultNow() int64 {
	if n := dstFaultBubbleNow(); n != 0 {
		return n
	}
	return nanotime()
}

// dstFaultInit adopts the registered slots, on the first hook call after an installation.
func dstFaultInit() {
	if dstFaultInited {
		return
	}
	dstFaultInited = true
	dstFaultBase = dstFaultNow()
	dstFaultArmed = uint64(dstFaultNWins)
}

//go:nosplit
func dstFaultWindowAt(w *dstFaultWindow) (int64, int64) {
	start := dstFaultBase + w.start*dstFaultMs
	if w.end == 0 {
		return start, 0
	}
	return start, dstFaultBase + w.end*dstFaultMs
}

//go:nosplit
func dstFaultBit(w *dstFaultWindow, actor, ord uint64) bool {
	if w.scale == 0 {
		return false
	}
	if w.scale >= 1000 {
		return true
	}
	if dstFaultDrawFn == nil {
		return false
	}
	addr := ord ^ (actor * 0x9E3779B97F4A7C15)
	return dstFaultDrawFn(w.nameHash, dstFaultSeed, addr)%1000 < w.scale
}

// dstIOAction is the registered fault action: it decides whether this operation is delayed or
// fails. Nil means no I/O faults are armed, and the hook is then the exact identity.
var dstIOAction func(op uint32, n int, now int64) error

//go:linkname dstFaultIORegister
func dstFaultIORegister(fn func(op uint32, n int, now int64) error) {
	dstIOAction = fn
}

var dstIOCount uint64

//go:linkname dstIOReset
func dstIOReset() { dstIOCount = 0 }

//go:linkname dstIORead
func dstIORead() uint64 { return dstIOCount }

// The io plane's de-duplication, and why it is per OPERATION rather than per dispatch.
const dstIOHookCap = 64

var (
	dstIOHookSlots [dstIOHookCap]uint64
	dstIOHookDepth [dstIOHookCap]uint32
)

func dstIOHookSlot() int {
	g := dstGoid()
	for i := 0; i < dstIOHookCap; i++ {
		if dstIOHookSlots[i] == g {
			return i
		}
	}
	return -1
}

// dstFileCost is the bench's model of what one file call costs, registered from GoDES (net/seam).
var dstFileCost func(op, fd, n uint32, draw uint64, raw bool) int64

//go:linkname dstFileCostArmed
func dstFileCostArmed() bool { return dstFileCost != nil }

//go:linkname dstFileCostRegister
func dstFileCostRegister(fn func(op, fd, n uint32, draw uint64, raw bool) int64) { dstFileCost = fn }

func dstFileDraw() uint64 {
	if v, ok := dstRandUint64(); ok {
		return v
	}
	return 0x9E3779B97F4A7C15
}

//go:linkname dstIOBegin

func dstIOBegin(op uint32, fd int32, n int, raw bool) error {
	if i := dstIOHookSlot(); i >= 0 {
		dstIOHookDepth[i]++
		return nil // an outer layer owns this operation
	}
	for i := 0; i < dstIOHookCap; i++ {
		if dstIOHookSlots[i] == 0 {
			dstIOHookSlots[i] = dstGoid()
			dstIOHookDepth[i] = 1
			// The durability counter moves at whichever layer OWNS the operation, so one fsync is
			// counted once however many hooks it crosses (and a raw one is counted at all).
			if op == 5 { // dstIOOpFsync
				dstIOCount++
			}
			break
		}
	}
	// read, pread, write, pwrite: the bytes this call moves. The console
	// (fd 0-2) pays its syscall but no bytes: a log line's length can carry
	// host facts (a heap address printed with %p), and the ledger must be a
	// function of the seed.
	if op >= 1 && op <= 4 && n > 0 && fd > 2 {
		dstCPUCharge(getg(), dstCPUByte, uint64(n))
	}
	if dstFileCost != nil {
		dstFileCost(op, uint32(fd), uint32(n), dstFileDraw(), raw)
	}
	return dstIODispatch(op, n)
}

//go:linkname dstIOEnd
func dstIOEnd() {
	if i := dstIOHookSlot(); i >= 0 {
		dstIOHookDepth[i]--
		if dstIOHookDepth[i] == 0 {
			dstIOHookSlots[i] = 0
		}
	}
}

// dstIOHeld reports whether this goroutine is already inside a hooked operation.
func dstIOHeld() bool { return dstIOHookSlot() >= 0 }

//go:linkname dstIOFaultSys
func dstIOFaultSys(op uint32, fd int32, n int) error {
	return dstIOBegin(op, fd, n, false)
}

//go:linkname dstIOFault
func dstIOFault(op uint32, fd int32, n int) error {
	if err := dstIOBegin(op, fd, n, false); err != nil {
		return err
	}
	dstIOEnd()
	return nil
}

// dstIODispatch is the registered action itself.
func dstIODispatch(op uint32, n int) error {
	if dstIOAction == nil {
		return nil
	}
	dstFaultInit()
	return dstIOAction(op, n, dstFaultNow())
}

// ---- the gate ----

//go:nosplit
func dstFaultMaskAt(t int64) uint32 {
	var m uint32
	for i := uint32(0); i < dstFaultNWins; i++ {
		start, end := dstFaultWindowAt(&dstFaultWins[i])
		if t >= start && (end == 0 || t < end) {
			m |= 1 << i
		}
	}
	return m
}

// dstFaultPick returns the index of the last-declared window of kind that is
// active and whose target admits nodeHash, or -1. globalOnly admits only
// untargeted windows: the shared bubble's advance is never one node's clock.
//
//go:nosplit
func dstFaultPick(kind, mask uint32, nodeHash uint64, globalOnly bool) int32 {
	for i := dstFaultNWins; i > 0; i-- {
		idx := int32(i - 1)
		w := &dstFaultWins[idx]
		if mask&(1<<idx) == 0 || w.kind != kind {
			continue
		}
		if globalOnly {
			if w.nodeHash != 0 {
				continue
			}
		} else if w.nodeHash != 0 && w.nodeHash != nodeHash {
			continue
		}
		return idx
	}
	return -1
}

// dstFaultReach marks one window reached, once. A targeted window reaches when
// its own node uses it, not when the shared clock passes its start.
//
//go:nosplit
func dstFaultReach(idx int32) {
	if idx < 0 || idx >= int32(dstFaultNWins) {
		return
	}
	bit := uint32(1) << uint32(idx)
	if dstFaultWinReached&bit == 0 {
		dstFaultWinReached |= bit
		dstFaultReached++
	}
}

// dstFaultFire records that one window changed a decision or a reading.
//
//go:nosplit
func dstFaultFire(idx int32) {
	if idx < 0 || idx >= int32(dstFaultNWins) {
		return
	}
	dstFaultWinFired[idx]++
	dstFaultFired++
}

//go:nosplit
func dstFaultRecordOne(kind uint32, at int64, actor, ordinal uint64, idx int32, reach bool) {
	n := dstFaultRecN
	if n < dstFaultRecCap {
		dstFaultRecKind[n] = kind
		dstFaultRecAt[n] = at
		dstFaultRecActor[n] = actor
		dstFaultRecOrd[n] = ordinal
	}
	dstFaultRecN = n + 1
	if reach {
		dstFaultReach(idx)
	}
}

// dstFaultRecord notes newly active windows. An untargeted window reaches as
// soon as the shared clock enters it; a targeted one waits for its node's own
// hook, so "reached" means the target observed it.
//
//go:nosplit
func dstFaultRecord(newMask uint32, at int64) {
	for i := uint32(0); i < dstFaultNWins; i++ {
		if newMask&(1<<i) == 0 {
			continue
		}
		dstFaultRecordOne(dstFaultWins[i].kind, at, 0, 0, int32(i), dstFaultWins[i].nodeHash == 0)
	}
}

// ---- hooks ----

// dstFaultAdvance is the clock-advance hook, called as `bubble.now = dstFaultAdvance(bubble.now, next)`.
func dstFaultAdvance(now, next int64) int64 {
	dstFaultInit()
	if dstFaultNWins == 0 || next <= now {
		return next
	}
	mask := dstFaultMaskAt(next)
	newly := mask &^ dstFaultMask
	if mask != dstFaultMask {
		dstFaultRecord(newly, next)
		dstFaultMask = mask
	}
	out := next
	if idx := dstFaultPick(dstFaultKindClock, mask, 0, true); idx >= 0 {
		dstFaultFire(idx)
		out = now + (next-now)*int64(dstFaultWins[idx].scale)/1000
	}
	if idx := dstFaultPick(dstFaultKindClockSkew, newly, 0, true); idx >= 0 {
		if off := int64(dstFaultWins[idx].scale); off > 0 && off <= dstFaultMaxJumpMs {
			dstFaultFire(idx)
			out += off * dstFaultMs
		}
	}
	return out
}

// dstFaultDeadline scales a sleep or timer deadline while a deadline window is
// active, called as `when := now + dstFaultDeadline(ns)`. A node's own drift
// also stretches its timers: the same reading that says a second passed on that
// node is the one its timer was armed against.
func dstFaultDeadline(ns int64) int64 {
	dstFaultInit()
	if dstFaultNWins == 0 || ns <= 0 {
		return ns
	}
	now := dstFaultNow()
	node := dstFaultNodeHash()
	deadline := uint64(1000)
	if idx := dstFaultPick(dstFaultKindDeadline, dstFaultMaskAt(now), node, false); idx >= 0 {
		deadline = dstFaultWins[idx].scale
		if deadline == 0 {
			deadline = 1000
		}
		dstFaultFire(idx)
	}
	scale := deadline
	if rate := dstFaultNodeRate(now, node); rate != 1000 {
		if scale > (1<<62)/1000 {
			return ns
		}
		scale = scale * 1000 / rate
		if scale == 0 {
			scale = 1
		}
	}
	if scale == 1000 {
		return ns
	}
	if ns > (1<<62)/int64(scale) {
		return ns
	}
	scaled := ns * int64(scale) / 1000
	if scaled < 1 {
		scaled = 1
	}
	return scaled
}

// dstFaultNodeRate is a node's drift rate at now, in permille: 1000 when no
// drift window of that node is open. Applying it marks the window reached and
// fired, because a stretched timer is the drift acting.
func dstFaultNodeRate(now int64, node uint64) uint64 {
	if node == 0 {
		return 1000
	}
	rate := uint64(1000)
	for i := uint32(0); i < dstFaultNWins; i++ {
		w := &dstFaultWins[i]
		if w.kind != dstFaultKindClock || w.nodeHash != node {
			continue
		}
		start, end := dstFaultWindowAt(w)
		if now < start || (end != 0 && now >= end) {
			continue
		}
		rate = w.scale
		if rate == 0 {
			rate = 1000
		}
		dstFaultReach(int32(i))
		dstFaultFire(int32(i))
	}
	return rate
}

// dstFaultTimerWhen adapts a timer's absolute deadline and period to the
// arming node's drift. The rate in force when the timer is armed is the one
// applied to its whole interval; a window that opens later does not re-scale a
// timer already in flight. Outside a bubble the values are unchanged, so an
// ordinary host timer is stock.
func dstFaultTimerWhen(when, period int64) (int64, int64) {
	dstFaultInit()
	if dstFaultNWins == 0 {
		return when, period
	}
	g := getg()
	if g == nil || g.bubble == nil {
		return when, period
	}
	now := g.bubble.now
	rate := dstFaultNodeRate(now, dstFaultNodeHash())
	if rate == 1000 {
		return when, period
	}
	if when > now {
		when = now + dstFaultScaleDuration(when-now, rate)
	}
	if period > 0 {
		period = dstFaultScaleDuration(period, rate)
	}
	return when, period
}

//go:nosplit
func dstFaultScaleDuration(ns int64, rate uint64) int64 {
	if ns <= 0 || rate == 1000 {
		return ns
	}
	if ns > (1<<62)/1000 {
		return 1 << 62
	}
	// rate is a node's clock rate: a fast clock reaches a declared deadline
	// sooner in shared time, so the shared duration is divided by it.
	out := ns * 1000 / int64(rate)
	if out < 1 {
		out = 1
	}
	return out
}

// dstFaultClockExtra is the extra wall time a drift of scale permille adds over
// delta nanoseconds, saturating rather than wrapping. A scale below 1000 is
// negative: a slow node's reading falls behind the bubble's.
func dstFaultClockExtra(delta int64, scale uint64) int64 {
	perm := int64(scale) - 1000
	if perm == 0 || delta <= 0 {
		return 0
	}
	q, r := delta/1000, delta%1000
	if perm > 0 {
		if q > (1<<62)/perm {
			return 1 << 62
		}
		return q*perm + r*perm/1000
	}
	p := -perm
	if q > (1<<62)/p {
		return -(1 << 62)
	}
	return -(q*p + r*p/1000)
}

// dstFaultNodeClock is the calling node's view of the shared clock: wall
// includes its steps and its drift, monotonic includes only the drift. ok is
// false when the node declares no clock, which keeps every untargeted run on
// the exact stock synctest reading (including no monotonic value inside a
// bubble). The shared bubble time remains the one source of truth: every
// reading here is a pure function of it.
func dstFaultNodeClock(now int64) (wall, mono int64, ok bool) {
	dstFaultInit()
	if dstFaultNWins == 0 {
		return 0, 0, false
	}
	node := dstFaultNodeHash()
	if node == 0 {
		return 0, 0, false
	}
	has := false
	for i := uint32(0); i < dstFaultNWins; i++ {
		w := &dstFaultWins[i]
		if (w.kind == dstFaultKindClock || w.kind == dstFaultKindClockSkew) && w.nodeHash == node {
			has = true
			break
		}
	}
	if !has {
		return 0, 0, false
	}
	var extra, steps int64
	for i := uint32(0); i < dstFaultNWins; i++ {
		w := &dstFaultWins[i]
		if w.nodeHash != node {
			continue
		}
		start, end := dstFaultWindowAt(w)
		switch w.kind {
		case dstFaultKindClock:
			if now <= start {
				continue
			}
			stop := now
			if end != 0 && end < stop {
				stop = end
			}
			extra += dstFaultClockExtra(stop-start, w.scale)
			if end == 0 || now < end {
				dstFaultReach(int32(i))
				dstFaultFire(int32(i))
			}
		case dstFaultKindClockSkew:
			if now < start {
				continue
			}
			if off := int64(w.scale); off > 0 && off <= dstFaultMaxJumpMs {
				steps += off * dstFaultMs
				dstFaultReach(int32(i))
				dstFaultFire(int32(i))
			}
		}
	}
	return now + extra + steps, now + extra, true
}

// ---- selective mode ----

//go:nosplit
func dstFaultSelect(kind uint32, actor uint64) bool {
	dstFaultInit()
	if dstFaultNWins == 0 {
		return false
	}
	now := dstFaultNow()
	idx := dstFaultPick(kind, dstFaultMaskAt(now), dstFaultNodeHash(), false)
	if idx < 0 {
		return false
	}
	if dstFaultActor != 0 && actor != dstFaultActor {
		return false
	}
	ord := dstFaultOrd[kind]
	dstFaultOrd[kind] = ord + 1
	if !dstFaultBit(&dstFaultWins[idx], actor, ord) {
		return false
	}
	dstFaultFire(idx)
	dstFaultRecordOne(kind, now, actor, ord, idx, true)
	return true
}

//go:nosplit
func dstFaultDropTimer() bool {
	return dstFaultSelect(dstFaultKindTimerDrop, 0)
}

//go:linkname dstFaultCollapseSeed
//go:nosplit
func dstFaultCollapseSeed() bool {
	return dstFaultSelect(dstFaultKindSeedCollapse, 0)
}

//go:linkname dstFaultClock
func dstFaultClock() int64 { return dstFaultNow() }

//go:linkname dstFaultStats
func dstFaultStats() (armed, reached, fired uint64) {
	return dstFaultArmed, dstFaultReached, dstFaultFired
}

//go:linkname dstFaultCfg
func dstFaultCfg() (nwins uint32, clockPermille, deadlinePermille, lostWakePermille, strandPermille, skewOffsetMs uint64) {
	for i := uint32(0); i < dstFaultNWins; i++ {
		if dstFaultWins[i].nodeHash != 0 {
			continue // a targeted window is not the shared transform this reports
		}
		switch dstFaultWins[i].kind {
		case dstFaultKindClock:
			clockPermille = dstFaultWins[i].scale
		case dstFaultKindDeadline:
			deadlinePermille = dstFaultWins[i].scale
		case dstFaultKindLostWake:
			lostWakePermille = dstFaultWins[i].scale
		case dstFaultKindStrand:
			strandPermille = dstFaultWins[i].scale
		case dstFaultKindClockSkew:
			// The offset, not a permille: named for what it is, because the gate asserts it.
			skewOffsetMs = dstFaultWins[i].scale
		}
	}
	return dstFaultNWins, clockPermille, deadlinePermille, lostWakePermille, strandPermille, skewOffsetMs
}

// dstFaultWindowStats is one installed window's engagement. Reached is 0 or 1;
// the linkname carries a uint32 rather than a bool so the layout cannot differ.
//
//go:linkname dstFaultWindowStats
func dstFaultWindowStats(i uint32) (reached uint32, fired uint64) {
	if i >= dstFaultNWins {
		return 0, 0
	}
	return (dstFaultWinReached >> i) & 1, dstFaultWinFired[i]
}

//go:linkname dstFaultAt
func dstFaultAt(i uint64) (kind uint32, at int64, actor, ordinal uint64) {
	if i >= dstFaultRecCap {
		return 0, 0, 0, 0
	}
	return dstFaultRecKind[i], dstFaultRecAt[i], dstFaultRecActor[i], dstFaultRecOrd[i]
}

//go:linkname dstFaultRecCount
func dstFaultRecCount() uint64 { return dstFaultRecN }

//go:linkname dstFaultRecCapN
func dstFaultRecCapN() uint64 { return dstFaultRecCap }

//go:linkname dstFaultBaseN
func dstFaultBaseN() int64 { return dstFaultBase }

//go:linkname dstFaultReset
func dstFaultReset() {
	dstFaultMask = 0
	dstFaultArmed = uint64(dstFaultNWins)
	dstFaultReached, dstFaultFired, dstFaultRecN = 0, 0, 0
	dstFaultWinReached = 0
	for i := range dstFaultOrd {
		dstFaultOrd[i] = 0
	}
	for i := range dstFaultWinFired {
		dstFaultWinFired[i] = 0
	}
}

var dstTrapHits uint64

//go:linkname dstTrapRead
func dstTrapRead() uint64 { return dstTrapHits }

func dstTrapOp(trap uintptr) uint32 {
	switch int(trap) {
	case 74: // SYS_FSYNC
		return 5
	case 75: // SYS_FDATASYNC
		return 5
	case 0: // SYS_READ
		return 1
	case 1: // SYS_WRITE
		return 3
	case 17, 18: // SYS_PREAD64, SYS_PWRITE64
		return 2
	}
	return 0
}

// dstTrapBypassOp names the file traps the charge does NOT model: the vectored and copy variants, and
// the truncate/msync family. A store using one of these is unmodelled, which the record must say.
func dstTrapBypassOp(trap uintptr) bool {
	switch int(trap) {
	case 19, 20: // SYS_READV, SYS_WRITEV
		return true
	case 295, 296: // SYS_PREADV, SYS_PWRITEV
		return true
	case 40, 326: // SYS_SENDFILE, SYS_COPY_FILE_RANGE
		return true
	case 77, 285, 26, 27: // SYS_FTRUNCATE, SYS_FALLOCATE, SYS_MSYNC, SYS_MADVISE
		return true
	}
	return false
}

//go:linkname dstTrapHook
func dstTrapHook(trap uintptr, a1 uintptr) int32 {
	op := dstTrapOp(trap)
	if op == 0 {
		// A file call the model has no kind for (vectored/copy/truncate): counted, never priced.
		if dstFileCost != nil && dstTrapBypassOp(trap) {
			dstFileCost(0, uint32(a1), 0, 0, true)
		}
		return 0
	}
	if dstIOHeld() {
		return 0 // a wrapper layer above us already owns this operation
	}
	dstTrapHits++
	if op == 5 && dstFileCost != nil { // dstIOOpFsync
		dstFileCost(op, uint32(a1), 0, 0, true)
	}
	return 0
}
