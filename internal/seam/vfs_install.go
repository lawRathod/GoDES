//go:build dstseam || dstseed

package seam

import _ "unsafe" // for go:linkname

// The runtime half is runtime_overlay/_seam/vfs/runtime.go. The dstseed tag is included because
// the overlay contract suite builds with it and routes its own probes through package vfs.

//go:linkname dstVFSRegister runtime.dstVFSRegister
func dstVFSRegister(fn VFSHandler)

//go:linkname dstVFSFdMark runtime.dstVFSFdMark
func dstVFSFdMark(fd int, on bool) bool

//go:linkname dstVFSProcDirRegister runtime.dstVFSProcDirRegister
func dstVFSProcDirRegister(fn VFSProcDirHandler)

// RegisterVFS installs fn as the runtime's file-operation handler; nil removes it and forgets
// every marked descriptor. It reports false in a build with no vfs seam.
func RegisterVFS(fn VFSHandler) bool {
	dstVFSRegister(fn)
	return true
}

// RegisterVFSProcDir installs fn as the listing reader for a synthetic /proc directory
// descriptor. It reports false in a build with no vfs seam.
func RegisterVFSProcDir(fn VFSProcDirHandler) bool {
	dstVFSProcDirRegister(fn)
	return true
}

// MarkVFSFD marks fd as a routed descriptor, or clears the mark. It reports false when fd is past
// the runtime's table, so the caller must not hand that descriptor out.
func MarkVFSFD(fd int, on bool) bool { return dstVFSFdMark(fd, on) }

//go:linkname dstVFSReadlinkRegister runtime.dstVFSReadlinkRegister
func dstVFSReadlinkRegister(fn VFSReadlinkHandler)

// RegisterVFSReadlink installs fn as the runtime's readlink handler; nil removes it. It reports
// false in a build with no vfs seam.
func RegisterVFSReadlink(fn VFSReadlinkHandler) bool {
	dstVFSReadlinkRegister(fn)
	return true
}
