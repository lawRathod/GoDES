package etcd

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is the whole of this bench's entry point: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*System]{
		Name:        "etcd",
		Seeds:       []int64{1},
		Budget:      5 * time.Minute,
		RequiresNet: true,
		Determinism: true,
		FileCost:    SampleConfig(0).FileCost(),
		// A dropped gRPC write is a torn connection, not a lost message (see the note above).
		StreamDrop: true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		// The record's two hooks: the world this seed drew, taken from the seed alone so a
		// configuration that fails bring-up is still a row, and this bench's own measurements.
		World:   func(seed int64) any { return SampleConfig(seed) },
		Details: func(s *System) any { return s.Summary() },
		Drive:   func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:  func(s *System) []runner.Verdict { return s.Checks() },
		Samples: func(s *System) []runner.Sample { return s.RegimeSamples() },
		// The node's own alarm store, in the node's own words: NOSPACE and CORRUPT are etcd's statement
		// that it has degraded itself, which is evidence no client-side check can produce.
		Monitor: func(s *System) string { return s.Monitor() },
		Units: map[string]string{
			"has_leader": "0/1",
			"term":       "count",
			"apply_lag":  "entries",
		},
		Tolerance: func(s *System) runner.RegimeTolerance {
			return runner.RegimeTolerance{Abs: 0.5, Rel: 0.10}
		},
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() },
		// etcd's own clocks: the raft tick and the election timeout it is counted against.
		Deadlines: func(s *System) map[string]int {
			out := map[string]int{}
			if s.cfg.TickMs != 0 {
				out["raft_tick"] = s.cfg.TickMs
			}
			if s.cfg.ElectionMs != 0 {
				out["election"] = s.cfg.ElectionMs
			}
			return out
		},
		Describe: func(s *System) string { return s.Describe() },
	})
}
