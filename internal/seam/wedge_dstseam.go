//go:build dstseam

package seam

import (
	"time"
	_ "unsafe" // for go:linkname
)

// The runtime's wedge table and captured block (runtime/zz_seam_wedge.go).

//go:linkname dstWedgeAt runtime.dstWedgeTakenAt
func dstWedgeAt() (kind uint32, nowNs int64, n, overflow uint32, ok bool)

//go:linkname dstWedgeRow runtime.dstWedgeTakenRow
func dstWedgeRow(i uint32) (goid uint64, node uint32, reason, status uint8, blockedNs, blockedAtNs int64, spawnPC, blockPC uintptr)

//go:linkname dstWedgeTake runtime.dstWedgeLive
func dstWedgeTake() bool

//go:linkname dstWedgeClear runtime.dstWedgeReset
func dstWedgeClear()

//go:linkname dstWedgeReasonName runtime.dstWedgeWaitReason
func dstWedgeReasonName(reason uint32) string

//go:linkname dstWedgeStateName runtime.dstWedgeStatusName
func dstWedgeStateName(status uint32) string

func wedgeAtDeadlock() (WedgeCapture, bool) {
	return wedgeTake(func(kind WedgeKind) bool {
		return kind == WedgeDeadlock || kind == WedgeDeadlockMainExited
	})
}

func wedgeLive() (WedgeCapture, bool) {
	if !dstWedgeTake() {
		return WedgeCapture{}, false
	}
	return wedgeTake(func(kind WedgeKind) bool { return kind == WedgeBudget })
}

func wedgeTake(want func(WedgeKind) bool) (WedgeCapture, bool) {
	kind, nowNs, n, overflow, ok := dstWedgeAt()
	if !ok || !want(WedgeKind(kind)) {
		return WedgeCapture{}, false
	}
	out := WedgeCapture{
		Kind:     WedgeKind(kind),
		Now:      time.Duration(nowNs),
		Overflow: overflow,
	}
	out.Rows = make([]WedgeRow, 0, n)
	for i := uint32(0); i < n; i++ {
		goid, node, reason, status, blockedNs, blockedAtNs, spawnPC, blockPC := dstWedgeRow(i)
		out.Rows = append(out.Rows, WedgeRow{
			Goroutine: goid,
			Node:      node,
			Reason:    reason,
			Status:    status,
			Blocked:   time.Duration(blockedNs),
			BlockedAt: time.Duration(blockedAtNs),
			SpawnPC:   spawnPC,
			BlockPC:   blockPC,
		})
	}
	return out, true
}

func wedgeReset() { dstWedgeClear() }

func wedgeReason(reason uint32) string { return dstWedgeReasonName(reason) }

func wedgeStatusName(status uint32) string { return dstWedgeStateName(status) }
