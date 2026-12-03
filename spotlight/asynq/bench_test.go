//go:build dstnet || dstseam

package asynq

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is the whole of this bench's entry point: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {

	runner.Run(t, runner.Bench[*System]{
		Name:        "asynq",
		Seeds:       []int64{1},
		Budget:      2 * time.Minute,
		RequiresNet: true,
		StreamDrop:  true,
		Determinism: true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		// The record's two hooks: the world this seed drew, taken from the seed alone so a
		// configuration that fails bring-up is still a row, and this bench's own measurements.
		World:   func(seed int64) any { return SampleConfig(seed) },
		Details: func(s *System) any { return s.Summary() },
		// The run's identity, stated the way this bench's own doc states it: the world and COUNTS, never the
		// order tasks ran in (System.Envelope). The two quiet arms are what prove it stable.
		Envelope: func(s *System) string { return s.Envelope() },
		// The regime channel: the queue's outstanding work at points the run already visits (one per offer,
		// one at the drain window's close).
		Samples:  func(s *System) []runner.Sample { return s.RegimeSamples() },
		Drive:    func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}
