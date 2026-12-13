package kvstore

import (
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// node is one simulated machine: its mount, its address, and the server
// incarnation currently running there. A crash clears the server; a restart
// installs a fresh one over the same mount and address.
type node struct {
	name    string
	addr    string
	dir     string
	cluster *cluster

	mu   sync.Mutex
	srv  *server
	done chan struct{}
}

func (n *node) current() *server {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.srv
}

type cluster struct {
	cfg   Config
	sys   *System
	nodes []*node
}

func (c *cluster) leaderServer() *server {
	now := time.Now()
	for _, nd := range c.nodes {
		srv := nd.current()
		if srv == nil {
			continue
		}
		srv.mu.Lock()
		leader := srv.isLeaderLocked(now)
		srv.mu.Unlock()
		if leader {
			return srv
		}
	}
	return nil
}

func (c *cluster) leaderCount() int {
	now := time.Now()
	n := 0
	for _, nd := range c.nodes {
		srv := nd.current()
		if srv == nil {
			continue
		}
		srv.mu.Lock()
		if srv.isLeaderLocked(now) {
			n++
		}
		srv.mu.Unlock()
	}
	return n
}

// leadership is one interval in which a node served as leader. The check is
// that no two intervals from different nodes overlap; "stuck" or open
// intervals are closed at the snapshot time.
type leadership struct {
	Node    string `json:"node"`
	Term    uint64 `json:"term"`
	StartNs int64  `json:"start_ns"`
	EndNs   int64  `json:"end_ns,omitempty"`
}

type nodeView struct {
	Node      string `json:"node"`
	Role      string `json:"role,omitempty"`
	Term      uint64 `json:"term,omitempty"`
	Leader    string `json:"leader,omitempty"`
	Applied   uint64 `json:"applied,omitempty"`
	LastIndex uint64 `json:"last_index,omitempty"`
	LogLen    int    `json:"log_len,omitempty"`
}

type verifyResult struct {
	Acked    int      `json:"acked"`
	Verified int      `json:"verified"`
	Missing  []string `json:"missing,omitempty"`
	NoLeader bool     `json:"no_leader,omitempty"`
	AtMs     int64    `json:"at_ms,omitempty"`
}

// hostEnv is the part of a run's world the system uses. runner.Env is the
// bench implementation; TestGodes adapts *godes.World with the same methods.
// Keeping the system on this seam is what lets the bench and the godes.Run
// entry point build an identical cluster.
type hostEnv interface {
	Mount(string) (string, error)
	VFSDigest() (string, error)
	Node(string, func(), ...runner.NodeOptions)
}

// System is one run of the replicated store and its open-loop client.
type System struct {
	cfg   Config
	env   hostEnv
	seed  int64
	start time.Time

	cluster *cluster
	client  *client

	leadMu     sync.Mutex
	leadership []leadership
	leadSendMu sync.Mutex
	recording  bool
	leadCh     chan leadershipEvent
	leadStop   chan struct{}
	leadDone   chan struct{}

	crashMu  sync.Mutex
	crashes  int
	restarts int

	sampleMu       sync.Mutex
	samples        []runner.Sample
	lastOffered    int64
	lastOK         int64
	lastFailed     int64
	lastRetries    int64
	lastP99        int64
	lastExpired    int64
	lastApplied    int64
	expiredWork    atomic.Int64
	expiredDropped atomic.Int64
	applied        atomic.Int64

	verify verifyResult
	vfs    string
	nodes  []nodeView

	snapMu sync.Mutex
	snap   *snapshot
	closed bool

	stopOnce sync.Once
}

// Build is the ONE way this cluster comes up: mount three disks, start three
// servers on their node-labelled goroutines, and return the live system.
func Build(t *testing.T, e hostEnv, seed int64, cfg Config) (*System, error) {
	t.Helper()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("kvstore: %w", err)
	}
	s := &System{
		cfg: cfg, env: e, seed: seed, start: time.Now(),
		recording: true,
		leadCh:    make(chan leadershipEvent, 256),
		leadStop:  make(chan struct{}),
		leadDone:  make(chan struct{}),
	}
	go s.recordLeadership()
	c := &cluster{cfg: cfg, sys: s}
	s.cluster = c
	for i, name := range Names {
		dir, err := e.Mount(name)
		if err != nil {
			return nil, fmt.Errorf("mount %s: %w", name, err)
		}
		c.nodes = append(c.nodes, &node{name: name, addr: Addrs[i], dir: dir, cluster: c})
	}
	for _, n := range c.nodes {
		if err := n.start(); err != nil {
			for _, started := range c.nodes {
				started.stop()
			}
			return nil, err
		}
	}
	s.client = newClient(s)
	return s, nil
}

// NodeControl is what the runner's node director uses for a scheduled crash:
// Stop tears down the server after the disk and transport have been cut, and
// Start brings a fresh process up over the same mount and address.
func (s *System) NodeControl() map[string]runner.NodeControl {
	out := map[string]runner.NodeControl{}
	for _, n := range s.cluster.nodes {
		name := n.name
		nd := n
		out[name] = runner.NodeControl{
			Stop: func() {
				s.noteCrash()
				nd.stop()
				s.endLeadership(name)
			},
			Start: func() error {
				s.noteRestart()
				return nd.start()
			},
		}
	}
	return out
}

func (s *System) noteCrash() {
	s.crashMu.Lock()
	s.crashes++
	s.crashMu.Unlock()
}

func (s *System) noteRestart() {
	s.crashMu.Lock()
	s.restarts++
	s.crashMu.Unlock()
}

// leadershipEvent is sent by a node and timestamped by the recorder. A node's
// own clock is exactly what a clock fault may move, so the interval must be
// measured on the harness's clock, not the server's.
type leadershipEvent struct {
	node  string
	term  uint64
	start bool
}

func (s *System) startLeadership(name string, term uint64) {
	s.sendLeadership(leadershipEvent{node: name, term: term, start: true})
}

func (s *System) endLeadership(name string) {
	s.sendLeadership(leadershipEvent{node: name})
}

func (s *System) sendLeadership(ev leadershipEvent) {
	s.leadSendMu.Lock()
	defer s.leadSendMu.Unlock()
	if !s.recording {
		return
	}
	select {
	case s.leadCh <- ev:
	case <-s.leadStop:
	}
}

// recordLeadership timestamps leadership transitions on the harness's clock.
// The recorder is started in Build, before any server, and stopped at the
// snapshot.
func (s *System) recordLeadership() {
	defer close(s.leadDone)
	record := func(ev leadershipEvent) {
		now := time.Since(s.start).Nanoseconds()
		s.leadMu.Lock()
		defer s.leadMu.Unlock()
		if ev.start {
			s.leadership = append(s.leadership, leadership{Node: ev.node, Term: ev.term, StartNs: now})
			return
		}
		for i := len(s.leadership) - 1; i >= 0; i-- {
			if s.leadership[i].Node == ev.node && s.leadership[i].EndNs == 0 {
				s.leadership[i].EndNs = now
				return
			}
		}
	}
	for {
		select {
		case ev := <-s.leadCh:
			record(ev)
		case <-s.leadStop:
			for {
				select {
				case ev := <-s.leadCh:
					record(ev)
				default:
					return
				}
			}
		}
	}
}

func (s *System) stopLeadership() {
	s.leadSendMu.Lock()
	if s.recording {
		s.recording = false
		close(s.leadStop)
	}
	s.leadSendMu.Unlock()
	<-s.leadDone
}

// Drive offers the open-loop load, waits for every request to settle, and then
// reads every acknowledged key back from whatever leader exists. It returns nil
// even when the system is broken: the checks are the verdict, not a drive error.
func (s *System) Drive() error {
	s.client.begin = time.Now()
	stopSampler := make(chan struct{})
	samplerDone := make(chan struct{})
	s.sampleOnce() // the t=0 row, so every lane covers the whole run
	go s.sampleLoop(stopSampler, samplerDone)
	// Wait for the first leader before offering load. The election is part of
	// the world, not a fault; a client that starts into an empty term only
	// measures its own retry loop.
	for waited := time.Duration(0); waited < time.Second && s.cluster.leaderCount() == 0; waited += 10 * time.Millisecond {
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.client.startPacer()
		}()
		go func() {
			defer wg.Done()
			s.client.startBurst()
		}()
		if s.cfg.BugRetryBackoff && (s.cfg.StormWrites > 0 || s.cfg.StormPerBurst > 0) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.client.startStorm()
			}()
		}
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		// Keep the world running to the horizon, so the last window is
		// observed rather than cut off at the last arrival.
		for time.Since(s.client.begin) < time.Duration(s.cfg.HorizonMs)*time.Millisecond {
			time.Sleep(10 * time.Millisecond)
		}
	case <-time.After(time.Duration(s.cfg.HorizonMs) * time.Millisecond):
	}
	s.client.cancelAll()
	close(stopSampler)
	<-samplerDone
	s.sampleOnce()

	s.verify = s.verifyAcked()
	s.closeSnapshot()
	return nil
}

func (s *System) sampleLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.sampleOnce()
		}
	}
}

// sampleOnce records the counters the story panel plots. The counters are
// cumulative; the sample carries the delta, so a rate lane is count/100ms.
func (s *System) sampleOnce() {
	s.sampleMu.Lock()
	defer s.sampleMu.Unlock()
	offered := s.client.offered.Load()
	ok := s.client.goodput.Load()
	failed := s.client.failed.Load()
	retries := s.client.retries.Load()
	expired := s.expiredWork.Load()
	applied := s.applied.Load()
	depth, waitP99 := 0, time.Duration(0)
	if srv := s.cluster.leaderServer(); srv != nil {
		depth, waitP99 = srv.queueSnapshot()
	}
	vals := map[string]float64{
		"offered":           float64(offered - s.lastOffered),
		"goodput":           float64(ok - s.lastOK),
		"backlog":           float64(offered - ok - failed),
		"retries":           float64(retries - s.lastRetries),
		"queue_depth":       float64(depth),
		"queue_wait_p99_ms": float64(waitP99.Milliseconds()),
		"expired_work":      float64(expired - s.lastExpired),
		"applied":           float64(applied - s.lastApplied),
		"leader":            float64(s.cluster.leaderCount()),
	}
	if p, has := s.client.takeLatencies(); has {
		s.lastP99 = p
		vals["p99_ms"] = float64(p)
	} else {
		vals["p99_ms"] = float64(s.lastP99)
	}
	s.lastOffered, s.lastOK, s.lastFailed, s.lastRetries = offered, ok, failed, retries
	s.lastExpired = expired
	s.lastApplied = applied
	s.samples = append(s.samples, runner.Sample{AtMs: time.Since(s.start).Milliseconds(), Values: vals})
}

func (s *System) verifyAcked() verifyResult {
	acked := s.client.ackedWrites()
	out := verifyResult{Acked: len(acked), AtMs: time.Since(s.start).Milliseconds()}
	if len(acked) == 0 {
		return out
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, w := range acked {
		value, found, ok := s.client.read(w.Key, deadline)
		switch {
		case !ok:
			out.NoLeader = true
			return out
		case !found || value != w.Value:
			out.Missing = append(out.Missing, fmt.Sprintf("%s (want %s, got %s found=%v)", w.Key, w.Value, value, found))
		default:
			out.Verified++
		}
		if len(out.Missing) >= 16 {
			break
		}
	}
	out.AtMs = time.Since(s.start).Milliseconds()
	return out
}

// closeSnapshot freezes the verdict evidence. Open leadership intervals are
// closed at this instant, so a leader still serving at the end is not an
// overlap with itself.
func (s *System) closeSnapshot() {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if s.closed {
		return
	}
	s.stopLeadership()
	now := time.Since(s.start).Nanoseconds()
	s.leadMu.Lock()
	for i := range s.leadership {
		if s.leadership[i].EndNs == 0 {
			s.leadership[i].EndNs = now
		}
	}
	intervals := append([]leadership(nil), s.leadership...)
	s.leadMu.Unlock()

	s.sampleMu.Lock()
	samples := append([]runner.Sample(nil), s.samples...)
	s.sampleMu.Unlock()

	s.crashMu.Lock()
	crashes, restarts := s.crashes, s.restarts
	s.crashMu.Unlock()

	nodes := make([]nodeView, 0, len(s.cluster.nodes))
	for _, n := range s.cluster.nodes {
		v := nodeView{Node: n.name}
		if srv := n.current(); srv != nil {
			srv.mu.Lock()
			v.Role = string(srv.role)
			v.Term = srv.term
			v.Leader = srv.leader
			v.Applied = srv.appliedIndex
			v.LastIndex = srv.lastIndexLocked()
			v.LogLen = len(srv.entries)
			srv.mu.Unlock()
		}
		nodes = append(nodes, v)
	}
	vfs, err := s.env.VFSDigest()
	if err != nil {
		vfs = "unreadable: " + err.Error()
	}
	s.vfs = vfs
	s.nodes = nodes
	s.snap = &snapshot{
		cfg:            s.cfg,
		client:         s.client.snapshot(),
		leadership:     intervals,
		crashes:        crashes,
		restarts:       restarts,
		verify:         s.verify,
		expiredWork:    s.expiredWork.Load(),
		expiredDropped: s.expiredDropped.Load(),
		applied:        s.applied.Load(),
		vfs:            vfs,
		nodes:          nodes,
		samples:        samples,
		closed:         true,
	}
	s.closed = true
}

// Stop tears the world down after the checks. No goroutine outlives the bubble.
func (s *System) Stop() {
	s.stopOnce.Do(func() {
		if s.client != nil {
			s.client.stop()
		}
		for _, n := range s.cluster.nodes {
			n.stop()
		}
	})
}

// snapshot is the consistent view the checks read.
type snapshot struct {
	cfg            Config
	client         clientSnapshot
	leadership     []leadership
	crashes        int
	restarts       int
	verify         verifyResult
	expiredWork    int64
	expiredDropped int64
	applied        int64
	vfs            string
	nodes          []nodeView
	samples        []runner.Sample
	closed         bool
}

func (s *System) snapshot() *snapshot {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	return s.snap
}

// Samples is the plot-shaped view. The story lane names are the ones the
// bench declares.
func (s *System) Samples() []runner.Sample {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if s.snap == nil {
		return nil
	}
	return append([]runner.Sample(nil), s.snap.samples...)
}

// Phases declares the burst. The viewer shades it and labels the post-window
// state stuck when goodput is still zero.
func (s *System) Phases() []runner.Phase {
	if !s.cfg.BurstDeclared() {
		return nil
	}
	return []runner.Phase{s.cfg.BurstPhase()}
}

// PushWindow tells the regime arithmetic which interval was the trigger.
func (s *System) PushWindow() runner.RegimeWindow {
	if !s.cfg.BurstDeclared() {
		return runner.RegimeWindow{}
	}
	return runner.RegimeWindow{StartMs: int64(s.cfg.BurstAtMs), EndMs: int64(s.cfg.BurstEndMs())}
}

// Details is this run's evidence beyond the checks.
func (s *System) Details() any {
	snap := s.snapshot()
	if snap == nil {
		return map[string]any{"closed": false}
	}
	intervals := make([]map[string]any, 0, len(snap.leadership))
	for _, l := range snap.leadership {
		intervals = append(intervals, map[string]any{
			"node": l.Node, "term": l.Term,
			"start_ms": l.StartNs / int64(time.Millisecond),
			"end_ms":   l.EndNs / int64(time.Millisecond),
		})
	}
	return map[string]any{
		"world":           snap.cfg.String(),
		"bugs":            snap.cfg.bugs(),
		"fault":           snap.cfg.Fault,
		"offered":         snap.client.Offered,
		"ok":              snap.client.OK,
		"failed":          snap.client.Failed,
		"attempts":        snap.client.Attempts,
		"retries":         snap.client.Retries,
		"acked":           snap.verify.Acked,
		"verified":        snap.verify.Verified,
		"missing":         snap.verify.Missing,
		"no_leader":       snap.verify.NoLeader,
		"crashes":         snap.crashes,
		"restarts":        snap.restarts,
		"expired_work":    snap.expiredWork,
		"expired_dropped": snap.expiredDropped,
		"applied":         snap.applied,
		"queue_capacity":  snap.cfg.ApplyQueue,
		"apply_workers":   snap.cfg.ApplyWorkers,
		"leadership":      intervals,
		"nodes":           snap.nodes,
		"vfs_digest":      snap.vfs,
		"burst_end_ms":    snap.cfg.BurstEndMs(),
	}
}

// Envelope is this bench's deterministic identity: the world, the outcome
// counters and every leadership interval, in node/term order.
func (s *System) Envelope() string {
	snap := s.snapshot()
	if snap == nil {
		return "unclosed"
	}
	out := fmt.Sprintf("%s offered=%d ok=%d failed=%d attempts=%d retries=%d acked=%d verified=%d missing=%d crashes=%d restarts=%d expired_work=%d expired_dropped=%d applied=%d",
		snap.cfg.String(), snap.client.Offered, snap.client.OK, snap.client.Failed,
		snap.client.Attempts, snap.client.Retries, snap.verify.Acked, snap.verify.Verified,
		len(snap.verify.Missing), snap.crashes, snap.restarts, snap.expiredWork, snap.expiredDropped, snap.applied)
	ls := append([]leadership(nil), snap.leadership...)
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].StartNs != ls[j].StartNs {
			return ls[i].StartNs < ls[j].StartNs
		}
		return ls[i].Node < ls[j].Node
	})
	for _, l := range ls {
		out += fmt.Sprintf(" leader:%s/%d@%d-%d", l.Node, l.Term, l.StartNs/int64(time.Millisecond), l.EndNs/int64(time.Millisecond))
	}
	for _, n := range snap.nodes {
		out += fmt.Sprintf(" node:%s=%s/term=%d/log=%d", n.Node, n.Role, n.Term, n.LogLen)
	}
	return out
}

func (s *System) Describe() string { return s.cfg.String() }
