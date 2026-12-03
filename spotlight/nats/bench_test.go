//go:build dstnet || dstseam

package nats

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is the whole of this bench's entry point: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*System]{
		Name:        "nats",
		Seeds:       []int64{1},
		Budget:      2 * time.Minute,
		RequiresNet: true,
		// NATS speaks its text protocol over a TCP byte stream: a dropped write must reset the
		// connection, not delete bytes out of a protocol line. The seam mode is inert without this.
		StreamDrop:          true,
		OneBubblePerProcess: true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		// The record's two hooks: the world this seed drew, taken from the seed alone so a
		// configuration that fails bring-up is still a row, and this bench's own measurements.
		World:    func(seed int64) any { return SampleConfig(seed) },
		Details:  func(s *System) any { return s.Summary() },
		Drive:    func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Samples:  func(s *System) []runner.Sample { return s.RegimeSamples() },
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string { return s.cfg.String() },
		Deadlines: func(s *System) map[string]int {
			ack := s.cfg.AckWaitMs
			if ack == 0 {
				ack = 30000
			}
			return map[string]int{"ack_wait": ack}
		},
		Describe: func(s *System) string { return s.Describe() },
	})
}
