//go:build dstseam

package cockroach

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// TestBench is the bench's entry point: one single-node CockroachDB cluster, one SQL workload.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*System]{
		Name:        "cockroach",
		Seeds:       []int64{1},
		Budget:      10 * time.Minute,
		RequiresNet: true,
		// CockroachDB keeps process-global state (cluster settings registry, metrics, the log
		// sinks, the test server factory), so a second bubble in the same process would inherit
		// the first one's.
		OneBubblePerProcess: true,
		NodeNames:           []string{nodeName},
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		World:       func(seed int64) any { return SampleConfig(seed) },
		Drive:       func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:      func(s *System) []runner.Verdict { return s.Checks() },
		Details:     func(s *System) any { return s.Details() },
		Describe:    func(s *System) string { return s.Describe() },
		Envelope:    func(s *System) string { return s.cfg.String() },
		Stop:        func(rt *testing.T, s *System) { s.Stop(rt) },
		SamplesNote: "n/a: the first CockroachDB bench is a bring-up and correctness cell with no time series yet",
	})
}
