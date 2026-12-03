package runner

import (
	"fmt"
	"math"

	"github.com/lawRathod/GoDES/core"
)

// The arrival kinds `Arrival.Kind` accepts.
const (
	// ArrivalConst is a fixed cadence: every gap is exactly Mean (coefficient of variation 0).
	ArrivalConst = "const"
	// ArrivalExp is a memoryless process: gaps are exponential with mean Mean (CV 1), i.e. Poisson arrivals.
	ArrivalExp = "exp"
)

// Arrival is an inter-arrival process: the choice of when load is offered, and the identity of that choice.
type Arrival struct {
	Kind string       // ArrivalConst or ArrivalExp
	Mean core.SimTime // mean inter-arrival gap in ms; the reciprocal of the arrival rate
}

// Validate refuses an arrival a run cannot honour. It names the accepted kinds, because the failure this
// prevents is a typo'd kind that would otherwise reach a bench as a silently constant cadence.
func (a Arrival) Validate() error {
	switch a.Kind {
	case ArrivalConst, ArrivalExp:
	default:
		return fmt.Errorf("runner: unknown arrival kind %q (known: %s, %s)", a.Kind, ArrivalConst, ArrivalExp)
	}
	if a.Mean <= 0 {
		return fmt.Errorf("runner: arrival mean must be positive, got %dms", a.Mean)
	}
	return nil
}

// String renders the process for a run line or an envelope, so two cells with the same rate and different
// processes cannot look alike: `exp@37ms` against `const@37ms`.
func (a Arrival) String() string { return fmt.Sprintf("%s@%dms", a.Kind, a.Mean) }

// Gap draws ONE inter-arrival gap from r, quantized to whole ms and floored at 1 ms.
func (a Arrival) Gap(r core.RNG) core.SimTime {
	g := core.SimTime(a.gap(r))
	if g < 1 {
		// An exponential draw can round to 0, and a zero-duration timer is a different process (a burst).
		return 1
	}
	return g
}

// gap is one draw in floating-point ms, before quantization.
func (a Arrival) gap(r core.RNG) float64 {
	if a.Kind == ArrivalExp {
		// The inverse CDF of the exponential: -ln(U)·mean. U is taken from (0,1] by 1-Float64, so the log
		// cannot hit zero and return an infinite gap.
		return -math.Log(1-r.Float64()) * float64(a.Mean)
	}
	return float64(a.Mean)
}

// Schedule returns every arrival instant inside (0, horizon], in ms from the start of the load.
func (a Arrival) Schedule(horizon core.SimTime, r core.RNG) ([]core.SimTime, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	if horizon <= 0 {
		return nil, fmt.Errorf("runner: arrival horizon must be positive, got %dms", horizon)
	}
	out := make([]core.SimTime, 0, int(float64(horizon)/float64(a.Mean))+1)
	at := 0.0
	for {
		at += a.gap(r)
		if at > float64(horizon) {
			return out, nil
		}
		out = append(out, core.SimTime(at))
	}
}
