package etcdwatch

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// Bench builds the runner bench shared by the etcd v3.6.1 module and the
// v3.6.2 control module. Only the module's dependency versions differ between
// the two registrations.
func Bench(name string) runner.Bench[*System] {
	cfg := loadConfig()
	nf, _ := faultSchedule(cfg)
	return runner.Bench[*System]{
		Name:                name,
		Seeds:               []int64{1},
		Budget:              5 * time.Minute,
		RequiresNet:         true,
		StreamDrop:          true,
		OneBubblePerProcess: true,
		Determinism:         true,
		NodeNames:           nodeNames(),
		NodeFaults:          nf,
		NodeControl:         func(s *System) map[string]runner.NodeControl { return s.NodeControl() },
		Env:                 []string{EnvFaults},
		SamplesNote:         "n/a: the watch bench reports put/event and property counters in details, not a time series",
		Build: func(t *testing.T, e runner.Env) (*System, error) {
			return Build(t, e, e.Seed, cfg)
		},
		World:    func(seed int64) any { return cfg },
		Drive:    func(t *testing.T, s *System) error { return s.Drive(t) },
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Details:  func(s *System) any { return s.Details() },
		Describe: func(s *System) string { return s.Describe() },
		Envelope: func(s *System) string { return s.Envelope() },
		Stop:     func(t *testing.T, s *System) { s.Stop(t) },
	}
}
