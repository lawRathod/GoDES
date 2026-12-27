package runtime

import (
	"internal/abi"
	"internal/runtime/atomic"
	"internal/runtime/maps"
	"unsafe"
)

const (
	dstSiteRunq uint32 = iota + 1
	dstSiteShuffle
	dstSiteSelect
	dstSiteMap
	dstSiteTimer
	dstSiteRand
	dstSiteCheap
	dstSiteCrypto
	dstSiteMapHash
	dstSitePrio
	dstSiteHeap
	// dstSitePrioInit is pct's initial-priority draw (one per goroutine).
	dstSitePrioInit
	// dstSitePrioCP is pct's global change-point stream (one draw per point).
	dstSitePrioCP
)

var dstSeedState uint64

// ---- scheduler policy ----
//
// DSTSCHED selects how runqput treats a goroutine that becomes ready:
//
//	fifo      no runnext slot, so the pick order is the ready order (default)
//	seeded    the old coin flip: a runnext slot half the time, from the seeded stream
//	lifo      runnext always, so the newest-ready goroutine runs next
//	priority  no runnext slot; runqget runs the highest class first, where a
//	          goroutine's class is its node's entry in dstNodePrio
//	randprio:K  no runnext slot; a goroutine's class is drawn at spawn over K
//	          levels, and it may be promoted or demoted once (dstPrioReady)
//	pct:d     real PCT: every goroutine gets a distinct random initial priority
//	          above d, and at each of the d-1 change points drawn in [1,k] the
//	          running goroutine is demoted below every initial priority. The
//	          step budget k arrives separately in DSTPCTSTEPS.
//
// The old DSTSCHED_FIFO switch is gone. An unknown value throws: a policy name
// a run cannot honour must not silently run as fifo. So does pct without a
// step budget, or a parameter outside its range.
const (
	dstSchedFIFO uint32 = iota
	dstSchedSeeded
	dstSchedLIFO
	dstSchedPriority
	dstSchedRandPrio
	dstSchedPCT
)

// dstRandPrioMaxK bounds randprio's K: its classes are 1..K, a demotion is 0
// and a promotion is K+1.
const dstRandPrioMaxK = 254

// dstPCTMaxDepth bounds pct's d so the d-1 change points fit the fixed table
// and every demoted level stays below the initial priorities.
const dstPCTMaxDepth = 1024

// dstPCTMaxSteps bounds pct's k to a positive uint32 the CLI can carry.
const dstPCTMaxSteps = 1<<31 - 1

var (
	dstSchedPolicy uint32
	dstSchedForced uint32
	// dstSchedK is randprio's level count; 0 under every other policy.
	dstSchedK uint32
	// dstSchedDepth is pct's d; dstSchedSteps is its k.
	dstSchedDepth uint32
	dstSchedSteps uint32
	// dstPrioTieMode forces equal initial pct priorities so a contract can
	// prove the spawn-ordinal tie-break. It is a test-only knob (DST_PCT_TIE).
	dstPrioTieMode uint32
)

// dstSchedFromEnv reads DSTSCHED (and pct's DSTPCTSTEPS). Unset is fifo, the
// same default the runner uses when a bench declares no policy.
func dstSchedFromEnv() {
	s := gogetenv("DSTSCHED")
	switch s {
	case "", "fifo":
		dstSchedPolicy = dstSchedFIFO
	case "seeded":
		dstSchedPolicy = dstSchedSeeded
	case "lifo":
		dstSchedPolicy = dstSchedLIFO
	case "priority":
		dstSchedPolicy = dstSchedPriority
	default:
		switch {
		case len(s) >= 9 && s[:9] == "randprio:":
			k := dstSchedNumber(s, 9, dstRandPrioMaxK, "DSTSCHED=randprio:K needs K in 1..254")
			dstSchedPolicy, dstSchedK = dstSchedRandPrio, k
		case len(s) >= 4 && s[:4] == "pct:":
			d := dstSchedNumber(s, 4, dstPCTMaxDepth, "DSTSCHED=pct:d needs d in 1..1024")
			steps := gogetenv("DSTPCTSTEPS")
			if steps == "" {
				throw("runtime: DSTSCHED=pct:d needs a step budget: set DSTPCTSTEPS (-pct-steps N)")
			}
			k := dstSchedNumber(steps, 0, dstPCTMaxSteps, "runtime: DSTPCTSTEPS needs k in 1..2147483647")
			dstSchedPolicy, dstSchedDepth, dstSchedSteps = dstSchedPCT, d, k
		case s == "pct":
			throw("runtime: DSTSCHED=pct is now pct:d (real PCT) or randprio:K (the old policy)")
		default:
			throw("runtime: DSTSCHED must be fifo, seeded, lifo, priority, randprio:K or pct:d")
		}
	}
	if v := gogetenv("DST_PCT_TIE"); v != "" {
		if v != "1" {
			throw("runtime: DST_PCT_TIE must be 1")
		}
		dstPrioTieMode = 1
	}
}

// dstSchedNumber parses the decimal tail of s from off, bounded by max.
func dstSchedNumber(s string, off int, max uint32, msg string) uint32 {
	var v uint64
	for i := off; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			throw(msg)
		}
		v = v*10 + uint64(c-'0')
		if v > uint64(max) {
			throw(msg)
		}
	}
	if v < 1 {
		throw(msg)
	}
	return uint32(v)
}

// dstForceSched makes a seeded run a simulation regardless of the environment:
// one P and no asynchronous preemption. It records whether it had to override
// anything (the runtime's own default, GOMAXPROCS, or asyncpreemptoff), so the
// record can say whether the host asked for something else.
func dstForceSched(procs *int32) {
	if !dstActive() {
		return
	}
	if *procs != 1 {
		dstSchedForced = 1
		*procs = 1
	}
	// The automatic GOMAXPROCS updater must not undo the forced value later.
	sched.customGOMAXPROCS = true
	if debug.asyncpreemptoff == 0 {
		debug.asyncpreemptoff = 1
		dstSchedForced = 1
	}
}

// dstSetSched selects the policy for the rest of the process. k is randprio's
// level count, d pct's bug depth and steps pct's k-step budget; each is 0 for
// every policy it does not belong to.
//
//go:linkname dstSetSched
func dstSetSched(policy, k, d, steps uint32) {
	if policy > dstSchedPCT {
		throw("runtime: invalid scheduler policy")
	}
	switch policy {
	case dstSchedFIFO, dstSchedSeeded, dstSchedLIFO, dstSchedPriority:
		if k != 0 || d != 0 || steps != 0 {
			throw("runtime: scheduler policy takes no parameter")
		}
	case dstSchedRandPrio:
		if k < 1 || k > dstRandPrioMaxK || d != 0 || steps != 0 {
			throw("runtime: invalid randprio level count")
		}
	case dstSchedPCT:
		if k != 0 || d < 1 || d > dstPCTMaxDepth || steps < 1 || steps > dstPCTMaxSteps {
			throw("runtime: invalid pct depth or step budget")
		}
	}
	dstSchedPolicy, dstSchedK, dstSchedDepth, dstSchedSteps = policy, k, d, steps
	dstPrioReset()
	if policy == dstSchedPCT && dstActive() {
		// The runner installs the policy from the test goroutine, after the
		// process has already spawned its harness. Every live goroutine needs
		// an initial priority above d, not just the ones spawned later.
		dstPrioAll()
	}
}

//go:linkname dstSchedState
func dstSchedState() (policy uint32, procs int32, asyncPreempt, forced uint32) {
	if debug.asyncpreemptoff == 0 {
		asyncPreempt = 1
	}
	return dstSchedPolicy, gomaxprocs, asyncPreempt, dstSchedForced
}

//go:linkname dstSchedLevels
func dstSchedLevels() uint32 { return dstSchedK }

//go:linkname dstSchedDepthValue
func dstSchedDepthValue() uint32 { return dstSchedDepth }

//go:linkname dstSchedStepsValue
func dstSchedStepsValue() uint32 { return dstSchedSteps }

// ---- priority classes (policies priority, randprio and pct) ----
//
// g.dstPrio is a goroutine's priority: higher runs first, and goroutines of
// one class run in ready order. Under priority it is its node's entry in
// dstNodePrio; under randprio it is drawn at spawn; under pct it is a seeded
// 64-bit key above every change-point level, with g.dstPrioOrd breaking a key
// tie so the initial order has no ties. Under every other policy nothing
// reads it.

// dstPrioNodes matches the node identity table's capacity (syscallvirt
// dstNodeCap); a node index at or beyond it is class 0.
const dstPrioNodes = 1024

// dstNodePrio is the priority policy's table: node index -> class. Index 0 is
// the unlabelled harness. The runner fills it before the bubble starts.
var dstNodePrio [dstPrioNodes]uint8

//go:linkname dstSetNodePrio
func dstSetNodePrio(node, class uint32) {
	if node >= dstPrioNodes || class > 255 {
		throw("runtime: node priority out of range")
	}
	dstNodePrio[node] = uint8(class)
}

//go:nosplit
func dstNodeClass(node uint32) uint8 {
	if node >= dstPrioNodes {
		return 0
	}
	return dstNodePrio[node]
}

// ---- real PCT state ----

var (
	// dstPrioCP is the drawn change-point table, sorted ascending.
	dstPrioCP      [dstPCTMaxDepth - 1]uint32
	dstPrioCPN     uint32
	dstPrioCPDrawn uint32
	// dstPrioStepN is the global scheduling-decision counter. A step is one
	// execute() of a goroutine: the point at which the single P starts it.
	dstPrioStepN uint64
)

// dstPrioReset clears the per-run pct state. Called from dstSetSeed and
// dstSetSched, before any decision of the run.
func dstPrioReset() {
	dstPrioCPN = 0
	dstPrioCPDrawn = 0
	dstPrioStepN = 0
}

// dstPrioSpawn gives a new goroutine its priority. Under randprio the level is
// the draw at (child seed, dstSitePrio, 0); later readies draw at ordinals 1,
// 2, ... The draw is the child's own, so it does not move any other stream.
// Under pct the spawn sets a fresh random key above every change-point level;
// dstPrioOrder then records the spawn ordinal that breaks a key tie.
//
//go:nosplit
func dstPrioSpawn(newg *g) {
	newg.dstPrio, newg.dstPrioN, newg.dstPrioOrd = 0, 0, 0
	switch dstSchedPolicy {
	case dstSchedPriority:
		newg.dstPrio = uint64(dstNodeClass(newg.dstNode))
	case dstSchedRandPrio:
		if newg.dstSeed == 0 || !dstActive() {
			// An unstamped goroutine has no stream: lowest drawn level, no move.
			newg.dstPrio, newg.dstPrioN = 1, dstPrioMoved
			return
		}
		v := dstDraw(newg.dstSeed, dstSitePrio, 0)
		newg.dstPrio = uint64(1 + (uint64(uint32(v))*uint64(dstSchedK))>>32)
		newg.dstPrioN = 1
	case dstSchedPCT:
		dstPrioInit(newg)
	}
}

// dstPrioInit gives one goroutine its pct initial priority: a fresh 64-bit
// key with the top bit set, so it is above every demoted level 1..d-1. A key
// tie is broken by dstPrioOrd.
//
//go:nosplit
func dstPrioInit(gp *g) {
	if !dstActive() {
		gp.dstPrio = 1 << 63
		return
	}
	if dstPrioTieMode != 0 {
		gp.dstPrio = 1 << 63
		return
	}
	actor := gp.dstSeed
	if actor == 0 {
		actor = dstMix(0x5bf0363581a1f0b5 ^ uint64(gp.goid))
	}
	gp.dstPrio = dstDraw(actor, dstSitePrioInit, 0) | (uint64(1) << 63)
}

// dstPrioOrder records gp's spawn ordinal, its goid. A goid is assigned in
// creation order and is a function of the process's program, not of an earlier
// arm's history, so the tie-break is stable across arms and replay. Omitted as
// its own recipe, every ordinal is 0 and a forced priority tie falls back to
// ready order.
//
//go:nosplit
func dstPrioOrder(gp *g) {
	if dstSchedPolicy != dstSchedPCT || !dstActive() {
		return
	}
	gp.dstPrioOrd = gp.goid
}

// dstPrioAll gives every live goroutine an initial pct priority and ordinal.
// The runner installs the policy after process startup, so the harness
// goroutines predate it. allgs order is creation order, which is deterministic.
func dstPrioAll() {
	n := atomic.Loaduintptr(&allglen)
	for i := uintptr(0); i < n; i++ {
		gp := allgs[i]
		dstPrioInit(gp)
		dstPrioOrder(gp)
	}
}

// dstPrioMoved marks a randprio goroutine that has used its one promotion or
// demotion; it makes no further draws.
const dstPrioMoved = ^uint32(0)

// dstPrioReady is randprio's change point: each time gp is put on the run queue
// it draws once at (gp's seed, dstSitePrio, its own ready ordinal). With
// probability 1/K it moves -- the draw's bit 32 picks promotion to K+1, above
// every drawn level, or demotion to 0, below them -- and then it never draws
// again. Every input is gp's own, so the schedule stays a pure function of the
// seed.
//
//go:nosplit
func dstPrioReady(gp *g) {
	if dstSchedPolicy != dstSchedRandPrio || gp.dstPrioN == dstPrioMoved || gp.dstSeed == 0 {
		return
	}
	v := dstDraw(gp.dstSeed, dstSitePrio, gp.dstPrioN)
	gp.dstPrioN++
	if (uint64(uint32(v))*uint64(dstSchedK))>>32 != 0 {
		return
	}
	if v&(1<<32) != 0 {
		gp.dstPrio = uint64(dstSchedK + 1)
	} else {
		gp.dstPrio = 0
	}
	gp.dstPrioN = dstPrioMoved
}

// dstPrioDrawChangePoints fills dstPrioCP on the first scheduling decision of
// a pct run. Each of the d-1 points is an independent uniform draw from
// [1,k]; duplicate points are allowed and then apply together.
func dstPrioDrawChangePoints() {
	if dstPrioCPDrawn != 0 {
		return
	}
	dstPrioCPDrawn = 1
	n := dstSchedDepth - 1
	for i := uint32(0); i < n; i++ {
		v := dstDraw(dstSeedState, dstSitePrioCP, i)
		dstPrioCP[i] = 1 + uint32((uint64(uint32(v))*uint64(dstSchedSteps))>>32)
	}
	// Insertion sort; d is bounded and this runs once.
	for i := uint32(1); i < n; i++ {
		v := dstPrioCP[i]
		j := i
		for j > 0 && dstPrioCP[j-1] > v {
			dstPrioCP[j] = dstPrioCP[j-1]
			j--
		}
		dstPrioCP[j] = v
	}
	dstPrioCPN = n
}

// dstPrioStep is one pct scheduling decision: it advances the global step
// counter and demotes the goroutine the single P is about to run when the
// counter reaches one of the drawn change points. Step 1 is the first
// execute() of the run, so k and the change points share one unit.
//
//go:nosplit
func dstPrioStep(gp *g) {
	if dstSchedPolicy != dstSchedPCT || !dstActive() {
		return
	}
	if dstSchedSteps == 0 || dstSchedDepth == 0 {
		throw("runtime: pct selected without a step budget")
	}
	dstPrioDrawChangePoints()
	dstPrioStepN++
	s := dstPrioStepN
	for i := uint32(0); i < dstPrioCPN; i++ {
		if uint64(dstPrioCP[i]) == s {
			gp.dstPrio = uint64(i + 1)
		}
	}
}

//go:linkname dstPrioStepCount
func dstPrioStepCount() uint64 { return dstPrioStepN }

// dstPrioPCTActive reports whether real PCT owns the run queue. The
// findRunnable fairness branch bypasses runqget, so PCT must skip it: its
// global-queue pick already compares the whole runnable set.
//
//go:linkname dstPrioPCTActive
//go:nosplit
func dstPrioPCTActive() bool { return dstSchedPolicy == dstSchedPCT && dstActive() }

// dstResetSched starts a fresh scheduler run inside one process: it clears
// pct's step counter and change points and restores every live goroutine's
// initial priority. The runner calls it at the start of each arm, so a second
// arm is the same world as the first and as a replay of either.
//
//go:linkname dstResetSched
func dstResetSched() {
	dstPrioReset()
	if dstSchedPolicy == dstSchedPCT && dstActive() {
		dstPrioAll()
	}
}

// dstPrioProbe reports the calling goroutine's pct priority and spawn ordinal.
// It is the host-facing probe contracts use to prove an initial priority is
// above d and that a forced tie is broken by spawn order.
//
//go:linkname dstPrioProbe
//go:nosplit
func dstPrioProbe() (prio, ord uint64) {
	g := getg()
	if g == nil {
		return 0, 0
	}
	return g.dstPrio, g.dstPrioOrd
}

//go:linkname dstPrioChangePointN
func dstPrioChangePointN() uint32 {
	if dstSchedPolicy != dstSchedPCT {
		return 0
	}
	dstPrioDrawChangePoints()
	return dstPrioCPN
}

//go:linkname dstPrioChangePointAt
func dstPrioChangePointAt(i uint32) uint32 {
	if i >= dstPrioCPN {
		throw("runtime: pct change point index out of range")
	}
	return dstPrioCP[i]
}

// dstPrioBetter reports whether a runs before b. Under pct the spawn ordinal
// breaks a key tie; under the class policies a tie keeps ready order.
//
//go:nosplit
func dstPrioBetter(a, b *g) bool {
	if a.dstPrio != b.dstPrio {
		return a.dstPrio > b.dstPrio
	}
	if dstSchedPolicy == dstSchedPCT {
		return a.dstPrioOrd < b.dstPrioOrd
	}
	return false
}

// dstGlobalPick returns the highest-priority goroutine on the global run
// queue when it beats local (nil means "no local candidate"). It removes and
// returns the global goroutine only in that case; otherwise the global queue
// is left untouched. sched.lock must not already be held.
func dstGlobalPick(local *g) *g {
	if dstSchedPolicy != dstSchedPCT || !dstActive() {
		return nil
	}
	lock(&sched.lock)
	var best, bestPrev, prev *g
	for gp := sched.runq.head.ptr(); gp != nil; gp = gp.schedlink.ptr() {
		if best == nil || dstPrioBetter(gp, best) {
			best, bestPrev = gp, prev
		}
		prev = gp
	}
	if best == nil || (local != nil && !dstPrioBetter(best, local)) {
		unlock(&sched.lock)
		return nil
	}
	if bestPrev == nil {
		sched.runq.head = best.schedlink
	} else {
		bestPrev.schedlink = best.schedlink
	}
	if sched.runq.tail.ptr() == best {
		if bestPrev == nil {
			sched.runq.tail = 0
		} else {
			sched.runq.tail.set(bestPrev)
		}
	}
	sched.runq.size--
	unlock(&sched.lock)
	best.schedlink = 0
	return best
}

// dstRunqPick takes the goroutine that PCT or a class policy selects from
// pp's local run queue (at most len(pp.runq) entries) and closes the gap, so
// the rest keep their ready order. Under real PCT it also considers the global
// queue, because a local queue overflow moves part of the runnable set there.
// It returns nil for an empty queue, or when more than one P exists: then a
// stealer may read the queue, and the shift is not safe. The caller has
// already taken runnext, which these policies leave empty.
func dstRunqPick(pp *p) *g {
	if gomaxprocs != 1 {
		return nil
	}
	h := atomic.LoadAcq(&pp.runqhead)
	t := pp.runqtail
	n := uint32(len(pp.runq))
	pct := dstSchedPolicy == dstSchedPCT
	var gp *g
	if t == h {
		if !pct {
			return nil
		}
		gp = dstGlobalPick(nil)
		if gp == nil {
			return nil
		}
		return gp
	}
	best := h
	top := pp.runq[h%n].ptr()
	for i := h + 1; i != t; i++ {
		if c := pp.runq[i%n].ptr(); dstPrioBetter(c, top) {
			best, top = i, c
		}
	}
	if pct {
		if g := dstGlobalPick(top); g != nil {
			return g
		}
	}
	gp = pp.runq[best%n].ptr()
	for i := best; i != h; i-- {
		pp.runq[i%n] = pp.runq[(i-1)%n]
	}
	if !atomic.CasRel(&pp.runqhead, h, h+1) {
		throw("runtime: run queue changed under the priority pick")
	}
	return gp
}

// Counters for goroutines that were never stamped (system goroutines).
var (
	dstGlobalRunq, dstGlobalSelect, dstGlobalMap                   uint32
	dstGlobalTimer, dstGlobalRand, dstGlobalCheap, dstGlobalCrypto uint32
)

// Stamped vs unstamped draw counts: unstamped draws are goroutines with no stream identity.
var dstStampedDraws, dstUnstampedDraws uint64

//go:linkname dstCoverage
func dstCoverage() (uint64, uint64) { return dstStampedDraws, dstUnstampedDraws }

//go:linkname dstSetSeed
func dstSetSeed(seed uint64) {
	dstSeedState = seed
	dstGlobalRunq, dstGlobalSelect, dstGlobalMap = 0, 0, 0
	dstGlobalTimer, dstGlobalRand, dstGlobalCheap, dstGlobalCrypto = 0, 0, 0, 0
	dstPrioReset()
	g := getg()
	if g == nil {
		return
	}
	g.dstSeed = seed
	g.dstRunq, g.dstSelect, g.dstMap, g.dstTimer = 0, 0, 0, 0
	g.dstRand, g.dstCheap, g.dstCrypto, g.dstChild = 0, 0, 0, 0
}

//go:linkname dstActive
//go:nosplit
func dstActive() bool { return dstSeedState != 0 }

// dstOverlayStamp is defined only when this generated overlay is in the build.
// A dstseam package imports a reference to it, so a seam build whose overlay
// map replaced nothing fails at link time instead of silently running stock.
//
//go:linkname dstOverlayStamp
func dstOverlayStamp() {}

// ---- pointer-key map identity ----
//
// A map keyed by a pointer hashes the address, and the address is not a
// function of the seed: the allocator places the same object differently in
// different processes. A range over such a map then follows the addresses, so
// two processes running the same schedule can visit its entries in a different
// order. Every pointer seen at a map hash site gets a virtual identity in
// first-use order, and its hash is a function of that identity and the map's
// seed. First use is program order on a deterministic run, so two processes
// that take the same path hash the same keys the same way.
//
// The table is fixed BSS (16 MB) and is read and written at map hash sites,
// which run at one P with async preemption off (the seam's scheduling
// assumption), so it needs no lock, like the per-goroutine decision counters.
// An identity is permanent: an entry inserted under one id must still find
// that id on every later lookup, so entries are never evicted.
//
// A full table is a failed determinism claim, not a quiet fallback: every
// hash that cannot get an identity increments dstPtrOverflow, and the runner
// turns a non-zero count into the pointer_identity_overflow check and the
// record's pointer block. The map stays correct either way.

const dstPtrTabCap = 1 << 20

var (
	dstPtrReal     [dstPtrTabCap]uintptr
	dstPtrVirt     [dstPtrTabCap]uint64
	dstPtrNext     uint64  = 1
	dstPtrLimit    uintptr = dstPtrTabCap
	dstPtrOverflow uint64
)

// dstPtrSetLimit changes the usable table size. It is a test-only knob: the
// check build forces a tiny table to prove the overflow path without hashing
// a million live pointers. The value is rounded down to a power of two.
//
//go:linkname dstPtrSetLimit
func dstPtrSetLimit(n uint32) {
	v := uintptr(1)
	for v*2 <= uintptr(n) && v*2 <= dstPtrTabCap {
		v *= 2
	}
	dstPtrLimit = v
}

//go:linkname dstPtrStats
func dstPtrStats() (limit, used, overflow uint64) {
	return uint64(dstPtrLimit), dstPtrNext - 1, dstPtrOverflow
}

//go:linkname dstPtrOverflowReset
func dstPtrOverflowReset() { dstPtrOverflow = 0 }

//go:nosplit
func dstPtrID(p uintptr) uint64 {
	if p == 0 {
		return 0
	}
	limit := dstPtrLimit
	mask := limit - 1
	i := uintptr(dstMix(uint64(p))) & mask
	for n := uintptr(0); n < limit; n++ {
		j := (i + n) & mask
		r := dstPtrReal[j]
		if r == p {
			return dstPtrVirt[j]
		}
		if r == 0 {
			dstPtrReal[j] = p
			dstPtrVirt[j] = dstPtrNext
			dstPtrNext++
			return dstPtrVirt[j]
		}
	}
	// The table is full. The map is still correct, but this key's order is no
	// longer a function of the seed; the count makes that a failed claim.
	dstPtrOverflow++
	return uint64(p)
}

// dstPtrHash returns the hash of one pointer key, or ok=false when the seam is
// off and the caller should return to the stock hash.
//
//go:linkname dstPtrHash
//go:nosplit
func dstPtrHash(p, seed uintptr) (uintptr, bool) {
	if dstSeedState == 0 {
		return 0, false
	}
	return uintptr(dstMix(dstPtrID(p)*0x9E3779B97F4A7C15 ^ uint64(seed))), true
}

// ---- struct and array keys that contain a pointer ----
//
// A struct or array key whose fields include a pointer is regular memory in
// the compiler's equality signature: it emits one memhash over the bytes, so
// the pointer word is hashed by address. The map entry points above only see a
// bare pointer key, so such a key still followed the allocator even after
// #36. dstPtrTypeHash hashes the pointer-bearing parts of a value through the
// same virtual identity, and leaves every pointer-free subtree to the type's
// own hasher, which preserves equality's rules for strings, interfaces and
// -0/+0.
//
// The type walk is memoised in a small direct-mapped table: the answer is a
// pure function of the type descriptor, and map hashing runs at one P with
// async preemption off, like dstPtrID's table.

const dstTypeCacheLen = 256

var dstTypeCache [dstTypeCacheLen]struct {
	typ *abi.Type
	has uint8
}

// dstTypeHasPtr reports whether t's representation contains a pointer that a
// map hash must treat by identity. Interfaces and strings are left to their
// own hashers: typehash (patched for this case) follows an interface's
// dynamic value, and a string is hashed by its contents.
//
//go:linkname dstTypeHasPtr
func dstTypeHasPtr(t *abi.Type) bool {
	i := (uintptr(unsafe.Pointer(t)) >> 4) & (dstTypeCacheLen - 1)
	if e := &dstTypeCache[i]; e.typ == t {
		return e.has == 1
	}
	has := dstTypeHasPtrWalk(t)
	e := &dstTypeCache[i]
	e.typ, e.has = t, 0
	if has {
		e.has = 1
	}
	return has
}

func dstTypeHasPtrWalk(t *abi.Type) bool {
	switch t.Kind() {
	case abi.Pointer, abi.UnsafePointer, abi.Chan, abi.Map, abi.Func:
		return true
	case abi.Array:
		a := (*abi.ArrayType)(unsafe.Pointer(t))
		return a.Len != 0 && dstTypeHasPtr(a.Elem)
	case abi.Struct:
		s := (*abi.StructType)(unsafe.Pointer(t))
		for i := range s.Fields {
			f := &s.Fields[i]
			if f.Name.IsBlank() {
				continue
			}
			if dstTypeHasPtr(f.Typ) {
				return true
			}
		}
	}
	return false
}

// dstPtrTypeHash hashes a map key, interface value or reflected value of type
// t through the virtual identity of every pointer it contains. ok=false means
// the seam is off or t has no pointer field, and the caller keeps the stock
// hasher. h is the running hash that stock hashers would thread through the
// type.
//
//go:linkname dstPtrTypeHash
func dstPtrTypeHash(t *abi.Type, p unsafe.Pointer, h uintptr) (uintptr, bool) {
	if dstSeedState == 0 || !dstTypeHasPtr(t) {
		return 0, false
	}
	return dstPtrTypeFields(t, p, h), true
}

func dstPtrTypeFields(t *abi.Type, p unsafe.Pointer, h uintptr) uintptr {
	if !dstTypeHasPtr(t) {
		return typehash(t, p, h)
	}
	switch t.Kind() {
	case abi.Pointer, abi.UnsafePointer, abi.Chan, abi.Map, abi.Func:
		if v, ok := dstPtrHash(uintptr(*(*unsafe.Pointer)(p)), h); ok {
			return v
		}
		return typehash(t, p, h)
	case abi.Array:
		a := (*abi.ArrayType)(unsafe.Pointer(t))
		for i := uintptr(0); i < a.Len; i++ {
			h = dstPtrTypeFields(a.Elem, add(p, i*a.Elem.Size_), h)
		}
		return h
	case abi.Struct:
		s := (*abi.StructType)(unsafe.Pointer(t))
		for i := range s.Fields {
			f := &s.Fields[i]
			if f.Name.IsBlank() {
				continue
			}
			h = dstPtrTypeFields(f.Typ, add(p, f.Offset), h)
		}
		return h
	}
	return typehash(t, p, h)
}

// ---- process map hash seed ----
//
// Go seeds the map hash key (internal/runtime/maps.hashkey and aeskeysched)
// from bootstrapRand inside maps.AlgInit. That runs in schedinit before
// goenvs, so DSTSEED is not parsed yet, and the key is process-wide: changing
// it after a map exists would orphan every entry hashed under the old key.
// Instead the seed is read from the raw argv environment before AlgInit, and
// the bootstrap draws made inside AlgInit become pure functions of
// (DSTSEED, ordinal).

var (
	dstMapHashOn  uint32
	dstMapHashOrd uint32
)

//go:nosplit
func dstMapHashBegin() {
	dstMapHashOrd = 0
	dstMapHashOn = 1
}

//go:nosplit
func dstMapHashEnd() { dstMapHashOn = 0 }

//go:nosplit
func dstMapHashDraw() (uint64, bool) {
	if dstMapHashOn == 0 || dstSeedState == 0 {
		return 0, false
	}
	o := dstMapHashOrd
	dstMapHashOrd++
	return dstDraw(dstSeedState, dstSiteMapHash, o), true
}

//go:linkname dstMapAESProbe
func dstMapAESProbe() bool { return maps.UseAeshash }

// dstHeapRand seeds the heap's base-address randomization. It is a draw of its
// own rather than the next bootstrapRand: map hash keys must keep the ordinal
// sequence they had before the heap draw existed. The heap base is part of the
// world a seed names, because a SUT may order work by pointer addresses (a
// pointer tiebreak in a tree, a struct map key that holds a pointer); a base
// drawn from host entropy makes those addresses, and that order, a function of
// the process instead of the seed.
//
//go:linkname dstHeapRand
//go:nosplit
func dstHeapRand() uint64 {
	dstHeapSeedDraws++
	if dstSeedState == 0 {
		return bootstrapRand()
	}
	h := dstDraw(dstSeedState, dstSiteHeap, 0)
	if dstHeapBaseOverride != 0 {
		h ^= dstMix(dstHeapBaseOverride)
	}
	return h
}

// dstHeapSeedDraws is test-facing: the heap seed is drawn exactly once, in
// mallocinit, so a contract can tell whether the recipe ran at all without
// depending on two host-random bases happening to differ.
var dstHeapSeedDraws uint64

// dstHeapBaseOverride is a test-only knob (DST_HEAPBASE). It perturbs the
// heap base inside one seed so a contract can ask whether an order follows
// addresses or virtual identities: identity hashing agrees across two bases,
// address hashing does not.
var dstHeapBaseOverride uint64

//go:linkname dstHeapSeedProbe
func dstHeapSeedProbe() uint64 { return dstHeapSeedDraws }

// dstSeedBeforeStartup reads DSTSEED before goenvs copies the environment.
// Without it, maps.AlgInit takes the hash key from host entropy and a later
// dstSetSeed cannot repair keys already used to place map entries.
func dstSeedBeforeStartup() {
	if s, ok := dstEnvEarly("DSTSEED"); ok {
		dstSeedFromEnv(s)
	} else {
		dstSetSeed(dstSeedDefault)
	}
	if s, ok := dstEnvEarly("DST_HEAPBASE"); ok {
		dstHeapBaseFromEnv(s)
	}
}

// dstEnvEarly scans the raw argv environment block that goenvs later copies
// into envs. It uses gogetenv's first-match rule. Like getGodebugEarly, it
// assumes the Linux/amd64 layout where the environment follows argv; that is
// the only platform this overlay supports, so no other lookup path is needed.
func dstEnvEarly(key string) (string, bool) {
	if argv == nil {
		return "", false
	}
	for i := argc + 1; ; i++ {
		p := argv_index(argv, i)
		if p == nil {
			return "", false
		}
		s := gostringnocopy(p)
		if len(s) > len(key) && s[len(key)] == '=' && envKeyEqual(s[:len(key)], key) {
			return s[len(key)+1:], true
		}
	}
}

//go:linkname dstActor
//go:nosplit
func dstActor() uint64 {
	if g := getg(); g != nil {
		return g.dstSeed
	}
	return 0
}

//go:nosplit
func dstMix(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

//go:nosplit
func dstChildSeed(parent *g) uint64 {
	if parent == nil || parent.dstSeed == 0 {
		return 0
	}
	c := parent.dstChild
	parent.dstChild++
	return dstMix(parent.dstSeed ^ (uint64(c)+1)*0x9E3779B97F4A7C15)
}

//go:nosplit
func dstLazyStamp(g *g) {
	if g == nil || g.dstSeed != 0 {
		return
	}
	g.dstSeed = dstMix(0x5bf0363581a1f0b5 ^ uint64(g.goid))
	g.dstRunq, g.dstSelect, g.dstMap, g.dstTimer = 0, 0, 0, 0
	g.dstRand, g.dstCheap, g.dstCrypto, g.dstChild = 0, 0, 0, 0
}

//go:nosplit
func dstRandn(site, n uint32) uint32 {
	g := getg()
	if dstSeedState == 0 {
		if site == dstSiteRunq {
			return randn(n)
		}
		return cheaprandn(n)
	}
	var actor uint64
	var o uint32
	if g != nil {
		dstLazyStamp(g)
	}
	if g == nil {
		dstUnstampedDraws++
		actor = dstSeedState ^ 0xD1B54A32D192ED03
		if site == dstSiteSelect {
			o, dstGlobalSelect = dstGlobalSelect, dstGlobalSelect+1
		} else {
			o, dstGlobalRunq = dstGlobalRunq, dstGlobalRunq+1
		}
	} else {
		dstStampedDraws++
		actor = g.dstSeed
		if site == dstSiteSelect {
			o, g.dstSelect = g.dstSelect, g.dstSelect+1
		} else {
			o, g.dstRunq = g.dstRunq, g.dstRunq+1
		}
	}
	if n == 0 {
		return 0
	}
	// Lemire, exactly as randn: truncate the draw to 32 bits first or the
	// multiply overflows and the result can reach n.
	return uint32((uint64(uint32(dstDraw(actor, site, o))) * uint64(n)) >> 32)
}

//go:nosplit
func dstMapDraw() (uint64, bool) {
	g := getg()
	if dstSeedState == 0 {
		return 0, false
	}
	if g != nil {
		dstLazyStamp(g)
	}
	if g == nil {
		o := dstGlobalMap
		dstGlobalMap++
		return dstDraw(dstSeedState^0xD1B54A32D192ED03, dstSiteMap, o), true
	}
	o := g.dstMap
	g.dstMap++
	return dstDraw(g.dstSeed, dstSiteMap, o), true
}

//go:nosplit
func dstRandUint64() (uint64, bool) {
	if dstSeedState == 0 {
		return 0, false
	}
	g := getg()
	var actor uint64
	var o uint32
	if g != nil {
		dstLazyStamp(g)
	}
	if g == nil {
		dstUnstampedDraws++
		actor = dstSeedState ^ 0xD1B54A32D192ED03
		o, dstGlobalRand = dstGlobalRand, dstGlobalRand+1
	} else {
		dstStampedDraws++
		actor = g.dstSeed
		o, g.dstRand = g.dstRand, g.dstRand+1
	}
	return dstDraw(actor, dstSiteRand, o), true
}

//go:nosplit
func dstCheapRand() (uint32, bool) {
	if dstSeedState == 0 {
		return 0, false
	}
	g := getg()
	var actor uint64
	var o uint32
	if g != nil {
		dstLazyStamp(g)
	}
	if g == nil {
		dstUnstampedDraws++
		actor = dstSeedState ^ 0xD1B54A32D192ED03
		o, dstGlobalCheap = dstGlobalCheap, dstGlobalCheap+1
	} else {
		dstStampedDraws++
		actor = g.dstSeed
		o, g.dstCheap = g.dstCheap, g.dstCheap+1
	}
	return uint32(dstDraw(actor, dstSiteCheap, o)), true
}

//go:nosplit
func dstCheapRandU64() (uint64, bool) {
	if dstSeedState == 0 {
		return 0, false
	}
	g := getg()
	if g != nil {
		dstLazyStamp(g)
	}
	if g == nil {
		dstUnstampedDraws++
		o := dstGlobalCheap
		dstGlobalCheap++
		return dstDraw(dstSeedState^0xD1B54A32D192ED03, dstSiteCheap, o), true
	}
	dstStampedDraws++
	o := g.dstCheap
	g.dstCheap++
	return dstDraw(g.dstSeed, dstSiteCheap, o), true
}

//go:nosplit
func dstTimerRand() uint32 {
	g := getg()
	if dstSeedState == 0 {
		return cheaprand()
	}
	if g != nil {
		dstLazyStamp(g)
	}
	if g == nil {
		o := dstGlobalTimer
		dstGlobalTimer++
		return uint32(dstDraw(dstSeedState^0xD1B54A32D192ED03, dstSiteTimer, o))
	}
	o := g.dstTimer
	g.dstTimer++
	return uint32(dstDraw(g.dstSeed, dstSiteTimer, o))
}

//go:linkname dstPrivateSeed
//go:nosplit
func dstPrivateSeed(seed int64) int64 {
	if v, ok := dstRandUint64(); ok {
		return int64(v)
	}
	return seed
}

//go:linkname dstFillRand
//go:nosplit
func dstFillRand(b []byte) bool {
	if dstSeedState == 0 || len(b) == 0 {
		return false
	}
	g := getg()
	for i := 0; i < len(b); {
		var actor uint64
		var o uint32
		if g != nil {
			dstLazyStamp(g)
		}
		if g == nil {
			dstUnstampedDraws++
			actor = dstSeedState ^ 0xD1B54A32D192ED03
			o, dstGlobalCrypto = dstGlobalCrypto, dstGlobalCrypto+1
		} else {
			dstStampedDraws++
			actor = g.dstSeed
			o, g.dstCrypto = g.dstCrypto, g.dstCrypto+1
		}
		v := dstDraw(actor, dstSiteCrypto, o)
		for k := 0; k < 8 && i < len(b); k++ {
			b[i] = byte(v)
			v >>= 8
			i++
		}
	}
	return true
}

//go:linkname dstFillRandNode
//go:nosplit
func dstFillRandNode(b []byte) bool {
	if dstSeedState == 0 || len(b) == 0 {
		return false
	}
	g := getg()
	var actor uint64
	if g != nil {
		dstLazyStamp(g)
		// A node is identity, but its entropy is part of what the node is:
		// two nodes running the same code must not draw the same bytes.
		actor = g.dstSeed ^ dstMix(uint64(g.dstNode)+1)
	} else {
		dstUnstampedDraws++
		actor = dstSeedState ^ 0xD1B54A32D192ED03
	}
	for i := 0; i < len(b); {
		var o uint32
		if g == nil {
			o, dstGlobalCrypto = dstGlobalCrypto, dstGlobalCrypto+1
		} else {
			dstStampedDraws++
			o, g.dstCrypto = g.dstCrypto, g.dstCrypto+1
		}
		v := dstDraw(actor, dstSiteCrypto, o)
		for k := 0; k < 8 && i < len(b); k++ {
			b[i] = byte(v)
			v >>= 8
			i++
		}
	}
	return true
}

// ---- switch-delay injection (DSSWEEP) ----  The second search axis: DSTSEED chooses the interleaving, DSSWEEP widens the window.

var (
	dstSweepK     uint32
	dstDelayTotal uint64
)

//go:linkname dstSwitchDelayK
func dstSwitchDelayK() uint32 { return dstSweepK }

//go:linkname dstDelayTotalN
func dstDelayTotalN() uint64 { return dstDelayTotal }

//go:linkname dstSwitchDelay
func dstSwitchDelay() {
	if dstSweepK == 0 {
		return
	}
	g := getg()
	if g == nil || g.m == nil || g.m.curg != g || g.m.locks != 0 || g.m.p == 0 {
		return
	}
	for i := uint32(0); i < dstSweepK; i++ {
		g.dstDelay++
		dstDelayTotal++
		Gosched()
	}
}

// dstSweepFromEnv parses DSSWEEP; malformed input throws, like DSTSEED.
func dstSweepFromEnv(s string) {
	var v uint32
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			throw("runtime: DSSWEEP must be a decimal integer")
		}
		v = v*10 + uint32(c-'0')
	}
	dstSweepK = v
}

func dstFeaturesFromEnv() {
	if s := gogetenv("DSTREACH"); s != "" {
		dstReachOn = dstEnvUint("DSTREACH", s, 1)
	}
	if s := gogetenv("DSTLOCKS"); s != "" {
		dstLockOn = dstEnvUint("DSTLOCKS", s, 1)
	}
	if s := gogetenv("DSTIDENT"); s != "" {
		dstIdentOn = dstEnvUint("DSTIDENT", s, 1)
	}
	if s := gogetenv("DSTESC"); s != "" {
		dstEscOn = dstEnvUint("DSTESC", s, 1)
	}
	if s := gogetenv("DSTTRACE"); s != "" {
		dstTraceOn = dstEnvUint("DSTTRACE", s, 1)
	}
	if s := gogetenv("DSTCPUCLOCK"); s != "" {
		dstCPUClockOn = dstEnvUint("DSTCPUCLOCK", s, 1)
	}
	if s := gogetenv("DST_AUTOGC"); s != "" {
		dstAutoGCOn = dstEnvUint("DST_AUTOGC", s, 1)
	}
	if s := gogetenv("DST_AUTOGC_STEP_MIB"); s != "" {
		mib := dstEnvUint("DST_AUTOGC_STEP_MIB", s, 1<<20)
		if mib == 0 {
			throw("runtime: DST_AUTOGC_STEP_MIB must be positive")
		}
		dstGCStepBytes = uint64(mib) << 20
		dstGCNext = dstGCStepBytes
	}
}

// dstEnvUint parses one gate: decimal digits, value <= max, nothing else.
func dstEnvUint(name, s string, max uint32) uint32 {
	var v uint32
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			throw("runtime: " + name + " must be a decimal integer")
		}
		v = v*10 + uint32(c-'0')
	}
	if v > max {
		throw("runtime: " + name + " is out of range")
	}
	return v
}

const dstSeedDefault uint64 = 42

// Gate bits for dstGateMask, so the host side needs one linkname rather than seven.
const (
	dstGateReach uint64 = 1 << iota
	dstGateLocks
	dstGateIdent
	dstGateEsc
	dstGateTrace
)

//go:linkname dstGateMask
func dstGateMask() uint64 {
	var m uint64
	if dstReachOn != 0 {
		m |= dstGateReach
	}
	if dstLockOn != 0 {
		m |= dstGateLocks
	}
	if dstIdentOn != 0 {
		m |= dstGateIdent
	}
	if dstEscOn != 0 {
		m |= dstGateEsc
	}
	if dstTraceOn != 0 {
		m |= dstGateTrace
	}
	return m
}

//go:linkname dstSeedValue
func dstSeedValue() uint64 { return dstSeedState }

//go:linkname dstGoid
//go:noinline
func dstGoid() uint64 { return getg().goid }

// Test-facing probes for runtime-internal draw sites that have no exported
// language surface. They call the same functions the hooks call, so omitting a
// hook changes their result; they add no behaviour of their own.
//
//go:linkname dstCheapRandProbe
//go:nosplit
func dstCheapRandProbe() uint32 { return cheaprand() }

//go:linkname dstCheapRandU64Probe
//go:nosplit
func dstCheapRandU64Probe() uint64 { return cheaprandu64() }

//go:linkname dstMutexSampleContentionProbe
func dstMutexSampleContentionProbe() bool { return mutexSampleContention() }

//go:linkname dstNanotimeProbe
//go:nosplit
func dstNanotimeProbe() int64 { return nanotime() }
