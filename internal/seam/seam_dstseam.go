//go:build dstseam

package seam

import (
	"time"
	_ "unsafe" // for go:linkname
)

// dstOverlayStamp is defined by the generated runtime overlay. Referencing it
// from init makes every dstseam build carry the reference, so an overlay map
// that replaced nothing fails at link time with this symbol instead of letting
// the binary run stock.
//
//go:linkname dstOverlayStamp runtime.dstOverlayStamp
func dstOverlayStamp()

func init() { dstOverlayStamp() }

//go:linkname dstActive runtime.dstActive
func dstActive() bool

//go:linkname dstCoverage runtime.dstCoverage
func dstCoverage() (uint64, uint64)

//go:linkname dstTraceEnable runtime.dstTraceEnable
func dstTraceEnable(on uint32)

//go:linkname dstTraceReset runtime.dstTraceReset
func dstTraceReset()

//go:linkname dstTraceStats runtime.dstTraceStats
func dstTraceStats() (uint64, uint64)

//go:linkname dstTraceAt runtime.dstTraceAt
func dstTraceAt(i uint64) (uint8, uint64, uint64, uint64)

//go:linkname dstTraceStored runtime.dstTraceStored
func dstTraceStored() (uint64, uint64, uint64)

//go:linkname dstTraceCheckStats runtime.dstTraceCheckStats
func dstTraceCheckStats() uint64

//go:linkname dstTraceCheckAt runtime.dstTraceCheckAt
func dstTraceCheckAt(i uint64) uint64

//go:linkname dstBranchArm runtime.dstBranchArm
func dstBranchArm(at, salt []uint64) bool

//go:linkname dstBranchState runtime.dstBranchState
func dstBranchState() (uint64, uint32)

// Lock-acquisition accounting.

//go:linkname dstLockEnable runtime.dstLockEnable
func dstLockEnable(on uint32)

//go:linkname dstLockReset runtime.dstLockReset
func dstLockReset()

//go:linkname dstLockAt runtime.dstLockAt
func dstLockAt(i uint32) (addr uintptr, try, cont, block uint32)

//go:linkname dstLockCap runtime.dstLockCapN
func dstLockCap() uint32

//go:linkname dstLockTotal runtime.dstLockTotalN
func dstLockTotal(kind uint32) uint64

// SeamState reports that this binary carries the probe (present) and whether
// the runtime seam is active.
func SeamState() (present, active bool) { return true, dstActive() }

//go:linkname dstSetSched runtime.dstSetSched
func dstSetSched(policy, k, depth, steps uint32)

//go:linkname dstSchedState runtime.dstSchedState
func dstSchedState() (policy uint32, procs int32, asyncPreempt, forced uint32)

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

//go:linkname dstResetSched runtime.dstResetSched
func dstResetSched()

//go:linkname dstSetNodePrio runtime.dstSetNodePrio
func dstSetNodePrio(node, class uint32)

func setSched(s SchedSpec) bool {
	dstSetSched(uint32(s.Policy), s.K, s.Depth, s.Steps)
	return true
}

func installNodePriority(index uint32, class uint8) { dstSetNodePrio(index, uint32(class)) }

func resetSched() { dstResetSched() }

func schedSnapshot() (SchedState, bool) {
	policy, procs, asyncPreempt, forced := dstSchedState()
	st := SchedState{
		Policy:       SchedPolicy(policy),
		K:            dstSchedLevels(),
		Depth:        dstSchedDepth(),
		Steps:        dstSchedSteps(),
		StepCount:    dstPrioStepCount(),
		Procs:        procs,
		AsyncPreempt: asyncPreempt != 0,
		Forced:       forced != 0,
	}
	if n := dstPrioChangePointN(); n > 0 {
		st.ChangePoints = make([]uint32, n)
		for i := range st.ChangePoints {
			st.ChangePoints[i] = dstPrioChangePointAt(uint32(i))
		}
	}
	return st, true
}

// The seam primitives, dstseam form: real linknames onto the patched runtime.
func seamCoverage() (stamped, unstamped uint64) { return dstCoverage() }

//go:linkname dstPtrStats runtime.dstPtrStats
func dstPtrStats() (limit, used, overflow uint64)

//go:linkname dstPtrOverflowReset runtime.dstPtrOverflowReset
func dstPtrOverflowReset()

func seamPointerStats() *PointerStats {
	limit, used, overflow := dstPtrStats()
	return &PointerStats{Limit: limit, Used: used, Overflow: overflow}
}

func seamPointerOverflowReset() { dstPtrOverflowReset() }

func seamTraceEnable() { dstTraceEnable(1) }

func seamTraceDisable() { dstTraceEnable(0) }

func seamTraceReset() { dstTraceReset() }

func seamTraceStats() (events, hash uint64) { return dstTraceStats() }

func seamTraceAt(i uint64) (kind uint8, actor, goid, parent uint64) { return dstTraceAt(i) }

func seamTraceStored() (count, prefix, tailStart uint64) { return dstTraceStored() }

func seamBranchArm(at, salt []uint64) bool { return dstBranchArm(at, salt) }

func seamBranchState() (key uint64, reached uint32) { return dstBranchState() }

func seamTraceChecks() uint64 { return dstTraceCheckStats() }

func seamTraceCheckAt(i uint64) uint64 { return dstTraceCheckAt(i) }

// The lock-acquisition counters, dstseam form.
func seamLockReset() { dstLockReset() }

func seamLockEnable(on uint32) { dstLockEnable(on) }

func seamLockTotal(kind uint32) uint64 { return dstLockTotal(kind) }

func seamLockAt(i uint32) (uintptr, uint32, uint32, uint32) { return dstLockAt(i) }

func seamLockCap() uint32 { return dstLockCap() }

// The site/actor reach map (feature A), dstseam form.

//go:linkname dstReachEnable runtime.dstReachEnable
func dstReachEnable(on uint32)

//go:linkname dstIOReset runtime.dstIOReset
func dstIOReset()

//go:linkname dstIORead runtime.dstIORead
func dstIORead() uint64

//go:linkname dstReachReset runtime.dstReachReset
func dstReachReset()

//go:linkname dstReachAt runtime.dstReachAt
func dstReachAt(i uint32) (actor uint64, site, count uint32)

//go:linkname dstReachCap runtime.dstReachCapN
func dstReachCap() uint32

//go:linkname dstReachOverflow runtime.dstReachOverflow
func dstReachOverflow() uint64

func seamReachReset() { dstReachReset() }

//go:linkname dstNetSkips net.dstNetSkipCount
func dstNetSkips() uint64

func seamNetSkips() uint64 { return dstNetSkips() }

func seamIOReset()       { dstIOReset() }
func seamIORead() uint64 { return dstIORead() }

//go:linkname dstTrapRead runtime.dstTrapRead
func dstTrapRead() uint64

func seamTrapRead() uint64 { return dstTrapRead() }

//go:linkname dstFileCostArmed runtime.dstFileCostArmed
func dstFileCostArmed() bool

func seamFileCostArmed() bool { return dstFileCostArmed() }

func seamReachEnable(on uint32) { dstReachEnable(on) }

func seamReachAt(i uint32) (uint64, uint32, uint32) { return dstReachAt(i) }

func seamReachCap() uint32 { return dstReachCap() }

func seamReachOverflow() uint64 { return dstReachOverflow() }

//go:linkname dstGateMask runtime.dstGateMask
func dstGateMask() uint64

//go:linkname dstSeedValue runtime.dstSeedValue
func dstSeedValue() uint64

//go:linkname dstSwitchDelayK runtime.dstSwitchDelayK
func dstSwitchDelayK() uint32

//go:linkname dstIdentEnable runtime.dstIdentEnable
func dstIdentEnable(on uint32)

//go:linkname dstIdentReset runtime.dstIdentReset
func dstIdentReset()

//go:linkname dstIdentAt runtime.dstIdentAt
func dstIdentAt(i uint32) (actor, parent uint64, spawnPC, blockPC uintptr, live uint32)

//go:linkname dstIdentCap runtime.dstIdentCapN
func dstIdentCap() uint32

//go:linkname dstIdentLive runtime.dstIdentLiveN
func dstIdentLive() uint64

//go:linkname dstIdentOverflow runtime.dstIdentOverflow
func dstIdentOverflow() uint64

//go:linkname dstNodeGet runtime.dstNodeGet
func dstNodeGet() uint32

//go:linkname dstNodeSet runtime.dstNodeSet
func dstNodeSet(index uint32) uint32

//go:linkname dstNodeIdentitySet runtime.dstNodeIdentitySet
func dstNodeIdentitySet(index uint32, hostname, username, name, home, zone string, uid, gid uint32, ncpu int32, mem int64, zoneOffset int32)

//go:linkname dstNodeIdentityReset runtime.dstNodeIdentityReset
func dstNodeIdentityReset()

func currentNode() uint32 { return dstNodeGet() }

func setNode(index uint32) uint32 { return dstNodeSet(index) }

// registerNodeIdentity publishes a node's fixed identity to the runtime table
// the os, os/user, runtime.NumCPU and time hooks read.
func registerNodeIdentity(index uint32, identity NodeIdentity) {
	dstNodeIdentitySet(index, identity.Hostname, identity.Username, identity.Name,
		identity.Home, identity.Zone, uint32(identity.UID), uint32(identity.GID),
		int32(identity.NumCPU), identity.MemBytes, int32(identity.ZoneOffset/time.Second))
}

func resetNodeIdentities() { dstNodeIdentityReset() }

//go:linkname dstNodeNumCPU runtime.dstNodeNumCPU
func dstNodeNumCPU() (int, bool)

//go:linkname dstNodeMemBytes runtime.dstNodeMemBytes
func dstNodeMemBytes() (int64, bool)

func nodeNumCPU() (int, bool)     { return dstNodeNumCPU() }
func nodeMemBytes() (int64, bool) { return dstNodeMemBytes() }

//go:linkname dstEscEnable runtime.dstEscEnable
func dstEscEnable(on uint32)

//go:linkname dstEscReset runtime.dstEscReset
func dstEscReset()

//go:linkname dstEscAt runtime.dstEscAt
func dstEscAt(i uint32) (pc uintptr, count uint32)

//go:linkname dstEscCap runtime.dstEscCapN
func dstEscCap() uint32

//go:linkname dstEscTotal runtime.dstEscTotalN
func dstEscTotal() uint64

//go:linkname dstEscOverflow runtime.dstEscOverflow
func dstEscOverflow() uint64

func seamGateMask() uint64 { return dstGateMask() }

func seamSeedValue() uint64 { return dstSeedValue() }

func seamSwitchDelayK() uint32 { return dstSwitchDelayK() }

func seamIdentReset() { dstIdentReset() }

func seamIdentEnable(on uint32) { dstIdentEnable(on) }

func seamIdentAt(i uint32) (uint64, uint64, uintptr, uintptr, uint32) { return dstIdentAt(i) }

func seamIdentCap() uint32 { return dstIdentCap() }

func seamIdentLive() uint64 { return dstIdentLive() }

func seamIdentOverflow() uint64 { return dstIdentOverflow() }

func seamEscapeReset() { dstEscReset() }

func seamEscapeEnable(on uint32) { dstEscEnable(on) }

func seamEscapeAt(i uint32) (uintptr, uint32) { return dstEscAt(i) }

func seamEscapeCap() uint32 { return dstEscCap() }

func seamEscapeTotal() uint64 { return dstEscTotal() }

func seamEscapeOverflow() uint64 { return dstEscOverflow() }
