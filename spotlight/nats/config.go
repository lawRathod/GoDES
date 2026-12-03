package nats

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// Config is the world a seed draws: the stream's storage is the only structural choice, and the numbers are the knobs a JetStream deployment actually sets.
type Config struct {
	// Messages is how many messages the run publishes into the stream.
	Messages int
	SpanMs   int
	// MaxDeliver is the consumer's redelivery cap.
	MaxDeliver int
	// MaxAckPending bounds unacknowledged deliveries in flight.
	MaxAckPending int
	AckWaitMs     int
}

func (c Config) String() string {
	return fmt.Sprintf("messages=%d span_ms=%d max_deliver=%d max_ack_pending=%d ack_wait_ms=%d",
		c.Messages, c.SpanMs, c.MaxDeliver, c.MaxAckPending, c.AckWaitMs)
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	c := Config{
		Messages:      pick(core.NewSubstreamRNG(root, "nats.messages"), 5, 20, 50),
		SpanMs:        pick(core.NewSubstreamRNG(root, "nats.span_ms"), 50, 2000, 6000),
		MaxDeliver:    pick(core.NewSubstreamRNG(root, "nats.max_deliver"), 1, 3),
		MaxAckPending: pick(core.NewSubstreamRNG(root, "nats.max_ack_pending"), 1, 8),
		// A NEW SUBSTREAM, so this knob cannot renumber the draws after it. 0 is the server default
		// (30 s), which is kept in the space because it is what a deployment that never tunes it gets.
		AckWaitMs: pick(core.NewSubstreamRNG(root, "nats.ack_wait_ms"), 0, 200, 500, 2000),
	}
	// Pins force one knob's value while the rest of the world stays the seed's draw (runner/pins.go).
	// A refused pin surfaces at the runner's VerifyPins gate, which reads the world this returns.
	_, _ = runner.ApplyPins(&c)
	return c
}

// pick draws one of xs.
func pick(r core.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }
