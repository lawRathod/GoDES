//go:build dstseam || dstnet

package workerpool

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is the whole of this bench's entry point: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*System]{
		Name:   "workerpool",
		Seeds:  []int64{1},
		Budget: 2 * time.Minute,
		// The service is in-process: Build starts goroutines and timers inside the runner's
		// synctest bubble, so the clock they see is virtual and two runs of a seed must agree.
		// The runner proves it by running the quiet arm twice and comparing fingerprints.
		Determinism: true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		// The record's two hooks: the world this seed drew, taken from the seed alone so a
		// configuration that fails bring-up is still a row, and this bench's own measurements.
		World:    func(seed int64) any { return SampleConfig(seed) },
		Details:  func(s *System) any { return s.Details() },
		Envelope: func(s *System) string { return s.Envelope() },
		// The bridge from the bench's own state to the row's plot-shaped series.
		Samples: func(s *System) []runner.Sample { return s.Samples() },
		Units:   map[string]string{"queue_depth": "count"},
		// The effective wait, not the raw config: a sweep needs the threshold the run used.
		Deadlines: func(s *System) map[string]int { return map[string]int{"drain": s.cfg.DrainMs()} },
		Drive:     func(rt *testing.T, s *System) error { return s.Drive() },
		Checks:    func(s *System) []runner.Verdict { return s.Checks() },
		Stop:      func(rt *testing.T, s *System) { s.Stop() },
		Describe:  func(s *System) string { return s.Describe() },
	})
}
