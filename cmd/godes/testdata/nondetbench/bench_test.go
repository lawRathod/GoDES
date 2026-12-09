//go:build dstseam

// Package nondetbench is a deliberately nondeterministic TestBench used by
// cmd/godes's determinism test. It is under testdata, so `go test ./...` and
// `go vet ./...` ignore it as a package to run; the command names it directly.
package nondetbench

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// TestBench puts the process id from /proc/self/status in Details. The
// virtualised os.Getpid would be identical in every process; this host value
// is not, so the determinism driver must reject it.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "nondet",
		Seeds:  []int64{1},
		Budget: 30 * time.Second,
		Build:  func(*testing.T, runner.Env) (*struct{}, error) { return &struct{}{}, nil },
		Details: func(*struct{}) any {
			return map[string]any{"host_pid": procPID()}
		},
		Drive: func(*testing.T, *struct{}) error { return nil },
	})
}

// procPID is the host process id, a value the syscall seam deliberately leaves
// to Phase 4's /proc work.
func procPID() int {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "Pid:") {
			n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Pid:")))
			return n
		}
	}
	return 0
}
