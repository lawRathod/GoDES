//go:build dstseed

package overlaycheck

import _ "unsafe" // for go:linkname

// The runtime seam supplied by ../mkpatch.py. These linknames are the whole host
// interface: an identity, and the value of a decision named by its address.

//go:linkname dstSetSeed runtime.dstSetSeed
func dstSetSeed(seed uint64)

//go:linkname dstActor runtime.dstActor
func dstActor() uint64

//go:linkname dstDecision runtime.dstDraw
func dstDecision(actor uint64, site, ordinal uint32) uint64

// Feature A: the site/actor reach map. dstReachAt walks the fixed table in
// slot order; empty slots come back with count==0 and must be skipped.

//go:linkname dstReachEnable runtime.dstReachEnable
func dstReachEnable(on uint32)

//go:linkname dstReachReset runtime.dstReachReset
func dstReachReset()

//go:linkname dstReachAt runtime.dstReachAt
func dstReachAt(i uint32) (actor uint64, site, count uint32)

//go:linkname dstReachCapN runtime.dstReachCapN
func dstReachCapN() uint32

//go:linkname dstReachOverflow runtime.dstReachOverflow
func dstReachOverflow() uint64

//go:linkname dstCoverageCounts runtime.dstCoverage
func dstCoverageCounts() (uint64, uint64)

// Feature C+F: actor identity, spawn site, blocking site, leak attribution.

//go:linkname dstIdentEnable runtime.dstIdentEnable
func dstIdentEnable(on uint32)

//go:linkname dstIdentReset runtime.dstIdentReset
func dstIdentReset()

//go:linkname dstIdentAt runtime.dstIdentAt
func dstIdentAt(i uint32) (actor, parent uint64, spawnPC, blockPC uintptr, live uint32)

//go:linkname dstIdentCapN runtime.dstIdentCapN
func dstIdentCapN() uint32

//go:linkname dstIdentLiveN runtime.dstIdentLiveN
func dstIdentLiveN() uint64

//go:linkname dstIdentOverflow runtime.dstIdentOverflow
func dstIdentOverflow() uint64

// Feature B: real syscalls made while a bubble is in scope.

//go:linkname dstEscEnable runtime.dstEscEnable
func dstEscEnable(on uint32)

//go:linkname dstEscReset runtime.dstEscReset
func dstEscReset()

//go:linkname dstEscAt runtime.dstEscAt
func dstEscAt(i uint32) (pc uintptr, count uint32)

//go:linkname dstEscCapN runtime.dstEscCapN
func dstEscCapN() uint32

//go:linkname dstEscTotalN runtime.dstEscTotalN
func dstEscTotalN() uint64

//go:linkname dstEscOverflow runtime.dstEscOverflow
func dstEscOverflow() uint64

// Feature D: switch-delay injection (DSSWEEP).

//go:linkname dstSwitchDelayK runtime.dstSwitchDelayK
func dstSwitchDelayK() uint32

//go:linkname dstDelayTotalN runtime.dstDelayTotalN
func dstDelayTotalN() uint64

// Schedule trace: an order-sensitive hash over every spawn/ready/park event, the
// signal that the injector bit without necessarily moving the outcome.

//go:linkname dstTraceEnable runtime.dstTraceEnable
func dstTraceEnable(on uint32)

//go:linkname dstTraceReset runtime.dstTraceReset
func dstTraceReset()

//go:linkname dstTraceStats runtime.dstTraceStats
func dstTraceStats() (events, hash uint64)

// Lock-acquisition accounting.

//go:linkname dstLockEnable runtime.dstLockEnable
func dstLockEnable(on uint32)

//go:linkname dstLockReset runtime.dstLockReset
func dstLockReset()

//go:linkname dstLockAt runtime.dstLockAt
func dstLockAt(i uint32) (addr uintptr, try, cont, block uint32)

//go:linkname dstLockCapN runtime.dstLockCapN
func dstLockCapN() uint32

//go:linkname dstLockTotalN runtime.dstLockTotalN
func dstLockTotalN(kind uint32) uint64

//go:linkname dstLockOverflow runtime.dstLockOverflow
func dstLockOverflow() uint64

//go:linkname dstGateMask runtime.dstGateMask
func dstGateMask() uint64

//go:linkname dstSeedValue runtime.dstSeedValue
func dstSeedValue() uint64

//go:linkname dstReplayOverflow runtime.dstReplayOverflow
func dstReplayOverflow() uint64

// seedRuntime reseeds the seam from a decimal string. Empty or non-numeric
// leaves the seam off, i.e. stock behaviour.
func seedRuntime(seed string) {
	var v uint64
	if seed == "" {
		dstSetSeed(0)
		return
	}
	for i := 0; i < len(seed); i++ {
		c := seed[i]
		if c < '0' || c > '9' {
			dstSetSeed(0)
			return
		}
		v = v*10 + uint64(c-'0')
	}
	dstSetSeed(v)
}

func actorIdentity() uint64 { return dstActor() }

func decisionValue(actor uint64, site, ordinal uint32) uint64 {
	return dstDecision(actor, site, ordinal)
}
