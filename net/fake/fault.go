package fake

import (
	"math"
	"sync"

	"github.com/lawRathod/GoDES/seed"
)

// NetworkPolicy defines transport-layer transformations applied to messages in the delivery path.
type NetworkPolicy interface {
	// Latency returns the delivery delay for a message from src to dst.
	Latency(src, dst string, payload []byte) seed.SimTime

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

// SimpleNetworkConfig configures a SimpleNetworkPolicy.
type SimpleNetworkConfig struct {
	Latency       seed.SimTime // base / mean delivery delay
	LatencyJitter seed.SimTime // stddev (0 = fixed latency)
	DropRate      float64      // probability of dropping a message [0.0, 1.0]
}

// SimpleNetworkPolicy implements NetworkPolicy with a fixed latency and probabilistic dropping.
type SimpleNetworkPolicy struct {
	seed     uint64
	latency  seed.SimTime
	jitter   seed.SimTime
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
	return &SimpleNetworkPolicy{
		seed:     seed,
		latency:  cfg.Latency,
		jitter:   cfg.LatencyJitter,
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

// Latency returns the per-message latency. When jitter > 0, uses Box-Muller.
func (p *SimpleNetworkPolicy) Latency(src, dst string, payload []byte) seed.SimTime {
	if p.jitter <= 0 {
		return p.latency
	}
	p.mu.Lock()
	rng := p.substream("fake.network-policy-latency")
	u1 := rng.Float64()
	u2 := rng.Float64()
	p.mu.Unlock()
	if u1 < 1e-12 {
		u1 = 1e-12
	}
	z := math.Sqrt(-2.0*math.Log(u1)) * math.Cos(2.0*math.Pi*u2)
	raw := float64(p.latency) + z*float64(p.jitter)
	if raw < 1 {
		raw = 1
	}
	return seed.SimTime(math.Round(raw))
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
