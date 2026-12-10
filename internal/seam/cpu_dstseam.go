//go:build dstseam || dstseed

package seam

import _ "unsafe" // for go:linkname

//go:linkname dstCPUSetRates runtime.dstCPUSetRates
func dstCPUSetRates(dispatch, syscall, perByte, message uint64)

//go:linkname dstCPURates runtime.dstCPURates
func dstCPURates() (dispatch, syscall, perByte, message uint64)

//go:linkname dstCPUReset runtime.dstCPUReset
func dstCPUReset()

//go:linkname dstCPUChargeSelf runtime.dstCPUChargeSelf
func dstCPUChargeSelf(class uint32, units uint64)

//go:linkname dstCPUCap runtime.dstCPUCap
func dstCPUCap() (nodes, buckets uint32, bucketNs int64)

//go:linkname dstCPUNodeAt runtime.dstCPUNodeAt
func dstCPUNodeAt(i uint32) (busy, dispatches, syscalls, bytes, messages uint64, maxRunnable uint32)

//go:linkname dstCPUSeriesAt runtime.dstCPUSeriesAt
func dstCPUSeriesAt(node, bucket uint32) uint64

//go:linkname dstCPUTotals runtime.dstCPUTotals
func dstCPUTotals() (total, folded, foldedNode uint64)

//go:linkname dstCPUGoroutineAt runtime.dstCPUGoroutineAt
func dstCPUGoroutineAt(i uint32) (actor, busy uint64, live uint32)

//go:linkname dstCPUIdentCap runtime.dstIdentCapN
func dstCPUIdentCap() uint32

//go:linkname dstCPUClockSet runtime.dstCPUClockSet
func dstCPUClockSet(on uint32)

//go:linkname dstCPUClockMode runtime.dstCPUClockMode
func dstCPUClockMode() uint32

func setCPUModel(m CPUModel) bool {
	dstCPUSetRates(m.DispatchPs, m.SyscallPs, m.BytePs, m.MessagePs)
	return true
}

func resetCPU() { dstCPUReset() }

func setCPUClock(on bool) bool {
	var v uint32
	if on {
		v = 1
	}
	dstCPUClockSet(v)
	return true
}

func cpuClock() bool { return dstCPUClockMode() != 0 }

func chargeCPU(class CPUClass, units uint64) { dstCPUChargeSelf(uint32(class), units) }

func cpuSnapshot() (CPULedger, bool) {
	var l CPULedger
	l.Model.DispatchPs, l.Model.SyscallPs, l.Model.BytePs, l.Model.MessagePs = dstCPURates()
	nodes, buckets, bucketNs := dstCPUCap()
	l.Buckets, l.BucketNs = int(buckets), bucketNs
	l.TotalPs, l.FoldedPs, l.FoldedNodePs = dstCPUTotals()
	l.Nodes = make([]CPUNode, nodes)
	for i := uint32(0); i < nodes; i++ {
		n := &l.Nodes[i]
		n.Index = i
		n.BusyPs, n.Dispatches, n.Syscalls, n.Bytes, n.Messages, n.MaxRunnable = dstCPUNodeAt(i)
		if n.BusyPs == 0 {
			continue
		}
		n.Series = make([]uint64, buckets)
		for b := uint32(0); b < buckets; b++ {
			n.Series[b] = dstCPUSeriesAt(i, b)
		}
	}
	return l, true
}

func cpuGoroutines() []CPUGoroutine {
	var out []CPUGoroutine
	for i := uint32(0); i < dstCPUIdentCap(); i++ {
		actor, busy, live := dstCPUGoroutineAt(i)
		if live != 0 && busy != 0 {
			out = append(out, CPUGoroutine{Actor: actor, BusyPs: busy})
		}
	}
	return out
}
