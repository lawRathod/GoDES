package runner

import (
	"fmt"
	"os"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// strictSyscallVerdict is the -strict gate: a run that made a raw syscall the
// seam did not virtualise is a failed run, not a row with a note. Without
// -strict the same counters are recorded but do not decide anything.
//
// It is read after Drive returns, outside the bubble: DSTSTRICT is host
// configuration, and the per-node environment inside a bubble cannot see it.
func strictSyscallVerdict() *Verdict {
	if os.Getenv("DSTSTRICT") == "" {
		return nil
	}
	stats := rtseam.SyscallSnapshot()
	if stats == nil || stats.Unknown == 0 {
		return &Verdict{Name: "syscalls_known", State: Pass, Detail: "no unvirtualised raw syscalls"}
	}
	return &Verdict{
		Name:   "syscalls_known",
		State:  Fail,
		Detail: fmt.Sprintf("%d unvirtualised raw syscall(s): %s", stats.Unknown, stats.UnknownSummary()),
	}
}
