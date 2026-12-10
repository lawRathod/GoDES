package runtime

import (
	"internal/runtime/maps"

	_ "unsafe" // for go:linkname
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
)

var dstSeedState uint64

// ---- scheduler policy ----
//
// DSTSCHED selects how runqput treats a goroutine that becomes ready:
//
//	fifo    no runnext slot, so the pick order is the ready order (default)
//	seeded  the old coin flip: a runnext slot half the time, from the seeded stream
//	lifo    runnext always, so the newest-ready goroutine runs next
//
// The old DSTSCHED_FIFO switch is gone. An unknown value throws: a policy name
// a run cannot honour must not silently run as fifo.
const (
	dstSchedFIFO uint32 = iota
	dstSchedSeeded
	dstSchedLIFO
)

var (
	dstSchedPolicy uint32
	dstSchedForced uint32
)

// dstSchedFromEnv reads DSTSCHED. Unset is fifo, the same default the runner
// uses when a bench declares no policy.
func dstSchedFromEnv() {
	switch gogetenv("DSTSCHED") {
	case "", "fifo":
		dstSchedPolicy = dstSchedFIFO
	case "seeded":
		dstSchedPolicy = dstSchedSeeded
	case "lifo":
		dstSchedPolicy = dstSchedLIFO
	default:
		throw("runtime: DSTSCHED must be fifo, seeded or lifo")
	}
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

//go:linkname dstSetSched
func dstSetSched(policy uint32) {
	if policy > dstSchedLIFO {
		throw("runtime: invalid scheduler policy")
	}
	dstSchedPolicy = policy
}

//go:linkname dstSchedState
func dstSchedState() (policy uint32, procs int32, asyncPreempt, forced uint32) {
	if debug.asyncpreemptoff == 0 {
		asyncPreempt = 1
	}
	return dstSchedPolicy, gomaxprocs, asyncPreempt, dstSchedForced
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

// dstSeedBeforeStartup reads DSTSEED before goenvs copies the environment.
// Without it, maps.AlgInit takes the hash key from host entropy and a later
// dstSetSeed cannot repair keys already used to place map entries.
func dstSeedBeforeStartup() {
	if s, ok := dstEnvEarly("DSTSEED"); ok {
		dstSeedFromEnv(s)
		return
	}
	dstSetSeed(dstSeedDefault)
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
	if s := gogetenv("DSTREPLAY"); s != "" {
		dstReplayMode = dstEnvUint("DSTREPLAY", s, 2)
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

const dstGateReplayShift = 8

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
	return m | uint64(dstReplayMode&3)<<dstGateReplayShift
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
