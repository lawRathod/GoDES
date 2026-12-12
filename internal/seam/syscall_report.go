package seam

import (
	"fmt"
	"strings"
)

// SyscallCount is one raw syscall number's count for a run. Only syscalls the
// seam did not virtualise are listed: those are the ones a run has to justify.
type SyscallCount struct {
	Number uintptr `json:"nr"`
	Count  uint64  `json:"count"`
}

// SyscallStats is the raw-syscall report a record carries. Virtualised counts
// every trap the seam answered itself; Unknown counts the rest, and ByNumber
// says which they were. Overflow is the number of unknown traps the fixed
// table could not hold, so a lossy report says so instead of undercounting.
// RuntimeMemory is the address-space management total: the host's map/unmap
// bookkeeping, reported apart because its call count follows the address the
// kernel returned (ASLR), not the run, and it is never charged to a node.
type SyscallStats struct {
	Virtualised   uint64         `json:"virtualised"`
	Unknown       uint64         `json:"unknown"`
	Overflow      uint64         `json:"overflow,omitempty"`
	ByNumber      []SyscallCount `json:"by_number,omitempty"`
	RuntimeMemory uint64         `json:"runtime_memory,omitempty"`
}

// UnknownSummary names the unvirtualised syscalls in number order, for a
// strict-mode failure line.
func (s *SyscallStats) UnknownSummary() string {
	if s == nil || len(s.ByNumber) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(s.ByNumber))
	for _, c := range s.ByNumber {
		parts = append(parts, fmt.Sprintf("%d x%d", c.Number, c.Count))
	}
	if s.Overflow != 0 {
		parts = append(parts, fmt.Sprintf("overflow x%d", s.Overflow))
	}
	return strings.Join(parts, ", ")
}
