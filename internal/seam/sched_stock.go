//go:build !dstseam && !dstseed

package seam

// A stock build has no runtime goroutine ledger and cannot mark a wait.
func markWait(WaitKind) {}

func goroutineSnapshot() (SchedLedger, bool) { return SchedLedger{}, false }
