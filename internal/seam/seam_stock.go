//go:build !dstseam

package seam

// SeamState reports "absent": this binary was built without -tags=dstseam, so it carries no probe onto the runtime seam.
func SeamState() (present, active bool) { return false, false }

// A stock build has no runtime seam, so it cannot set or report a scheduler
// policy: the request is refused and the snapshot is absent.
func setSched(s SchedSpec) bool { return false }

func installNodePriority(index uint32, class uint8) {}

func resetSched() {}

func schedSnapshot() (SchedState, bool) { return SchedState{}, false }

// The seam primitives, stock form.
func seamCoverage() (stamped, unstamped uint64) { return 0, 0 }

func seamTraceEnable() {}

func seamTraceDisable() {}

func seamPointerStats() *PointerStats { return nil }

func seamPointerOverflowReset() {}

func seamTraceReset() {}

func seamTraceStats() (events, hash uint64) { return 0, 0 }

func seamTraceAt(i uint64) (kind uint8, actor, goid, parent uint64) { return 0, 0, 0, 0 }

func seamTraceStored() (count, prefix, tailStart uint64) { return 0, 0, 0 }

func seamBranchArm(at, salt []uint64) bool { return false }

func seamBranchState() (key uint64, reached uint32) { return 0, 0 }

func seamTraceChecks() uint64 { return 0 }

func seamTraceCheckAt(i uint64) uint64 { return 0 }

// The lock-acquisition counters, stock form: honest zeroes, no error. A stock
// run has no seam, so it has nothing to count.
func seamLockReset() {}

func seamLockEnable(on uint32) {}

func seamLockTotal(kind uint32) uint64 { return 0 }

func seamLockAt(i uint32) (uintptr, uint32, uint32, uint32) { return 0, 0, 0, 0 }

func seamLockCap() uint32 { return 0 }

// The reach map, stock form: nothing was reached, because there is no seam.
func seamReachReset() {}

// The durability counter, stock form: a stock build has no seam at the syscall layer, so it has
// nothing to count and says so with a zero rather than pretending.
func seamIOReset()            {}
func seamTrapRead() uint64    { return 0 }
func seamFileCostArmed() bool { return false }
func seamIORead() uint64      { return 0 }

// The net-hook skip counter, stock form: no seam at the net layer, nothing to count.
func seamNetSkips() uint64 { return 0 }

func seamReachEnable(on uint32) {}

func seamReachAt(i uint32) (uint64, uint32, uint32) { return 0, 0, 0 }

func seamReachCap() uint32 { return 0 }

func seamReachOverflow() uint64 { return 0 }

// The feature gates and the identity/escape instruments, stock form: no seam,
// so nothing is on and nothing was reached.
func seamGateMask() uint64 { return 0 }

func seamSeedValue() uint64 { return 0 }

func seamSwitchDelayK() uint32 { return 0 }

func seamIdentReset() {}

func seamIdentEnable(on uint32) {}

func seamIdentAt(i uint32) (uint64, uint64, uintptr, uintptr, uint32) { return 0, 0, 0, 0, 0 }

func seamIdentCap() uint32 { return 0 }

func seamIdentLive() uint64 { return 0 }

func seamIdentOverflow() uint64 { return 0 }

// The node identity, stock form: there is no simulated node, so every
// goroutine stays unlabelled. SetNode still registers the name in the table
// (the record can say what the bench declared), but no goroutine carries it.
func currentNode() uint32 { return 0 }

func setNode(index uint32) uint32 { return 0 }

// The identity a node reports is runtime state the stock build does not have.
func registerNodeIdentity(index uint32, identity NodeIdentity) {}

func resetNodeIdentities() {}

func seamEscapeReset() {}

func seamEscapeEnable(on uint32) {}

func seamEscapeAt(i uint32) (uintptr, uint32) { return 0, 0 }

func seamEscapeCap() uint32 { return 0 }

func seamEscapeTotal() uint64 { return 0 }

func seamEscapeOverflow() uint64 { return 0 }

func nodeNumCPU() (int, bool)     { return 0, false }
func nodeMemBytes() (int64, bool) { return 0, false }
