package runtime

import (
	"internal/runtime/atomic"
	_ "unsafe" // for go:linkname
)

// ---- wedge capture ----
//
// A wedge is a run that stopped making progress: synctest found every
// goroutine in the bubble durably blocked with no timer, or the runner's wall
// budget expired while the bubble was still live. The runner needs to say
// which goroutines are stuck, on which node, why, and for how long in virtual
// time.
//
// The live table is indexed by the identity slot (g.dstSlot-1) and updated on
// the paths a goroutine already takes: spawn, a status transition, a park, and
// death. Nothing here feeds a draw, the scheduler or a fault decision; it only
// records what those paths did. A goroutine that never entered a bubble, or
// one the identity table never stamped (DSTSEED=0, DSTIDENT=0), has no row.
//
// The budget watchdog reads the table from outside the bubble while bubble
// goroutines may still run, so every field it reads is written with the
// runtime's atomics. Capture at a deadlock needs no atomics for correctness
// (the bubble is frozen), but it uses the same accessors.

const (
	// dstWedgeDeadlock is synctest's own verdict: every goroutine in the
	// bubble is durably blocked and nothing can advance.
	dstWedgeDeadlock uint32 = 1
	// dstWedgeBudget is the runner's wall budget expiring with the bubble
	// still live: a livelock, or a wait no simulated event will end.
	dstWedgeBudget uint32 = 2
	// dstWedgeDeadlockMainExited is the deadlock variant synctest reports
	// when the bubble's main goroutine has exited and blocked goroutines
	// remain.
	dstWedgeDeadlockMainExited uint32 = 3
)

// The status field of a row. It is the goroutine's last runtime status, so a
// budget capture can name a spinner that never parked as well as a waiter.
const (
	dstWedgeStatusNone = iota
	dstWedgeStatusWaiting
	dstWedgeStatusRunnable
	dstWedgeStatusRunning
	// dstWedgeStatusSyscall is a goroutine inside a real syscall, which is
	// neither a durable wait nor runnable. A budget capture names it so a
	// blocking host call is not reported as "running".
	dstWedgeStatusSyscall
)

const (
	// dstWedgeSnapRows bounds one captured block. A bubble with more stuck
	// goroutines than this reports the rest as overflow; a record that
	// listed thousands of rows would be unusable anyway.
	dstWedgeSnapRows = 1024
	// dstWedgeBaseNs is synctestRun's synctestBaseTime (midnight UTC
	// 2000-01-01). Captured times are reported relative to it, so at_ms is
	// "virtual time since the bubble opened" and does not carry the epoch.
	dstWedgeBaseNs int64 = 946684800000000000
)

type dstWedgeEntry struct {
	// bubble is the synctest bubble id (synctestBubble.id). 0 means the
	// goroutine has no bubble and is outside every capture.
	bubble uint64
	// goid is filled on the first status transition, because newproc1 calls
	// dstIdentAdd before it assigns the id.
	goid    uint64
	spawnPC uintptr
	blockPC uintptr
	// state packs status in bits 0-7, the wait reason in bits 8-15 and the
	// node index in bits 16-31.
	state uint64
	// since is the virtual nanosecond (bubble.now) at which the current
	// wait began.
	since uint64
}

var dstWedgeTable [dstIdentCap]dstWedgeEntry

// dstWedgeNow is the most recent virtual time any wedge-aware hook observed.
// A budget capture uses it as "now": the bubble may be frozen, and its clock
// cannot be read from outside it otherwise.
var dstWedgeNow uint64

// dstWedgeActive is the bubble id of the last goroutine the wedge hooks saw.
// Runs are sequential in the runner, so it names the bubble a budget abort is
// about. It is reset when a run starts.
var dstWedgeActive uint64

type dstWedgeSnapRow struct {
	goid      uint64
	spawnPC   uintptr
	blockPC   uintptr
	node      uint32
	reason    uint8
	status    uint8
	blockedNs int64
	// blockedAtNs is since relative to the bubble's start.
	blockedAtNs int64
}

var (
	dstWedgeTaken     uint32
	dstWedgeKind      uint32
	dstWedgeTakenNow  uint64
	dstWedgeTakenN    uint32
	dstWedgeTakenOver uint64
	dstWedgeTakenRows [dstWedgeSnapRows]dstWedgeSnapRow
	// dstWedgeFillLock serialises two captures (a deadlock racing the
	// watchdog). It is a runtime CAS, not a mutex: capture may run while
	// other runtime locks are held.
	dstWedgeFillLock uint32
)

// dstWedgeSpawn registers gp when it is created inside a bubble. Called from
// dstIdentAdd after the slot exists; goid is still 0 here, so the first status
// transition fills it.
func dstWedgeSpawn(gp *g) {
	if gp.dstSlot == 0 || gp.bubble == nil {
		return
	}
	e := &dstWedgeTable[gp.dstSlot-1]
	atomic.Store64(&e.bubble, gp.bubble.id)
	atomic.Storeuintptr(&e.spawnPC, gp.gopc)
	atomic.Store64(&e.goid, 0)
	atomic.Storeuintptr(&e.blockPC, 0)
	atomic.Store64(&e.state, dstWedgeStatusRunnable)
	atomic.Store64(&e.since, 0)
	atomic.Store64(&dstWedgeActive, gp.bubble.id)
}

// dstWedgeDeath clears gp's row. A captured block must not keep naming a
// goroutine that has exited and whose slot a later goroutine now owns.
func dstWedgeDeath(gp *g) {
	if gp.dstSlot == 0 {
		return
	}
	e := &dstWedgeTable[gp.dstSlot-1]
	atomic.Store64(&e.bubble, 0)
	atomic.Store64(&e.goid, 0)
	atomic.Storeuintptr(&e.spawnPC, 0)
	atomic.Storeuintptr(&e.blockPC, 0)
	atomic.Store64(&e.state, dstWedgeStatusNone)
	atomic.Store64(&e.since, 0)
}

// dstWedgeBlock records where gp parked. It runs from dstIdentBlock, so it
// carries the PC of gopark's caller: runtime.chanrecv, runtime.selectgo,
// runtime.semacquire1, runtime.netpollblock and so on.
func dstWedgeBlock(gp *g, pc uintptr) {
	if gp.dstSlot == 0 {
		return
	}
	atomic.Storeuintptr(&dstWedgeTable[gp.dstSlot-1].blockPC, pc)
}

// dstWedgeStatus records a goroutine's runtime status transition. The reason
// is read from gp.waitreason, which gopark has already set by the time the
// _Gwaiting transition is published.
func dstWedgeStatus(gp *g, newval uint32) {
	if gp.dstSlot == 0 || gp.bubble == nil {
		return
	}
	e := &dstWedgeTable[gp.dstSlot-1]
	atomic.Store64(&e.bubble, gp.bubble.id)
	atomic.Storeuintptr(&e.spawnPC, gp.gopc)
	atomic.Store64(&e.goid, gp.goid)
	atomic.Store64(&dstWedgeActive, gp.bubble.id)
	node := uint64(gp.dstNode) << 16
	switch newval {
	case _Gwaiting:
		now := uint64(gp.bubble.now)
		atomic.Store64(&e.state, dstWedgeStatusWaiting|uint64(uint8(gp.waitreason))<<8|node)
		atomic.Store64(&e.since, now)
		atomic.Store64(&dstWedgeNow, now)
	case _Grunnable:
		atomic.Store64(&e.state, dstWedgeStatusRunnable|node)
	case _Grunning:
		atomic.Store64(&e.state, dstWedgeStatusRunning|node)
	case _Gsyscall:
		atomic.Store64(&e.state, dstWedgeStatusSyscall|node)
	}
}

// dstWedgeCapture records the bubble at the edge of its deadlock. synctest has
// already decided nobody can run and no timer is due, so every bubble
// goroutine is parked and the table is stable.
//
//go:linkname dstWedgeCapture
func dstWedgeCapture(bubble *synctestBubble) {
	if bubble == nil {
		return
	}
	kind := dstWedgeDeadlock
	if bubble.done {
		kind = dstWedgeDeadlockMainExited
	}
	dstWedgeFill(bubble.id, uint64(bubble.now), kind)
}

// dstWedgeLive captures the running bubble from outside it for a budget abort.
// The watchdog calls it when the wall clock, not the simulation, says the run
// has taken too long.
//
//go:linkname dstWedgeLive
func dstWedgeLive() bool {
	id := atomic.Load64(&dstWedgeActive)
	if id == 0 {
		return false
	}
	dstWedgeFill(id, atomic.Load64(&dstWedgeNow), dstWedgeBudget)
	return true
}

// dstWedgeFill copies every live row of bubble id into the snapshot table. The
// snapshot is what internal/seam reads, so the caller never walks a table that
// a running goroutine is still updating.
func dstWedgeFill(id uint64, now uint64, kind uint32) {
	for !atomic.Cas(&dstWedgeFillLock, 0, 1) {
		osyield()
	}
	n, over := uint32(0), uint64(0)
	for i := 0; i < dstIdentCap; i++ {
		e := &dstWedgeTable[i]
		state := atomic.Load64(&e.state)
		if state == 0 {
			continue
		}
		if atomic.Load64(&e.bubble) != id {
			continue
		}
		if n >= dstWedgeSnapRows {
			over++
			continue
		}
		since := atomic.Load64(&e.since)
		blocked := int64(0)
		at := int64(0)
		if state&0xff == dstWedgeStatusWaiting {
			if now > since {
				blocked = int64(now - since)
			}
			if since > uint64(dstWedgeBaseNs) {
				at = int64(since - uint64(dstWedgeBaseNs))
			}
		}
		dstWedgeTakenRows[n] = dstWedgeSnapRow{
			goid:        atomic.Load64(&e.goid),
			spawnPC:     atomic.Loaduintptr(&e.spawnPC),
			blockPC:     atomic.Loaduintptr(&e.blockPC),
			node:        uint32(state>>16) & 0xffff,
			reason:      uint8(state >> 8),
			status:      uint8(state & 0xff),
			blockedNs:   blocked,
			blockedAtNs: at,
		}
		n++
	}
	rel := int64(0)
	if now > uint64(dstWedgeBaseNs) {
		rel = int64(now - uint64(dstWedgeBaseNs))
	}
	atomic.Store64(&dstWedgeTakenNow, uint64(rel))
	atomic.Store(&dstWedgeTakenN, n)
	atomic.Store64(&dstWedgeTakenOver, over)
	atomic.Store(&dstWedgeKind, kind)
	atomic.Store(&dstWedgeTaken, 1)
	atomic.Store(&dstWedgeFillLock, 0)
}

// dstWedgeReset forgets every row and the captured block. The runner calls it
// before each arm, so one run's wedge cannot be read as the next one's.
//
//go:linkname dstWedgeReset
func dstWedgeReset() {
	for i := range dstWedgeTable {
		e := &dstWedgeTable[i]
		atomic.Store64(&e.bubble, 0)
		atomic.Store64(&e.goid, 0)
		atomic.Storeuintptr(&e.spawnPC, 0)
		atomic.Storeuintptr(&e.blockPC, 0)
		atomic.Store64(&e.state, dstWedgeStatusNone)
		atomic.Store64(&e.since, 0)
	}
	atomic.Store64(&dstWedgeNow, 0)
	atomic.Store64(&dstWedgeActive, 0)
	atomic.Store(&dstWedgeTakenN, 0)
	atomic.Store64(&dstWedgeTakenOver, 0)
	atomic.Store64(&dstWedgeTakenNow, 0)
	atomic.Store(&dstWedgeKind, 0)
	atomic.Store(&dstWedgeTaken, 0)
}

// dstWedgeTakenAt is the captured block's header. ok is false when no capture
// has happened since the last reset.
//
//go:linkname dstWedgeTakenAt
func dstWedgeTakenAt() (kind uint32, nowNs int64, n, overflow uint32, ok bool) {
	return atomic.Load(&dstWedgeKind), int64(atomic.Load64(&dstWedgeTakenNow)),
		atomic.Load(&dstWedgeTakenN), uint32(atomic.Load64(&dstWedgeTakenOver)),
		atomic.Load(&dstWedgeTaken) != 0
}

// dstWedgeTakenRow is one row of the captured block, in slot order. The GoDES
// side sorts it for the record.
//
//go:linkname dstWedgeTakenRow
func dstWedgeTakenRow(i uint32) (goid uint64, node uint32, reason, status uint8, blockedNs, blockedAtNs int64, spawnPC, blockPC uintptr) {
	if i >= atomic.Load(&dstWedgeTakenN) || i >= dstWedgeSnapRows {
		return
	}
	r := &dstWedgeTakenRows[i]
	return r.goid, r.node, r.reason, r.status, r.blockedNs, r.blockedAtNs, r.spawnPC, r.blockPC
}

// dstWedgeWaitReason renders a captured wait reason with the runtime's own
// table, so the record names exactly what gopark was told.
//
//go:linkname dstWedgeWaitReason
func dstWedgeWaitReason(reason uint32) string {
	if reason > 255 {
		return ""
	}
	return waitReason(uint8(reason)).String()
}

// dstWedgeStatusName renders a captured status.
//
//go:linkname dstWedgeStatusName
func dstWedgeStatusName(status uint32) string {
	switch status {
	case dstWedgeStatusWaiting:
		return "waiting"
	case dstWedgeStatusRunnable:
		return "runnable"
	case dstWedgeStatusRunning:
		return "running"
	case dstWedgeStatusSyscall:
		return "syscall"
	}
	return ""
}
