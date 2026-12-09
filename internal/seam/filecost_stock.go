//go:build !dstseam && !dstfault

package seam

// RegisterFileCharge reports false on a build with no io seam.
func RegisterFileCharge(fn func(op, fd, n uint32, draw uint64, raw bool) int64) bool { return false }
