package etcd

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/seam"
	"github.com/lawRathod/GoDES/runner"
)

func TestClusterExperiment(t *testing.T) {
	if os.Getenv("GODES_EXPERIMENT") != "cluster" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=cluster (it prints a table, it asserts nothing)")
	}
	synctest.Test(t, func(t *testing.T) { runClusterExperiment(t) })
}

type clusterMember struct {
	name   string
	client string
	peer   string
	e      *embed.Etcd
	cli    *clientv3.Client
	cfg    *embed.Config // kept so restart() can bring the same member back on the same data dir
}

// selfLeads reports whether this member believes IT is the leader, and in which term: the split-brain witness.
func (m *clusterMember) selfLeads() (uint64, bool) {
	if m.e == nil || m.cli == nil {
		return 0, false
	}
	st := m.status()
	if st == nil {
		return 0, false
	}
	return st.RaftTerm, st.Leader != 0 && st.Leader == uint64(m.e.Server.MemberID())
}

func (m *clusterMember) restart(t *testing.T) {
	t.Helper()
	var node *embed.Etcd
	var startErr error
	runner.WithNode(m.name, func() { node, startErr = embed.StartEtcd(m.cfg) })
	if startErr != nil {
		t.Fatalf("etcd: restart %s: %v", m.name, startErr)
	}
	m.e = node
	select {
	case <-node.Server.ReadyNotify():
	case <-time.After(20 * time.Second): // virtual
		t.Fatalf("etcd: restarted %s never became ready", m.name)
	}
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{"http://" + node.Clients[0].Addr().String()},
		DialTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("etcd: client %s: %v", m.name, err)
	}
	m.cli = cli
}

// buildCluster starts n members on their own simulated addresses and waits for each to be ready.
type clusterCfg struct {
	N             int
	QuotaBytes    int64 // 0 = the driver's 64 MiB cap, which exists only to bound bbolt's mmap
	Quotas        []int64
	AutoCompact   string // e.g. "1s": etcd's --auto-compaction-retention, periodic
	TickMs        int
	ElectionMs    int
	SnapshotCount int
}

func (c clusterCfg) withDefaults() clusterCfg {
	if c.N == 0 {
		c.N = 3
	}
	if c.TickMs == 0 {
		c.TickMs = 100
	}
	if c.ElectionMs == 0 {
		c.ElectionMs = 1000
	}
	if c.SnapshotCount == 0 {
		c.SnapshotCount = 1000
	}
	return c
}

func buildCluster(t *testing.T, cfgIn clusterCfg) []*clusterMember {
	t.Helper()
	cl := cfgIn.withDefaults()
	n, quotaBytes := cl.N, cl.QuotaBytes
	t.Helper()
	members := make([]*clusterMember, 0, n)
	var initial []string
	for i := 0; i < n; i++ {
		client := fmt.Sprintf("127.0.0.1:%d", 40000+10*i)
		peer := fmt.Sprintf("127.0.0.1:%d", 40003+10*i)
		members = append(members, &clusterMember{
			name:   fmt.Sprintf("m%d", i),
			client: client,
			peer:   peer,
		})
		initial = append(initial, fmt.Sprintf("m%d=http://%s", i, peer))
	}
	cluster := strings.Join(initial, ",")

	// Data on a REAL disk, not /tmp: three members on tmpfs hold their WAL and db in RAM, and the
	// previous run of this driver took the WSL VM down.
	base := filepath.Join(os.Getenv("HOME"), ".cache", "godes", "etcdcluster")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("cluster data dir: %v", err)
	}

	for i, m := range members {
		cfg := embed.NewConfig()
		cfg.Name = m.name
		dir, err := os.MkdirTemp(base, "m-")
		if err != nil {
			t.Fatalf("member dir: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		cfg.Dir = dir
		clientURL := []url.URL{{Scheme: "http", Host: m.client}}
		peerURL := []url.URL{{Scheme: "http", Host: m.peer}}
		cfg.ListenClientUrls, cfg.AdvertiseClientUrls = clientURL, clientURL
		cfg.ListenPeerUrls, cfg.AdvertisePeerUrls = peerURL, peerURL
		cfg.InitialCluster = cluster
		cfg.ClusterState = embed.ClusterStateFlagNew
		cfg.TickMs = uint(cl.TickMs)
		cfg.ElectionMs = uint(cl.ElectionMs)
		cfg.SnapshotCount = uint64(cl.SnapshotCount)
		if cl.AutoCompact != "" {
			cfg.AutoCompactionMode = "periodic"
			cfg.AutoCompactionRetention = cl.AutoCompact
		}
		if catchup := envInt("DST_CATCHUP", 0); catchup > 0 {
			// A small catch-up window forces a restarted follower onto the SNAPSHOT path.
			cfg.SnapshotCatchUpEntries = uint64(catchup)
		}
		cfg.LogLevel = "error"
		memberQuota := quotaBytes
		if i < len(cl.Quotas) && cl.Quotas[i] > 0 {
			memberQuota = cl.Quotas[i]
		}
		cfg.QuotaBackendBytes = 64 << 20
		if memberQuota > 0 {
			cfg.QuotaBackendBytes = memberQuota
		}
		var node *embed.Etcd
		var startErr error
		runner.WithNode(m.name, func() { node, startErr = embed.StartEtcd(cfg) })
		if startErr != nil {
			t.Fatalf("etcd: StartEtcd %s: %v", m.name, startErr)
		}
		m.e = node
		m.cfg = cfg
	}

	// PHASE 2: every member is listening now, so a quorum can form; wait for each to serve.
	for _, m := range members {
		select {
		case <-m.e.Server.ReadyNotify():
		case <-time.After(20 * time.Second):
			t.Fatalf("etcd: %s never became ready", m.name)
		}
		cli, err := clientv3.New(clientv3.Config{
			Endpoints:   []string{"http://" + m.e.Clients[0].Addr().String()},
			DialTimeout: 10 * time.Second,
		})
		if err != nil {
			t.Fatalf("etcd: client %s: %v", m.name, err)
		}
		m.cli = cli
	}
	return members
}

func (m *clusterMember) stop() {
	if m.cli != nil {
		_ = m.cli.Close()
	}
	if m.e != nil {
		m.e.Close()
	}
}

// status is this member's own view; nil when it cannot answer, which is itself a reading.
func (m *clusterMember) status() *clientv3.StatusResponse {
	if m.cli == nil { // a stopped member answers nothing, which is itself a reading
		return nil
	}
	st, err := m.cli.Status(context.Background(), m.client)
	if err != nil {
		return nil
	}
	return st
}

func runClusterExperiment(t *testing.T) {
	t.Helper()
	dose := envInt("DST_DOSE", 0)
	winStart := envInt("DST_START", 500)
	winEnd := envInt("DST_END", 3500)
	runMs := envInt("DST_RUN_MS", 6000)
	writers := envInt("DST_WRITERS", 2)
	killAt := envInt("DST_KILL_AT", 0)
	restartAt := envInt("DST_RESTART_AT", 0) // stop a FOLLOWER at this ms and bring it back downMs later
	downMs := envInt("DST_DOWN_MS", 500)

	// Three embedded servers in one process: bound the heap so a mistake becomes a slow run rather than
	// an OOM that takes the developer's VM with it.
	debug.SetMemoryLimit(2 << 30)
	start := time.Now()
	reg, ok := seam.Install(seam.Config{
		Clock: func() time.Duration { return time.Since(start) },
	})
	if !ok {
		t.Skip("no net seam in this build (needs -tags dstseam and the overlay)")
	}
	defer func() { reg.Uninstall(); _ = reg.Close() }()
	reg.DeclareLoopback() // blocker 1 in the header: without it, 9 GB of orphaned pending dials

	var armed bool

	fmt.Printf("CLUSTERDOSE dose_ms=%d window_ms=%d:%d run_ms=%d writers=%d armed=%v\n",
		dose, winStart, winEnd, runMs, writers, armed)

	members := buildCluster(t, clusterCfg{N: 3})
	stopAll := func() {
		for _, m := range members {
			m.stop()
		}
		reg.Uninstall()
		_ = reg.Close()
		// Settle in steps: closing a member unwinds through net/http's persistConn readers AND writers, each
		// of which needs a clock step to notice, so one sleep is not enough.
		for i := 0; i < 20; i++ {
			time.Sleep(10 * time.Millisecond) // virtual
			synctest.Wait()
		}
	}

	// Baseline: who leads, and does replication work at all?
	leader := waitLeader(t, members, 20*time.Second)
	if leader == nil {
		t.Fatalf("no leader after bring-up")
	}
	boot := time.Now()
	if dose > 0 {
		sched, serr := faults.New(7, 0, faults.Fault{
			Site: faults.SiteIO, Kind: faults.Delay, Key: "fsync",
			Rate: 1000, Offset: time.Duration(dose) * time.Millisecond, Start: time.Duration(winStart) * time.Millisecond, End: time.Duration(winEnd) * time.Millisecond,
		})
		if serr != nil {
			t.Fatalf("schedule: %v", serr)
		}
		armed, serr = machine.InstallWith(sched, machine.Options{
			Sleep: func(d time.Duration) { time.Sleep(d) },
		})
		if serr != nil {
			t.Fatalf("machine plane: %v", serr)
		}
	}
	fmt.Printf("CLUSTERPLANE dose_ms=%d window_ms=%d:%d armed=%v (origin: post-boot)\n",
		dose, winStart, winEnd, armed)
	fmt.Printf("CLUSTERBOOT leader=%s term=%d\n", leader.name, leader.status().RaftTerm)

	// The write load: each writer resolves the current leader before every Put, so a leader change is
	// visible as a retry rather than as a silent "not leader" error.
	type writeResult struct {
		lat  int64
		err  error
		atMs int64
	}
	results := make(chan writeResult, 8192)
	stop := make(chan struct{})
	var wgDone = make(chan struct{}, writers)
	origin := boot
	ctx := context.Background()
	for w := 0; w < writers; w++ {
		go func(w int) {
			defer func() { wgDone <- struct{}{} }()
			for i := 0; i < 100000; i++ {
				select {
				case <-stop:
					return
				default:
				}
				cur := waitLeader(t, members, 2*time.Second)
				t0 := time.Now()
				var err error
				if cur == nil {
					err = fmt.Errorf("no leader")
				} else {
					_, err = cur.cli.Put(ctx, fmt.Sprintf("c%02d-%06d", w, i), "v")
				}
				results <- writeResult{lat: time.Since(t0).Milliseconds(), err: err, atMs: time.Since(origin).Milliseconds()}
				time.Sleep(20 * time.Millisecond) // virtual
			}
		}(w)
	}

	// The lease arm (P3): a lease attached before the window, renewed by a live client throughout.
	var leaseID clientv3.LeaseID
	var leasedKeys []string
	if ttl := envInt("DST_TTL", 0); ttl > 0 && leader != nil {
		grant, gerr := leader.cli.Grant(ctx, int64(ttl))
		if gerr == nil {
			leaseID = grant.ID
			for i := 0; i < 3; i++ {
				k := fmt.Sprintf("lk%d", i)
				if _, perr := leader.cli.Put(ctx, k, "v", clientv3.WithLease(leaseID)); perr == nil {
					leasedKeys = append(leasedKeys, k)
				}
			}
			kaCtx, kaCancel := context.WithCancel(ctx)
			kaCh, kaErr := leader.cli.KeepAlive(kaCtx, leaseID)
			if kaErr == nil {
				go func() {
					for range kaCh {
					}
				}()
			}
			defer kaCancel()
		}
	}

	// Sampling: per-member term/leader/applied every 100 ms of virtual time.
	type sample struct {
		atMs int64
		term map[string]uint64
		lead map[string]uint64
		lag  map[string]uint64
	}
	var samples []sample
	killed := false
	killMs := int64(-1)
	var victim *clusterMember
	victimDownAt, victimUpAt, caughtUpAt := int64(-1), int64(-1), int64(-1)
	newLeaderMs := int64(-1)
	fmt.Printf("CLUSTERKILL planned_at_ms=%d\n", killAt)
	for elapsed := 0; elapsed < runMs; elapsed += 100 {
		time.Sleep(100 * time.Millisecond) // virtual
		if killAt > 0 && !killed && int64(elapsed+100) >= int64(killAt) {
			leader.stop()
			leader.e, leader.cli = nil, nil
			killed = true
			killMs = int64(elapsed + 100)
			fmt.Printf("CLUSTERKILLED member=%s at_ms=%d\n", leader.name, killMs)
		}
		s := sample{atMs: int64(elapsed + 100), term: map[string]uint64{}, lead: map[string]uint64{}, lag: map[string]uint64{}}
		for _, m := range members {
			if st := m.status(); st != nil {
				s.term[m.name] = st.RaftTerm
				s.lead[m.name] = st.Leader
				s.lag[m.name] = st.RaftIndex - st.RaftAppliedIndex
			}
		}
		if restartAt > 0 {
			switch {
			case victim == nil && int64(elapsed+100) >= int64(restartAt):
				for _, m := range members {
					if m != leader && m.e != nil {
						victim = m
						break
					}
				}
				if victim != nil {
					victim.stop()
					victim.e, victim.cli = nil, nil
					victimDownAt = int64(elapsed + 100)
					fmt.Printf("CLUSTERRESTART down member=%s at_ms=%d\n", victim.name, victimDownAt)
				}
			case victim != nil && victimUpAt < 0 && int64(elapsed+100) >= victimDownAt+int64(downMs):
				victim.restart(t)
				victimUpAt = int64(elapsed + 100)
				fmt.Printf("CLUSTERRESTART up member=%s at_ms=%d\n", victim.name, victimUpAt)
			}
			if victim != nil && victimUpAt > 0 {
				if st := victim.status(); st != nil {
					fmt.Printf("CLUSTERFOLLOW at_ms=%d applied=%d raft=%d db=%d\n",
						elapsed+100, st.RaftAppliedIndex, st.RaftIndex, st.DbSize)
				}
			}
			if victim != nil && victimUpAt > 0 && caughtUpAt < 0 {
				// The target is the highest raft index any live member reports: the restarted member has
				// caught up when its APPLIED index reaches it.
				var target uint64
				for _, m := range members {
					if st := m.status(); st != nil && st.RaftIndex > target {
						target = st.RaftIndex
					}
				}
				if st := victim.status(); st != nil && target > 0 && st.RaftAppliedIndex >= target {
					caughtUpAt = int64(elapsed + 100)
					fmt.Printf("CLUSTERCATCHUP caught_up_at_ms=%d lag_at_up_ms=%d target_index=%d\n",
						caughtUpAt, caughtUpAt-victimUpAt, target)
				}
			}
		}
		if killed && newLeaderMs < 0 {
			// A NEW leader means a quorum reports a non-zero leader that is not the one we stopped.
			counts := map[uint64]int{}
			for _, l := range s.lead {
				if l != 0 {
					counts[l]++
				}
			}
			for id, n := range counts {
				if n >= 2 && id != 0 {
					newLeaderMs = s.atMs
				}
			}
		}
		samples = append(samples, s)
	}
	close(stop)
	for i := 0; i < writers; i++ {
		<-wgDone
	}

	// Summarise: churn is the number of term increases seen by ANY member; service is the client's own
	// view; and the last third of the run is the "after the device healed" window.
	var resultsAll []writeResult
	for {
		select {
		case r := <-results:
			resultsAll = append(resultsAll, r)
			continue
		default:
		}
		break
	}
	terms := map[string]uint64{}
	for _, s := range samples {
		for name, t := range s.term {
			if t > terms[name] {
				terms[name] = t
			}
		}
	}
	churn := 0
	prevLeader := uint64(0)
	for _, s := range samples {
		// A leader identity change is the event the cluster's own status reports.
		for _, l := range s.lead {
			if l != prevLeader && l != 0 {
				churn++
				prevLeader = l
			}
			break
		}
	}
	maxTerm := uint64(0)
	for _, t := range terms {
		if t > maxTerm {
			maxTerm = t
		}
	}
	fmt.Printf("CLUSTERCHURN leader_changes=%d max_term=%d\n", churn, maxTerm)
	if restartAt > 0 {
		fmt.Printf("CLUSTEROUTAGE victim=%s down_at_ms=%d up_at_ms=%d caught_up_at_ms=%d\n",
			victimName(victim), victimDownAt, victimUpAt, caughtUpAt)
	}
	if killed {
		gap := int64(-1)
		if newLeaderMs > 0 {
			gap = newLeaderMs - killMs
		}
		fmt.Printf("CLUSTERELECTION killed_at_ms=%d new_leader_at_ms=%d gap_ms=%d max_term=%d\n",
			killMs, newLeaderMs, gap, maxTerm)
	}

	splitByWindow := func(rs []writeResult) (pre, in, post []writeResult) {
		for _, r := range rs {
			switch {
			case r.atMs < int64(winStart):
				pre = append(pre, r)
			case r.atMs < int64(winEnd):
				in = append(in, r)
			default:
				post = append(post, r)
			}
		}
		return
	}
	pre, in, post := splitByWindow(resultsAll)
	for _, w := range []struct {
		name string
		rs   []writeResult
	}{{"pre", pre}, {"in", in}, {"post", post}} {
		if len(w.rs) == 0 {
			continue
		}
		var lats []int64
		errs := 0
		for _, r := range w.rs {
			lats = append(lats, r.lat)
			if r.err != nil {
				errs++
			}
		}
		fmt.Printf("CLUSTERPHASE %-4s puts=%d errors=%d p50=%dms p90=%dms p99=%dms max=%dms\n",
			w.name, len(lats), errs, pct(lats, 50), pct(lats, 90), pct(lats, 99), pct(lats, 100))
	}
	// Per-member end state, and the lease arm's fate.
	for _, m := range members {
		st := m.status()
		if st == nil {
			fmt.Printf("CLUSTERMEMBER %s unreadable\n", m.name)
			continue
		}
		fmt.Printf("CLUSTERMEMBER %s term=%d leader=%d raft=%d applied=%d db_size=%d\n",
			m.name, st.RaftTerm, st.Leader, st.RaftIndex, st.RaftAppliedIndex, st.DbSize)
	}
	if len(leasedKeys) > 0 {
		present := 0
		for _, k := range leasedKeys {
			if resp, err := leader.cli.Get(ctx, k); err == nil && len(resp.Kvs) > 0 {
				present++
			}
		}
		ttlLeft := int64(-1)
		if resp, err := leader.cli.TimeToLive(ctx, leaseID, clientv3.WithAttachedKeys()); err == nil {
			ttlLeft = resp.TTL
		}
		fmt.Printf("CLUSTERLEASE ttl_s=%d keys_present=%d/%d ttl_left=%d\n",
			envInt("DST_TTL", 0), present, len(leasedKeys), ttlLeft)
	}
	fmt.Printf("CLUSTERSUM fsyncs=%d virtual_ms=%d\n", rtseam.SeamIORead(), time.Since(start).Milliseconds())
	stopAll()
}

// victimName is the restarted member's name, or "<none>" when the restart never happened.
func victimName(m *clusterMember) string {
	if m == nil {
		return "<none>"
	}
	return m.name
}

// waitLeader polls the members' own status until they agree on a non-zero leader.
func waitLeader(t *testing.T, members []*clusterMember, within time.Duration) *clusterMember {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		counts := map[uint64]int{}
		byID := map[uint64]*clusterMember{}
		for _, m := range members {
			st := m.status()
			if st == nil {
				continue
			}
			if st.Leader != 0 {
				counts[st.Leader]++
				byID[st.Leader] = m
			}
		}
		if len(counts) > 0 {
			ids := make([]uint64, 0, len(counts))
			for id := range counts {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return counts[ids[i]] > counts[ids[j]] })
			if counts[ids[0]] >= 2 { // a quorum agrees
				// The leader is the member whose own MemberID matches, if we can see it; otherwise the
				// first member that reports this leader (its client still routes to the leader's API).
				for _, m := range members {
					if m.e != nil && uint64(m.e.Server.MemberID()) == ids[0] {
						return m
					}
				}
				return byID[ids[0]]
			}
		}
		time.Sleep(20 * time.Millisecond) // virtual
	}
	return nil
}
