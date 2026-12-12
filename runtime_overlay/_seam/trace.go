package runtime

import _ "unsafe" // for go:linkname

const dstTraceBuf = 262144

var (
	dstTraceOn     uint32 = 1
	dstTraceCount  uint64
	dstTraceHash   uint64 = 0xcbf29ce484222325
	dstTraceKind   [dstTraceBuf]uint8
	dstTraceActor  [dstTraceBuf]uint64
	dstTraceGoid   [dstTraceBuf]uint64
	dstTraceParent [dstTraceBuf]uint64
)

//go:linkname dstTraceEnable
func dstTraceEnable(on uint32) { dstTraceOn = on }

//go:linkname dstTraceReset
func dstTraceReset() { dstTraceCount, dstTraceHash = 0, 0xcbf29ce484222325 }

//go:linkname dstTraceStats
func dstTraceStats() (uint64, uint64) { return dstTraceCount, dstTraceHash }

//go:linkname dstTraceAt
func dstTraceAt(i uint64) (uint8, uint64, uint64, uint64) {
	if i >= dstTraceBuf {
		return 0, 0, 0, 0
	}
	return dstTraceKind[i], dstTraceActor[i], dstTraceGoid[i], dstTraceParent[i]
}

//go:nosplit
func dstTraceEvent(kind uint8, actor, goid, parent uint64) {
	if dstTraceOn == 0 {
		return
	}
	n := dstTraceCount
	if n < dstTraceBuf {
		dstTraceKind[n], dstTraceActor[n], dstTraceGoid[n] = kind, actor, goid
		dstTraceParent[n] = parent
	}
	dstTraceCount = n + 1
	h := dstTraceHash
	h = (h ^ uint64(kind)) * 0x100000001b3
	h = (h ^ actor) * 0x100000001b3
	h = (h ^ goid) * 0x100000001b3
	dstTraceHash = h
}

const (
	dstTraceSpawn uint8 = 1
	dstTraceReady uint8 = 2
	dstTracePark  uint8 = 3
)

//go:nosplit
func dstDrawPure(actor uint64, site, ordinal uint32) uint64 {
	return dstMix(actor ^ (uint64(site)+1)*0x9E3779B97F4A7C15 ^ (uint64(ordinal)+1)*0xD1B54A32D192ED03)
}

// dstDraw is the one decision primitive. It is a pure function of the actor,
// the site and the draw's ordinal, which is what lets a run be replayed by
// rerunning it: no decision table is recorded, and none can be forced.
//
//go:linkname dstDraw
//go:nosplit
func dstDraw(actor uint64, site, ordinal uint32) uint64 {
	dstReachCount(actor, site)
	return dstDrawPure(actor, site, ordinal)
}
