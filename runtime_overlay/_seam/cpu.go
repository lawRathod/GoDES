package runtime

import _ "unsafe" // for go:linkname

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
// decision, so a charge cannot change a run. Only goroutines inside a bubble
// are charged; node 0 is the unlabelled harness (the "unattributed" row), and a
// node index past the table folds into slot 0 and is counted separately.
const (
	dstCPUNodes    = 64
	dstCPUBuckets  = 600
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

// dstCPUPark is the gopark charge: one dispatch for the goroutine parking.
//
//go:nosplit
func dstCPUPark(gp *g) { dstCPUCharge(gp, dstCPUDispatch, 1) }

// dstCPUStatus tracks how many of a node's goroutines are runnable at once.
// casgstatus calls it for every transition; only in-bubble goroutines count,
// and a goroutine that was runnable before the ledger was reset is not
// decremented below zero.
//
// The runnable counters are plain adds with no atomics or lock, like every
// ledger field. That is safe only because a seeded run is forced to one P
// (dstForceSched): no two Ms change goroutine status in the bubble at once.
// They are statistics for the record's cpu block, outside the fingerprint,
// and no scheduling, draw, clock or fault decision ever reads them.
//
//go:nosplit
func dstCPUStatus(gp *g, oldval, newval uint32) {
	if dstSeedState == 0 || gp.bubble == nil {
		return
	}
	n, _ := dstCPUSlot(gp)
	if newval == _Grunnable {
		dstCPURunnable[n]++
		if dstCPURunnable[n] > dstCPUMaxRunnable[n] {
			dstCPUMaxRunnable[n] = dstCPURunnable[n]
		}
	} else if oldval == _Grunnable && dstCPURunnable[n] > 0 {
		dstCPURunnable[n]--
	}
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
	for i := range dstIdentTable {
		dstIdentTable[i].busy = 0
	}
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
