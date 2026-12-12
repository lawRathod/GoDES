package runtime

import _ "unsafe" // for go:linkname

// ---- goroutine ledger ----
//
// The timeline answers "why is this node stuck?" with three per-node signals
// the seam already sees: how many goroutines are runnable, how many are
// blocked and on what, and how many timers fired. All three are counted on the
// paths a goroutine already takes -- spawn, a status transition (which is what
// gopark and every wake end in), and a timer fire -- and stamped into the same
// fixed 100 ms buckets as the CPU ledger.
//
// Nothing here samples the bubble and nothing adds a goroutine or a timer.
// The arrays are plain state, safe for the same reason the CPU ledger is: a
// seeded run is forced to one P (dstForceSched), so only one goroutine changes
// them at a time. No scheduling, draw, clock or fault decision reads them.
//
// Wait counts are kept live per node and written into the bucket of the event,
// with every wait category in that bucket. A reader carries the last stamped
// bucket forward: no event means no change, so the carried value is the state
// at every boundary in between. The high bit of the runnable cell says the
// bucket was stamped, which is what tells a real zero from "no event yet".
const (
	dstSchedNodes       = dstCPUNodes
	dstSchedBuckets     = dstCPUBuckets
	dstSchedBucketNs    = dstCPUBucketNs
	dstSchedBubbleStart = dstCPUBubbleStart
	// dstSchedWaitStamped marks a bucket whose wait cells were written. A
	// goroutine count is far below 2^31, so the bit is free in the first cell.
	dstSchedWaitStamped uint32 = 1 << 31
)

// The wait categories the timeline names. The numbers are the seam's public
// spelling (internal/seam's WaitKind), so a reader and this table cannot drift.
const (
	dstSchedWaitChan uint8 = iota
	dstSchedWaitSelect
	dstSchedWaitMutex
	dstSchedWaitNet
	dstSchedWaitTimer
	dstSchedWaitOther
	dstSchedWaitCats
)

var (
	// dstSchedRunnable is the most goroutines the node had in _Grunnable in
	// the bucket. It is a maximum, not a point sample: synctest advances the
	// clock only when every goroutine is durably blocked, so a runnable count
	// observed at a boundary would always be zero.
	dstSchedRunnable [dstSchedNodes][dstSchedBuckets]uint32
	// dstSchedWaitAt is every category's blocked count in a stamped bucket;
	// the first cell's high bit says the bucket was stamped.
	dstSchedWaitAt [dstSchedNodes][dstSchedBuckets][dstSchedWaitCats]uint32
	// dstSchedTimers counts the timers that fired in the bucket, attributed to
	// the node that armed them.
	dstSchedTimers [dstSchedNodes][dstSchedBuckets]uint32
	// dstSchedWaitNow is the live blocked count per category.
	dstSchedWaitNow [dstSchedNodes][dstSchedWaitCats]uint32
	// dstSchedLast is the last bucket a node stamped, or -1 before its first
	// transition. It bounds the timeline's span.
	dstSchedLast [dstSchedNodes]int32
	// dstSchedSeen marks a node that has any goroutine or timer evidence.
	dstSchedSeen [dstSchedNodes]uint32
	// dstSchedFolded counts events from a node index past the table, which
	// slot 0 also carries (like the CPU ledger's folded node).
	dstSchedFolded uint64
)

// dstSchedBucket is now's 100 ms bucket relative to the bubble's start, or -1
// when the run has outlived the table.
//
//go:nosplit
func dstSchedBucket(now int64) int {
	b := (now - dstSchedBubbleStart) / dstSchedBucketNs
	if b < 0 {
		return 0
	}
	if b >= dstSchedBuckets {
		return -1
	}
	return int(b)
}

// dstSchedStamp writes a node's live wait state into bucket b. Every category
// is written together, so a reader never mixes one category's value from one
// event with another's from a later one.
//
//go:nosplit
func dstSchedStamp(n uint32, b int) {
	if b < 0 {
		return
	}
	for c := uint8(0); c < dstSchedWaitCats; c++ {
		dstSchedWaitAt[n][b][c] = dstSchedWaitNow[n][c]
	}
	dstSchedWaitAt[n][b][0] |= dstSchedWaitStamped
	if int32(b) > dstSchedLast[n] {
		dstSchedLast[n] = int32(b)
	}
	dstSchedSeen[n] = 1
}

// dstSchedWaitKind maps a parked goroutine's wait reason to the timeline's
// categories. A goroutine a transport marked as waiting on a socket keeps that
// category: the simulated transport waits on a channel, so its reason alone
// would say "chan" when the work is a network read or write.
//
//go:nosplit
func dstSchedWaitKind(gp *g) uint8 {
	if gp.dstWaitMark != 0 {
		return gp.dstWaitMark - 1
	}
	switch gp.waitreason {
	case waitReasonChanReceive, waitReasonChanSend,
		waitReasonChanReceiveNilChan, waitReasonChanSendNilChan,
		waitReasonSynctestChanReceive, waitReasonSynctestChanSend:
		return dstSchedWaitChan
	case waitReasonSelect, waitReasonSelectNoCases, waitReasonSynctestSelect:
		return dstSchedWaitSelect
	case waitReasonSemacquire, waitReasonSyncCondWait, waitReasonSyncMutexLock,
		waitReasonSyncRWMutexRLock, waitReasonSyncRWMutexLock,
		waitReasonSyncWaitGroupWait, waitReasonSynctestWaitGroupWait:
		return dstSchedWaitMutex
	case waitReasonIOWait:
		return dstSchedWaitNet
	case waitReasonSleep:
		return dstSchedWaitTimer
	}
	return dstSchedWaitOther
}

// dstSchedStatus maintains the node's runnable and blocked counts on every
// status transition, and stamps the bucket the transition happens in. It runs
// from dstCPUStatus after the goroutine's bubble is known.
//
// A goroutine entering _Gwaiting was classified by gopark's reason; leaving
// _Gwaiting releases the category it was charged under, on the node it was
// charged to (a goroutine may change node while parked).
//
//go:nosplit
func dstSchedStatus(gp *g, oldval, newval uint32) {
	if oldval == _Gdead {
		// A recycled g starts with no explicit wait mark.
		gp.dstWaitMark = 0
	}
	n, folded := dstCPUSlot(gp)
	if folded {
		dstSchedFolded++
	}
	b := dstSchedBucket(gp.bubble.now)
	if newval == _Gwaiting {
		dstSchedWaitNow[n][dstSchedWaitKind(gp)]++
	} else if oldval == _Gwaiting {
		// The wait reason is still the one the park was charged under; the
		// transport's mark is cleared only after the receive returns.
		cat := dstSchedWaitKind(gp)
		if dstSchedWaitNow[n][cat] > 0 {
			dstSchedWaitNow[n][cat]--
		}
	}
	if newval == _Grunnable {
		dstCPURunnable[n]++
		if dstCPURunnable[n] > dstCPUMaxRunnable[n] {
			dstCPUMaxRunnable[n] = dstCPURunnable[n]
		}
		if b >= 0 && dstCPURunnable[n] > dstSchedRunnable[n][b] {
			dstSchedRunnable[n][b] = dstCPURunnable[n]
		}
	} else if oldval == _Grunnable && dstCPURunnable[n] > 0 {
		dstCPURunnable[n]--
	}
	dstSchedStamp(n, b)
}

// dstSchedTimerArm records the node a timer belongs to. It runs from timer.modify,
// which every arming path (NewTimer, Reset, time.Sleep and a re-armed ticker)
// goes through, before a fake timer may fire immediately.
//
//go:nosplit
func dstSchedTimerArm(t *timer) {
	gp := getg()
	if gp == nil || gp.bubble == nil {
		return
	}
	n, _ := dstCPUSlot(gp)
	t.dstNode = n
}

// dstSchedTimerFire counts one timer fire on the node that armed it, in the
// bucket of the fire. It runs for bubble timers only: a host timer is the
// harness's, not the run's.
//
//go:nosplit
func dstSchedTimerFire(t *timer, now int64) {
	b := dstSchedBucket(now)
	if b < 0 {
		dstSchedFolded++
		return
	}
	n := t.dstNode
	if n >= dstSchedNodes {
		n = 0
	}
	dstSchedTimers[n][b]++
	if int32(b) > dstSchedLast[n] {
		dstSchedLast[n] = int32(b)
	}
	dstSchedSeen[n] = 1
}

// dstSchedWaitMark sets the calling goroutine's explicit wait category, or
// clears it when kind is 0. The simulated transport marks its socket waits so
// a read or write is named as network work rather than as a channel receive.
//
//go:linkname dstSchedWaitMark
//go:nosplit
func dstSchedWaitMark(kind uint32) {
	gp := getg()
	if gp == nil || gp.bubble == nil {
		return
	}
	if kind > uint32(dstSchedWaitCats) {
		kind = 0
	}
	gp.dstWaitMark = uint8(kind)
}

// dstSchedReset zeroes the goroutine ledger. The CPU ledger calls it at the
// start of every arm.
func dstSchedReset() {
	for i := range dstSchedRunnable {
		dstSchedRunnable[i] = [dstSchedBuckets]uint32{}
		dstSchedWaitAt[i] = [dstSchedBuckets][dstSchedWaitCats]uint32{}
		dstSchedTimers[i] = [dstSchedBuckets]uint32{}
		dstSchedWaitNow[i] = [dstSchedWaitCats]uint32{}
		dstSchedLast[i] = -1
		dstSchedSeen[i] = 0
	}
	dstSchedFolded = 0
}

//go:linkname dstSchedCap
func dstSchedCap() (nodes, buckets uint32, bucketNs int64) {
	return dstSchedNodes, dstSchedBuckets, dstSchedBucketNs
}

//go:linkname dstSchedNodeAt
func dstSchedNodeAt(i uint32) (seen uint32, last int32, folded uint64) {
	if i >= dstSchedNodes {
		return 0, -1, 0
	}
	return dstSchedSeen[i], dstSchedLast[i], dstSchedFolded
}

//go:linkname dstSchedBucketAt
func dstSchedBucketAt(node, bucket uint32) (runnable, stamped, chanW, selectW, mutexW, netW, timerW, otherW, timers uint32) {
	if node >= dstSchedNodes || bucket >= dstSchedBuckets {
		return 0, 0, 0, 0, 0, 0, 0, 0, 0
	}
	w := &dstSchedWaitAt[node][bucket]
	timers = dstSchedTimers[node][bucket]
	if w[0]&dstSchedWaitStamped == 0 {
		return dstSchedRunnable[node][bucket], 0, 0, 0, 0, 0, 0, 0, timers
	}
	return dstSchedRunnable[node][bucket], 1, w[0] &^ dstSchedWaitStamped, w[1], w[2], w[3], w[4], w[5], timers
}
