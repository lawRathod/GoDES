package cockroach

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is the whole of this bench's entry point: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {
	t.Skip("spotlight standard: a synctest bubble is required; this target cannot close one yet")
	runner.Run(t, runner.Bench[*System]{
		Name:        "cockroach",
		Seeds:       []int64{1},
		Budget:      5 * time.Minute,
		RequiresNet: true,
		// CockroachDB's SQL/gRPC client speaks HTTP/2 over TCP: a dropped write must reset the
		// connection, not delete bytes out of an HTTP/2 frame. The seam mode is inert without this.
		StreamDrop: true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		// The record's two hooks: the world this seed drew, taken from the seed alone so a
		// configuration that fails bring-up is still a row, and this bench's own measurements.
		World:    func(seed int64) any { return SampleConfig(seed) },
		Details:  func(s *System) any { return s.Summary() },
		Drive:    func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() },
		Samples:  func(s *System) []runner.Sample { return s.RegimeSamples() },
		// The episode is the WRITE BURST, not the fault window, and it is declared here because the bench's
		// samples are on a different clock from the armed schedule's: see PushWindow.
		PushWindow: func(s *System) runner.RegimeWindow { return s.PushWindow() },
		Tolerance: func(s *System) runner.RegimeTolerance {
			return runner.RegimeTolerance{Abs: 0.5, Rel: 0}
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"raft_tick": 500, "raft_heartbeat": 1000, "raft_election": 2000}
		},
		Describe: func(s *System) string { return s.Describe() },
	})
}
