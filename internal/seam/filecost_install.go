//go:build dstseam || dstfault

package seam

import _ "unsafe" // for go:linkname

//go:linkname dstFileCostRegister runtime.dstFileCostRegister
func dstFileCostRegister(fn func(op, fd, n uint32, draw uint64, raw bool) int64)

// RegisterFileCharge tells the runtime where to ask about a file call's cost.
// False means this build has no io seam, so a bench that declared a cost is
// running uncharged and must be told.
func RegisterFileCharge(fn func(op, fd, n uint32, draw uint64, raw bool) int64) bool {
	dstFileCostRegister(fn)
	return true
}
