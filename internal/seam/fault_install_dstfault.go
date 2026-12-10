//go:build dstfault

package seam

import _ "unsafe" // for go:linkname

// MaxFaultSlots mirrors the runtime's window capacity. More declared faults
// than the machine plane can hold is an error, never a silent truncation.
const MaxFaultSlots = 16

// FaultSlot mirrors the patched runtime's dstFaultSlot field for field. Every
// field is uint64 so the two sides cannot disagree about padding: a linknamed
// call carries a memory layout, not a type.
type FaultSlot struct {
	Kind     uint64
	StartMs  uint64
	EndMs    uint64
	Scale    uint64 // magnitude permille, or the share of decisions for a selective kind
	NameHash uint64 // faults.CoinName(site, kind, key)
	NodeHash uint64 // faults.NodeHash(node); 0 is untargeted
}

//go:linkname dstFaultRegister runtime.dstFaultRegister
func dstFaultRegister(slots *[MaxFaultSlots]FaultSlot, n uint32, seed, actor uint64, draw func(nameHash, seed, ord uint64) uint64)

//go:linkname dstFaultNodeNameSet runtime.dstFaultNodeNameSet
func dstFaultNodeNameSet(index uint32, name string)

//go:linkname dstFaultWindowStats runtime.dstFaultWindowStats
func dstFaultWindowStats(i uint32) (reached uint32, fired uint64)

//go:linkname dstFaultStats runtime.dstFaultStats
func dstFaultStats() (armed, reached, fired uint64)

//go:linkname dstFaultNow runtime.dstFaultClock
func dstFaultNow() int64

//go:linkname dstFaultBaseN runtime.dstFaultBaseN
func dstFaultBaseN() int64

//go:linkname dstFaultInit runtime.dstFaultInit
func dstFaultInit()

//go:linkname dstNodeFreeze runtime.dstNodeFreeze
func dstNodeFreeze(index uint32)

//go:linkname dstNodeThaw runtime.dstNodeThaw
func dstNodeThaw(index uint32)

//go:linkname dstFaultIORegister runtime.dstFaultIORegister
func dstFaultIORegister(fn func(op uint32, n int, now int64) error)

// InstallFaults registers the machine plane's windows. False means this build
// has no fault seam to install onto.
func InstallFaults(slots *[MaxFaultSlots]FaultSlot, n uint32, seed, actor uint64, draw func(nameHash, seed, ord uint64) uint64) bool {
	dstFaultRegister(slots, n, seed, actor, draw)
	return true
}

// UninstallFaults is an empty table, which the runtime reads as "no windows":
// every hook is then the exact identity.
func UninstallFaults() bool { return InstallFaults(nil, 0, 0, 0, nil) }

// FaultStats reads the runtime's own engagement record -- the numbers the
// windows and decisions accumulated there, not a copy kept here.
func FaultStats() (armed, reached, fired uint64) { return dstFaultStats() }

// FaultNowNanos is the runtime's current clock.
func FaultNowNanos() int64 { return dstFaultNow() }

// FaultBaseNanos is the runtime's clock at the instant it first saw the bubble.
func FaultBaseNanos() int64 { return dstFaultBaseN() }

// InitFaultBase makes the runtime adopt its fault-clock origin now and returns
// it. A node director calls this before scheduling its windows, so the pause
// bit and the director's timers share one origin; without it the origin would
// be the first unrelated fault hook.
func InitFaultBase() int64 {
	dstFaultInit()
	return dstFaultBaseN()
}

// NodeFreeze stops the runtime from running index's goroutines until NodeThaw.
// It reports false when this build has no fault seam.
func NodeFreeze(index uint32) bool {
	dstNodeFreeze(index)
	return true
}

// NodeThaw clears index's frozen state and makes every goroutine it held
// runnable. It reports false when this build has no fault seam.
func NodeThaw(index uint32) bool {
	dstNodeThaw(index)
	return true
}

// installFaultNodeName binds a node index to its name's hash in the runtime,
// so a targeted window can compare against the calling goroutine's node without
// carrying a string into a hook.
func installFaultNodeName(index uint32, name string) { dstFaultNodeNameSet(index, name) }

// FaultWindowStats is one installed window's own engagement counters. reached is
// false when the window never observed its target.
func FaultWindowStats(i uint32) (reached bool, fired uint64) {
	r, f := dstFaultWindowStats(i)
	return r != 0, f
}

// RegisterFaultIO registers (or clears) the I/O fault action.
func RegisterFaultIO(fn func(op uint32, n int, now int64) error) { dstFaultIORegister(fn) }
