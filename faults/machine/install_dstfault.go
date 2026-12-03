//go:build dstfault

package machine

import _ "unsafe" // for go:linkname

//go:linkname dstFaultRegister runtime.dstFaultRegister
func dstFaultRegister(slots *[maxSlots]slot, n uint32, seed, actor uint64, draw func(nameHash, seed, ord uint64) uint64)

//go:linkname dstFaultStats runtime.dstFaultStats
func dstFaultStats() (armed, reached, fired uint64)

//go:linkname dstFaultNow runtime.dstFaultClock
func dstFaultNow() int64

//go:linkname dstFaultBaseN runtime.dstFaultBaseN
func dstFaultBaseN() int64

func nowNanos() int64  { return dstFaultNow() }
func baseNanos() int64 { return dstFaultBaseN() }

//go:linkname dstFaultIORegister runtime.dstFaultIORegister
func dstFaultIORegister(fn func(op uint32, n int, now int64) error)

// ioInstall registers (or clears) the I/O fault action.
func ioInstall(fn func(op uint32, n int, now int64) error) { dstFaultIORegister(fn) }

func install(slots *[maxSlots]slot, n uint32, seed, actor uint64, draw func(nameHash, seed, ord uint64) uint64) bool {
	dstFaultRegister(slots, n, seed, actor, draw)
	return true
}

// stats reads the runtime's own engagement record -- the numbers the windows and decisions
// accumulated there, not a copy kept here.
func stats() (armed, reached, fired uint64) { return dstFaultStats() }

// uninstall is an empty table, which the runtime reads as "no windows": every hook is then the
// exact identity.
func uninstall() bool { return install(nil, 0, 0, 0, nil) }
