package time

import _ "unsafe" // for go:linkname

// dstNodeZone is the fixed zone of the calling goroutine's simulated node. It
// reports ok=false outside a synctest bubble.
//
//go:linkname dstNodeZone runtime.dstNodeZone
func dstNodeZone() (name string, offset int32, ok bool)

// dstLocalLocation resolves Local for a bubble. Location.get calls it before
// initLocal, so a host TZ or /etc/localtime is never consulted inside one.
func dstLocalLocation() (*Location, bool) {
	name, offset, ok := dstNodeZone()
	if !ok {
		return nil, false
	}
	if name == "UTC" && offset == 0 {
		return UTC, true
	}
	return FixedZone(name, int(offset)), true
}
