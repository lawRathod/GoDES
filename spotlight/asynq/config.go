package asynq

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// Config is the world a seed draws.
type Config struct {
	// Concurrency is the number of concurrent workers the server runs.
	Concurrency int
	// Tasks is how many tasks the run offers.
	Tasks int
	// Retries is each task's retry budget (asynq's per-task MaxRetry).
	Retries int
}

func (c Config) String() string {
	return fmt.Sprintf("concurrency=%d tasks=%d retries=%d", c.Concurrency, c.Tasks, c.Retries)
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	c := Config{
		Concurrency: pick(core.NewSubstreamRNG(root, "asynq.concurrency"), 1, 2, 4),
		Tasks:       pick(core.NewSubstreamRNG(root, "asynq.tasks"), 5, 20, 50),
		Retries:     pick(core.NewSubstreamRNG(root, "asynq.retries"), 0, 3),
	}
	// Pins force one knob's value while the rest of the world stays the seed's draw (runner/pins.go).
	// A refused pin surfaces at the runner's VerifyPins gate, which reads the world this returns.
	_, _ = runner.ApplyPins(&c)
	return c
}

// pick draws one of xs. The nth-substream draw is deterministic, so a seed and a knob name are
// enough to recompute any value in this file.
func pick(r core.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }
