//go:build dstseam || dstseed

package seam

import _ "unsafe" // for go:linkname

//go:linkname dstSchedCap runtime.dstSchedCap
func dstSchedCap() (nodes, buckets uint32, bucketNs int64)

//go:linkname dstSchedNodeAt runtime.dstSchedNodeAt
func dstSchedNodeAt(i uint32) (seen uint32, last int32, folded uint64)

//go:linkname dstSchedBucketAt runtime.dstSchedBucketAt
func dstSchedBucketAt(node, bucket uint32) (runnable, stamped, chanW, selectW, mutexW, netW, timerW, otherW, timers uint32)

//go:linkname dstSchedWaitMark runtime.dstSchedWaitMark
func dstSchedWaitMark(kind uint32)

func markWait(k WaitKind) { dstSchedWaitMark(uint32(k) + 1) }

func goroutineSnapshot() (SchedLedger, bool) {
	nodes, buckets, bucketNs := dstSchedCap()
	l := SchedLedger{Buckets: int(buckets), BucketNs: bucketNs}
	for i := uint32(0); i < nodes; i++ {
		seen, last, folded := dstSchedNodeAt(i)
		l.Folded = folded
		if seen == 0 || last < 0 {
			continue
		}
		n := SchedNode{
			Index:      i,
			LastBucket: int(last),
			Runnable:   make([]uint32, int(last)+1),
			Wait:       make([][WaitKinds]uint32, int(last)+1),
			Timers:     make([]uint32, int(last)+1),
		}
		var wait [WaitKinds]uint32
		for b := uint32(0); b <= uint32(last); b++ {
			runnable, stamped, chanW, selectW, mutexW, netW, timerW, otherW, timers := dstSchedBucketAt(i, b)
			if stamped != 0 {
				wait = [WaitKinds]uint32{chanW, selectW, mutexW, netW, timerW, otherW}
			}
			n.Runnable[b] = runnable
			n.Wait[b] = wait
			n.Timers[b] = timers
		}
		l.Nodes = append(l.Nodes, n)
	}
	return l, true
}
