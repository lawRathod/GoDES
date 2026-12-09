//go:build !dstseam && !dstseed

package seam

// A stock build has no syscall seam and therefore no report.

// SyscallReset is a no-op outside the overlay.
func SyscallReset() {}

// SyscallSnapshot is nil outside the overlay.
func SyscallSnapshot() *SyscallStats { return nil }
