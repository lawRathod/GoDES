package workerpool

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// Config is the world a seed draws: a worker pool, its queue, and the work offered to it.
type Config struct {
	// Workers is how many goroutines consume the queue.
	Workers int
	// Jobs is how many jobs the run offers.
	Jobs int
	// QueueCap is the queue's buffer, so the pool is bounded: an offer waits when it is full.
	QueueCap int
	// ServiceMs is how long one attempt takes.
	ServiceMs int
	// Retries is each job's retry budget; a job gets Retries+1 attempts at most.
	Retries int
	// FailEvery makes every FailEvery-th job fail its first attempt. It is never zero, so every
	// world exercises the retry (or the terminal-failure) path.
	FailEvery int
	// ArrivalEveryMs paces offers; 0 is a burst at virtual t=0.
	ArrivalEveryMs int
}

func (c Config) String() string {
	arrival := "burst"
	if c.ArrivalEveryMs > 0 {
		arrival = fmt.Sprintf("every=%dms", c.ArrivalEveryMs)
	}
	return fmt.Sprintf("workers=%d jobs=%d queue=%d service_ms=%d retries=%d fail_every=%d arrival=%s",
		c.Workers, c.Jobs, c.QueueCap, c.ServiceMs, c.Retries, c.FailEvery, arrival)
}

// DrainMs is how long Drive waits for the pool to empty, derived from the world rather than
// drawn: a bound below the work's own size would make the queue check fail for a reason that is
// not the pool's.
func (c Config) DrainMs() int {
	perJob := (c.ServiceMs + retryBackoffMs) * (c.Retries + 1)
	return 10 + 2*(c.Jobs/c.Workers+1)*perJob
}

// SampleConfig draws this seed's world. It is a pure function of the seed, so a world that fails
// to come up is still a row in the record.
func SampleConfig(seed int64) Config {
	root := uint64(seed)
	c := Config{
		Workers:        pick(core.NewSubstreamRNG(root, "example.workers"), 1, 2, 4),
		Jobs:           pick(core.NewSubstreamRNG(root, "example.jobs"), 8, 16, 32),
		QueueCap:       pick(core.NewSubstreamRNG(root, "example.queue_cap"), 1, 4, 8),
		ServiceMs:      pick(core.NewSubstreamRNG(root, "example.service_ms"), 1, 3, 6),
		Retries:        pick(core.NewSubstreamRNG(root, "example.retries"), 0, 1, 2),
		FailEvery:      pick(core.NewSubstreamRNG(root, "example.fail_every"), 2, 3, 4),
		ArrivalEveryMs: pick(core.NewSubstreamRNG(root, "example.arrival_every_ms"), 0, 1, 2),
	}
	// Pins force one knob while the rest of the world stays the seed's draw (runner/pins.go).
	_, _ = runner.ApplyPins(&c)
	return c
}

// pick draws one of xs from a named substream. The substream name is what keeps two knobs from
// sharing a draw: changing one never shifts another.
func pick(r core.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }
