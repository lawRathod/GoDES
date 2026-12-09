//go:build dstseed

package overlaycheck

import _ "unsafe" // for go:linkname

// The syscall seam's node declarations. They are push-linknamed in
// runtime_overlay/_seam/syscallvirt/syscall.go, so a check build with the
// overlay can drive them without importing package syscall's unexported API.

//go:linkname dstNodeDeclare syscall.dstNodeDeclare
func dstNodeDeclare(index uint32, name string)

//go:linkname dstNodeValues syscall.dstNodeValues
func dstNodeValues(index uint32, pid, ppid, tid, uid, euid, gid, egid int)

//go:linkname dstNodeEnvSet syscall.dstNodeEnvSet
func dstNodeEnvSet(index uint32, key, value string)

//go:linkname dstNodeEnvReset syscall.dstNodeEnvReset
func dstNodeEnvReset(index uint32)

//go:linkname dstNodeSeamReset syscall.dstNodeReset
func dstNodeSeamReset()

//go:linkname dstSyscallStats syscall.dstSyscallSnapshot
func dstSyscallStats() (virtualised, unknown, overflow uint64)

//go:linkname dstSyscallAt syscall.dstSyscallTableAt
func dstSyscallAt(i uint32) (nr uintptr, count uint64)

//go:linkname dstSyscallSeamCap syscall.dstSyscallTableCap
func dstSyscallSeamCap() uint32
