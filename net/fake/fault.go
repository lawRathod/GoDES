package fake

import (
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/seed"
)

// NetworkPolicy defines transport-layer transformations applied to messages in the delivery path.
type NetworkPolicy interface {
	// Latency returns the delivery delay for a message from src to dst.
	Latency(src, dst string, payload []byte) time.Duration

	// ShouldDrop returns true if the message should be dropped (not delivered).
	ShouldDrop(src, dst string, payload []byte) bool
}

// DuplicatingPolicy is implemented by a policy that can deliver one message MORE THAN ONCE: the transport half of the vocabulary's `duplicate`.
type DuplicatingPolicy interface {
	// ShouldDuplicate reports whether this message should be delivered a second time, in addition
	// to the first delivery, which always happens.
	ShouldDuplicate(src, dst string, payload []byte) bool
}

// FailingPolicy is implemented by a policy that can REFUSE a connect attempt outright: the transport half of the vocabulary's `fail`.
type FailingPolicy interface {
	ShouldFail(src, dst string, payload []byte) bool
}

// LatencyDist names the shape of SimpleNetworkPolicy's per-message latency draw.
type LatencyDist string

const (
	// LatencyNormal draws a normal with LatencyJitter as its standard deviation
	// (Box-Muller): the zero value and the default.
	LatencyNormal LatencyDist = ""
	// LatencyExp draws an exponential with mean LatencyJitter, in whole
	// milliseconds, capped at ExpLatencyCap times the mean.
	LatencyExp LatencyDist = "exp"
)

// ExpLatencyCap bounds one exponential latency draw at this multiple of its mean, the
// same cap faults.ExpJitterCap puts on an exponential jitter.
const ExpLatencyCap = 20

// String names the distribution, so a message says "normal" instead of an empty field.
func (d LatencyDist) String() string {
	if d == LatencyNormal {
		return "normal"
	}
	return string(d)
}

// SimpleNetworkConfig configures a SimpleNetworkPolicy.
type SimpleNetworkConfig struct {
	Latency time.Duration // base / mean delivery delay
	// LatencyJitter is the normal's standard deviation or the exponential's mean
	// (0 = fixed latency).
	LatencyJitter time.Duration
	// LatencyDist selects the jitter's shape: LatencyNormal (the zero value) or
	// LatencyExp. An exponential draw is capped at ExpLatencyCap means.
	LatencyDist LatencyDist
	DropRate    float64 // probability of dropping a message [0.0, 1.0]
}

// SimpleNetworkPolicy implements NetworkPolicy with a fixed latency and probabilistic dropping.
type SimpleNetworkPolicy struct {
	seed     uint64
	latency  time.Duration
	jitter   time.Duration
	dist     LatencyDist
	dropRate float64

	// streams caches the named substreams, as the simulation's Substream did:
	// a fresh RNG per draw would replay the same values.
	mu      sync.Mutex
	streams map[string]seed.RNG
}

// NewSimpleNetworkPolicy creates a SimpleNetworkPolicy with the given config.
// seed is the run seed its draws derive from; the draws are the same ones the
// old simulation-owned substreams produced.
func NewSimpleNetworkPolicy(seed uint64, cfg SimpleNetworkConfig) *SimpleNetworkPolicy {
	dropRate := cfg.DropRate
	if dropRate < 0 {
		dropRate = 0
	}
	if dropRate > 1.0 {
		dropRate = 1.0
	}
	switch cfg.LatencyDist {
	case LatencyNormal, LatencyExp:
	default:
		// A misspelt shape would silently draw a different distribution than the
		// declaration names, so it is refused where the policy is built.
		panic(fmt.Sprintf("fake: unknown latency distribution %q (want normal or exp)", string(cfg.LatencyDist)))
	}
	return &SimpleNetworkPolicy{
		seed:     seed,
		latency:  cfg.Latency,
		jitter:   cfg.LatencyJitter,
		dist:     cfg.LatencyDist,
		dropRate: dropRate,
	}
}

// substream returns the named cached stream. Caller holds p.mu.
func (p *SimpleNetworkPolicy) substream(name string) seed.RNG {
	if p.streams == nil {
		p.streams = make(map[string]seed.RNG)
	}
	if r, ok := p.streams[name]; ok {
		return r
	}
	r := seed.NewSubstreamRNG(p.seed, name)
	p.streams[name] = r
	return r
}

// PrewarmRNGs ensures substreams are created deterministically in order.
func (p *SimpleNetworkPolicy) PrewarmRNGs() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.substream("fake.network-policy")
	if p.jitter > 0 {
		p.substream("fake.network-policy-latency")
	}
}

// Latency returns the per-message latency. When jitter > 0 it draws the configured
// shape: normal (Box-Muller) by default, or an exponential with mean jitter.
func (p *SimpleNetworkPolicy) Latency(src, dst string, payload []byte) time.Duration {
	if p.jitter <= 0 {
		return p.latency
	}
	p.mu.Lock()
	rng := p.substream("fake.network-policy-latency")
	if p.dist == LatencyExp {
		// 1-Float64 maps [0,1) to (0,1], so the logarithm stays finite and a draw of
		// exactly 1 contributes nothing.
		u := 1 - rng.Float64()
		p.mu.Unlock()
		meanMs := float64(p.jitter / time.Millisecond)
		extra := math.Round(-meanMs * math.Log(u))
		if extra < 0 {
			extra = 0
		}
		if capMs := float64(ExpLatencyCap) * meanMs; extra > capMs {
			extra = capMs
		}
		raw := float64(p.latency/time.Millisecond) + extra
		if raw < 0 {
			raw = 0
		}
		return time.Duration(math.Round(raw)) * time.Millisecond
	}
	u1 := rng.Float64()
	u2 := rng.Float64()
	p.mu.Unlock()
	if u1 < 1e-12 {
		u1 = 1e-12
	}
	z := math.Sqrt(-2.0*math.Log(u1)) * math.Cos(2.0*math.Pi*u2)
	// The draw is in whole milliseconds, the unit the policy was declared in, so the same seed
	// and the same config produce the same timeline.
	raw := float64(p.latency/time.Millisecond) + z*float64(p.jitter/time.Millisecond)
	if raw < 1 {
		raw = 1
	}
	return time.Duration(math.Round(raw)) * time.Millisecond
}

// ShouldDrop returns true with probability p.dropRate.
func (p *SimpleNetworkPolicy) ShouldDrop(src, dst string, payload []byte) bool {
	if p.dropRate <= 0 {
		return false
	}
	if p.dropRate >= 1.0 {
		return true
	}
	p.mu.Lock()
	v := p.substream("fake.network-policy").Float64()
	p.mu.Unlock()
	return v < p.dropRate
}
