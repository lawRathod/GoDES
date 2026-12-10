package fake

import "time"

type CompositePolicy struct {
	members []NetworkPolicy
}

// NewCompositePolicy combines members. A nil member is ignored, so a caller can pass an
// optional policy without a special case.
func NewCompositePolicy(members ...NetworkPolicy) *CompositePolicy {
	kept := make([]NetworkPolicy, 0, len(members))
	for _, m := range members {
		if m != nil {
			kept = append(kept, m)
		}
	}
	return &CompositePolicy{members: kept}
}

// Latency returns the sum of the members' latencies, saturating.
func (p *CompositePolicy) Latency(src, dst string, payload []byte) time.Duration {
	var total time.Duration
	for _, m := range p.members {
		total += m.Latency(src, dst, payload)
	}
	return total
}

// ShouldDrop reports true when any member drops the message.
func (p *CompositePolicy) ShouldDrop(src, dst string, payload []byte) bool {
	for _, m := range p.members {
		if m.ShouldDrop(src, dst, payload) {
			return true
		}
	}
	return false
}

// PrewarmRNGs creates the members' streams in a deterministic order, for the members that draw.
func (p *CompositePolicy) ShouldDuplicate(src, dst string, payload []byte) bool {
	for _, m := range p.members {
		if d, ok := m.(DuplicatingPolicy); ok && d.ShouldDuplicate(src, dst, payload) {
			return true
		}
	}
	return false
}

// ShouldFail forwards the optional refusal question, for the same reason: a refusal declared in a
// schedule must bite in a composed world too, and it is the COMPOSITE the dialer asks.
func (p *CompositePolicy) ShouldFail(src, dst string, payload []byte) bool {
	for _, m := range p.members {
		if f, ok := m.(FailingPolicy); ok && f.ShouldFail(src, dst, payload) {
			return true
		}
	}
	return false
}

func (p *CompositePolicy) PrewarmRNGs() {
	for _, m := range p.members {
		if pw, ok := m.(interface{ PrewarmRNGs() }); ok {
			pw.PrewarmRNGs()
		}
	}
}

// LatencyLink sums the members' latencies. A member that knows the link's
// nodes is asked with them; every other member sees the labels it always did.
func (p *CompositePolicy) LatencyLink(l Link, payload []byte) time.Duration {
	var total time.Duration
	for _, m := range p.members {
		if lp, ok := m.(LinkPolicy); ok {
			total += lp.LatencyLink(l, payload)
			continue
		}
		total += m.Latency(l.Src, l.Dst, payload)
	}
	return total
}

// ShouldDropLink reports true when any member drops the message.
func (p *CompositePolicy) ShouldDropLink(l Link, payload []byte) bool {
	for _, m := range p.members {
		if lp, ok := m.(LinkPolicy); ok {
			if lp.ShouldDropLink(l, payload) {
				return true
			}
			continue
		}
		if m.ShouldDrop(l.Src, l.Dst, payload) {
			return true
		}
	}
	return false
}

// ShouldDuplicateLink reports true when any member duplicates the message.
func (p *CompositePolicy) ShouldDuplicateLink(l Link, payload []byte) bool {
	for _, m := range p.members {
		if lp, ok := m.(LinkPolicy); ok {
			if lp.ShouldDuplicateLink(l, payload) {
				return true
			}
			continue
		}
		if d, ok := m.(DuplicatingPolicy); ok && d.ShouldDuplicate(l.Src, l.Dst, payload) {
			return true
		}
	}
	return false
}

// ShouldFailLink reports true when any member refuses this connect.
func (p *CompositePolicy) ShouldFailLink(l Link, payload []byte) bool {
	for _, m := range p.members {
		if lp, ok := m.(LinkPolicy); ok {
			if lp.ShouldFailLink(l, payload) {
				return true
			}
			continue
		}
		if f, ok := m.(FailingPolicy); ok && f.ShouldFail(l.Src, l.Dst, payload) {
			return true
		}
	}
	return false
}

// ShouldBlackhole reports true when any member drops the connect's SYN.
func (p *CompositePolicy) ShouldBlackhole(l Link, payload []byte) bool {
	for _, m := range p.members {
		if b, ok := m.(BlackholePolicy); ok && b.ShouldBlackhole(l, payload) {
			return true
		}
	}
	return false
}

// NextReset returns the earliest reset instant any member schedules for this
// link, as a delay from now.
func (p *CompositePolicy) NextReset(l Link) (time.Duration, bool) {
	var (
		best  time.Duration
		found bool
	)
	for _, m := range p.members {
		r, ok := m.(ResettingPolicy)
		if !ok {
			continue
		}
		if d, ok := r.NextReset(l); ok && (!found || d < best) {
			best, found = d, true
		}
	}
	return best, found
}

// Reset records the instant at each member that takes this route, and reports
// whether any did.
func (p *CompositePolicy) Reset(l Link) bool {
	fired := false
	for _, m := range p.members {
		if r, ok := m.(ResettingPolicy); ok && r.Reset(l) {
			fired = true
		}
	}
	return fired
}

// LinkRate returns the tightest rate any member declares: two limits compose
// to the smaller one, and 0 is unlimited.
func (p *CompositePolicy) LinkRate(l Link) uint64 {
	var best uint64
	for _, m := range p.members {
		b, ok := m.(BandwidthPolicy)
		if !ok {
			continue
		}
		if rate := b.LinkRate(l); rate > 0 && (best == 0 || rate < best) {
			best = rate
		}
	}
	return best
}
