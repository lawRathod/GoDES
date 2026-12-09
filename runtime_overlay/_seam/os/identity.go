package os

import _ "unsafe" // for go:linkname

// dstNodeHostname is the fixed hostname of the calling goroutine's simulated
// node. It reports ok=false outside a synctest bubble, where the host's
// /proc/sys/kernel/hostname (or the platform's uname fallback) is the right
// answer.
//
//go:linkname dstNodeHostname runtime.dstNodeHostname
func dstNodeHostname() (string, bool)
