//go:build dstseed

package overlaycheck

import _ "unsafe" // for go:linkname

// The CPU ledger (runtime_overlay/_seam/cpu.go). Rates are picoseconds per
// unit; the classes are dispatch, syscall, byte and message, in that order.

const (
	cpuDispatch uint32 = iota
	cpuSyscall
	cpuByte
	cpuMessage
)

//go:linkname dstCPUSetRates runtime.dstCPUSetRates
func dstCPUSetRates(dispatch, syscall, perByte, message uint64)

//go:linkname dstCPUReset runtime.dstCPUReset
func dstCPUReset()

//go:linkname dstCPUChargeSelf runtime.dstCPUChargeSelf
func dstCPUChargeSelf(class uint32, units uint64)

//go:linkname dstCPUNodeAt runtime.dstCPUNodeAt
func dstCPUNodeAt(i uint32) (busy, dispatches, syscalls, bytes, messages uint64, maxRunnable uint32)

//go:linkname dstCPUTotals runtime.dstCPUTotals
func dstCPUTotals() (total, folded, foldedNode uint64)

//go:linkname dstCPUGoroutineAt runtime.dstCPUGoroutineAt
func dstCPUGoroutineAt(i uint32) (actor, busy uint64, live uint32)

//go:linkname dstCPUClockSet runtime.dstCPUClockSet
func dstCPUClockSet(on uint32)

//go:linkname dstCPUClockMode runtime.dstCPUClockMode
func dstCPUClockMode() uint32
