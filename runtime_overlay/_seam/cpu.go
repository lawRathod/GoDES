package runtime

import "unsafe"

// ---- CPU ledger ----
//
// Execution costs no virtual time in a synctest bubble, so a run's CPU use is
// not observed: it is modelled. Every charge class is a count the seam already
// sees, priced by a rate the runner installs:
//
//	dispatch  one per gopark: a goroutine ran and gave up the P
//	syscall   one per raw syscall that reaches the syscall funnel
//	byte      one per byte moved through the file seam or the net seam
//	message   one per message the simulated network delivered
//
// Rates are picoseconds per unit. A charge is a plain add: one P runs the
// bubble, and the ledger is never read by any draw, scheduling, clock or fault
// decision, so a charge cannot change a run -- unless the opt-in clock mode
// below is on, where charged work also delays the bubble's clock and nothing
// else. Only goroutines inside a bubble are charged; node 0 is the unlabelled
// harness (the "unattributed" row), and a node index past the table folds into
// slot 0 and is counted separately.
const (
	dstCPUNodes = 64
	// 2000 buckets = 200 s at 100 ms, the same span as the timeline. The
	// 180 s showcase needs the tail; a shorter table would fold it away.
	dstCPUBuckets  = 2000
	dstCPUBucketNs = 100 * 1000 * 1000
	// dstCPUBubbleStart is synctestBaseTime: every bubble starts at this
	// instant, so a bucket is a fixed slice of a run's virtual time.
	dstCPUBubbleStart = 946684800000000000
)

const (
	dstCPUDispatch uint32 = iota
	dstCPUSyscall
	dstCPUByte
	dstCPUMessage
	dstCPUClasses
)

var (
	dstCPURate        [dstCPUClasses]uint64
	dstCPUBusy        [dstCPUNodes]uint64
	dstCPUCount       [dstCPUNodes][dstCPUClasses]uint64
	dstCPURunnable    [dstCPUNodes]uint32
	dstCPUMaxRunnable [dstCPUNodes]uint32
	dstCPUSeries      [dstCPUNodes][dstCPUBuckets]uint64
	// dstCPUTotal is kept apart from the per-node table, so "the nodes plus
	// the unattributed row add up to the total" is a check, not an identity.
	dstCPUTotal uint64
	// dstCPUFolded is busy charged past the last bucket; dstCPUFoldedNode is
	// busy from a node index past the table, which slot 0 also carries.
	dstCPUFolded     uint64
	dstCPUFoldedNode uint64
)

//go:nosplit
func dstCPUSlot(gp *g) (uint32, bool) {
	n := gp.dstNode
	if n >= dstCPUNodes {
		return 0, true
	}
	return n, false
}

// dstCPUOwner is the goroutine a charge belongs to: on the system stack the
// work is the running user goroutine's. Nil means "not in a bubble": nothing
// outside one is charged, because the harness and the runtime's own
// goroutines run on the host's schedule, not the run's.
//
//go:nosplit
func dstCPUOwner(gp *g) *g {
	if dstSeedState == 0 || gp == nil {
		return nil
	}
	if gp.bubble == nil && gp.m != nil && gp.m.curg != nil {
		gp = gp.m.curg
	}
	if gp.bubble == nil {
		return nil
	}
	return gp
}

// dstCPUCharge adds units of class to gp's node, its goroutine, the bucket
// of the bubble's current time, and the total.
//
//go:nosplit
func dstCPUCharge(gp *g, class uint32, units uint64) {
	gp = dstCPUOwner(gp)
	if gp == nil || units == 0 || class >= dstCPUClasses {
		return
	}
	n, folded := dstCPUSlot(gp)
	dstCPUCount[n][class] += units
	cost := dstCPURate[class] * units
	if cost == 0 {
		return
	}
	dstCPUBusy[n] += cost
	dstCPUTotal += cost
	if folded {
		dstCPUFoldedNode += cost
	}
	if gp.dstSlot != 0 && gp.dstSlot-1 < dstIdentCap {
		dstIdentTable[gp.dstSlot-1].busy += cost
	}
	if dstCPUClockOn != 0 {
		dstCPUClockQueue(gp.bubble, cost)
	}
	b := (gp.bubble.now - dstCPUBubbleStart) / dstCPUBucketNs
	if b < 0 {
		b = 0
	}
	if b >= dstCPUBuckets {
		dstCPUFolded += cost
		return
	}
	dstCPUSeries[n][b] += cost
}

// ---- CPU charged to the clock (opt-in: DSTCPUCLOCK=1, pin cpu.clock=1) ----
//
// Off (the default), the ledger is a record and nothing more. On, every
// in-bubble charge is also work the bubble's one CPU must finish before
// virtual time may pass it: the charges queue end to end from the bubble's
// current time, and dstCPUClockUntil is the instant the last one finishes.
// Time still moves only where synctest moves it, the durably-blocked advance
// in synctestRun, which becomes now = max(advance, until): a timer that fell
// due while charged work was pending fires when that work is done -- late,
// never early -- and the clock never runs backwards, because the result is
// never below the advance synctest (and the fault clock) chose.
//
// The queue is kept per bubble: charges from an earlier bubble in the same
// process never reach a later one. Like the rest of the ledger it is plain
// state with no lock, safe because a seeded run is forced to one P.
var (
	dstCPUClockOn uint32
	// dstCPUClockBubble is the bubble the queue belongs to (synctestBubble.id).
	dstCPUClockBubble uint64
	// dstCPUClockUntil is when the queued work ends, in whole nanoseconds of
	// the bubble's clock; dstCPUClockFrac is the sub-nanosecond rest, in
	// picoseconds (always < 1000).
	dstCPUClockUntil int64
	dstCPUClockFrac  uint64
)

// dstCPUClockQueue appends cost picoseconds of work, charged at the bubble's
// current time, to the bubble's queue.
//
//go:nosplit
func dstCPUClockQueue(b *synctestBubble, cost uint64) {
	if b.id != dstCPUClockBubble || dstCPUClockUntil < b.now {
		// A new bubble, or the queue drained before now: the work starts now.
		dstCPUClockBubble, dstCPUClockUntil, dstCPUClockFrac = b.id, b.now, 0
	}
	cost += dstCPUClockFrac
	dstCPUClockUntil += int64(cost / 1000)
	dstCPUClockFrac = cost % 1000
}

// dstCPUClockAdvance is the synctest advance hook, called right after the
// advance as `bubble.now = dstCPUClockAdvance(bubble.id, bubble.now)`: it
// returns now unchanged when the mode is off or this bubble queued nothing,
// and otherwise the later of now and the end of the queued work, rounded up
// to the nanosecond so a timer never fires before the work it waits behind.
func dstCPUClockAdvance(bubble uint64, now int64) int64 {
	if dstCPUClockOn == 0 || bubble != dstCPUClockBubble {
		return now
	}
	end := dstCPUClockUntil
	if dstCPUClockFrac != 0 {
		end++
	}
	if end > now {
		return end
	}
	return now
}

//go:linkname dstCPUClockSet
func dstCPUClockSet(on uint32) {
	if on > 1 {
		throw("runtime: dstCPUClockSet: mode must be 0 or 1")
	}
	dstCPUClockOn = on
	dstCPUClockBubble, dstCPUClockUntil, dstCPUClockFrac = 0, 0, 0
}

//go:linkname dstCPUClockMode
func dstCPUClockMode() uint32 { return dstCPUClockOn }

// dstCPUPark is the gopark charge: one dispatch for the goroutine parking.
//
//go:nosplit
func dstCPUPark(gp *g) { dstCPUCharge(gp, dstCPUDispatch, 1) }

// dstCPUStatus is every in-bubble status transition: the wedge row's status,
// wait reason and virtual wait start stay current, and the goroutine ledger
// keeps the node's runnable count and blocked-by-reason counts, stamped into
// the timeline's bucket. Only in-bubble goroutines count, and a goroutine that
// was runnable before the ledger was reset is not decremented below zero.
//
// The counters are plain adds with no atomics or lock, like every ledger
// field. That is safe only because a seeded run is forced to one P
// (dstForceSched): no two Ms change goroutine status in the bubble at once.
// They are statistics for the record's cpu block and the timeline, outside
// the fingerprint, and no scheduling, draw, clock or fault decision ever
// reads them.
//
//go:nosplit
func dstCPUStatus(gp *g, oldval, newval uint32) {
	if dstSeedState == 0 || gp.bubble == nil {
		return
	}
	dstWedgeStatus(gp, newval)
	dstSchedStatus(gp, oldval, newval)
}

// dstCPUSyscallCharge is package syscall's charge: one syscall for the caller.
//
//go:linkname dstCPUSyscallCharge
//go:nosplit
func dstCPUSyscallCharge() { dstCPUCharge(getg(), dstCPUSyscall, 1) }

// dstCPUChargeSelf is the GoDES side's charge (the net seam's bytes and the
// simulated network's deliveries), for the calling goroutine.
//
//go:linkname dstCPUChargeSelf
func dstCPUChargeSelf(class uint32, units uint64) { dstCPUCharge(getg(), class, units) }

//go:linkname dstCPUSetRates
func dstCPUSetRates(dispatch, syscall, perByte, message uint64) {
	dstCPURate = [dstCPUClasses]uint64{dispatch, syscall, perByte, message}
}

//go:linkname dstCPURates
func dstCPURates() (dispatch, syscall, perByte, message uint64) {
	return dstCPURate[dstCPUDispatch], dstCPURate[dstCPUSyscall], dstCPURate[dstCPUByte], dstCPURate[dstCPUMessage]
}

// dstCPUReset zeroes the ledger. The rates are the run's model and stay.
//
//go:linkname dstCPUReset
func dstCPUReset() {
	dstCPUBusy = [dstCPUNodes]uint64{}
	dstCPUCount = [dstCPUNodes][dstCPUClasses]uint64{}
	dstCPURunnable = [dstCPUNodes]uint32{}
	dstCPUMaxRunnable = [dstCPUNodes]uint32{}
	for i := range dstCPUSeries {
		dstCPUSeries[i] = [dstCPUBuckets]uint64{}
	}
	dstCPUTotal, dstCPUFolded, dstCPUFoldedNode = 0, 0, 0
	dstCPUClockBubble, dstCPUClockUntil, dstCPUClockFrac = 0, 0, 0
	for i := range dstIdentTable {
		dstIdentTable[i].busy = 0
	}
	// The goroutine ledger shares the 100 ms grid and the arm's lifetime, so
	// one reset clears both.
	dstSchedReset()
}

//go:linkname dstCPUCap
func dstCPUCap() (nodes, buckets uint32, bucketNs int64) {
	return dstCPUNodes, dstCPUBuckets, dstCPUBucketNs
}

//go:linkname dstCPUNodeAt
func dstCPUNodeAt(i uint32) (busy, dispatches, syscalls, bytes, messages uint64, maxRunnable uint32) {
	if i >= dstCPUNodes {
		return
	}
	c := &dstCPUCount[i]
	return dstCPUBusy[i], c[dstCPUDispatch], c[dstCPUSyscall], c[dstCPUByte], c[dstCPUMessage], dstCPUMaxRunnable[i]
}

//go:linkname dstCPUSeriesAt
func dstCPUSeriesAt(node, bucket uint32) uint64 {
	if node >= dstCPUNodes || bucket >= dstCPUBuckets {
		return 0
	}
	return dstCPUSeries[node][bucket]
}

//go:linkname dstCPUTotals
func dstCPUTotals() (total, folded, foldedNode uint64) {
	return dstCPUTotal, dstCPUFolded, dstCPUFoldedNode
}

// dstCPUGoroutineAt is the per-goroutine ledger: the identity-table entry's
// actor and the busy it was charged while it lived. A goroutine's row is freed
// when it exits, like the rest of its identity entry.
//
//go:linkname dstCPUGoroutineAt
func dstCPUGoroutineAt(i uint32) (actor, busy uint64, live uint32) {
	if i >= dstIdentCap {
		return 0, 0, 0
	}
	e := &dstIdentTable[i]
	return e.actor, e.busy, e.live
}

// ---- automatic GC at the program's allocation points (DST_AUTOGC=1) ----
//
// Off (the default), the seam drops every automatic GC trigger. On, with the
// seam active, a cycle starts each time the bubble's goroutines have
// allocated another step of bytes (dstAutoGCAlloc), and it runs stop-the-world
// with an eager sweep, so the program sees each cycle as one atomic step at a
// point of its own allocation sequence.
var dstAutoGCOn uint32

// dstAutoGC reports whether automatic GC runs: the knob is set and the seam is
// active, so DSTSEED=0 stays the stock runtime.
//
//go:nosplit
func dstAutoGC() bool { return dstAutoGCOn != 0 && dstSeedState != 0 }

// dstAutoGCAllowed reports whether gcStart may run an automatic cycle under
// the seam. Only a bubble goroutine's trigger runs one; a system goroutine's
// (forcegchelper's time trigger among them) is still dropped.
//
//go:nosplit
func dstAutoGCAllowed() bool {
	return dstAutoGC() && getg().bubble != nil
}

// dstAutoGCSet switches automatic GC for the overlay's
// contract tests; a run sets it once from DST_AUTOGC.
//
//go:linkname dstAutoGCSet
func dstAutoGCSet(on uint32) {
	if on > 1 {
		throw("runtime: dstAutoGCSet: mode must be 0 or 1")
	}
	dstAutoGCOn = on
}

// dstGCCycles reports whether automatic GC runs and how
// many cycles the process has completed (memstats.numgc, a plain counter: no
// stop-the-world; explicit runtime.GC cycles count too).
//
//go:linkname dstGCCycles
func dstGCCycles() (on uint32, cycles uint32) {
	if dstAutoGC() {
		on = 1
	}
	return on, memstats.numgc
}

// The DST_AUTOGC trigger counts only the program's own allocations: every
// object a bubble goroutine allocates adds its size class to dstGCAllocated,
// and a cycle starts on the allocation that crosses dstGCNext. The stock
// trigger compares the runtime's live-heap total with its goal instead. That
// total also counts bytes from before the bubble and from goroutines outside
// it, and is only checked when a shared allocation cache refills, so the cycle
// would start at a point that moves with host timing.
var (
	dstGCAllocated uint64
	dstGCStepBytes uint64 = dstGCStepDefaultMiB << 20
	dstGCNext      uint64 = dstGCStepDefaultMiB << 20
	// dstGCFromAlloc is set while dstAutoGCAlloc calls gcStart, so the heap
	// trigger's own test passes only for this caller.
	dstGCFromAlloc uint32
)

// dstGCStepDefaultMiB is DST_AUTOGC_STEP_MIB's default.
const dstGCStepDefaultMiB = 64

// dstAutoGCAlloc counts one allocation of elemsize bytes and starts a cycle
// when the count crosses the next step. mallocgc calls it after every
// allocation.
func dstAutoGCAlloc(elemsize uintptr) {
	if !dstAutoGC() {
		return
	}
	gp := getg().m.curg
	if gp == nil || gp.bubble == nil || dstGCUncounted != 0 {
		return
	}
	dstGCAllocated += uint64(elemsize)
	if dstGCAllocated < dstGCNext || gcphase != _GCoff {
		return
	}
	c := work.cycles.Load()
	dstGCFromAlloc = 1
	gcStart(gcTrigger{kind: gcTriggerHeap})
	dstGCFromAlloc = 0
	if work.cycles.Load() != c {
		dstGCNext = dstGCAllocated + dstGCStepBytes
	}
}

// dstGCUncounted is nonzero while dstUncountedMalloc allocates.
var dstGCUncounted uint32

// dstUncountedMalloc is mallocgc for the runtime's process-wide lazy caches
// (iface.hook): whether a bubble goroutine or another one builds an entry
// first is a host race, so the allocation is not counted toward the trigger.
func dstUncountedMalloc(size uintptr, typ *_type, needzero bool) unsafe.Pointer {
	dstGCUncounted++
	p := mallocgc(size, typ, needzero)
	dstGCUncounted--
	return p
}

// dstAutoGCSetStep sets the allocation step in bytes and restarts the count
// from now, for the overlay's contract tests; a run sets it from
// DST_AUTOGC_STEP_MIB.
//
//go:linkname dstAutoGCSetStep
func dstAutoGCSetStep(bytes uint64) {
	if bytes == 0 {
		throw("runtime: dstAutoGCSetStep: step must be positive")
	}
	dstGCStepBytes = bytes
	dstGCNext = dstGCAllocated + bytes
}
