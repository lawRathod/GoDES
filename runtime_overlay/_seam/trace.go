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

const dstReplayCap = 262144

type dstReplayEntry struct {
	actor   uint64
	site    uint32
	ordinal uint32
	value   uint64
}

var (
	dstReplay     [dstReplayCap]dstReplayEntry
	dstReplayN    uint64
	dstReplayOver uint64
	dstReplayMode uint32 = 1
	dstReplayHit  uint64
	dstReplayMiss uint64
)

//go:linkname dstReplayEnable
func dstReplayEnable(mode uint32) { dstReplayMode = mode }

//go:linkname dstReplayReset
func dstReplayReset() { dstReplayN, dstReplayOver, dstReplayHit, dstReplayMiss = 0, 0, 0, 0 }

//go:linkname dstReplayStats
func dstReplayStats() (uint64, uint64, uint64) { return dstReplayN, dstReplayHit, dstReplayMiss }

//go:linkname dstReplayOverflow
func dstReplayOverflow() uint64 { return dstReplayOver }

//go:linkname dstReplayAdd
func dstReplayAdd(actor uint64, site, ordinal uint32, value uint64) {
	if dstReplayN >= dstReplayCap {
		dstReplayOver++
		return
	}
	i := dstReplaySlot(actor, site, ordinal)
	for p := uint64(0); p < dstReplayCap; p++ {
		e := &dstReplay[(i+p)%dstReplayCap]
		if e.value == 0 && e.actor == 0 && e.site == 0 && e.ordinal == 0 {
			*e = dstReplayEntry{actor, site, ordinal, value}
			dstReplayN++
			return
		}
	}
	dstReplayOver++
}

//go:linkname dstReplayAt
func dstReplayAt(i uint64) (uint64, uint32, uint32, uint64) {
	if i >= dstReplayCap {
		return 0, 0, 0, 0
	}
	e := dstReplay[i]
	return e.actor, e.site, e.ordinal, e.value
}

//go:linkname dstReplayCapN
func dstReplayCapN() uint64 { return dstReplayCap }

//go:nosplit
func dstReplaySlot(actor uint64, site, ordinal uint32) uint64 {
	return dstMix(actor^(uint64(site)+1)*0x9E3779B97F4A7C15^(uint64(ordinal)+1)*0xD1B54A32D192ED03) % dstReplayCap
}

//go:nosplit
func dstReplayLookup(actor uint64, site, ordinal uint32) (uint64, bool) {
	i := dstReplaySlot(actor, site, ordinal)
	for p := uint64(0); p < 16; p++ {
		e := &dstReplay[(i+p)%dstReplayCap]
		if e.value == 0 && e.actor == 0 && e.site == 0 && e.ordinal == 0 {
			return 0, false
		}
		if e.actor == actor && e.site == site && e.ordinal == ordinal {
			return e.value, true
		}
	}
	return 0, false
}

//go:nosplit
func dstDrawPure(actor uint64, site, ordinal uint32) uint64 {
	return dstMix(actor ^ (uint64(site)+1)*0x9E3779B97F4A7C15 ^ (uint64(ordinal)+1)*0xD1B54A32D192ED03)
}

//go:linkname dstDraw
//go:nosplit
func dstDraw(actor uint64, site, ordinal uint32) uint64 {
	dstReachCount(actor, site)
	v := dstDrawPure(actor, site, ordinal)
	switch dstReplayMode {
	case 1:
		dstReplayAdd(actor, site, ordinal, v)
	case 2:
		if rv, ok := dstReplayLookup(actor, site, ordinal); ok {
			dstReplayHit++
			return rv
		}
		dstReplayMiss++
	}
	return v
}
