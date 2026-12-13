package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// A bubble owns its allocation arena and its mcentral lists. The host heap is
// left exactly where the launcher put it: pre-bubble spans stay in the ordinary
// mcentrals, and a sweep never hands one to a bubble.
//
// The arena is reserved in mallocinit, before user code can change the live
// set. It is mapped in chunks as the bubble allocates. Its spans are normal
// entries in mheap.allspans and mheap.heapArenas, so the marker scans them; the
// only non-stock part is their free path, which returns a span to the bubble
// lists instead of mheap.freeSpan.
//
// One process normally runs one godes seed and therefore one bubble. Sequential
// bubbles reuse one arena only when the previous bubble's spans are all free;
// see dstBubbleStart. A bubble object that is reachable from a later bubble or
// from host code keeps its arena segment alive.

const (
	dstBubbleArenaBytes = uintptr(1 << 30) // virtual; mapped on demand
	dstBubbleMapChunk   = uintptr(1 << 20)
	dstBubbleMaxLarge   = 64
)

var (
	dstBubbleBase     uintptr
	dstBubbleEnd      uintptr
	dstBubbleNext     uintptr
	dstBubbleMapped   uintptr
	dstBubbleID       uint64
	dstBubbleCache    *mcache
	dstBubbleCentral  [numSpanClasses]mcentral
	dstBubbleLarge    [dstBubbleMaxLarge]*mspan
	dstBubbleLargeN   int
	dstBubbleStarted  uint32
	dstBubbleFreed    uint64
	dstBubblePagesOn uint32
)

var dstBubbleArenaHint arenaHint
var dstBubbleArenaList *arenaHint

// dstBubbleArenaInit reserves the arena at a seed-derived address. It runs
// after mheap_.init and before any user allocation. The hint is deliberately
// not h.arenaHints: the normal heap must not consume this range, and the
// bubble allocator wants a fixed base rather than the next heap hint.
func dstBubbleArenaInit() {
	draw := dstDraw(dstSeedState, dstSiteHeap, 1)
	base := uintptr(0x0000100000000000) + uintptr(draw&0x3ff)<<26
	dstBubbleArenaHint.addr = base
	dstBubbleArenaList = &dstBubbleArenaHint

	lock(&mheap_.lock)
	v, size := mheap_.sysAlloc(dstBubbleArenaBytes, &dstBubbleArenaList, &mheap_.heapArenas)
	if v == nil {
		unlock(&mheap_.lock)
		return
	}
	dstBubbleBase = uintptr(v)
	dstBubbleEnd = dstBubbleBase + size
	dstBubbleNext = dstBubbleBase
	dstBubbleMapped = dstBubbleBase
	// Do not touch the ordinary page allocator here: mallocinit runs before
	// the launcher's pre-bubble allocations, and adding this range would move
	// their addresses. The bubble marks the range unavailable on its first
	// start, after the pre-bubble world is complete.
	for i := range dstBubbleCentral {
		dstBubbleCentral[i].init(spanClass(i))
		dstBubbleCentral[i].bubble = true
	}
	unlock(&mheap_.lock)
}

// dstBubbleStart gives the bubble its own allocator state. It runs before
// gp.bubble is assigned, so the host P's mcache is not adopted. A fresh mcache
// also means no pre-bubble span can be handed to a bubble allocation.
//
//go:linkname dstBubbleStart

func dstBubbleStart(id uint64) {
	if dstBubbleBase == 0 {
		throw("dstBubbleStart: no bubble arena")
	}
	if dstBubbleID == id && dstBubbleStarted != 0 {
		return
	}
	if dstBubblePagesOn == 0 {
		lock(&mheap_.lock)
		mheap_.pages.grow(dstBubbleBase, dstBubbleEnd-dstBubbleBase)
		mheap_.pages.allocRange(dstBubbleBase, (dstBubbleEnd-dstBubbleBase)/pageSize)
		dstBubblePagesOn = 1
		unlock(&mheap_.lock)
	}
	if dstBubbleStarted != 0 {
		// A later bubble starts from a known state only if no bubble object
		// survived the previous one. Flush its cache and collect before
		// deciding; a live host or cross-bubble pointer keeps the arena at its
		// current bump offset and is never overwritten.
		if dstBubbleCache != nil {
			dstBubbleCache.releaseAll()
		}
		GC()
		if dstBubbleNoLive() {
			dstBubbleReset()
		}
	}
	dstBubbleID = id
	dstBubbleCache = allocmcache()
	dstBubbleCache.bubble = true
	dstBubbleStarted = 1
}

// dstBubbleNoLive reports whether the previous bubble left no reachable object.
func dstBubbleNoLive() bool {
	lock(&mheap_.lock)
	defer unlock(&mheap_.lock)
	for _, s := range mheap_.allspans {
		if s.dstBubbleID != 0 && s.allocCount != 0 {
			return false
		}
	}
	return true
}

// dstBubbleReset retires the previous bubble's spans without returning their
// pages to the ordinary heap. The pages stay in the reserved arena, so the next
// bubble can carve the same addresses. No span with a live object may reach
// this function: dstBubbleStart calls it only after dstBubbleNoLive.
func dstBubbleReset() {
	lock(&mheap_.lock)
	for _, s := range mheap_.allspans {
		if s.dstBubbleID == 0 {
			continue
		}
		nbytes := s.npages * pageSize
		s.state.set(mSpanDead)
		mheap_.pagesInUse.Add(-s.npages)
		gcController.heapInUse.add(-int64(nbytes))
		stats := memstats.heapStats.acquire()
		atomic.Xaddint64(&stats.inHeap, -int64(nbytes))
		memstats.heapStats.release()
		s.dstBubbleID = 0
	}
	for i := range dstBubbleCentral {
		c := &dstBubbleCentral[i]
		for _, set := range []*spanSet{
			c.partialSwept(mheap_.sweepgen), c.partialUnswept(mheap_.sweepgen),
			c.fullSwept(mheap_.sweepgen), c.fullUnswept(mheap_.sweepgen),
		} {
			for set.pop() != nil {
			}
			set.reset()
		}
	}
	for i := range dstBubbleLarge {
		dstBubbleLarge[i] = nil
	}
	dstBubbleLargeN = 0
	dstBubbleFreed = 0
	dstBubbleNext = dstBubbleBase
	unlock(&mheap_.lock)
}

// dstBubbleCentralFor returns the mcentral table an mcache uses. A bubble
// mcache only ever sees the bubble table; a host mcache only sees the host
// table.
func dstBubbleCentralFor(c *mcache, spc spanClass) *mcentral {
	if c.bubble {
		return &dstBubbleCentral[spc]
	}
	return &mheap_.central[spc].mcentral
}

// dstBubbleMCache returns the bubble cache for a goroutine in a bubble. The
// current P's ordinary mcache stays with the host.
func dstBubbleMCache() *mcache {
	if dstBubbleStarted == 0 || dstBubbleCache == nil {
		return nil
	}
	gp := getg()
	if gp == nil || gp.bubble == nil || gp.bubble.id != dstBubbleID {
		return nil
	}
	return dstBubbleCache
}

// dstBubbleAllocTag is set while initSpan publishes a bubble span.
var dstBubbleAllocTag uint32

// allocBubbleSpan carves one span from the arena. It mirrors the accounting in
// mheap.allocSpan: the span is mapped first, then published in the arena map by
// initSpan, and its pages move from mapped memory into heapInUse. The arena was
// already marked allocated in the page allocator, so no free page is involved.
func (h *mheap) allocBubbleSpan(npages uintptr, spanclass spanClass) *mspan {
	nbytes := npages * pageSize
	var s *mspan
	var base uintptr

	if spanclass.sizeclass() == 0 {
		lock(&h.lock)
		for i := 0; i < dstBubbleLargeN; i++ {
			if dstBubbleLarge[i] != nil && dstBubbleLarge[i].npages == npages {
				s = dstBubbleLarge[i]
				dstBubbleLarge[i] = dstBubbleLarge[dstBubbleLargeN-1]
				dstBubbleLarge[dstBubbleLargeN-1] = nil
				dstBubbleLargeN--
				break
			}
		}
		unlock(&h.lock)
		if s != nil {
			s.dstBubbleID = uint32(dstBubbleID)
			s.needzero = 1
			s.specials = nil
			s.largeType = nil
			memclrNoHeapPointers(unsafe.Pointer(s.base()), nbytes)
			s.limit = s.base() + nbytes
			s.allocCount = 0
			s.freeindex = 0
			s.freeIndexForScan = 0
			s.allocCache = ^uint64(0)
			s.allocBits = s.gcmarkBits
			s.gcmarkBits = newMarkBits(uintptr(s.nelems))
			s.refillAllocCache(0)
			return s
		}
	}

	systemstack(func() {
		lock(&h.lock)
		if dstBubbleNext+nbytes > dstBubbleEnd {
			unlock(&h.lock)
			throw("bubble arena exhausted")
		}
		base = dstBubbleNext
		dstBubbleNext += nbytes
		s = h.allocMSpanLocked()
		unlock(&h.lock)
	})
	dstBubbleMap(base, nbytes)
	h.initSpan(s, spanAllocHeap, spanclass, base, npages, 0)
	if s.dstBubbleID != 0 && s.dstBubbleID != uint32(dstBubbleID) {
		throw("bubble span tag mismatch")
	}
	s.dstBubbleID = uint32(dstBubbleID)
	// A reset arena reuses mapped pages. initSpan's zeroedBase watermark is not
	// enough after a bubble has written them, so force the allocator to clear a
	// reused span before its first object is handed out.
	s.needzero = 1
	// sysMap put the chunk in heapReleased. Moving the span into heapInUse is
	// the same transition allocSpan makes when it consumes scavenged memory.
	gcController.heapReleased.add(-int64(nbytes))
	gcController.heapInUse.add(int64(nbytes))
	stats := memstats.heapStats.acquire()
	atomic.Xaddint64(&stats.inHeap, int64(nbytes))
	memstats.heapStats.release()
	return s
}

// dstBubbleMap maps enough of the reserved arena to cover [base, base+n). The
// reservation is virtual only until this point, so GOMEMLIMIT and RSS see the
// pages the bubble actually uses.
func dstBubbleMap(base, n uintptr) {
	end := base + n
	for dstBubbleMapped < end {
		next := dstBubbleMapped + dstBubbleMapChunk
		if next > dstBubbleEnd {
			next = dstBubbleEnd
		}
		sysMap(unsafe.Pointer(dstBubbleMapped), next-dstBubbleMapped, &gcController.heapReleased, "bubble arena")
		dstBubbleMapped = next
	}
}

// dstBubbleSweepPut returns a swept bubble span to the bubble table. It must
// never call mheap.freeSpan: the page allocator marked the arena unavailable
// and a free there would let the host reuse a bubble page.
func dstBubbleSweepPut(s *mspan) {
	dstBubbleFreed++
	spc := s.spanclass
	if spc.sizeclass() == 0 {
		if dstBubbleLargeN >= len(dstBubbleLarge) {
			return
		}
		dstBubbleLarge[dstBubbleLargeN] = s
		dstBubbleLargeN++
		return
	}
	if s.allocCount == s.nelems {
		dstBubbleCentral[spc].fullSwept(mheap_.sweepgen).push(s)
	} else {
		dstBubbleCentral[spc].partialSwept(mheap_.sweepgen).push(s)
	}
}

// dstBubbleEnsureSwept lets addfinalizer/addspecial act on a bubble span even
// when the ordinary sweep generation is between list sweeps. The span is either
// already swept or has exactly the unswept generation; no host span is affected.



func dstBubbleEnsureSwept(s *mspan) {
	sg := mheap_.sweepgen
	if atomic.Load(&s.sweepgen) == sg-2 {
		atomic.Store(&s.sweepgen, sg-1)
		sl := sweepLocked{s}
		sl.sweep(false)
	}
}

// dstBubbleNextSpan supplies the bubble half of the sweeper's work.
func dstBubbleNextSpan(spc spanClass, full bool) *mspan {
	c := &dstBubbleCentral[spc]
	if full {
		return c.fullUnswept(mheap_.sweepgen).pop()
	}
	return c.partialUnswept(mheap_.sweepgen).pop()
}

// dstBubbleSpanProbe reports the arena's bump offset and the number of spans
// the bubble has handed back to its own lists. It is test-facing and does not
// allocate.
//
//go:linkname dstBubbleSpanProbe
func dstBubbleSpanProbe() (used, freed uint64) {
	return uint64(dstBubbleNext - dstBubbleBase), dstBubbleFreed
}
