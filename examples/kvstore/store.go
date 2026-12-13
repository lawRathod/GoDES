package kvstore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/seed"
)

// The wire protocol is one JSON request per connection. It is deliberately
// boring: a line-oriented RPC is enough to show a replicated log, a lease and
// a leader, without adding a framework to the example.
type rpcRequest struct {
	Op   string `json:"op"`
	From string `json:"from,omitempty"`
	Term uint64 `json:"term,omitempty"`

	// vote
	LastLogIndex uint64 `json:"last_log_index,omitempty"`
	LastLogTerm  uint64 `json:"last_log_term,omitempty"`

	// append
	PrevIndex    uint64  `json:"prev_index,omitempty"`
	PrevTerm     uint64  `json:"prev_term,omitempty"`
	Entries      []Entry `json:"entries,omitempty"`
	LeaderCommit uint64  `json:"leader_commit,omitempty"`
	LeaderWallMs int64   `json:"leader_wall_ms,omitempty"`

	// put / get
	ID    uint64 `json:"id,omitempty"`
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
	// DeadlineMs is the client's absolute deadline for this request, on the
	// bubble's wall clock. The apply queue drops a job past it (or, with the
	// queue bug, keeps spending capacity on it).
	DeadlineMs int64 `json:"deadline_ms,omitempty"`
}

type rpcResponse struct {
	Term    uint64 `json:"term"`
	Leader  string `json:"leader,omitempty"`
	Granted bool   `json:"granted,omitempty"`
	Success bool   `json:"success,omitempty"`
	Match   uint64 `json:"match,omitempty"`
	Busy    bool   `json:"busy,omitempty"`
	Found   bool   `json:"found,omitempty"`
	Value   string `json:"value,omitempty"`
	Index   uint64 `json:"index,omitempty"`
	Expired bool   `json:"expired,omitempty"`
	Error   string `json:"error,omitempty"`
	// Status fields, for the client's leader discovery.
	IsLeader bool   `json:"is_leader,omitempty"`
	Role     string `json:"role,omitempty"`
	Applied  uint64 `json:"applied,omitempty"`
	LogLen   uint64 `json:"log_len,omitempty"`
}

// Entry is one replicated log record. A no-op entry is how a new leader
// commits the entries its predecessors left behind.
type Entry struct {
	Index uint64 `json:"i"`
	Term  uint64 `json:"t"`
	ID    uint64 `json:"id,omitempty"`
	Key   string `json:"k,omitempty"`
	Value string `json:"v,omitempty"`
	Noop  bool   `json:"noop,omitempty"`
}

// Log is one node's write-ahead log. It is a JSON-lines file on the node's
// mounted disk; every append ends in fsync. On a fresh file the fixed system
// also fsyncs the directory, because a file's name is not durable until its
// directory entry is. That is the first planted bug: BugDirFsync skips exactly
// that directory sync, so a crash.host can lose a log whose data was synced.
type Log struct {
	dir    string
	f      *os.File
	bugged bool
}

func openLog(dir string, bugged bool) (*Log, error) {
	path := filepath.Join(dir, "wal.jsonl")
	_, statErr := os.Stat(path)
	existed := statErr == nil
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	l := &Log{dir: dir, f: f, bugged: bugged}
	if !existed && !bugged {
		// The file's contents are at the end of append; its NAME is durable
		// only after the directory entry is synced.
		d, err := os.Open(dir)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		err = d.Sync()
		closeErr := d.Close()
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if closeErr != nil {
			_ = f.Close()
			return nil, closeErr
		}
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		_ = f.Close()
		return nil, err
	}
	return l, nil
}

// Replay reads the log back. A trailing partial line is what a crash between
// the write and its fsync can leave; it is discarded, not guessed at.
func (l *Log) Replay() ([]Entry, error) {
	b, err := os.ReadFile(filepath.Join(l.dir, "wal.jsonl"))
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			break
		}
		out = append(out, e)
	}
	return out, nil
}

// Append writes one entry and makes it durable.
func (l *Log) Append(e Entry) error { return l.AppendList([]Entry{e}) }

// AppendList writes a batch and pays one fsync for it.
func (l *Log) AppendList(entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	var b strings.Builder
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if _, err := l.f.WriteString(b.String()); err != nil {
		return err
	}
	return l.f.Sync()
}

// TruncateFrom rewrites the log without entries at or after index. It is used
// only for an uncommitted divergent suffix; a committed entry is never cut.
func (l *Log) TruncateFrom(index uint64, keep []Entry) error {
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	if _, err := l.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	var b strings.Builder
	for _, e := range keep {
		if e.Index >= index {
			continue
		}
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if _, err := l.f.WriteString(b.String()); err != nil {
		return err
	}
	if err := l.f.Sync(); err != nil {
		return err
	}
	_, err := l.f.Seek(0, io.SeekEnd)
	return err
}

func (l *Log) Close() error { return l.f.Close() }

type role string

const (
	follower  role = "follower"
	candidate role = "candidate"
	leader    role = "leader"
)

// server is one node's process. A crash abandons the server and a restart
// makes a fresh one over the same mount and address.
type server struct {
	n   *node
	cfg Config

	mu       sync.Mutex
	term     uint64
	votedFor string
	role     role
	leader   string
	// leaseUntil is the leader's own monotonic lease. The fixed system never
	// reads a wall clock here, which is what makes a node-targeted clock skew
	// harmless; the buggy lease stores a wall-clock deadline instead.
	leaseUntil   time.Time
	lastContact  time.Time
	wallDeadline int64
	electionMs   int

	log          *Log
	entries      []Entry
	commit       uint64
	appliedIndex uint64
	applied      map[string]string
	results      map[uint64]string
	match        map[string]uint64
	commitNoop   bool

	applyQ     chan applyJob
	queueMu    sync.Mutex
	queueWaits []time.Duration

	ln     net.Listener
	stop   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup
	connMu sync.Mutex
	conns  map[net.Conn]struct{}
}

// queueCapacity is the planted queue bug's other shape: the fixed queue is
// bounded by apply_queue, while the zombie arm admits almost everything so a
// burst's stale work has somewhere to wait. The checked queue then keeps that
// work and spends the worker pool on it instead of dropping it at dequeue.
func queueCapacity(c Config) int {
	if c.BugQueueZombie {
		return 1 << 20
	}
	return c.ApplyQueue
}

func newServer(n *node) (*server, error) {
	l, err := openLog(n.dir, n.cluster.cfg.BugDirFsync)
	if err != nil {
		return nil, err
	}
	entries, err := l.Replay()
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	maxTerm := uint64(0)
	for _, e := range entries {
		if e.Term > maxTerm {
			maxTerm = e.Term
		}
	}
	now := time.Now()
	election := n.cluster.cfg.ElectionMs
	if half := election / 2; half > 0 {
		rng := seed.NewSubstreamRNG(uint64(n.cluster.sys.seed), "kvstore.election."+n.name)
		election += int(rng.Int64N(int64(half)))
	}
	return &server{
		n:            n,
		electionMs:   election,
		cfg:          n.cluster.cfg,
		term:         maxTerm,
		role:         follower,
		lastContact:  now,
		wallDeadline: now.UnixMilli() + int64(election),
		log:          l,
		entries:      entries,
		applied:      map[string]string{},
		results:      map[uint64]string{},
		match:        map[string]uint64{},
		applyQ:       make(chan applyJob, queueCapacity(n.cluster.cfg)),
		stop:         make(chan struct{}),
		conns:        map[net.Conn]struct{}{},
	}, nil
}

// start listens, stores the server on the node, and runs it in a goroutine
// labelled with the node's name. The caller waits until the listener exists,
// so a restart that could not bind fails at the node-control callback rather
// than silently leaving the node down.
func (n *node) start() error {
	ready := make(chan error, 1)
	done := make(chan struct{})
	// Env.Node labels the calling goroutine; the server's own goroutines are
	// started from inside it and inherit the label. It runs fn synchronously,
	// so fn returns after handing the server to its serving goroutine.
	n.cluster.sys.env.Node(n.name, func() {
		srv, err := newServer(n)
		if err != nil {
			ready <- err
			return
		}
		ln, err := net.Listen("tcp", n.addr)
		if err != nil {
			_ = srv.log.Close()
			ready <- fmt.Errorf("listen %s: %w", n.addr, err)
			return
		}
		srv.ln = ln
		n.mu.Lock()
		n.srv = srv
		n.done = done
		n.mu.Unlock()
		ready <- nil
		go func() {
			defer close(done)
			srv.serve()
		}()
	})
	if err := <-ready; err != nil {
		return err
	}
	return nil
}

// stop closes the server's listener and endpoints and waits for its goroutines.
func (n *node) stop() {
	n.mu.Lock()
	srv, done := n.srv, n.done
	n.srv, n.done = nil, nil
	n.mu.Unlock()
	if srv == nil {
		return
	}
	srv.shutdown()
	if done != nil {
		<-done
	}
}

func (s *server) shutdown() {
	s.once.Do(func() { close(s.stop) })
	if s.ln != nil {
		_ = s.ln.Close()
	}
	s.connMu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.connMu.Unlock()
	s.wg.Wait()
	_ = s.log.Close()
}

func (s *server) serve() {
	s.wg.Add(3 + s.cfg.ApplyWorkers)
	go func() {
		defer s.wg.Done()
		s.acceptLoop()
	}()
	go func() {
		defer s.wg.Done()
		s.loop()
	}()
	go func() {
		defer s.wg.Done()
		s.heartbeatLoop()
	}()
	for i := 0; i < s.cfg.ApplyWorkers; i++ {
		go func() {
			defer s.wg.Done()
			s.applyLoop()
		}()
	}
	<-s.stop
	s.connMu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.connMu.Unlock()
	_ = s.ln.Close()
}

func (s *server) acceptLoop() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.connMu.Lock()
		s.conns[c] = struct{}{}
		s.connMu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.connMu.Lock()
				delete(s.conns, c)
				s.connMu.Unlock()
				_ = c.Close()
			}()
			s.handleConn(c)
		}()
	}
}

func (s *server) handleConn(c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(time.Duration(2*s.cfg.AttemptTimeoutMs) * time.Millisecond))
	var req rpcRequest
	dec := json.NewDecoder(io.LimitReader(c, 1<<20))
	if err := dec.Decode(&req); err != nil {
		return
	}
	resp := s.handle(req)
	if err := json.NewEncoder(c).Encode(resp); err != nil {
		return
	}
	// Wait for the peer's close before closing this end. A delayed transport
	// delivers the response after the write returns, and an immediate close
	// would put its FIN ahead of those bytes. Waiting for the client's close is
	// what a one-request-per-connection server does with a keep-alive-less
	// protocol, and it costs only the client's own decode.
	_ = c.SetDeadline(time.Now().Add(time.Duration(2*s.cfg.AttemptTimeoutMs+20) * time.Millisecond))
	var sink [1]byte
	_, _ = c.Read(sink[:])
}

func (s *server) handle(req rpcRequest) rpcResponse {
	switch req.Op {
	case "vote":
		return s.handleVote(req)
	case "append":
		return s.handleAppend(req)
	case "heartbeat":
		return s.handleHeartbeat(req)
	case "put":
		return s.handlePut(req)
	case "get":
		return s.handleGet(req)
	case "status":
		return s.handleStatus()
	default:
		return rpcResponse{Error: "unknown op " + req.Op}
	}
}

func (s *server) handleStatus() rpcResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	return rpcResponse{
		Term:     s.term,
		Leader:   s.leader,
		IsLeader: s.isLeaderLocked(time.Now()),
		Role:     string(s.role),
		Applied:  s.appliedIndexLocked(),
		LogLen:   uint64(len(s.entries)),
	}
}

func (s *server) handleVote(req rpcRequest) rpcResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Term < s.term {
		return rpcResponse{Term: s.term, Leader: s.leader}
	}
	// A leader that still holds its lease ignores a disruption request. That is
	// the lease's promise: the old leader keeps serving until its own monotonic
	// deadline, and a follower that waits its election timeout cannot ask
	// before that deadline passes. The planted clock bug makes a follower ask
	// early, which is the only way around this guard.
	if req.Term > s.term && s.role == leader && s.isLeaderLocked(time.Now()) {
		return rpcResponse{Term: s.term, Leader: s.leader, Granted: false}
	}
	if req.Term > s.term {
		s.becomeFollowerLocked(req.Term, "")
	}
	lastIdx, lastTerm := s.lastLogLocked()
	upToDate := req.LastLogTerm > lastTerm || (req.LastLogTerm == lastTerm && req.LastLogIndex >= lastIdx)
	granted := upToDate && (s.votedFor == "" || s.votedFor == req.From)
	if granted {
		s.votedFor = req.From
		s.resetElectionLocked(time.Now())
	}
	return rpcResponse{Term: s.term, Leader: s.leader, Granted: granted}
}

func (s *server) handleAppend(req rpcRequest) rpcResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Term < s.term {
		return rpcResponse{Term: s.term, Leader: s.leader, Match: s.lastIndexLocked()}
	}
	if req.Term > s.term {
		s.becomeFollowerLocked(req.Term, req.From)
	}
	s.leader = req.From
	now := time.Now()
	s.resetElectionLocked(now)
	if s.cfg.BugLeaseClock {
		// The planted bug: the follower stores the LEADER's wall-clock
		// deadline and later compares it with its own wall clock. A forward
		// step makes a live lease look expired.
		s.wallDeadline = req.LeaderWallMs + int64(s.electionMs)
	}
	last := s.lastIndexLocked()
	if req.PrevIndex > last {
		return rpcResponse{Term: s.term, Leader: s.leader, Match: last}
	}
	if req.PrevIndex > 0 {
		prevTerm := s.entries[req.PrevIndex-1].Term
		if prevTerm != req.PrevTerm {
			if req.PrevIndex <= s.commit {
				return rpcResponse{Term: s.term, Leader: s.leader, Match: last, Error: "prev term mismatch at a committed index"}
			}
			if err := s.truncateLocked(req.PrevIndex, req.PrevIndex-1); err != nil {
				return rpcResponse{Term: s.term, Leader: s.leader, Match: last, Error: err.Error()}
			}
			return rpcResponse{Term: s.term, Leader: s.leader, Match: req.PrevIndex - 1}
		}
	}
	appendFrom := req.PrevIndex + 1
	if len(req.Entries) > 0 && appendFrom <= s.lastIndexLocked() {
		// An entry at this index already exists. If it is the same entry, skip
		// it; otherwise cut the uncommitted suffix and take the leader's.
		have := s.entries[appendFrom-1]
		if have.Term != req.Entries[0].Term || have.Index != req.Entries[0].Index {
			if appendFrom <= s.commit {
				return rpcResponse{Term: s.term, Leader: s.leader, Match: s.lastIndexLocked(), Error: "conflict at a committed index"}
			}
			if err := s.truncateLocked(appendFrom, appendFrom-1); err != nil {
				return rpcResponse{Term: s.term, Leader: s.leader, Match: s.lastIndexLocked(), Error: err.Error()}
			}
		}
	}
	var fresh []Entry
	next := s.lastIndexLocked() + 1
	for _, e := range req.Entries {
		if e.Index < next {
			continue
		}
		if e.Index != next {
			return rpcResponse{Term: s.term, Leader: s.leader, Match: s.lastIndexLocked(), Error: "non-contiguous append"}
		}
		fresh = append(fresh, e)
		next++
	}
	if len(fresh) > 0 {
		if err := s.log.AppendList(fresh); err != nil {
			return rpcResponse{Term: s.term, Leader: s.leader, Match: s.lastIndexLocked(), Error: err.Error()}
		}
		s.entries = append(s.entries, fresh...)
	}
	if req.LeaderCommit > s.commit {
		c := req.LeaderCommit
		if c > s.lastIndexLocked() {
			c = s.lastIndexLocked()
		}
		s.commit = c
		s.applyLocked()
	}
	return rpcResponse{Term: s.term, Leader: s.leader, Success: true, Match: s.lastIndexLocked()}
}

type applyJob struct {
	req   rpcRequest
	at    time.Time
	reply chan rpcResponse
}

// handlePut admits a write to the bounded apply queue. A full queue is a
// refusal, not a wait: that is the point a retry storm hammers, and it is what
// keeps the server's memory bounded while a client is timing out.
func (s *server) handlePut(req rpcRequest) rpcResponse {
	s.mu.Lock()
	if !s.isLeaderLocked(time.Now()) {
		resp := rpcResponse{Term: s.term, Leader: s.leader}
		s.mu.Unlock()
		return resp
	}
	if v, ok := s.results[req.ID]; ok {
		term, idx := s.term, s.commit
		s.mu.Unlock()
		return rpcResponse{Term: term, Leader: s.name(), Success: true, Value: v, Index: idx}
	}
	term := s.term
	s.mu.Unlock()

	job := applyJob{req: req, at: time.Now(), reply: make(chan rpcResponse, 1)}
	select {
	case s.applyQ <- job:
	default:
		return rpcResponse{Term: term, Leader: s.name(), Busy: true}
	}
	select {
	case resp := <-job.reply:
		return resp
	case <-time.After(time.Duration(s.cfg.AttemptTimeoutMs) * time.Millisecond):
		// The job stays queued: the work is already admitted, and a retry
		// with the same ID will find the result. The client's attempt is over.
		return rpcResponse{Term: term, Leader: s.name(), Busy: true}
	case <-s.stop:
		return rpcResponse{Term: term, Leader: s.name(), Error: "stopped"}
	}
}

// applyLoop is one of the fixed apply workers. FIFO is the queue's order, so a
// burst that fills the queue is served in offer order; the workers only decide
// how fast the queue drains.
func (s *server) applyLoop() {
	for {
		select {
		case <-s.stop:
			return
		case job := <-s.applyQ:
			s.applyOne(job)
		}
	}
}

func (s *server) applyOne(job applyJob) {
	s.recordQueueWait(time.Since(job.at))
	expired := job.req.DeadlineMs > 0 && time.Now().UnixMilli() > job.req.DeadlineMs
	if expired && !s.cfg.BugQueueZombie {
		// The fixed queue drops work the client already gave up on. Dropping
		// at dequeue, not at admission, is what makes the queue depth and wait
		// observably different from the zombie arm.
		s.n.cluster.sys.expiredDropped.Add(1)
		s.mu.Lock()
		term, leader := s.term, s.leader
		s.mu.Unlock()
		select {
		case job.reply <- rpcResponse{Term: term, Leader: leader, Expired: true}:
		default:
		}
		return
	}
	if expired {
		s.n.cluster.sys.expiredWork.Add(1)
	}
	// The applied counter is server work done, including work the client has
	// already abandoned. It is the throughput lane next to goodput.
	s.n.cluster.sys.applied.Add(1)
	reply := func(resp rpcResponse) {
		select {
		case job.reply <- resp:
		default:
		}
	}
	// The service time is paid even when the client has already timed out.
	// That stale work is what makes a no-backoff storm consume capacity.
	if s.cfg.ServiceMs > 0 {
		time.Sleep(time.Duration(s.cfg.ServiceMs) * time.Millisecond)
	}
	s.mu.Lock()
	if !s.isLeaderLocked(time.Now()) {
		resp := rpcResponse{Term: s.term, Leader: s.leader}
		s.mu.Unlock()
		reply(resp)
		return
	}
	if v, ok := s.results[job.req.ID]; ok {
		term, idx := s.term, s.commit
		s.mu.Unlock()
		reply(rpcResponse{Term: term, Leader: s.name(), Success: true, Value: v, Index: idx})
		return
	}
	term := s.term
	e := Entry{Index: s.lastIndexLocked() + 1, Term: term, ID: job.req.ID, Key: job.req.Key, Value: job.req.Value}
	if err := s.log.Append(e); err != nil {
		s.mu.Unlock()
		reply(rpcResponse{Term: term, Leader: s.name(), Error: err.Error()})
		return
	}
	s.entries = append(s.entries, e)
	index := e.Index
	s.mu.Unlock()

	s.replicateAllAndCommit()
	s.mu.Lock()
	committed := s.commit
	value, found := s.results[job.req.ID]
	isLeader := s.isLeaderLocked(time.Now())
	s.mu.Unlock()
	if !isLeader {
		reply(rpcResponse{Term: term, Leader: s.leader})
		return
	}
	if committed >= index && found {
		reply(rpcResponse{Term: term, Leader: s.name(), Success: true, Value: value, Index: index})
		return
	}
	reply(rpcResponse{Term: term, Leader: s.name(), Busy: true, Index: index})
}

// recordQueueWait keeps the waits seen by the workers since the last sample.
// The system samples every 100ms, so the p99 is the interval's tail.
func (s *server) recordQueueWait(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.queueMu.Lock()
	s.queueWaits = append(s.queueWaits, d)
	s.queueMu.Unlock()
}

// queueSnapshot is the depth and the interval's wait p99. It is read from the
// leader by the sampler; a non-leader has no admitted work to report.
func (s *server) queueSnapshot() (depth int, p99 time.Duration) {
	depth = len(s.applyQ)
	s.queueMu.Lock()
	waits := s.queueWaits
	s.queueWaits = nil
	s.queueMu.Unlock()
	if len(waits) == 0 {
		return depth, 0
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	idx := (len(waits)*99 + 99) / 100
	if idx < 1 {
		idx = 1
	}
	if idx > len(waits) {
		idx = len(waits)
	}
	return depth, waits[idx-1]
}

func (s *server) handleGet(req rpcRequest) rpcResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isLeaderLocked(time.Now()) {
		return rpcResponse{Term: s.term, Leader: s.leader}
	}
	v, ok := s.applied[req.Key]
	return rpcResponse{Term: s.term, Leader: s.leader, IsLeader: true, Found: ok, Value: v}
}

// replicateAllAndCommit is the leader's commit path: send the missing suffix
// to every peer, then commit the highest index a majority holds. The caller
// holds applyMu, so a leader can have one replication round in flight.
func (s *server) replicateAllAndCommit() {
	s.mu.Lock()
	if s.role != leader {
		s.mu.Unlock()
		return
	}
	last := s.lastIndexLocked()
	term := s.term
	s.mu.Unlock()
	for _, name := range Names {
		if name == s.n.name {
			continue
		}
		s.replicateTo(name, last, term)
	}
	s.mu.Lock()
	match := []uint64{last}
	for _, name := range Names {
		if name == s.n.name {
			continue
		}
		match = append(match, s.match[name])
	}
	sort.Slice(match, func(i, j int) bool { return match[i] < match[j] })
	// majority is the median of three nodes, self included.
	commit := match[len(match)/2]
	if commit > s.commit {
		s.commit = commit
		s.applyLocked()
	}
	s.mu.Unlock()
}

// replicateTo sends the entries peer is missing. A stale match is corrected by
// retrying from the follower's reported last index.
func (s *server) replicateTo(name string, last, term uint64) {
	for tries := 0; tries < 4; tries++ {
		s.mu.Lock()
		if s.role != leader || s.term != term {
			s.mu.Unlock()
			return
		}
		match, ok := s.match[name]
		if !ok || match > last {
			match = 0
		}
		next := match + 1
		var entries []Entry
		if next <= last {
			entries = append([]Entry(nil), s.entries[next-1:last]...)
		}
		prev := next - 1
		prevTerm := uint64(0)
		if prev > 0 && prev <= uint64(len(s.entries)) {
			prevTerm = s.entries[prev-1].Term
		}
		req := rpcRequest{
			Op: "append", From: s.n.name, Term: term,
			PrevIndex: prev, PrevTerm: prevTerm, Entries: entries,
			LeaderCommit: s.commit, LeaderWallMs: time.Now().UnixMilli(),
		}
		s.mu.Unlock()

		resp, err := s.call(name, req)
		if err != nil {
			return
		}
		s.mu.Lock()
		if resp.Term > s.term {
			s.becomeFollowerLocked(resp.Term, resp.Leader)
			s.mu.Unlock()
			return
		}
		if resp.Success {
			if resp.Match > s.match[name] {
				s.match[name] = resp.Match
			}
			s.mu.Unlock()
			return
		}
		if resp.Match >= last {
			s.mu.Unlock()
			return
		}
		// Retry from the index the follower reported.
		s.match[name] = resp.Match
		s.mu.Unlock()
		if resp.Match+1 >= next {
			return
		}
	}
}

func (s *server) heartbeatLoop() {
	t := time.NewTicker(time.Duration(s.cfg.HeartbeatMs) * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.heartbeatRound()
		}
	}
}

// heartbeatRound is one leader round. It is deliberately independent of the
// apply path: a lease must be extended by a majority's answer, not by the
// leader's own log catch-up. That is also what keeps a slow or backlogged
// client from starving the lease.
func (s *server) heartbeatRound() {
	s.mu.Lock()
	if s.role != leader {
		s.mu.Unlock()
		return
	}
	term := s.term
	s.mu.Unlock()
	acks := 1
	higher := uint64(0)
	for _, name := range Names {
		if name == s.n.name {
			continue
		}
		resp, err := s.call(name, rpcRequest{Op: "heartbeat", From: s.n.name, Term: term, LeaderWallMs: time.Now().UnixMilli()})
		if err != nil {
			continue
		}
		if resp.Term > term {
			if resp.Term > higher {
				higher = resp.Term
			}
			continue
		}
		acks++
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if higher > s.term {
		s.becomeFollowerLocked(higher, "")
		return
	}
	if s.role != leader || s.term != term {
		return
	}
	if acks >= 2 {
		s.leaseUntil = time.Now().Add(time.Duration(s.cfg.LeaseMs) * time.Millisecond)
	}
}

func (s *server) handleHeartbeat(req rpcRequest) rpcResponse {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Term < s.term {
		return rpcResponse{Term: s.term, Leader: s.leader}
	}
	if req.Term > s.term {
		s.becomeFollowerLocked(req.Term, req.From)
	}
	s.leader = req.From
	s.resetElectionLocked(time.Now())
	if s.cfg.BugLeaseClock {
		s.wallDeadline = req.LeaderWallMs + int64(s.electionMs)
	}
	return rpcResponse{Term: s.term, Leader: s.leader, Success: true}
}

func (s *server) loop() {
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.maybeCampaign()
		}
	}
}

func (s *server) maybeCampaign() {
	now := time.Now()
	s.mu.Lock()
	if s.role == leader {
		if !now.Before(s.leaseUntil) {
			s.stepDownLocked("lease expired")
		}
		s.mu.Unlock()
		return
	}
	due := false
	if s.cfg.BugLeaseClock {
		due = now.UnixMilli() >= s.wallDeadline
	} else {
		due = now.Sub(s.lastContact) >= time.Duration(s.electionMs)*time.Millisecond
	}
	if !due {
		s.mu.Unlock()
		return
	}
	s.term++
	term := s.term
	s.role = candidate
	s.votedFor = s.n.name
	s.lastContact = now
	s.wallDeadline = now.UnixMilli() + int64(s.electionMs)
	s.mu.Unlock()
	go s.campaign(term)
}

func (s *server) campaign(term uint64) {
	s.mu.Lock()
	lastIdx, lastTerm := s.lastLogLocked()
	s.mu.Unlock()
	votes := 1
	req := rpcRequest{Op: "vote", From: s.n.name, Term: term, LastLogIndex: lastIdx, LastLogTerm: lastTerm}
	for _, name := range Names {
		if name == s.n.name {
			continue
		}
		resp, err := s.call(name, req)
		if err != nil {
			continue
		}
		if resp.Term > term {
			s.mu.Lock()
			s.becomeFollowerLocked(resp.Term, resp.Leader)
			s.mu.Unlock()
			return
		}
		if resp.Granted {
			votes++
		}
	}
	if votes < 2 {
		s.mu.Lock()
		if s.role == candidate && s.term == term {
			s.resetElectionLocked(time.Now())
		}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	if s.role != candidate || s.term != term {
		s.mu.Unlock()
		return
	}
	s.role = leader
	s.leader = s.n.name
	s.leaseUntil = time.Now().Add(time.Duration(s.cfg.LeaseMs) * time.Millisecond)
	s.match = map[string]uint64{}
	s.commitNoop = false
	s.mu.Unlock()
	s.n.cluster.sys.startLeadership(s.n.name, term)
	// A fresh leader's no-op commits every entry its predecessors left. The
	// heartbeat round drives the actual quorum round.
	go s.appendNoop(term)
}

func (s *server) appendNoop(term uint64) {
	s.mu.Lock()
	if s.role != leader || s.term != term {
		s.mu.Unlock()
		return
	}
	if s.commitNoop {
		s.mu.Unlock()
		return
	}
	s.commitNoop = true
	e := Entry{Index: s.lastIndexLocked() + 1, Term: term, Noop: true}
	if err := s.log.Append(e); err != nil {
		s.commitNoop = false
		s.mu.Unlock()
		return
	}
	s.entries = append(s.entries, e)
	s.mu.Unlock()
}

// becomeFollowerLocked installs a new term and clears the leadership. The
// caller holds mu.
func (s *server) becomeFollowerLocked(term uint64, leaderName string) {
	if s.role == leader {
		s.n.cluster.sys.endLeadership(s.n.name)
	}
	if term > s.term {
		s.term = term
		s.votedFor = ""
	}
	s.role = follower
	s.leader = leaderName
	s.leaseUntil = time.Time{}
	s.resetElectionLocked(time.Now())
}

func (s *server) stepDownLocked(why string) {
	if s.role == leader {
		s.n.cluster.sys.endLeadership(s.n.name)
	}
	s.role = follower
	s.leader = ""
	s.leaseUntil = time.Time{}
	s.resetElectionLocked(time.Now())
}

func (s *server) resetElectionLocked(now time.Time) {
	s.lastContact = now
	s.wallDeadline = now.UnixMilli() + int64(s.electionMs)
}

func (s *server) isLeaderLocked(now time.Time) bool {
	return s.role == leader && now.Before(s.leaseUntil)
}

func (s *server) lastLogLocked() (uint64, uint64) {
	if len(s.entries) == 0 {
		return 0, 0
	}
	e := s.entries[len(s.entries)-1]
	return e.Index, e.Term
}

func (s *server) lastIndexLocked() uint64 {
	if len(s.entries) == 0 {
		return 0
	}
	return s.entries[len(s.entries)-1].Index
}

func (s *server) appliedIndexLocked() uint64 {
	return s.commit
}

func (s *server) truncateLocked(index uint64, _ uint64) error {
	if index <= s.commit {
		return fmt.Errorf("refusing to truncate committed index %d", index)
	}
	keep := append([]Entry(nil), s.entries...)
	if err := s.log.TruncateFrom(index, keep); err != nil {
		return err
	}
	for len(s.entries) > 0 && s.entries[len(s.entries)-1].Index >= index {
		s.entries = s.entries[:len(s.entries)-1]
	}
	return nil
}

func (s *server) applyLocked() {
	for _, e := range s.entries {
		if e.Index > s.commit {
			break
		}
		if e.Index <= s.appliedIndex {
			continue
		}
		if !e.Noop {
			s.applied[e.Key] = e.Value
			s.results[e.ID] = e.Value
		}
		s.appliedIndex = e.Index
	}
}

func (s *server) name() string { return s.n.name }

func (s *server) call(peer string, req rpcRequest) (rpcResponse, error) {
	addr, ok := addrOf(peer)
	if !ok {
		return rpcResponse{}, fmt.Errorf("unknown peer %q", peer)
	}
	timeout := time.Duration(s.cfg.AttemptTimeoutMs) * time.Millisecond
	if timeout > 20*time.Millisecond {
		timeout = 20 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return rpcResponse{}, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return rpcResponse{}, err
	}
	var resp rpcResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return rpcResponse{}, err
	}
	return resp, nil
}

func addrOf(name string) (string, bool) {
	for i, n := range Names {
		if n == name {
			return Addrs[i], true
		}
	}
	return "", false
}
