package poll

import _ "unsafe" // for go:linkname

const (
	dstIOOpRead uint32 = 1 + iota
	dstIOOpPread
	dstIOOpWrite
	dstIOOpPwrite
	dstIOOpFsync
)

//go:linkname dstIOFault runtime.dstIOFault
func dstIOFault(op uint32, fd int32, n int) error

//go:linkname dstIOBegin runtime.dstIOBegin
func dstIOBegin(op uint32, fd int32, n int, raw bool) error

//go:linkname dstIOEnd runtime.dstIOEnd
func dstIOEnd()
