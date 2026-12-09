package fake

import (
	"github.com/lawRathod/GoDES/seed"
)

type PartitionPolicy struct {
	now     func() seed.SimTime // injected clock (bubble: virtual elapsed)
	startMs int64
	endMs   int64 // 0 = open-ended from StartMs
	groupFn func(host string) int
}

// PartitionConfig configures a PartitionPolicy.
type PartitionConfig struct {
	StartMs int64 // partition window start (sim ticks)
	EndMs   int64 // window end; 0 = open-ended
	GroupFn func(host string) int
}

// NewPartitionPolicy creates a partition policy.
func NewPartitionPolicy(now func() seed.SimTime, cfg PartitionConfig) *PartitionPolicy {
	group := cfg.GroupFn
	if group == nil {
		group = defaultGroup
	}
	return &PartitionPolicy{
		now:     now,
		startMs: cfg.StartMs,
		endMs:   cfg.EndMs,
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
	if p.startMs <= 0 && p.endMs <= 0 {
		return false // off
	}
	now := p.now().Int64()
	if now < p.startMs {
		return false
	}
	if p.endMs <= 0 {
		return true
	}
	return now < p.endMs
}

// Latency returns zero (partition doesn't add latency, it drops).
func (p *PartitionPolicy) Latency(src, dst string, payload []byte) seed.SimTime {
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
