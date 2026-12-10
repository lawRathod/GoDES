//go:build dstseed && faultcheck

package overlaycheck

import _ "unsafe" // for go:linkname

//go:linkname dstFaultStats runtime.dstFaultStats
func dstFaultStats() (armed, reached, fired uint64)

//go:linkname dstFaultCfg runtime.dstFaultCfg
func dstFaultCfg() (nwins uint32, clockPermille, deadlinePermille, lostWakePermille, strandPermille, skewOffsetMs uint64)

//go:linkname dstFaultAt runtime.dstFaultAt
func dstFaultAt(i uint64) (kind uint32, at int64, actor, ordinal uint64)

//go:linkname dstFaultRecCount runtime.dstFaultRecCount
func dstFaultRecCount() uint64

//go:linkname dstFaultRecCapN runtime.dstFaultRecCapN
func dstFaultRecCapN() uint64

//go:linkname dstFaultBaseN runtime.dstFaultBaseN
func dstFaultBaseN() int64

//go:linkname dstFaultReset runtime.dstFaultReset
func dstFaultReset()

//go:linkname dstFaultNodeNameSet runtime.dstFaultNodeNameSet
func dstFaultNodeNameSet(index uint32, name string)

//go:linkname dstFaultWindowStats runtime.dstFaultWindowStats
func dstFaultWindowStats(i uint32) (reached uint32, fired uint64)

//go:linkname dstNodeFreeze runtime.dstNodeFreeze
func dstNodeFreeze(index uint32)

//go:linkname dstNodeThaw runtime.dstNodeThaw
func dstNodeThaw(index uint32)

//go:linkname dstIORead runtime.dstIORead
func dstIORead() uint64

//go:linkname dstTrapRead runtime.dstTrapRead
func dstTrapRead() uint64
