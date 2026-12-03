package dists

import (
	"hash/fnv"
	"math"
)

// DrawSite is a stable identifier for a random sampling location.
type DrawSite struct {
	// Tag is a human-readable label, e.g. "arrival", "service", "retry_backoff".
	Tag string
	// SiteID is a stable hash of the site identity, derived via FNV-1a.
	// Use NewDrawSite to compute this from a tag.
	SiteID uint64
}

// NewDrawSite creates a DrawSite with a SiteID derived from tag via FNV-1a hashing.
func NewDrawSite(tag string) DrawSite {
	h := fnv.New64a()
	_, _ = h.Write([]byte(tag))
	return DrawSite{Tag: tag, SiteID: h.Sum64()}
}

// RandomProvider is an injectable sampling facade.
type RandomProvider interface {
	SampleExponential(site DrawSite, rate float64) float64
}

// RandomFromFunc adapts a function returning a uniform float64 in [0,1) into a RandomProvider.
type RandomFromFunc struct {
	// Float64 must return a uniform value in [0, 1). It is called
	// once per SampleExponential invocation.
	Float64 func() float64
}

// SampleExponential implements RandomProvider.
func (r *RandomFromFunc) SampleExponential(_ DrawSite, rate float64) float64 {
	u := r.Float64()
	if u <= 0 {
		u = 1e-9
	}
	return -math.Log(1.0-u) / rate
}

// Compile-time check: RandomFromFunc implements RandomProvider.
var _ RandomProvider = (*RandomFromFunc)(nil)
