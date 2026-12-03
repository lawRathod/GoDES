package tasqueue

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// This is the Tasqueue bench's knob space: the real library's own parameters plus the arrival shape.
type Config struct {
	// Concurrency is the queue's worker count (TaskOpts.Concurrency).
	Concurrency int
	MaxRetries  int
	ServiceMs   int
	TimeoutMs   int
	FailPct     int
	// Jobs is how many arrivals the run places.
	Jobs int
	// EveryMs paces those arrivals; 0 means a burst (all at virtual t=0).
	EveryMs int

	ChainSteps int
	// SaveResult makes the handler call JobCtx.Save. A chain step that does not save is the documented
	// "no previous result" case, so this is the converse arm's knob.
	SaveResult bool
	// Unroutable is how many of the first arrivals name a task nobody registered.
	Unroutable int
	// Panic makes the handler panic. It is reachable only from the subprocess child (panic_test.go):
	// the process dies before any check can run, so it is not a runner arm and it is not a pin.
	Panic bool
	// DrainBoundMs bounds the wait for quiescence, for an arm that CANNOT quiesce by construction (a
	// lost job never reaches a terminal row). 0 uses the harness's own drive bound.
	DrainBoundMs int
}

type Origin string

const (
	// OriginJob is one plain job per arrival: the drawn world, and the only origin the sampler makes.
	OriginJob Origin = "job"
	// OriginChain places a chain of ChainSteps jobs per arrival, linked through the server's OnSuccess.
	OriginChain Origin = "chain"
	// OriginUnroutable places jobs whose task name no worker registered.
	OriginUnroutable Origin = "unroutable"
	// OriginPanic is a handler that panics. Never a runner arm: see panic_test.go.
	OriginPanic Origin = "panic"
)

// Origin is the work shape this world places.
func (c Config) Origin() Origin {
	switch {
	case c.Panic:
		return OriginPanic
	case c.Unroutable > 0:
		return OriginUnroutable
	case c.ChainSteps > 1:
		return OriginChain
	default:
		return OriginJob
	}
}

// RetryBudget is the most handler invocations Tasqueue's own retry gate permits: MaxRetries+1, since
// execJob re-enqueues only while msg.MaxRetry != msg.Retried.
func (c Config) RetryBudget() int { return c.MaxRetries + 1 }

func (c Config) String() string {
	mode := "burst"
	if c.EveryMs > 0 {
		mode = fmt.Sprintf("every=%dms", c.EveryMs)
	}
	out := fmt.Sprintf("origin=%s concurrency=%d max_retries=%d service_ms=%d timeout_ms=%d fail_pct=%d jobs=%d arrival=%s",
		c.Origin(), c.Concurrency, c.MaxRetries, c.ServiceMs, c.TimeoutMs, c.FailPct, c.Jobs, mode)
	// The arms: rendered only when pinned, so a drawn world's line stays the seven drawn knobs.
	if c.ChainSteps > 1 {
		out += fmt.Sprintf(" chain_steps=%d save=%v", c.ChainSteps, c.SaveResult)
	}
	if c.Unroutable > 0 {
		out += fmt.Sprintf(" unroutable=%d", c.Unroutable)
	}
	if c.DrainBoundMs > 0 {
		out += fmt.Sprintf(" drain_ms=%d", c.DrainBoundMs)
	}
	return out
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	c := Config{
		Concurrency: pick(core.NewSubstreamRNG(root, "tasqueue.concurrency"), 1, 3, 5),
		MaxRetries:  pick(core.NewSubstreamRNG(root, "tasqueue.max_retries"), 0, 1, 3),
		ServiceMs:   pick(core.NewSubstreamRNG(root, "tasqueue.service_ms"), 1, 5, 50),
		TimeoutMs:   pick(core.NewSubstreamRNG(root, "tasqueue.timeout_ms"), 0, 2, 3),
		FailPct:     pick(core.NewSubstreamRNG(root, "tasqueue.fail_pct"), 0, 5),
		Jobs:        pick(core.NewSubstreamRNG(root, "tasqueue.jobs"), 20, 50, 100),
		EveryMs:     pick(core.NewSubstreamRNG(root, "tasqueue.every_ms"), 0, 1, 10),
		ChainSteps:  1,
	}
	// Pins force one knob's value while the rest of the world stays the seed's draw (runner/pins.go).
	// A refused pin surfaces at the runner's VerifyPins gate, which reads the world this returns.
	_, _ = runner.ApplyPins(&c)
	return c
}

// pick draws one of xs.
func pick(r core.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }

type Pins struct {
	// ChainSteps fixes how many jobs an arrival links into a chain. A chain needs at least two.
	ChainSteps *int
	// SaveResult fixes whether the handler persists a result, which is what a chain step must do before
	// the server will enqueue the next step.
	SaveResult *bool
	// Unroutable fixes how many of the first arrivals name a task nobody registered.
	Unroutable *int
	// DrainBoundMs bounds the wait for quiescence on an arm that cannot quiesce.
	DrainBoundMs *int
	TimeoutMs    *int
	// Panic is not settable from the environment: the process dies before a check can run, so only
	// panic_test.go's child builds this world. It is here so the child builds it the same way.
	Panic *bool
}

// PinsEnv is the environment variable a study pins an arm with, e.g.
const PinsEnv = "TQ_PINS"

// WithPins applies a pinned set to a drawn world. A pin always wins over the draw: the arm is a claim
// about a world, and a world that half-applied its pin would be neither.
func (c Config) WithPins(p Pins) Config {
	if p.ChainSteps != nil {
		c.ChainSteps = *p.ChainSteps
	}
	if p.SaveResult != nil {
		c.SaveResult = *p.SaveResult
	}
	if p.Unroutable != nil {
		c.Unroutable = *p.Unroutable
	}
	if p.Panic != nil {
		c.Panic = *p.Panic
	}
	if p.DrainBoundMs != nil {
		c.DrainBoundMs = *p.DrainBoundMs
	}
	if p.TimeoutMs != nil {
		c.TimeoutMs = *p.TimeoutMs
	}
	return c
}

// PinsFromEnv parses the pins a caller asked for.
func PinsFromEnv(getenv func(string) string) (Pins, error) {
	var p Pins
	v := getenv(PinsEnv)
	if v == "" {
		return p, nil
	}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, ok := strings.Cut(part, "=")
		if !ok {
			return p, fmt.Errorf("tasqueue: %s: %q is not key=value", PinsEnv, part)
		}
		switch key {
		case "steps":
			n, err := strconv.Atoi(val)
			if err != nil || n < 2 {
				return p, fmt.Errorf("tasqueue: %s: steps=%q must be an integer >= 2 (a chain needs two jobs)", PinsEnv, val)
			}
			p.ChainSteps = &n
		case "save":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return p, fmt.Errorf("tasqueue: %s: save=%q must be true/false/1/0", PinsEnv, val)
			}
			p.SaveResult = &b
		case "unroutable":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return p, fmt.Errorf("tasqueue: %s: unroutable=%q must be an integer >= 1", PinsEnv, val)
			}
			p.Unroutable = &n
		case "timeout_ms":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return p, fmt.Errorf("tasqueue: %s: timeout_ms=%q must be a non-negative integer (0 = no deadline)", PinsEnv, val)
			}
			p.TimeoutMs = &n
		case "drain_ms":
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 {
				return p, fmt.Errorf("tasqueue: %s: drain_ms=%q must be an integer >= 1", PinsEnv, val)
			}
			p.DrainBoundMs = &n
		default:
			return p, fmt.Errorf("tasqueue: %s: unknown pin %q (have steps, save, unroutable, timeout_ms, drain_ms "+
				"and NOT panic: a panicking handler kills the process before a check runs)", PinsEnv, key)
		}
	}
	return p, nil
}
