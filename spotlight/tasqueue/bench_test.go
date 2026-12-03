package tasqueue

import (
	"os"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is this bench's drawn arm: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {
	runner.Run(t, benchFor("tasqueue", Pins{}))
}

func TestBenchFinding(t *testing.T) {
	pins, err := PinsFromEnv(os.Getenv)
	if err != nil {
		t.Fatalf("%v", err)
	}
	if pins == (Pins{}) {
		t.Skipf("%s is unset: a finding arm has to be asked for, e.g. %s=steps=2,save=0,timeout_ms=0,drain_ms=2000",
			PinsEnv, PinsEnv)
	}
	runner.Run(t, benchFor("tasqueue", pins))
}

// benchFor builds the declaration for one arm.
func benchFor(name string, pins Pins) runner.Bench[*System] {
	world := func(seed int64) Config { return SampleConfig(seed).WithPins(pins) }
	return runner.Bench[*System]{
		Name:   name,
		Exp:    string(world(1).Origin()),
		Seeds:  []int64{1},
		Budget: 2 * time.Minute,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, world(e.Seed))
		},
		// The clock is virtual, so two runs of one seed must produce identical evidence; the gate
		// below checks it rather than assuming it.
		Determinism: true,
		// The record's two hooks: the world this seed drew, taken from the seed alone so a
		// configuration that fails bring-up is still a row, and this bench's own measurements.
		World:    func(seed int64) any { return world(seed) },
		Details:  func(s *System) any { return s.Summary() },
		Drive:    func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Envelope: func(s *System) string { return s.Envelope() },
		Deadlines: func(s *System) map[string]int {
			out := map[string]int{}
			if s.cfg.TimeoutMs != 0 {
				out["attempt_timeout"] = s.cfg.TimeoutMs
			}
			return out
		},
		Samples:  func(s *System) []runner.Sample { return s.RegimeSamples() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	}
}
