package raft

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	hraft "github.com/hashicorp/raft"
)

// errPeerDown is what a call to an unavailable node returns. It is deliberately NOT
// hraft.ErrNotLeader: the two are different states and a study must not read one as the other.
var errPeerDown = errors.New("raft: peer unavailable (process down)")

// gate is the PROCESS-LEVEL availability of each peer, which is not the same thing as a packet fault.
type gate struct {
	mu   sync.RWMutex
	down map[hraft.ServerID]bool
}

func newGate() *gate { return &gate{down: make(map[hraft.ServerID]bool)} }

func (g *gate) isDown(id hraft.ServerID) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.down[id]
}

func (g *gate) set(id hraft.ServerID, down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if down {
		g.down[id] = true
		return
	}
	delete(g.down, id)
}

type gateTransport struct {
	hraft.Transport
	gate     *gate
	id       hraft.ServerID
	out      chan hraft.RPC
	stop     chan struct{}
	wg       sync.WaitGroup
	dropAEIn atomic.Bool
	// blockAETo drops OUTBOUND AppendEntries from THIS node to a peer, keeping RequestVote open: how a
	// follower is made to lag behind a leader that keeps serving the rest.
	blockAETo sync.Map // hraft.ServerID -> struct{}
	delayTo   sync.Map // hraft.ServerID -> int64 (ms)
}

type gatePipeline struct {
	hraft.AppendPipeline
	owner *gateTransport
	peer  hraft.ServerID
}

func (p *gatePipeline) AppendEntries(args *hraft.AppendEntriesRequest,
	resp *hraft.AppendEntriesResponse) (hraft.AppendFuture, error) {
	p.owner.waitPeer(p.peer)
	return p.AppendPipeline.AppendEntries(args, resp)
}

func (t *gateTransport) AppendEntriesPipeline(id hraft.ServerID, target hraft.ServerAddress) (hraft.AppendPipeline, error) {
	inner, err := t.Transport.AppendEntriesPipeline(id, target)
	if err != nil {
		return nil, err
	}
	return &gatePipeline{AppendPipeline: inner, owner: t, peer: id}, nil
}

func (t *gateTransport) waitPeer(id hraft.ServerID) {
	if v, ok := t.delayTo.Load(id); ok {
		if ms, _ := v.(int64); ms > 0 {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
	}
}

func newGateTransport(inner hraft.Transport, g *gate, id hraft.ServerID) *gateTransport {
	t := &gateTransport{Transport: inner, gate: g, id: id, out: make(chan hraft.RPC, 64), stop: make(chan struct{})}
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		// NEVER close t.out: raft's main loop reads it, and a closed channel delivers zero-value RPCs
		// forever -- a spinning main loop, not a clean stop.
		for {
			select {
			case <-t.stop:
				return
			case rpc, ok := <-inner.Consumer():
				if !ok {
					return
				}
				if id, ok := rpcSender(rpc.Command); ok && g.isDown(id) {
					continue
				}
				if t.dropAEIn.Load() {
					if _, isAE := rpc.Command.(*hraft.AppendEntriesRequest); isAE {
						continue
					}
				}
				select {
				case t.out <- rpc:
				case <-t.stop:
					return
				}
			}
		}
	}()
	return t
}

// close stops the forwarding goroutine. It exists because a goroutine parked on the transport at the end
// of a run is a leaked goroutine, and inside the bubble that is a run that never quiesces.
func (t *gateTransport) close() {
	select {
	case <-t.stop:
	default:
		close(t.stop)
	}
	t.wg.Wait()
}

// CloseGate stops every gate's forwarding goroutine. A study calls it at the end of its drive; shutdown
// calls it again defensively (close is idempotent through the stopped check).
func (s *System) CloseGate() {
	for _, g := range s.gates {
		g.close()
	}
}

func (t *gateTransport) Consumer() <-chan hraft.RPC { return t.out }

// rpcSender names the node that SENT an RPC. Every raft request embeds RPCHeader, which carries the
// sender's identity -- the field `timeoutNow` reads none of.
func rpcSender(cmd any) (hraft.ServerID, bool) {
	var id []byte
	switch c := cmd.(type) {
	case *hraft.AppendEntriesRequest:
		id = c.RPCHeader.ID
	case *hraft.RequestVoteRequest:
		id = c.RPCHeader.ID
	case *hraft.RequestPreVoteRequest:
		id = c.RPCHeader.ID
	case *hraft.InstallSnapshotRequest:
		id = c.RPCHeader.ID
	case *hraft.TimeoutNowRequest:
		id = c.RPCHeader.ID
	default:
		return "", false
	}
	return hraft.ServerID(string(id)), true
}

func (t *gateTransport) AppendEntries(id hraft.ServerID, target hraft.ServerAddress,
	a *hraft.AppendEntriesRequest, r *hraft.AppendEntriesResponse) error {
	if t.gate.isDown(id) {
		return errPeerDown
	}
	if _, blocked := t.blockAETo.Load(id); blocked {
		return errPeerDown
	}
	t.waitPeer(id)
	return t.Transport.AppendEntries(id, target, a, r)
}

func (t *gateTransport) RequestVote(id hraft.ServerID, target hraft.ServerAddress,
	a *hraft.RequestVoteRequest, r *hraft.RequestVoteResponse) error {
	if t.gate.isDown(id) {
		return errPeerDown
	}
	t.waitPeer(id)
	return t.Transport.RequestVote(id, target, a, r)
}

func (t *gateTransport) InstallSnapshot(id hraft.ServerID, target hraft.ServerAddress,
	a *hraft.InstallSnapshotRequest, r *hraft.InstallSnapshotResponse, data io.Reader) error {
	if t.gate.isDown(id) {
		return errPeerDown
	}
	return t.Transport.InstallSnapshot(id, target, a, r, data)
}

func (t *gateTransport) TimeoutNow(id hraft.ServerID, target hraft.ServerAddress,
	a *hraft.TimeoutNowRequest, r *hraft.TimeoutNowResponse) error {
	if t.gate.isDown(id) {
		return errPeerDown
	}
	t.waitPeer(id)
	return t.Transport.TimeoutNow(id, target, a, r)
}

// SetPeerDelay makes this node's outbound RPCs to `to` take ms longer (0 clears).
func (s *System) SetPeerDelay(from, to hraft.ServerID, ms int) {
	g := s.gatesByID[from]
	if g == nil {
		return
	}
	g.delayTo.Store(to, int64(ms))
}

// DropInboundAt installs the #666 shape at one node: it hears no AppendEntries (so it can never learn a
// higher term) while its own outbound heartbeats and their rejections keep the lease fed.
func (s *System) DropInboundAt(id hraft.ServerID, on bool) {
	if g := s.gatesByID[id]; g != nil {
		g.dropAEIn.Store(on)
	}
}

// BlockAppendFrom stops one node replicating to a peer, leaving RequestVote traffic alone.
func (s *System) BlockAppendFrom(from, to hraft.ServerID, on bool) {
	g := s.gatesByID[from]
	if g == nil {
		return
	}
	if on {
		g.blockAETo.Store(to, struct{}{})
		return
	}
	g.blockAETo.Delete(to)
}

// SetUnavailable marks a peer's process down (or back up). Both directions follow from it: this node
// stops dialing it, and RPCs it sends are dropped before raft's handlers.
func (s *System) SetUnavailable(id hraft.ServerID, down bool) { s.gate.set(id, down) }

// GuardDropped reports how many copies the receiver-side guard suppressed (zero when no guard is set).
func (s *System) GuardDropped() int64 {
	var n int64
	for _, m := range s.messages {
		n += m.dropped.Load()
	}
	return n
}

// SetReceiverGuard installs the counterfactual fix on every node's message site: a copy is dropped when the receiving node is ALREADY leader.
func (s *System) SetReceiverGuard() {
	for _, m := range s.messages {
		if m.isLeader != nil {
			m.guard = m.isLeader
		}
	}
}
