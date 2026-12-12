package temporal

import (
	"math"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
)

// ArrivalEnv is the environment spelling of the arrival-process axis.
const ArrivalEnv = "TEMPORAL_ARRIVAL"

// The arrival processes this bench can offer. Both are OPEN LOOP: the pacer waits out the drawn gap whether or
// not an earlier arrival has finished, so the two differ only in the gap's variance, never in its mean.
const (
	// ArrivalConst is a uniform gap over [e/2, 3e/2): a process rather than a metronome, but bounded.
	ArrivalConst = "const"
	// ArrivalPoisson is an exponential gap with mean e, drawn from the arrival stream: λ arrivals/s with
	// Var(gap) = 1/λ². Overflow is the load a real queue sees, and the axis this one exists to test.
	ArrivalPoisson = "poisson"
)

// arrivalMode is the environment's spelling of the axis, normalised. The world's own Arrivals field
// (Config.WithPins) wins over it.
func arrivalMode() string {
	if runner.Getenv(ArrivalEnv) == "exp" || runner.Getenv(ArrivalEnv) == ArrivalPoisson {
		return ArrivalPoisson
	}
	return ArrivalConst
}

// OpKind names one operation a generated program can contain.
type OpKind string

const (
	// OpActivity runs an activity that occupies a worker slot for the world's activity
	// duration. It is the only kind that produces load.
	OpActivity OpKind = "activity"
	// OpTimer waits inside the workflow. The workflow is alive but holds no worker slot,
	// so a burst of timers raises in-flight work without raising service demand.
	OpTimer OpKind = "timer"
	// OpFail runs an activity that fails once (retryably) and succeeds on the second
	// attempt: a transient dependency failure, from the attempt number alone.
	OpFail OpKind = "fail"
)

// AllKinds is the default vocabulary.
func AllKinds() []OpKind { return []OpKind{OpActivity, OpTimer, OpFail} }

// Op is one generated operation.
type Op struct {
	Kind OpKind `json:"kind"`
	Ms   int64  `json:"ms"`
}

// generateProgram draws one workflow's operations from the vocabulary.
func generateProgram(r seed.RNG, kinds []OpKind, ops int, activityMs int64) []Op {
	if len(kinds) == 0 {
		kinds = AllKinds()
	}
	prog := make([]Op, 0, ops)
	for i := 0; i < ops; i++ {
		k := kinds[r.Int64N(int64(len(kinds)))]
		ms := activityMs
		if k == OpTimer {
			// A timer that took a full activity slot would make the kinds
			// indistinguishable in the load they produce.
			ms = activityMs / 2
		}
		prog = append(prog, Op{Kind: k, Ms: ms})
	}
	return prog
}

// spacingMs draws one inter-arrival gap: the world's cadence plus up to half again as jitter, so arrivals are a process rather than a metronome.
func spacingMs(r seed.RNG, everyMs int64, mode string) int64 {
	if everyMs <= 0 {
		return 1
	}
	if mode == ArrivalPoisson {
		// A Poisson process with the same mean as the jittered cadence: open loop either way, so the two
		// cells differ only in the arrival's variance and not in its rate.
		g := int64(-math.Log(1-r.Float64()) * float64(everyMs))
		if g < 1 {
			g = 1
		}
		return g
	}
	return everyMs/2 + r.Int64N(everyMs)
}
