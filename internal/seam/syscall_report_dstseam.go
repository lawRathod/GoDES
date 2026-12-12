//go:build dstseam || dstseed

package seam

import (
	"sort"

	_ "unsafe" // for go:linkname
)

// Package syscall's report functions are push-linknamed in the overlay module
// (runtime_overlay/_seam/syscallvirt/syscall.go). The dstseed tag is included
// because the overlay contract suite uses it without dstseam, and its probe
// record must exercise the same report a bench writes.

//go:linkname dstSyscallSnapshot syscall.dstSyscallSnapshot
func dstSyscallSnapshot() (virtualised, unknown, overflow uint64)

//go:linkname dstSyscallAddressSpaceCount syscall.dstSyscallAddressSpaceCount
func dstSyscallAddressSpaceCount() uint64

//go:linkname dstSyscallTableAt syscall.dstSyscallTableAt
func dstSyscallTableAt(i uint32) (nr uintptr, count uint64)

//go:linkname dstSyscallTableCap syscall.dstSyscallTableCap
func dstSyscallTableCap() uint32

//go:linkname dstSyscallReset syscall.dstSyscallReset
func dstSyscallReset()

// SyscallReset zeroes the counters. The runner calls it at the start of every
// arm, so one arm's syscalls never appear in the next arm's record.
func SyscallReset() { dstSyscallReset() }

// SyscallSnapshot reads the current counters. It returns nil when the run made
// no raw syscall and the seam answered none, so a quiet record does not grow a
// block that says nothing.
func SyscallSnapshot() *SyscallStats {
	virtualised, unknown, overflow := dstSyscallSnapshot()
	addressSpace := dstSyscallAddressSpaceCount()
	if virtualised == 0 && unknown == 0 && overflow == 0 && addressSpace == 0 {
		return nil
	}
	stats := &SyscallStats{Virtualised: virtualised, Unknown: unknown, Overflow: overflow, RuntimeMemory: addressSpace}
	for i := uint32(0); i < dstSyscallTableCap(); i++ {
		nr, count := dstSyscallTableAt(i)
		if count != 0 {
			stats.ByNumber = append(stats.ByNumber, SyscallCount{Number: nr, Count: count})
		}
	}
	sort.Slice(stats.ByNumber, func(i, j int) bool { return stats.ByNumber[i].Number < stats.ByNumber[j].Number })
	return stats
}
