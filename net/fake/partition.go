package fake

import "time"

type PartitionPolicy struct {
	now     func() time.Duration // injected clock (bubble: virtual elapsed)
	start   time.Duration
	end     time.Duration // 0 = open-ended from Start
	groupFn func(host string) int
}

// PartitionConfig configures a PartitionPolicy.
type PartitionConfig struct {
	Start   time.Duration // partition window start
	End     time.Duration // window end; 0 = open-ended
	GroupFn func(host string) int
}

// NewPartitionPolicy creates a partition policy.
func NewPartitionPolicy(now func() time.Duration, cfg PartitionConfig) *PartitionPolicy {
	group := cfg.GroupFn
	if group == nil {
		group = defaultGroup
	}
	return &PartitionPolicy{
		now:     now,
		start:   cfg.Start,
		end:     cfg.End,
		groupFn: group,
	}
}

// Group returns the partition group for a host (deterministic hash).
func (p *PartitionPolicy) Group(host string) int { return p.groupFn(host) }

func defaultGroup(host string) int {
	h := uint32(2166136261)
	for i := 0; i < len(host); i++ {
		h ^= uint32(host[i])
		h *= 16777619
	}
	return int((h >> 7) % 2)
}

// partitionActive reports whether the virtual clock is inside the window.
func (p *PartitionPolicy) partitionActive() bool {
	if p.start <= 0 && p.end <= 0 {
		return false // off
	}
	now := p.now()
	if now < p.start {
		return false
	}
	if p.end <= 0 {
		return true
	}
	return now < p.end
}

// Latency returns zero (partition doesn't add latency, it drops).
func (p *PartitionPolicy) Latency(src, dst string, payload []byte) time.Duration {
	return 0
}

// ShouldDrop drops ALL cross-group traffic during the partition window.
func (p *PartitionPolicy) ShouldDrop(src, dst string, payload []byte) bool {
	if !p.partitionActive() {
		return false
	}
	return p.groupFn(src) != p.groupFn(dst)
}

// IsPartitioned reports whether the partition window is currently active.
func (p *PartitionPolicy) IsPartitioned() bool { return p.partitionActive() }
