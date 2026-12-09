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

// TestBench puts the process id in Details, which is stable within one process
// and different in every other: the record digest must move between runs.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "nondet",
		Seeds:  []int64{1},
		Budget: 30 * time.Second,
		Build:  func(*testing.T, runner.Env) (*struct{}, error) { return &struct{}{}, nil },
		Details: func(*struct{}) any {
			return map[string]any{"pid": os.Getpid()}
		},
		Drive: func(*testing.T, *struct{}) error { return nil },
	})
}
