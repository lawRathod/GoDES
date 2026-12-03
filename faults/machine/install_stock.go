//go:build !dstfault

package machine

// Stock build: this toolchain's runtime has no fault registration to install onto, so nothing is installed and both calls report false.
func install(_ *[maxSlots]slot, _ uint32, _ uint64, _ uint64, _ func(nameHash, seed, ord uint64) uint64) bool {
	return false
}

func uninstall() bool { return false }

// stats reports nothing on a stock build, which is the truth: no machine faults can be armed.
func stats() (armed, reached, fired uint64) { return 0, 0, 0 }

// nowNanos and baseNanos report nothing: a stock build has no machine clock to read.
func nowNanos() int64  { return 0 }
func baseNanos() int64 { return 0 }

// ioInstall does nothing: a stock build has no I/O seam to register an action on.
func ioInstall(_ func(op uint32, n int, now int64) error) {}
