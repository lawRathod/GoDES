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
}

// dstFaultSlot is the layout the GoDES side fills and hands over.
type dstFaultSlot struct {
	kind     uint64 // dstFaultKind* -- the index contract below
	startMs  uint64
	endMs    uint64
	scale    uint64
	nameHash uint64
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
)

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
	for i := range dstFaultOrd {
		dstFaultOrd[i] = 0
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

//go:nosplit
func dstFaultPick(kind uint32, mask uint32) *dstFaultWindow {
	for i := dstFaultNWins; i > 0; i-- {
		if mask&(1<<(i-1)) != 0 && dstFaultWins[i-1].kind == kind {
			return &dstFaultWins[i-1]
		}
	}
	return nil
}

//go:nosplit
func dstFaultRecordOne(kind uint32, at int64, actor, ordinal uint64, activation bool) {
	n := dstFaultRecN
	if n < dstFaultRecCap {
		dstFaultRecKind[n] = kind
		dstFaultRecAt[n] = at
		dstFaultRecActor[n] = actor
		dstFaultRecOrd[n] = ordinal
	}
	dstFaultRecN = n + 1
	if activation {
		dstFaultReached++
	}
}

//go:nosplit
func dstFaultRecord(newMask uint32, at int64) {
	for i := uint32(0); i < dstFaultNWins; i++ {
		if newMask&(1<<i) == 0 {
			continue
		}
		dstFaultRecordOne(dstFaultWins[i].kind, at, 0, 0, true)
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
	if w := dstFaultPick(dstFaultKindClock, mask); w != nil {
		dstFaultFired++
		out = now + (next-now)*int64(w.scale)/1000
	}
	if j := dstFaultPick(dstFaultKindClockSkew, newly); j != nil {
		if off := int64(j.scale); off > 0 && off <= dstFaultMaxJumpMs {
			dstFaultFired++
			out += off * dstFaultMs
		}
	}
	return out
}

// dstFaultDeadline scales a sleep or timer deadline while a deadline window is active, called as `when := now + dstFaultDeadline(ns)`.
func dstFaultDeadline(ns int64) int64 {
	dstFaultInit()
	if dstFaultNWins == 0 || ns <= 0 {
		return ns
	}
	w := dstFaultPick(dstFaultKindDeadline, dstFaultMaskAt(dstFaultNow()))
	if w == nil {
		return ns
	}
	if ns > (1<<62)/int64(w.scale) {
		return ns
	}
	dstFaultFired++
	scaled := ns * int64(w.scale) / 1000
	if scaled < 1 {
		scaled = 1
	}
	return scaled
}

// ---- selective mode ----

//go:nosplit
func dstFaultSelect(kind uint32, actor uint64) bool {
	dstFaultInit()
	if dstFaultNWins == 0 {
		return false
	}
	now := dstFaultNow()
	w := dstFaultPick(kind, dstFaultMaskAt(now))
	if w == nil {
		return false
	}
	if dstFaultActor != 0 && actor != dstFaultActor {
		return false
	}
	ord := dstFaultOrd[kind]
	dstFaultOrd[kind] = ord + 1
	if !dstFaultBit(w, actor, ord) {
		return false
	}
	dstFaultFired++
	dstFaultRecordOne(kind, now, actor, ord, false)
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
	for i := range dstFaultOrd {
		dstFaultOrd[i] = 0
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
