//go:build dstseed

package overlaycheck

import _ "unsafe" // for go:linkname

// overlayPresent distinguishes the overlay build from the stock baseline in
// TestMain: the overlay carries every contract, the stock build only the ones
// that do not touch the seam.
const overlayPresent = true

// The runtime seam supplied by ../mkpatch.py. These linknames are the whole host
// interface: an identity, and the value of a decision named by its address.

//go:linkname dstSetSeed runtime.dstSetSeed
func dstSetSeed(seed uint64)

// Scheduler state: the policy the run selected, the P count and async
// preemption the runtime ended up with, and whether the seam forced them.
//
//go:linkname dstSchedState runtime.dstSchedState
func dstSchedState() (policy uint32, procs int32, asyncPreempt, forced uint32)

//go:linkname dstSetSched runtime.dstSetSched
func dstSetSched(policy, k, depth, steps uint32)

// randprio's level count and pct's depth/step budget, the scheduling-decision
// count, the drawn change points, and the calling goroutine's pct priority.
//
//go:linkname dstSchedLevels runtime.dstSchedLevels
func dstSchedLevels() uint32

//go:linkname dstSchedDepth runtime.dstSchedDepthValue
func dstSchedDepth() uint32

//go:linkname dstSchedSteps runtime.dstSchedStepsValue
func dstSchedSteps() uint32

//go:linkname dstPrioStepCount runtime.dstPrioStepCount
func dstPrioStepCount() uint64

//go:linkname dstPrioChangePointN runtime.dstPrioChangePointN
func dstPrioChangePointN() uint32

//go:linkname dstPrioChangePointAt runtime.dstPrioChangePointAt
func dstPrioChangePointAt(i uint32) uint32

//go:linkname dstPrioProbe runtime.dstPrioProbe
func dstPrioProbe() (prio, ord uint64)

//go:linkname dstSetNodePrio runtime.dstSetNodePrio
func dstSetNodePrio(node, class uint32)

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

//go:linkname dstHeapSeedProbe runtime.dstHeapSeedProbe
func dstHeapSeedProbe() uint64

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

// The vDSO getrandom refusal count: the hook that keeps unix.Getrandom on the
// seeded syscall funnel is unobservable on a host whose VDSO already lacks
// __vdso_getrandom, so the contract counts the refusal itself.
//
//go:linkname dstVgetrandomBlocks runtime.dstVgetrandomBlocksN
func dstVgetrandomBlocks() uint64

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

// Node identity: the calling goroutine's simulated node index, set by a node
// scope and inherited by every goroutine it spawns.
//
//go:linkname dstNodeSet runtime.dstNodeSet
func dstNodeSet(index uint32) uint32

//go:linkname dstNodeGet runtime.dstNodeGet
func dstNodeGet() uint32

// Node identity: the fixed OS and runtime values a node reports through
// package os, os/user, time and runtime.NumCPU.
//
//go:linkname dstNodeIdentitySet runtime.dstNodeIdentitySet
func dstNodeIdentitySet(index uint32, hostname, username, name, home, zone string, uid, gid uint32, ncpu int32, mem int64, zoneOffset int32)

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

//go:linkname dstMapAESProbe runtime.dstMapAESProbe
func dstMapAESProbe() bool

// Test-facing probes for runtime-internal draws (see _seam/base.go).
//
//go:linkname dstCheapRandProbe runtime.dstCheapRandProbe
func dstCheapRandProbe() uint32

//go:linkname dstCheapRandU64Probe runtime.dstCheapRandU64Probe
func dstCheapRandU64Probe() uint64

// Trace buffer access for the trace contract.
//
//go:linkname dstTraceAt runtime.dstTraceAt
func dstTraceAt(i uint64) (kind uint8, actor, goid, parent uint64)

//go:linkname dstMutexSampleContentionProbe runtime.dstMutexSampleContentionProbe
func dstMutexSampleContentionProbe() bool

//go:linkname dstNanotimeProbe runtime.dstNanotimeProbe
func dstNanotimeProbe() int64

//go:linkname dstBubbleSpanProbe runtime.dstBubbleSpanProbe
func dstBubbleSpanProbe() (used, freed uint64)

func actorIdentity() uint64 { return dstActor() }

func decisionValue(actor uint64, site, ordinal uint32) uint64 {
	return dstDecision(actor, site, ordinal)
}
