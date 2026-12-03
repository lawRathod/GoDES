package raft

import (
	"sync"
	"sync/atomic"
	"time"

	hraft "github.com/hashicorp/raft"
)

// blockableStore is the #666 precondition, expressed as the thing the issue names: the leader's disk stalls.
type blockableStore struct {
	*hraft.InmemStore
	mu    sync.Mutex
	gate  chan struct{} // non-nil while stalled; closed to release
	delay atomic.Int64  // ms added to every StoreLog: the "slow disk" that makes the cluster the bottleneck
}

// stall blocks every subsequent GetLog until it is called with false. Idempotent.
func (b *blockableStore) stall(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on && b.gate == nil {
		b.gate = make(chan struct{})
	}
	if !on && b.gate != nil {
		close(b.gate)
		b.gate = nil
	}
}

// StoreLog with an optional delay models fsync latency: the lever that lowers the cluster's own capacity
// without touching the client (concurrency and link latency both hit the simulated net's limit first).
func (b *blockableStore) StoreLog(log *hraft.Log) error {
	if d := b.delay.Load(); d > 0 {
		time.Sleep(time.Duration(d) * time.Millisecond)
	}
	return b.InmemStore.StoreLog(log)
}

func (b *blockableStore) StoreLogs(logs []*hraft.Log) error {
	if d := b.delay.Load(); d > 0 {
		time.Sleep(time.Duration(d) * time.Millisecond)
	}
	return b.InmemStore.StoreLogs(logs)
}

func (b *blockableStore) GetLog(index uint64, log *hraft.Log) error {
	b.mu.Lock()
	gate := b.gate
	b.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return b.InmemStore.GetLog(index, log)
}
