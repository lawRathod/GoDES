package runtime

import _ "unsafe" // for go:linkname

// The schedule trace keeps three things, all bounded:
//
//   - the first dstTraceBuf events verbatim, as before;
//   - a rolling tail of the last dstTraceTailCap events, so a divergence at
//     the end of a long trace is still named by index, kind, goroutine and
//     site;
//   - a hash chain checkpointed every dstTraceStride events, so a divergence
//     in the unretained middle is at least bounded to one checkpoint interval
//     and replay can say where it starts.
const (
	dstTraceBuf      = 262144
	dstTraceTailCap  = 65536
	dstTraceStride   = 4096
	dstTraceCheckCap = 16384 // 67,108,864 events of checkpoint chain
)

var (
	dstTraceOn         uint32 = 1
	dstTraceCount      uint64
	dstTraceHash       uint64 = 0xcbf29ce484222325
	dstTraceKind       [dstTraceBuf]uint8
	dstTraceActor      [dstTraceBuf]uint64
	dstTraceGoid       [dstTraceBuf]uint64
	dstTraceParent     [dstTraceBuf]uint64
	dstTraceTailKind   [dstTraceTailCap]uint8
	dstTraceTailActor  [dstTraceTailCap]uint64
	dstTraceTailGoid   [dstTraceTailCap]uint64
	dstTraceTailParent [dstTraceTailCap]uint64
	dstTraceCheck      [dstTraceCheckCap]uint64
	dstTraceChecks     uint64
)

//go:linkname dstTraceEnable
func dstTraceEnable(on uint32) { dstTraceOn = on }

//go:linkname dstTraceReset
func dstTraceReset() {
	dstTraceCount, dstTraceHash, dstTraceChecks = 0, 0xcbf29ce484222325, 0
	dstBranchLen, dstBranchNext, dstBranchKey = 0, 0, 0
}

// A branch path perturbs a run from a moment on. Point i says: once the trace
// has recorded dstBranchAt[i] events, fold dstBranchSalt[i] into the key every
// later dstDraw mixes into its actor. Events before the first point are made
// by unsalted draws, so a branch reproduces its parent's prefix exactly; the
// checkpoint chain is how a caller proves that. The key is a pure function of
// the points reached, so a branch is still replayed by rerunning it.
const dstBranchCap = 16

var (
	dstBranchAt   [dstBranchCap]uint64
	dstBranchSalt [dstBranchCap]uint64
	dstBranchLen  uint32
	dstBranchNext uint32
	dstBranchKey  uint64
)

// dstBranchArm installs a branch path for the trace that dstTraceReset just
// started. Points must be strictly increasing and non-zero; the caller checks.
// It reports false when the path is longer than the runtime keeps.
//
//go:linkname dstBranchArm
func dstBranchArm(at, salt []uint64) bool {
	if len(at) != len(salt) || len(at) > dstBranchCap {
		return false
	}
	dstBranchLen, dstBranchNext, dstBranchKey = uint32(len(at)), 0, 0
	for i := range at {
		dstBranchAt[i], dstBranchSalt[i] = at[i], salt[i]
	}
	return true
}

// dstBranchState is the key draws currently mix in (0 before the first point)
// and how many points the trace has reached.
//
//go:linkname dstBranchState
//go:nosplit
func dstBranchState() (key uint64, reached uint32) { return dstBranchKey, dstBranchNext }

//go:nosplit
func dstBranchAdvance(count uint64) {
	for dstBranchNext < dstBranchLen && count >= dstBranchAt[dstBranchNext] {
		k := dstMix(dstBranchKey ^ dstBranchSalt[dstBranchNext])
		if k == 0 {
			k = 1
		}
		dstBranchKey = k
		dstBranchNext++
	}
}

//go:linkname dstTraceStats
func dstTraceStats() (uint64, uint64) { return dstTraceCount, dstTraceHash }

//go:linkname dstTraceStored
func dstTraceStored() (count, prefix, tailStart uint64) {
	count = dstTraceCount
	prefix = count
	if prefix > dstTraceBuf {
		prefix = dstTraceBuf
	}
	tailStart = count
	if count > dstTraceBuf {
		// The ring covers the last dstTraceTailCap events. When that reaches
		// into the prefix the two ranges meet, so every event is retained.
		tailStart = count - dstTraceTailCap
		if tailStart < dstTraceBuf {
			tailStart = dstTraceBuf
		}
	}
	return count, prefix, tailStart
}

//go:linkname dstTraceAt
func dstTraceAt(i uint64) (uint8, uint64, uint64, uint64) {
	if i < dstTraceBuf && i < dstTraceCount {
		return dstTraceKind[i], dstTraceActor[i], dstTraceGoid[i], dstTraceParent[i]
	}
	if dstTraceCount > dstTraceBuf {
		start := dstTraceCount - dstTraceTailCap
		if i >= start && i < dstTraceCount {
			slot := i % dstTraceTailCap
			return dstTraceTailKind[slot], dstTraceTailActor[slot], dstTraceTailGoid[slot], dstTraceTailParent[slot]
		}
	}
	return 0, 0, 0, 0
}

//go:linkname dstTraceCheckStats
func dstTraceCheckStats() uint64 { return dstTraceChecks }

//go:linkname dstTraceCheckAt
func dstTraceCheckAt(i uint64) uint64 {
	if i >= dstTraceChecks {
		return 0
	}
	return dstTraceCheck[i]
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
	slot := n % dstTraceTailCap
	dstTraceTailKind[slot], dstTraceTailActor[slot], dstTraceTailGoid[slot] = kind, actor, goid
	dstTraceTailParent[slot] = parent
	dstTraceCount = n + 1
	if dstBranchNext < dstBranchLen {
		dstBranchAdvance(n + 1)
	}
	h := dstTraceHash
	h = (h ^ uint64(kind)) * 0x100000001b3
	h = (h ^ actor) * 0x100000001b3
	h = (h ^ goid) * 0x100000001b3
	dstTraceHash = h
	if (n+1)%dstTraceStride == 0 {
		c := n / dstTraceStride
		if c < dstTraceCheckCap {
			dstTraceCheck[c] = h
			dstTraceChecks = c + 1
		}
	}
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
// the site, the draw's ordinal and the branch key, which is what lets a run be
// replayed by rerunning it: no decision table is recorded, and none can be
// forced. The key is 0 unless a branch path has reached its first point.
//
//go:linkname dstDraw
//go:nosplit
func dstDraw(actor uint64, site, ordinal uint32) uint64 {
	dstReachCount(actor, site)
	return dstDrawPure(actor^dstBranchKey, site, ordinal)
}
