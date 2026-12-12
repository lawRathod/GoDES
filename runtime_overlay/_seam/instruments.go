package runtime

import "unsafe" // for go:linkname and for unsafe.Pointer (lock table keys)

// ---- site reach ----  Which (actor, site) pairs a run actually reaches.

const dstReachCap = 65536

type dstReachEntry struct {
	actor uint64
	site  uint32
	count uint32
}

var (
	dstReachOn    uint32 = 1
	dstReachUsed  uint32
	dstReachOver  uint64
	dstReachTable [dstReachCap]dstReachEntry
)

//go:linkname dstReachEnable
func dstReachEnable(on uint32) { dstReachOn = on }

//go:linkname dstReachReset
func dstReachReset() {
	for i := range dstReachTable {
		dstReachTable[i] = dstReachEntry{}
	}
	dstReachUsed, dstReachOver = 0, 0
}

//go:linkname dstReachCapN
func dstReachCapN() uint32 { return dstReachCap }

//go:linkname dstReachOverflow
func dstReachOverflow() uint64 { return dstReachOver }

//go:linkname dstReachAt
func dstReachAt(i uint32) (uint64, uint32, uint32) {
	if i >= dstReachCap {
		return 0, 0, 0
	}
	e := dstReachTable[i]
	return e.actor, e.site, e.count
}

//go:nosplit
func dstReachCount(actor uint64, site uint32) {
	if dstReachOn == 0 {
		return
	}
	i := uint32(dstMix(actor^(uint64(site)+1)*0x9E3779B97F4A7C15)) % dstReachCap
	for p := uint32(0); p < 64; p++ {
		e := &dstReachTable[(i+p)%dstReachCap]
		if e.count == 0 {
			e.actor, e.site, e.count = actor, site, 1
			dstReachUsed++
			return
		}
		if e.actor == actor && e.site == site {
			e.count++
			return
		}
	}
	dstReachOver++
}

const dstIdentCap = 8192

type dstIdentEntry struct {
	actor   uint64
	parent  uint64
	spawnPC uintptr
	blockPC uintptr
	// busy is this goroutine's CPU ledger row in picoseconds (cpu.go).
	busy uint64
	live uint32
	_    uint32
}

var (
	dstIdentOn    uint32 = 1
	dstIdentLive  uint64
	dstIdentOver  uint64
	dstIdentTable [dstIdentCap]dstIdentEntry
)

//go:linkname dstIdentEnable
func dstIdentEnable(on uint32) { dstIdentOn = on }

//go:linkname dstIdentReset
func dstIdentReset() {
	for i := range dstIdentTable {
		dstIdentTable[i] = dstIdentEntry{}
	}
	dstIdentLive, dstIdentOver = 0, 0
	dstWedgeReset()
}

//go:linkname dstIdentCapN
func dstIdentCapN() uint32 { return dstIdentCap }

//go:linkname dstIdentLiveN
func dstIdentLiveN() uint64 { return dstIdentLive }

//go:linkname dstIdentOverflow
func dstIdentOverflow() uint64 { return dstIdentOver }

//go:linkname dstIdentAt
func dstIdentAt(i uint32) (uint64, uint64, uintptr, uintptr, uint32) {
	if i >= dstIdentCap {
		return 0, 0, 0, 0, 0
	}
	e := dstIdentTable[i]
	return e.actor, e.parent, e.spawnPC, e.blockPC, e.live
}

//go:nosplit
func dstIdentAdd(gp *g, parent uint64) {
	if dstIdentOn == 0 || gp.dstSeed == 0 {
		return
	}
	i := uint32(dstMix(gp.dstSeed)) % dstIdentCap
	for p := uint32(0); p < 64; p++ {
		slot := (i + p) % dstIdentCap
		if dstIdentTable[slot].live == 0 {
			dstIdentTable[slot] = dstIdentEntry{
				actor: gp.dstSeed, parent: parent, spawnPC: gp.gopc, live: 1,
			}
			gp.dstSlot = slot + 1 // 1-based: 0 means "not registered"
			dstIdentLive++
			dstWedgeSpawn(gp)
			return
		}
	}
	dstIdentOver++
}

//go:nosplit
func dstIdentDel(gp *g) {
	if gp.dstSlot == 0 {
		return
	}
	dstWedgeDeath(gp)
	if slot := gp.dstSlot - 1; slot < dstIdentCap && dstIdentTable[slot].live != 0 {
		dstIdentTable[slot] = dstIdentEntry{}
		dstIdentLive--
	}
	gp.dstSlot = 0
}

//go:nosplit
func dstIdentBlock(gp *g, pc uintptr) {
	if gp.dstSlot == 0 {
		return
	}
	if slot := gp.dstSlot - 1; slot < dstIdentCap {
		dstIdentTable[slot].blockPC = pc
		dstWedgeBlock(gp, pc)
	}
}

// dstVgetrandomBlocks counts the times runtime.vgetrandom refused the vDSO
// path inside a bubble. The refusal has no host-visible effect when the host's
// VDSO lacks __vdso_getrandom in the first place (some sandboxes do), so the
// contract needs this count to prove the hook is installed at all.
var dstVgetrandomBlocks uint64

//go:linkname dstVgetrandomBlock
//go:nosplit
func dstVgetrandomBlock() { dstVgetrandomBlocks++ }

//go:linkname dstVgetrandomBlocksN
func dstVgetrandomBlocksN() uint64 { return dstVgetrandomBlocks }

// dstNodeGet is the calling goroutine's simulated node index. 0 means
// unlabelled: the harness, or a goroutine that was never inside a node.
//
//go:linkname dstNodeGet
//go:nosplit
func dstNodeGet() uint32 {
	if g := getg(); g != nil {
		return g.dstNode
	}
	return 0
}

// dstNodeSet makes index the calling goroutine's node and returns the previous
// one. newproc1 copies it to every child, so a node scope covers the whole
// spawn tree it starts. Under the priority policy the goroutine also takes the
// new node's class, so a goroutine runs at the class of the node it is in.
//
//go:linkname dstNodeSet
//go:nosplit
func dstNodeSet(index uint32) uint32 {
	g := getg()
	if g == nil {
		return 0
	}
	prev := g.dstNode
	g.dstNode = index
	// A goroutine entering a node is not inside a transport wait: the mark
	// belongs to the park it was set before, which is over.
	g.dstWaitMark = 0
	if dstSchedPolicy == dstSchedPriority {
		g.dstPrio = uint64(dstNodeClass(index))
	}
	return prev
}

const dstEscCap = 256

type dstEscEntry struct {
	pc    uintptr
	count uint32
	_     uint32
}

var (
	dstEscOn    uint32 = 1
	dstEscTotal uint64
	dstEscOver  uint64
	dstEscTable [dstEscCap]dstEscEntry
)

//go:linkname dstEscEnable
func dstEscEnable(on uint32) { dstEscOn = on }

//go:linkname dstEscReset
func dstEscReset() {
	for i := range dstEscTable {
		dstEscTable[i] = dstEscEntry{}
	}
	dstEscTotal, dstEscOver = 0, 0
}

//go:linkname dstEscCapN
func dstEscCapN() uint32 { return dstEscCap }

//go:linkname dstEscTotalN
func dstEscTotalN() uint64 { return dstEscTotal }

//go:linkname dstEscOverflow
func dstEscOverflow() uint64 { return dstEscOver }

//go:linkname dstEscAt
func dstEscAt(i uint32) (uintptr, uint32) {
	if i >= dstEscCap {
		return 0, 0
	}
	e := dstEscTable[i]
	return e.pc, e.count
}

//go:nosplit
func dstEscInBubble(g *g) bool {
	if g == nil {
		return false
	}
	if g.bubble != nil {
		return true
	}
	// Runtime work on the system stack acts on behalf of the goroutine the M
	// is running, same as the nanotime fallback.
	if g.m != nil && g.m.curg != nil && g.m.curg.bubble != nil {
		return true
	}
	return false
}

// dstInBubbleProbe is the syscall layer's bubble test. It is the same rule as
// dstEscInBubble, exposed through a push linkname so package syscall can ask
// without importing the runtime's internals.
//
//go:linkname dstInBubbleProbe
//go:nosplit
func dstInBubbleProbe() bool { return dstEscInBubble(getg()) }

// dstBubbleNanos is the bubble's wall clock in nanoseconds since the Unix
// epoch. A bubble starts at synctestBaseTime and only its timers advance it,
// so every caller in a bubble sees the same time as time.Now and nanotime.
//
//go:linkname dstBubbleNanos
//go:nosplit
func dstBubbleNanos() (int64, bool) {
	g := getg()
	if g != nil {
		if b := g.bubble; b != nil {
			return b.now, true
		}
		if g.m != nil && g.m.curg != nil && g.m.curg.bubble != nil {
			return g.m.curg.bubble.now, true
		}
	}
	return 0, false
}

//go:nosplit
func dstEscSyscall(pc uintptr) {
	if dstEscOn == 0 || !dstEscInBubble(getg()) {
		return
	}
	dstEscTotal++
	i := uint32(dstMix(uint64(pc))) % dstEscCap
	for p := uint32(0); p < 16; p++ {
		e := &dstEscTable[(i+p)%dstEscCap]
		if e.count == 0 {
			e.pc, e.count = pc, 1
			return
		}
		if e.pc == pc {
			e.count++
			return
		}
	}
	dstEscOver++
}

const (
	dstLockTry     uint32 = 1
	dstLockContend uint32 = 2
	dstLockBlock   uint32 = 3
)

const dstLockCap = 1024

type dstLockEntry struct {
	addr  uintptr
	try   uint32
	cont  uint32
	block uint32
}

var (
	dstLockOn     uint32    = 1
	dstLockCounts [4]uint64 // indexed by kind; [0] unused
	dstLockOver   uint64
	dstLockTable  [dstLockCap]dstLockEntry
)

//go:linkname dstLockEnable
func dstLockEnable(on uint32) { dstLockOn = on }

//go:linkname dstLockReset
func dstLockReset() {
	for i := range dstLockTable {
		dstLockTable[i] = dstLockEntry{}
	}
	dstLockCounts = [4]uint64{}
	dstLockOver = 0
}

//go:linkname dstLockCapN
func dstLockCapN() uint32 { return dstLockCap }

//go:linkname dstLockOverflow
func dstLockOverflow() uint64 { return dstLockOver }

//go:linkname dstLockTotalN
func dstLockTotalN(kind uint32) uint64 {
	if kind >= 4 {
		return 0
	}
	return dstLockCounts[kind]
}

//go:linkname dstLockAt
func dstLockAt(i uint32) (uintptr, uint32, uint32, uint32) {
	if i >= dstLockCap {
		return 0, 0, 0, 0
	}
	e := dstLockTable[i]
	return e.addr, e.try, e.cont, e.block
}

//go:linkname dstLockWait
//go:nosplit
func dstLockWait(addr unsafe.Pointer, kind uint32) {
	if dstLockOn == 0 || kind == 0 || kind >= 4 {
		return
	}
	dstLockCounts[kind]++
	a := uintptr(addr)
	i := uint32(dstMix(uint64(a))) % dstLockCap
	for p := uint32(0); p < 16; p++ {
		e := &dstLockTable[(i+p)%dstLockCap]
		if e.addr == 0 {
			e.addr = a
		}
		if e.addr == a {
			switch kind {
			case dstLockTry:
				e.try++
			case dstLockContend:
				e.cont++
			case dstLockBlock:
				e.block++
			}
			return
		}
	}
	dstLockOver++
}

// dstSeedFromEnv parses DSTSEED; malformed input throws rather than silently
// disabling the seam.
func dstSeedFromEnv(s string) {
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			throw("runtime: DSTSEED must be a decimal integer")
		}
		v = v*10 + uint64(c-'0')
	}
	dstSetSeed(v)
}

// dstHeapBaseFromEnv parses the test-only DST_HEAPBASE knob. It perturbs the
// heap base inside one seed; it is not part of the seed and must not be used
// to name a world.
func dstHeapBaseFromEnv(s string) {
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			throw("runtime: DST_HEAPBASE must be a decimal integer")
		}
		v = v*10 + uint64(c-'0')
	}
	dstHeapBaseOverride = v
}
