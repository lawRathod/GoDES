//go:build linux

package seam

import "os"

// procPath names the file behind an fd. /proc is the only source that works for a target opening
// files its own way (a pure-Go port calling openat itself), and it is read once per fd.
func procPath(fd int) string {
	p, err := os.Readlink("/proc/self/fd/" + itoa(fd))
	if err != nil {
		return ""
	}
	// A deleted file reads "path (deleted)"; the path is still what the store opened, so keep it and
	// drop the marker rather than showing an empty string.
	const deleted = " (deleted)"
	if len(p) > len(deleted) && p[len(p)-len(deleted):] == deleted {
		p = p[:len(p)-len(deleted)]
	}
	return p
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
