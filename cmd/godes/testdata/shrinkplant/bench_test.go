//go:build dstseam

// Package shrinkplant is a deliberately failing TestBench used by cmd/godes's
// shrink test. It declares four faults; only one of them, plant.toxic, can make
// the check fail. A shrink of its record must therefore reach exactly that one
// fault. It is under testdata, so `go test ./...` and `go vet ./...` ignore it
// as a package to run; the shrink test names the directory directly.
package shrinkplant

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

type plantSystem struct {
	env   runner.Env
	start time.Time
	toxic bool
}

// TestBench is the fixture: four armed faults, one of which fires and fails the
// check. The three noise sites are never queried, so they are present in the
// schedule and cannot change the verdict.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*plantSystem]{
		Name:        "shrinkplant",
		Seeds:       []int64{1},
		Budget:      30 * time.Second,
		RequiresNet: true, // the custom plant sites are accounted with the transport plane
		SamplesNote: "n/a: the shrink fixture declares a check, not a time series",
		NodeFaults: []faults.Fault{
			{Site: "plant.toxic", Kind: faults.Delay, Rate: 1000, Offset: 5 * time.Millisecond,
				Start: 100 * time.Millisecond, End: 200 * time.Millisecond},
			{Site: "plant.noise-a", Kind: faults.Delay, Rate: 1000, Offset: 3 * time.Millisecond,
				Start: 100 * time.Millisecond, End: 200 * time.Millisecond},
			{Site: "plant.noise-b", Kind: faults.Delay, Rate: 500, Offset: 2 * time.Millisecond,
				Start: 120 * time.Millisecond, End: 180 * time.Millisecond},
			{Site: "plant.noise-c", Kind: faults.Delay, Rate: 250, Offset: 1 * time.Millisecond,
				Start: 90 * time.Millisecond, End: 210 * time.Millisecond},
		},
		Build: func(rt *testing.T, e runner.Env) (*plantSystem, error) {
			return &plantSystem{env: e, start: time.Now()}, nil
		},
		Drive: func(rt *testing.T, s *plantSystem) error {
			// One request arrives 150ms in, inside every declared window. Only
			// the toxic site is queried; the noise sites stay unread, so they
			// cannot influence the check.
			time.Sleep(150 * time.Millisecond)
			if _, ok := s.env.Schedule.At("plant.toxic").Magnitude(time.Since(s.start), "request"); ok {
				s.toxic = true
			}
			return nil
		},
		Checks: func(s *plantSystem) []runner.Verdict {
			if s.toxic {
				return []runner.Verdict{{
					Name:   "planted_trigger",
					State:  runner.Fail,
					Detail: "the toxic fault fired at the request's arrival",
				}}
			}
			return []runner.Verdict{{
				Name:   "planted_trigger",
				State:  runner.Pass,
				Detail: "the toxic fault did not fire",
			}}
		},
		Describe: func(s *plantSystem) string { return "one request at 150ms; plant.toxic is the only site queried" },
	})
}
