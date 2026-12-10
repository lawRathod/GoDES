//go:build !dstseam && !dstseed

package seam

// A stock build has no runtime ledger: a model cannot be installed, charges
// go nowhere, and there is no snapshot to record.
func setCPUModel(CPUModel) bool { return false }

func resetCPU() {}

func chargeCPU(CPUClass, uint64) {}

func cpuSnapshot() (CPULedger, bool) { return CPULedger{}, false }

func cpuGoroutines() []CPUGoroutine { return nil }

func setCPUClock(bool) bool { return false }

func cpuClock() bool { return false }
