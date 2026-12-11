package seam

// The CPU ledger's GoDES half. Execution costs no virtual time inside a
// bubble, so a run's CPU use is modelled: the runtime counts four charge
// classes per simulated node and prices each with a rate from a CPUModel.

// CPUClass is one kind of work the ledger charges.
type CPUClass uint32

const (
	// CPUDispatch is one gopark: a goroutine ran and gave up the P.
	CPUDispatch CPUClass = iota
	// CPUSyscall is one raw syscall that reached the syscall funnel and is
	// not address-space bookkeeping (mmap, munmap, ...), which is never
	// charged.
	CPUSyscall
	// CPUByte is one byte moved through the file seam or the net seam.
	CPUByte
	// CPUMessage is one message the simulated network delivered.
	CPUMessage
)

// CPUModel is the cost of one unit of each class, in picoseconds.
type CPUModel struct {
	DispatchPs uint64 `json:"dispatch_ps"`
	SyscallPs  uint64 `json:"syscall_ps"`
	BytePs     uint64 `json:"byte_ps"`
	MessagePs  uint64 `json:"message_ps"`
}

// The calibrated rates: the default CPUModel of every run.
//
// Produced by `go tool godes calibrate` (cmd/godes/calibrate.go) and committed
// as constants; rerun the command and replace all four together, never one by
// hand. Syscall, byte and message are timed with the real wall clock outside
// any bubble at GOMAXPROCS=1, median of 7 trials: a raw getppid; the marginal
// cost per byte of a page-cached pread at the etcd run's mean payload (178
// bytes); a 1-byte loopback TCP write plus read. Dispatch is fitted to an etcd
// run (seed 1, quiet, both arms) in each run: the host CPU its bubbles used
// (188.9 to 211.0 ms, from getrusage) minus what the other three classes
// explain, over its 10386 parks. It is the mean CPU of the work between two
// parks; the bare scheduler cost of a park measured about 216 ns.
//
// Measured by the `cpu-calibration` workflow on a GitHub ubuntu runner: five
// full `go tool godes calibrate -trials 7` runs on 2026-12-11, one median per
// class (every run's output is the workflow run's artifact). The host values,
// not a laptop's or an orb's, set the constants.
//
//	workflow: https://github.com/lawRathod/GoDES/actions/runs/48844388173
//	machine:  INTEL(R) XEON(R) PLATINUM 8573C, 4 CPUs, linux 7.0.0-1020-azure, linux/amd64, go1.27.4
//	medians:  dispatch 12838841, syscall 178269, byte 54, message 8682955 ps
const (
	CPUDispatchPsCalibrated uint64 = 12_838_841
	CPUSyscallPsCalibrated  uint64 = 178_269
	CPUBytePsCalibrated     uint64 = 54
	CPUMessagePsCalibrated  uint64 = 8_682_955
)

// CalibratedCPUModel is the model a run uses when nothing overrides it.
func CalibratedCPUModel() CPUModel {
	return CPUModel{
		DispatchPs: CPUDispatchPsCalibrated,
		SyscallPs:  CPUSyscallPsCalibrated,
		BytePs:     CPUBytePsCalibrated,
		MessagePs:  CPUMessagePsCalibrated,
	}
}

// CPUNode is one node's row of the ledger. Index 0 is the unlabelled harness.
type CPUNode struct {
	Index       uint32
	BusyPs      uint64
	Dispatches  uint64
	Syscalls    uint64
	Bytes       uint64
	Messages    uint64
	MaxRunnable uint32
	// Series is busy picoseconds per bucket of BucketNs virtual time, from the
	// bubble's start.
	Series []uint64
}

// CPULedger is the runtime's ledger as one read.
type CPULedger struct {
	Model CPUModel
	// Nodes is every slot of the fixed table, index 0 first.
	Nodes []CPUNode
	// Buckets is the series length the ledger keeps; BucketNs is one
	// bucket's span of virtual time.
	Buckets  int
	BucketNs int64
	// TotalPs is the runtime's own running total, kept apart from the rows.
	TotalPs uint64
	// FoldedPs is busy charged after the last bucket; FoldedNodePs is busy
	// from node indices past the table, which row 0 also carries.
	FoldedPs     uint64
	FoldedNodePs uint64
}

// CPUGoroutine is one live goroutine's row: its spawn-path identity and the
// busy it was charged.
type CPUGoroutine struct {
	Actor  uint64
	BusyPs uint64
}

// SetCPUModel installs the rates every later charge uses. It reports whether
// the build carries the ledger.
func SetCPUModel(m CPUModel) bool { return setCPUModel(m) }

// ResetCPU zeroes the ledger (not the model). The runner calls it at the
// start of every arm.
func ResetCPU() { resetCPU() }

// ChargeCPU charges units of class to the calling goroutine's node. Outside a
// bubble, or in a stock build, it does nothing.
func ChargeCPU(class CPUClass, units uint64) {
	if units != 0 {
		chargeCPU(class, units)
	}
}

// CPUSnapshot reads the ledger. False means this build has no ledger.
func CPUSnapshot() (CPULedger, bool) { return cpuSnapshot() }

// CPUGoroutines lists the live goroutines with a nonzero ledger row.
func CPUGoroutines() []CPUGoroutine { return cpuGoroutines() }

// SetCPUClock turns the opt-in CPU clock on or off: when on, every charge also
// delays the bubble's virtual clock, so a timer fires only after the charged
// work before it is done. It reports whether the build carries the mode.
// DSTCPUCLOCK=1 turns it on at startup instead.
func SetCPUClock(on bool) bool { return setCPUClock(on) }

// CPUClock reports whether charges advance the clock. Always false in a stock
// build.
func CPUClock() bool { return cpuClock() }
