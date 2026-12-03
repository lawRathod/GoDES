package fake

import "github.com/lawRathod/GoDES/core"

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
func (p *CompositePolicy) Latency(src, dst string, payload []byte) core.SimTime {
	var total core.SimTime
	for _, m := range p.members {
		total = total.Add(m.Latency(src, dst, payload).Int64())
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
