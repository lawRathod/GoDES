package fake

import "github.com/lawRathod/GoDES/core"

type WindowPolicy struct {
	now   func() core.SimTime
	from  core.SimTime // inclusive
	until core.SimTime // exclusive; 0 = open-ended from From
	inner NetworkPolicy
}

// NewWindowPolicy wraps inner so it applies only in [from, until).
func NewWindowPolicy(now func() core.SimTime, from, until core.SimTime, inner NetworkPolicy) *WindowPolicy {
	if now == nil || inner == nil {
		panic("fake: NewWindowPolicy needs a clock and an inner policy")
	}
	return &WindowPolicy{now: now, from: from, until: until, inner: inner}
}

func (p *WindowPolicy) active() bool {
	now := p.now()
	if now < p.from {
		return false
	}
	return p.until <= 0 || now < p.until
}

// Latency adds the inner policy's delay only inside the window.
func (p *WindowPolicy) Latency(src, dst string, payload []byte) core.SimTime {
	if !p.active() {
		return 0
	}
	return p.inner.Latency(src, dst, payload)
}

// ShouldDrop drops only inside the window.
func (p *WindowPolicy) ShouldDrop(src, dst string, payload []byte) bool {
	return p.active() && p.inner.ShouldDrop(src, dst, payload)
}

// PrewarmRNGs forwards to the inner policy, so a window that draws does not defer its substream
// creation to the first fault (wall-clock order).
func (p *WindowPolicy) PrewarmRNGs() {
	if pw, ok := p.inner.(interface{ PrewarmRNGs() }); ok {
		pw.PrewarmRNGs()
	}
}
