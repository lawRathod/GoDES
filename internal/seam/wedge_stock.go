//go:build !dstseam

package seam

// The wedge detector has no seam in a stock build: there is no per-goroutine
// identity table to read, so every question answers "no".
func wedgeAtDeadlock() (WedgeCapture, bool) { return WedgeCapture{}, false }

func wedgeLive() (WedgeCapture, bool) { return WedgeCapture{}, false }

func wedgeReset() {}

func wedgeReason(reason uint32) string { return "" }

func wedgeStatusName(status uint32) string { return "" }
