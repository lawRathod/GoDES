package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hashicorp/raft"
)

const (
	heartbeatTimeout = 200 * time.Millisecond
	electionTimeout  = 600 * time.Millisecond
	leaderLease      = 100 * time.Millisecond
	commitTimeout    = 20 * time.Millisecond
)

// atLeastOnce wraps a raft.Transport and keeps the last TimeoutNow it handed to raft, so the same request can be delivered again.
type atLeastOnce struct {
	raft.Transport
	out      chan raft.RPC
	captured atomic.Pointer[raft.TimeoutNowRequest]
	seen     atomic.Int64
	replays  atomic.Int64
}

func newAtLeastOnce(inner raft.Transport, logf *log.Logger) *atLeastOnce {
	t := &atLeastOnce{Transport: inner, out: make(chan raft.RPC, 64)}
	go func() {
		for rpc := range inner.Consumer() {
			if cmd, ok := rpc.Command.(*raft.TimeoutNowRequest); ok {
				t.captured.Store(cmd)
				t.seen.Add(1)
				logf.Printf("inbound TimeoutNow: recorded (term is not part of this RPC; it has no term field)")
			}
			t.out <- rpc
		}
	}()
	return t
}

func (t *atLeastOnce) Consumer() <-chan raft.RPC { return t.out }

// Replay re-delivers the recorded TimeoutNow with a fresh response channel, exactly as a second delivery of the
// same request would arrive. The reply is drained so the handler's Respond cannot block.
func (t *atLeastOnce) Replay() error {
	cmd := t.captured.Load()
	if cmd == nil {
		return errors.New("no TimeoutNow has arrived yet: transfer leadership to this node first")
	}
	resp := make(chan raft.RPCResponse, 1)
	t.out <- raft.RPC{Command: cmd, RespChan: resp}
	select {
	case r := <-resp:
		if r.Error != nil {
			return r.Error
		}
	case <-time.After(2 * time.Second):
		// The handler always responds; a timeout means raft is wedged, which the probe should see as a failure.
		return errors.New("replayed TimeoutNow was not answered within 2s")
	}
	t.replays.Add(1)
	return nil
}

type fsm struct{ applied atomic.Uint64 }

func (f *fsm) Apply(l *raft.Log) interface{}       { f.applied.Add(1); return l.Index }
func (f *fsm) Snapshot() (raft.FSMSnapshot, error) { return noSnapshot{}, nil }
func (f *fsm) Restore(io.ReadCloser) error         { return nil }

type noSnapshot struct{}

func (noSnapshot) Persist(sink raft.SnapshotSink) error { return sink.Close() }
func (noSnapshot) Release()                             {}

type delayTransport struct {
	raft.Transport
	ms   *atomic.Int64
	both *atomic.Bool // delay the response as well: round trip = 2d, matching the bench's slowlink
}

func (d *delayTransport) wait() {
	if v := d.ms.Load(); v > 0 {
		time.Sleep(time.Duration(v) * time.Millisecond)
	}
}

// answer applies the second half of a two-way delay: raft's transports return after the response is decoded,
// so sleeping here delays the response as seen by raft.
func (d *delayTransport) answer() {
	if d.both != nil && d.both.Load() {
		d.wait()
	}
}

func (d *delayTransport) AppendEntries(id raft.ServerID, a raft.ServerAddress, req *raft.AppendEntriesRequest, r *raft.AppendEntriesResponse) error {
	d.wait()
	err := d.Transport.AppendEntries(id, a, req, r)
	d.answer()
	return err
}

func (d *delayTransport) RequestVote(id raft.ServerID, a raft.ServerAddress, req *raft.RequestVoteRequest, r *raft.RequestVoteResponse) error {
	d.wait()
	err := d.Transport.RequestVote(id, a, req, r)
	d.answer()
	return err
}

func (d *delayTransport) TimeoutNow(id raft.ServerID, a raft.ServerAddress, req *raft.TimeoutNowRequest, r *raft.TimeoutNowResponse) error {
	d.wait()
	err := d.Transport.TimeoutNow(id, a, req, r)
	d.answer()
	return err
}

func (d *delayTransport) InstallSnapshot(id raft.ServerID, a raft.ServerAddress, req *raft.InstallSnapshotRequest, r *raft.InstallSnapshotResponse, data io.Reader) error {
	d.wait()
	err := d.Transport.InstallSnapshot(id, a, req, r, data)
	d.answer()
	return err
}

func (d *delayTransport) AppendEntriesPipeline(id raft.ServerID, a raft.ServerAddress) (raft.AppendPipeline, error) {
	inner, err := d.Transport.AppendEntriesPipeline(id, a)
	if err != nil {
		return nil, err
	}
	return &delayedPipeline{AppendPipeline: inner, owner: d}, nil
}

type delayedPipeline struct {
	raft.AppendPipeline
	owner *delayTransport
}

func (p *delayedPipeline) AppendEntries(req *raft.AppendEntriesRequest, resp *raft.AppendEntriesResponse) (raft.AppendFuture, error) {
	p.owner.wait()
	f, err := p.AppendPipeline.AppendEntries(req, resp)
	p.owner.answer()
	return f, err
}

type node struct {
	delayMs     atomic.Int64
	delayBoth   atomic.Bool
	id          string
	addr        string
	raft        *raft.Raft
	transport   *atLeastOnce
	logf        *log.Logger
	transitions atomic.Uint64
}

func main() {
	mode := flag.String("mode", "node", "node | probe")
	id := flag.String("id", "", "node: raft server ID (stable across restarts)")
	advertise := flag.String("advertise", "", "node: raft address other nodes must dial, e.g. 10.244.0.5:8300")
	bind := flag.String("bind", "0.0.0.0:8300", "node: raft bind address")
	httpAddr := flag.String("http", "0.0.0.0:2112", "node: /state, /metrics and control endpoints")
	bootstrapID := flag.String("bootstrap-id", "", "node: the single node that bootstraps the cluster (its own ID)")

	nodes := flag.String("nodes", "", "probe: comma-separated host:port list of the nodes' /state endpoints")
	hbMs := flag.Int("hb", 200, "node: heartbeat timeout, ms")
	elMs := flag.Int("el", 600, "node: election timeout, ms")
	leaseMs := flag.Int("lease", 100, "node: leader lease timeout, ms")
	loadNodes := flag.String("load-nodes", "", "load: comma-separated host:port of /state endpoints")
	loadEvery := flag.Duration("load-every", 200*time.Millisecond, "load: pace of offered writes")
	loadDur := flag.Duration("load-dur", 10*time.Second, "load: how long to offer writes")
	rpcDelay := flag.Int("rpc-delay", 0, "node: delay every raft RPC by this many ms (the fault)")
	rpcDelayBoth := flag.Bool("rpc-delay-both", false, "node: delay the RESPONSE too, so a round trip pays 2d (the bench's slowlink)")
	settle := flag.Duration("settle", 3*time.Second, "probe: how long to watch a term after an arm's trigger")
	timeout := flag.Duration("timeout", 120*time.Second, "probe: overall budget for bring-up")
	flag.Parse()

	logf := log.New(os.Stdout, "raftnode: ", log.LstdFlags|log.Lmicroseconds)

	if *mode == "load" {
		if err := runLoad(*loadNodes, *loadEvery, *loadDur, logf); err != nil {
			fmt.Fprintf(os.Stderr, "load: %v\n", err)
			os.Exit(2)
		}
		return
	}
	if *mode == "probe" {
		if err := runProbe(*nodes, *settle, *timeout, logf); err != nil {
			fmt.Fprintf(os.Stderr, "probe: %v\n", err)
			os.Exit(2)
		}
		return
	}

	if *id == "" || *advertise == "" {
		logf.Fatal("-id and -advertise are required in node mode")
	}

	cfg := raft.DefaultConfig()
	cfg.LocalID = raft.ServerID(*id)
	cfg.HeartbeatTimeout = time.Duration(*hbMs) * time.Millisecond
	cfg.ElectionTimeout = time.Duration(*elMs) * time.Millisecond
	cfg.LeaderLeaseTimeout = time.Duration(*leaseMs) * time.Millisecond
	cfg.CommitTimeout = commitTimeout
	// No snapshots in a 30-second scenario: the log is the subject, and a snapshot would hide it.
	cfg.SnapshotThreshold = 1 << 20
	cfg.LogLevel = "WARN"
	cfg.LogOutput = os.Stderr

	adv, err := net.ResolveTCPAddr("tcp", *advertise)
	if err != nil {
		logf.Fatalf("resolve advertise %q: %v", *advertise, err)
	}
	inner, err := raft.NewTCPTransport(*bind, adv, 4, 5*time.Second, io.Discard)
	if err != nil {
		logf.Fatalf("tcp transport: %v", err)
	}
	n := &node{id: *id, addr: *advertise, transport: nil, logf: logf}
	dly := &delayTransport{Transport: inner, ms: &n.delayMs, both: &n.delayBoth}
	tr := newAtLeastOnce(dly, logf)

	logStore := raft.NewInmemStore()
	stableStore := raft.NewInmemStore()
	snapshots := raft.NewInmemSnapshotStore()

	r, err := raft.NewRaft(cfg, &fsm{}, logStore, stableStore, snapshots, tr)
	if err != nil {
		logf.Fatalf("new raft: %v", err)
	}

	// One node bootstraps the three-server configuration; the others join it. Anything else (all three
	// bootstrapping) creates three one-node clusters that never merge.
	if *bootstrapID != "" && *bootstrapID == *id {
		servers := make([]raft.Server, 0, 3)
		for _, p := range peersFromEnv() {
			servers = append(servers, raft.Server{Suffrage: raft.Voter, ID: raft.ServerID(p.id), Address: raft.ServerAddress(p.addr)})
		}
		f := r.BootstrapCluster(raft.Configuration{Servers: servers})
		if err := f.Error(); err != nil {
			logf.Printf("bootstrap: %v (already configured)", err)
		} else {
			logf.Printf("bootstrapped %d servers", len(servers))
		}
	}

	n.raft = r
	n.transport = tr
	n.delayMs.Store(int64(*rpcDelay))
	n.delayBoth.Store(*rpcDelayBoth)
	go func() {
		for isLeader := range r.LeaderCh() {
			if isLeader {
				n.transitions.Add(1)
				_, lid := r.LeaderWithID()
				logf.Printf("became leader: term=%s other-id-in-config=%s", r.Stats()["term"], lid)
			}
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("/state", n.state)
	mux.HandleFunc("/transfer", n.transfer)
	mux.HandleFunc("/replay", n.replay)
	mux.HandleFunc("/write", n.write)
	mux.HandleFunc("/metrics", n.metrics)
	// The fault's control surface: POST /delay?ms=N sleeps N ms before every outbound raft RPC, so a raft
	// round trip pays 2d when all three nodes do it -- the bench's slowlink shape, as a container arg.
	mux.HandleFunc("/delay", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
			n.delayMs.Store(int64(ms))
			n.delayBoth.Store(r.URL.Query().Get("dir") == "both")
		}
		fmt.Fprintf(w, "%d dir=%v\n", n.delayMs.Load(), n.delayBoth.Load())
	})

	logf.Printf("node %s listening raft=%s http=%s", *id, *advertise, *httpAddr)
	logf.Fatal(http.ListenAndServe(*httpAddr, mux))
}

// peersFromEnv reads the static configuration the manifests pass as RAFT_PEERS="id=addr,id=addr,...".
func peersFromEnv() []struct{ id, addr string } {
	raw := os.Getenv("RAFT_PEERS")
	out := make([]struct{ id, addr string }, 0, 3)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if kv := strings.SplitN(part, "=", 2); len(kv) == 2 {
			out = append(out, struct{ id, addr string }{kv[0], kv[1]})
			continue
		}
		host := part
		if h, _, ok := strings.Cut(part, ":"); ok {
			host = h
		}
		if h, _, ok := strings.Cut(host, "."); ok {
			host = h
		}
		if host != "" {
			out = append(out, struct{ id, addr string }{host, part})
		}
	}
	return out
}

type stateReply struct {
	ID                    string `json:"id"`
	Addr                  string `json:"addr"`
	Term                  uint64 `json:"term"`
	State                 string `json:"state"`
	Leader                bool   `json:"leader"`
	LeaderID              string `json:"leader_id"`
	LastLogIndex          uint64 `json:"last_log_index"`
	AppliedIndex          uint64 `json:"applied_index"`
	Replays               int64  `json:"replays"`
	TimeoutNowSeen        int64  `json:"timeoutnow_seen"`
	LeadershipTransitions uint64 `json:"leadership_transitions"`
}

func (n *node) snapshot() stateReply {
	s := n.raft.Stats()
	term, _ := strconv.ParseUint(s["term"], 10, 64)
	last, _ := strconv.ParseUint(s["last_log_index"], 10, 64)
	applied, _ := strconv.ParseUint(s["applied_index"], 10, 64)
	_, leaderID := n.raft.LeaderWithID()
	return stateReply{
		ID: n.id, Addr: n.addr, Term: term, State: s["state"],
		Leader:   s["state"] == "Leader" && leaderID == raft.ServerID(n.id),
		LeaderID: string(leaderID), LastLogIndex: last, AppliedIndex: applied,
		Replays: n.transport.replays.Load(), TimeoutNowSeen: n.transport.seen.Load(),
		LeadershipTransitions: n.transitions.Load(),
	}
}

func (n *node) state(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(n.snapshot())
}

func (n *node) transfer(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	targetID := req.URL.Query().Get("id")
	targetAddr := req.URL.Query().Get("addr")
	if targetID == "" || targetAddr == "" {
		http.Error(w, "id and addr are required", http.StatusBadRequest)
		return
	}
	f := n.raft.LeadershipTransferToServer(raft.ServerID(targetID), raft.ServerAddress(targetAddr))
	if err := f.Error(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n.logf.Printf("transfer to %s requested and completed", targetID)
	fmt.Fprintf(w, "transfer to %s ok\n", targetID)
}

func (n *node) replay(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	if err := n.transport.Replay(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	n.logf.Printf("replayed the recorded TimeoutNow (replays=%d)", n.transport.replays.Load())
	fmt.Fprintf(w, "replayed (replays=%d)\n", n.transport.replays.Load())
}

func (n *node) write(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	count, _ := strconv.Atoi(req.URL.Query().Get("n"))
	if count <= 0 {
		count = 1
	}
	for i := 0; i < count; i++ {
		if err := n.raft.Apply([]byte("write"), 5*time.Second).Error(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	fmt.Fprintf(w, "applied %d\n", count)
}

// metrics is hand-written because there are seven numbers and no library.
func (n *node) metrics(w http.ResponseWriter, _ *http.Request) {
	s := n.snapshot()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	leader := 0
	if s.Leader {
		leader = 1
	}
	fmt.Fprintf(w, "# TYPE raftnode_up gauge\nraftnode_up{node=%q} 1\n", s.ID)
	fmt.Fprintf(w, "# TYPE raftnode_term gauge\nraftnode_term{node=%q} %d\n", s.ID, s.Term)
	fmt.Fprintf(w, "# TYPE raftnode_is_leader gauge\nraftnode_is_leader{node=%q} %d\n", s.ID, leader)
	fmt.Fprintf(w, "# TYPE raftnode_applied_index gauge\nraftnode_applied_index{node=%q} %d\n", s.ID, s.AppliedIndex)
	fmt.Fprintf(w, "# TYPE raftnode_last_log_index gauge\nraftnode_last_log_index{node=%q} %d\n", s.ID, s.LastLogIndex)
	fmt.Fprintf(w, "# TYPE raftnode_leadership_transitions_total counter\nraftnode_leadership_transitions_total{node=%q} %d\n", s.ID, s.LeadershipTransitions)
	fmt.Fprintf(w, "# TYPE raftnode_timeoutnow_seen_total counter\nraftnode_timeoutnow_seen_total{node=%q} %d\n", s.ID, s.TimeoutNowSeen)
	fmt.Fprintf(w, "# TYPE raftnode_replays_total counter\nraftnode_replays_total{node=%q} %d\n", s.ID, s.Replays)
}

func runProxy(listen, target, httpAddr string, logf *log.Logger) error {
	if listen == "" || target == "" {
		return errors.New("-proxy-listen and -proxy-target are required in proxy mode")
	}
	var delayMs atomic.Int64
	if httpAddr != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/delay", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
				delayMs.Store(int64(ms))
			}
			fmt.Fprintf(w, "%d\n", delayMs.Load())
		})
		go func() { _ = http.ListenAndServe(httpAddr, mux) }()
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	logf.Printf("proxy %s -> %s (delay via %s)", listen, target, httpAddr)
	for {
		client, err := ln.Accept()
		if err != nil {
			return err
		}
		server, err := net.Dial("tcp", target)
		if err != nil {
			client.Close()
			continue
		}
		pipe := func(dst, src net.Conn) {
			defer dst.Close()
			buf := make([]byte, 64*1024)
			for {
				n, rerr := src.Read(buf)
				if n > 0 {
					if ms := delayMs.Load(); ms > 0 {
						time.Sleep(time.Duration(ms) * time.Millisecond)
					}
					if _, werr := dst.Write(buf[:n]); werr != nil {
						return
					}
				}
				if rerr != nil {
					return
				}
			}
		}
		go pipe(server, client)
		go pipe(client, server)
	}
}

func runLoad(rawNodes string, every, dur time.Duration, logf *log.Logger) error {
	peers := make([]*peer, 0, 3)
	for _, n := range strings.Split(rawNodes, ",") {
		if n = strings.TrimSpace(n); n != "" {
			peers = append(peers, &peer{base: "http://" + n})
		}
	}
	if len(peers) == 0 {
		return errors.New("-load-nodes is required in load mode")
	}
	// Baseline: 20 HTTP round trips per node, so the cluster leg can subtract half of it (the bench's delay
	// is one-way and the round trip carries it twice).
	var rtts []int64
	for _, p := range peers {
		for i := 0; i < 20; i++ {
			t0 := time.Now()
			if err := p.refresh(); err != nil {
				continue
			}
			rtts = append(rtts, time.Since(t0).Milliseconds())
		}
	}
	sort.Slice(rtts, func(i, j int) bool { return rtts[i] < rtts[j] })
	p50 := int64(0)
	if len(rtts) > 0 {
		p50 = rtts[len(rtts)/2]
	}

	stop := time.Now().Add(dur)
	offered, ok, changes := 0, 0, 0
	lastLeader := ""
	cl := http.Client{Timeout: 5 * time.Second}
	for time.Now().Before(stop) {
		var leader *peer
		for _, p := range peers {
			_ = p.refresh()
			if p.Leader {
				leader = p
			}
		}
		if leader == nil {
			time.Sleep(every)
			continue
		}
		if lastLeader != "" && leader.ID != lastLeader {
			changes++
		}
		lastLeader = leader.ID
		if every > 0 { // every <= 0 = idle: watch leadership, offer nothing (the idle cell)
			offered++
			resp, err := cl.Post(leader.base+"/write?n=1", "text/plain", nil)
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ok++
				}
			}
			logf.Printf("write %d: leader=%s ok=%v", offered, leader.ID, err == nil)
		}
		if every > 0 {
			time.Sleep(every)
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	term := uint64(0)
	if lastLeader != "" {
		for _, p := range peers {
			if p.ID == lastLeader {
				term = p.Term
			}
		}
	}
	fmt.Printf("LOAD baseline_rtt_p50_ms=%d offered=%d ok=%d changes=%d leader=%s term=%d\n",
		p50, offered, ok, changes, lastLeader, term)
	return nil
}

// ---- probe -------------------------------------------------------------------------------------------------

type peer struct {
	base string
	stateReply
}

func (p *peer) refresh() error {
	cl := http.Client{Timeout: 3 * time.Second}
	resp, err := cl.Get(p.base + "/state")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", p.base, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(&p.stateReply)
}

func (p *peer) post(path string) error {
	cl := http.Client{Timeout: 10 * time.Second}
	resp, err := cl.Post(p.base+path, "text/plain", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s%s: %s: %s", p.base, path, resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

func runProbe(rawNodes string, settle, budget time.Duration, logf *log.Logger) error {
	if rawNodes == "" {
		return errors.New("-nodes is required in probe mode")
	}
	peers := make([]*peer, 0, 3)
	for _, n := range strings.Split(rawNodes, ",") {
		if n = strings.TrimSpace(n); n != "" {
			peers = append(peers, &peer{base: "http://" + n})
		}
	}
	if len(peers) != 3 {
		return fmt.Errorf("expected 3 nodes, got %d", len(peers))
	}
	deadline := time.Now().Add(budget)

	// Bring-up: all three reachable, exactly one leader, and something in the log so the transfer is a real one.
	for {
		ok, leader := poll(peers)
		if ok && leader != nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no stable leader within %s (last: %s)", budget, describe(peers))
		}
		time.Sleep(500 * time.Millisecond)
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].ID < peers[j].ID })
	var leader *peer
	for _, p := range peers {
		if p.Leader {
			leader = p
		}
	}
	if err := leader.post("/write?n=5"); err != nil {
		return fmt.Errorf("seed write: %w", err)
	}
	logf.Printf("cluster up: leader=%s term=%d applied=%d", leader.ID, leader.Term, leader.AppliedIndex)

	others := make([]*peer, 0, 2)
	for _, p := range peers {
		if p.ID != leader.ID {
			others = append(others, p)
		}
	}
	controlTarget, treatmentTarget := others[0], others[1]

	// ARM 1 -- control: a completed transfer, and nothing delivered again.
	ctl, err := runArm(leader, controlTarget, false, settle, logf)
	if err != nil {
		return fmt.Errorf("control arm: %w", err)
	}

	// ARM 2 -- treatment: the same completed transfer, then the recorded TimeoutNow delivered a second time.
	trt, err := runArm(controlTarget, treatmentTarget, true, settle, logf)
	if err != nil {
		return fmt.Errorf("treatment arm: %w", err)
	}

	reproduced := ctl.delta == 0 && trt.delta >= 1
	verdict := "false"
	if reproduced {
		verdict = "true"
	}
	fmt.Printf("FINDING raft-replayed-timeoutnow reproduced=%s control_term_delta=%d treatment_term_delta=%d replay_count=%d control_settled_at_term=%d treatment_after_trigger_term=%d\n",
		verdict, ctl.delta, trt.delta, trt.replays, ctl.settledTerm, trt.settledTerm)
	logf.Printf("evidence: control %s settled at term %d (delta %d); treatment %s settled at term %d (delta %d), replays=%d",
		controlTarget.ID, ctl.settledTerm, ctl.delta, treatmentTarget.ID, trt.settledTerm, trt.delta, trt.replays)
	if reproduced {
		fmt.Printf("VERDICT the replayed TimeoutNow forced a second election on %s (settled term %d) while the identical transfer without the replay did not (settled term %d)\n",
			treatmentTarget.ID, trt.settledTerm, ctl.settledTerm)
		return nil
	}
	return fmt.Errorf("NOT REPRODUCED: control delta %d (want 0), treatment delta %d (want >= 1)", ctl.delta, trt.delta)
}

type armResult struct {
	delta       uint64 // term at settle minus term at transfer completion
	settledTerm uint64
	replays     int64
}

// runArm transfers leadership from `from` to `to`, waits for `to` to lead, optionally replays the recorded
// TimeoutNow, then watches the term for the settle window.
func runArm(from, to *peer, replay bool, settle time.Duration, logf *log.Logger) (armResult, error) {
	if err := from.post("/transfer?id=" + to.ID + "&addr=" + to.Addr); err != nil {
		return armResult{}, fmt.Errorf("transfer %s -> %s: %w", from.ID, to.ID, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		_ = to.refresh()
		if to.Leader {
			break
		}
		if time.Now().After(deadline) {
			return armResult{}, fmt.Errorf("%s never became leader after transfer", to.ID)
		}
		time.Sleep(100 * time.Millisecond)
	}
	atCompletion := to.Term

	if replay {
		if err := to.post("/replay"); err != nil {
			return armResult{}, fmt.Errorf("replay on %s: %w", to.ID, err)
		}
		logf.Printf("replayed TimeoutNow on %s (term was %d)", to.ID, atCompletion)
	}
	time.Sleep(settle)
	if err := to.refresh(); err != nil {
		return armResult{}, err
	}
	res := armResult{settledTerm: to.Term, replays: to.Replays}
	if to.Term > atCompletion {
		res.delta = to.Term - atCompletion
	}
	logf.Printf("arm(replay=%v): %s term at transfer completion=%d, after %s=%d", replay, to.ID, atCompletion, settle, to.Term)
	return res, nil
}

// poll refreshes every node and reports whether all responded and exactly one claims leadership.
func poll(peers []*peer) (bool, *peer) {
	ok := true
	var leaders []*peer
	for _, p := range peers {
		if err := p.refresh(); err != nil {
			ok = false
			continue
		}
		if p.Leader {
			leaders = append(leaders, p)
		}
	}
	if !ok || len(leaders) != 1 {
		return false, nil
	}
	return true, leaders[0]
}

func describe(peers []*peer) string {
	parts := make([]string, 0, len(peers))
	for _, p := range peers {
		if p.State == "" {
			parts = append(parts, p.base+"=unreachable")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s state=%s term=%d leader=%v", p.ID, p.State, p.Term, p.Leader))
	}
	return strings.Join(parts, "; ")
}
