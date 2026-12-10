//go:build !dstfault

package seam

// MaxFaultSlots mirrors the runtime's window capacity; a stock build has no
// runtime slots to fill.
const MaxFaultSlots = 16

// FaultSlot mirrors the patched runtime's dstFaultSlot field for field.
type FaultSlot struct {
	Kind     uint64
	StartMs  uint64
	EndMs    uint64
	Scale    uint64
	NameHash uint64
	NodeHash uint64
}

// InstallFaults reports false on a stock build: this toolchain's runtime has no
// fault registration to install onto.
func InstallFaults(_ *[MaxFaultSlots]FaultSlot, _ uint32, _ uint64, _ uint64, _ func(nameHash, seed, ord uint64) uint64) bool {
	return false
}

// UninstallFaults reports false on a stock build.
func UninstallFaults() bool { return false }

// FaultStats reports nothing on a stock build, which is the truth: no machine
// faults can be armed.
func FaultStats() (armed, reached, fired uint64) { return 0, 0, 0 }

// FaultNowNanos and FaultBaseNanos report nothing: a stock build has no machine
// clock to read.
func FaultNowNanos() int64  { return 0 }
func FaultBaseNanos() int64 { return 0 }

// InitFaultBase reports no runtime fault clock: a stock build cannot freeze a
// node.
func InitFaultBase() int64 { return 0 }

// NodeFreeze and NodeThaw report false: a stock build has no run queue to hold.
func NodeFreeze(index uint32) bool { return false }
func NodeThaw(index uint32) bool   { return false }

// installFaultNodeName does nothing: a stock build has no runtime window table
// that could be targeted.
func installFaultNodeName(index uint32, name string) {}

// FaultWindowStats reports no engagement: no machine window exists.
func FaultWindowStats(i uint32) (reached bool, fired uint64) { return false, 0 }

// RegisterFaultIO does nothing: a stock build has no I/O seam to register an
// action on.
func RegisterFaultIO(_ func(op uint32, n int, now int64) error) {}
