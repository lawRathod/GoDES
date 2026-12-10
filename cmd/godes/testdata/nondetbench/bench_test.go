//go:build dstseam

// Package nondetbench is a deliberately nondeterministic TestBench used by
// cmd/godes's determinism test. It is under testdata, so `go test ./...` and
// `go vet ./...` ignore it as a package to run; the command names it directly.
package nondetbench

import (
	"os"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// hostPID is read in package initialisation, before the runner enters any
// synctest bubble. Inside a bubble os.Getpid is virtualised to the calling
// node's value and is identical in every process; this host value is not, so
// the determinism driver must reject a record that carries it.
var hostPID = os.Getpid()

// TestBench puts a host value in Details. 4D virtualises /proc/self, so the
// old control (reading /proc/self/status) now agrees across processes; init
// runs outside the bubble and remains a host fact.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "nondet",
		Seeds:  []int64{1},
		Budget: 30 * time.Second,
		Build:  func(*testing.T, runner.Env) (*struct{}, error) { return &struct{}{}, nil },
		Details: func(*struct{}) any {
			return map[string]any{"host_pid": hostPID}
		},
		Drive: func(*testing.T, *struct{}) error { return nil },
	})
}
