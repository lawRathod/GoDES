//go:build !dstseam && !dstfault

package seam

// registerFileCharge on a build with no io seam.
func registerFileCharge(fn func(op, fd, n uint32, draw uint64, raw bool) int64) bool { return false }
