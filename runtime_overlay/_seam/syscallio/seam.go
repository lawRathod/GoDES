package syscall

import _ "unsafe" // for go:linkname

const dstIOOpFsync uint32 = 5

//go:linkname dstIOFaultSys runtime.dstIOFaultSys
func dstIOFaultSys(op uint32, fd int32, n int) error

//go:linkname dstIOEnd runtime.dstIOEnd
func dstIOEnd()

//go:linkname dstTrapHook runtime.dstTrapHook
func dstTrapHook(trap uintptr, a1 uintptr) int32
