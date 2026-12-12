//go:build dstseed

package overlaycheck

import _ "unsafe" // for go:linkname

// The goroutine ledger (runtime_overlay/_seam/sched.go). A bucket's runnable
// cell is the most goroutines that were runnable in it; the wait cells are
// the blocked counts at the last status transition in the bucket, stamped so a
// reader can carry them forward.
//
//go:linkname dstSchedNodeAt runtime.dstSchedNodeAt
func dstSchedNodeAt(i uint32) (seen uint32, last int32, folded uint64)

//go:linkname dstSchedBucketAt runtime.dstSchedBucketAt
func dstSchedBucketAt(node, bucket uint32) (runnable, stamped, chanW, selectW, mutexW, netW, timerW, otherW, timers uint32)

//go:linkname dstSchedWaitMark runtime.dstSchedWaitMark
func dstSchedWaitMark(kind uint32)
