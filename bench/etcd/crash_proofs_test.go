//go:build dstseam

package etcd

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// The crash proofs run the real embedded etcd on per-node mounts. Expectations come from the
// durability contracts, not from watching the first run:
//
//   - etcd acknowledges a Put only after the proposal is committed through raft and applied to
//     the MVCC store. The MVCC commit is a bbolt transaction whose commit writes the dirty
//     pages, fdatasyncs them, writes the meta page into slot txid%2, and fdatasyncs again
//     (bbolt tx.go). The transaction is durable only after that second sync.
//   - The WAL fsyncs a raft entry and the hard state before they are sent, so an entry an etcd
//     server has accepted from a quorum is on that server's durable log.
//   - A VFS lostfsync returns success but commits nothing. A transaction whose last sync is the
//     dropped one can therefore be lost even though bbolt returned success; that is the one
//     loss the fault is allowed to cause.
//   - bbolt's two meta pages and checksums mean a crash between the two syncs leaves the older
//     valid meta page, and etcd's WAL repair discards an unsynced tail. The restarted server
//     must therefore start cleanly, not merely refuse to open.
//
// A key acknowledged BEFORE the drop has both a durable WAL entry and a durable backend commit;
// losing it is a finding, not an allowed loss. A key acknowledged at or after the drop may have
// depended on the dropped sync; it is recorded separately, and losing it is reported too.

type crashDetails struct {
	Scenario string `json:"scenario"`
	Seed     int64  `json:"seed"`

	LostSyncPath string `json:"lost_sync_path,omitempty"`
	LostSyncs    uint64 `json:"lost_syncs"`

	LeaderBefore string `json:"leader_before,omitempty"`
	TermBefore   uint64 `json:"term_before,omitempty"`
	LeaderAfter  string `json:"leader_after,omitempty"`
	TermAfter    uint64 `json:"term_after,omitempty"`

	Follower          string `json:"follower,omitempty"`
	FollowerCaughtUp  bool   `json:"follower_caught_up"`
	OldLeaderRejoined bool   `json:"old_leader_rejoined"`

	AckedBefore     int      `json:"acked_before"`
	AckedAfterDrop  int      `json:"acked_after_drop"`
	AckedAfterCrash int      `json:"acked_after_crash"`
	Kept            int      `json:"kept"`
	Lost            []string `json:"lost,omitempty"`
	LostAfterDrop   []string `json:"lost_after_drop,omitempty"`
	LostAfterCrash  []string `json:"lost_after_crash,omitempty"`
	Divergence      []string `json:"divergence,omitempty"`

	VFSDigest string `json:"vfs_digest"`
}

type crashSystem struct {
	env      runner.Env
	scenario string
	members  []*clusterMember
	checks   []runner.Verdict
	d        crashDetails
}

// TestCrashSingle writes acknowledged keys, drops one fsync while more writes are in flight,
// cuts the member's power, restarts it over the same mount, and reads every acknowledged key
// back. Every key acknowledged before the drop must survive; the restarted member must serve.
func TestCrashSingle(t *testing.T) {
	runner.Run(t, runner.Bench[*crashSystem]{
		Name:                "etcd-crash-single",
		Seeds:               []int64{1},
		Budget:              10 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		SamplesNote:         "n/a: a crash proof reports acknowledged/kept/lost counts in details, not a time series",
		World: func(seed int64) any {
			w, _ := bootstrapConfig(4)
			return w
		},
		Build: func(rt *testing.T, e runner.Env) (*crashSystem, error) {
			w, err := bootstrapConfig(4)
			if err != nil {
				return nil, err
			}
			members := buildCluster(rt, clusterCfg{
				N: 1, PortBase: 41000,
				PreSync: presyncFromPin(w.BootstrapPresync),
				Dirs:    func(name string) (string, error) { return e.Mount(name) },
			})
			return &crashSystem{env: e, scenario: "single", members: members}, nil
		},
		Drive:    func(rt *testing.T, s *crashSystem) error { return s.driveSingle(rt) },
		Checks:   func(s *crashSystem) []runner.Verdict { return s.checks },
		Details:  func(s *crashSystem) any { return s.d },
		Stop:     func(rt *testing.T, s *crashSystem) { s.stop() },
		Describe: func(s *crashSystem) string { return s.describe() },
		Envelope: func(s *crashSystem) string { return "single member, one mount, one lost fsync then crash" },
	})
}

func (s *crashSystem) driveSingle(t *testing.T) error {
	t.Helper()
	m := s.members[0]
	ctx := context.Background()
	s.d.Scenario, s.d.Seed = s.scenario, s.env.Seed

	const baseline = 6
	pre := map[string]string{}
	for i := 0; i < baseline; i++ {
		key := fmt.Sprintf("proof/single/before/%02d", i)
		if _, err := m.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("baseline put %s: %w", key, err)
		}
		pre[key] = "v"
	}
	s.d.LeaderBefore, s.d.TermBefore = m.name, termOf(m)

	sched, fired, err := s.armLostFsync(m)
	if err != nil {
		return err
	}

	// More writes are in flight when the sync is dropped. They start only after the fault is
	// armed, and each reports the virtual instant its Put returned.
	const inflight = 8
	type outcome struct {
		key string
		err error
		at  time.Time
	}
	results := make(chan outcome, inflight)
	start := make(chan struct{})
	wctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < inflight; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			key := fmt.Sprintf("proof/single/inflight/%02d", i)
			_, err := m.cli.Put(wctx, key, "v")
			results <- outcome{key: key, err: err, at: time.Now()}
		}(i)
	}
	close(start)

	lostPath, err := waitLost(fired, sched, 30*time.Second)
	if err != nil {
		return err
	}
	s.d.LostSyncPath = lostPath
	s.d.LostSyncs = firedCount(sched)
	faultAt := time.Now()

	// Mark the disk at the drop, cut the member's network, stop the server, then roll back.
	if err := s.env.Crash(m.name, func() { m.crashServer() }); err != nil {
		return err
	}
	cancel()
	ackedAfterDrop := map[string]string{}
	for i := 0; i < inflight; i++ {
		o := <-results
		if o.err != nil {
			continue
		}
		if o.at.Before(faultAt) {
			pre[o.key] = "v"
		} else {
			ackedAfterDrop[o.key] = "v"
		}
	}
	wg.Wait()
	if m.cli != nil {
		_ = m.cli.Close()
		m.cli = nil
	}
	s.d.AckedBefore, s.d.AckedAfterDrop = len(pre), len(ackedAfterDrop)

	if err := s.env.Restart(m.name); err != nil {
		return fmt.Errorf("restart %s: %w", m.name, err)
	}
	if err := m.start(); err != nil {
		return fmt.Errorf("bring %s back: %w", m.name, err)
	}
	if leader := waitLeader(t, s.members, 30*time.Second); leader == nil {
		return errors.New("the restarted single member never elected itself")
	}

	all := map[string]string{}
	for k, v := range pre {
		all[k] = v
	}
	for k, v := range ackedAfterDrop {
		all[k] = v
	}
	got, err := readKeys(ctx, m.cli, sortedKeys(all))
	if err != nil {
		return err
	}
	kept, lostPre, lostAfter := classify(all, got, pre)
	s.d.Kept = kept
	s.d.Lost = append(s.d.Lost, lostPre...)
	s.d.Lost = append(s.d.Lost, lostAfter...)
	s.d.LostAfterDrop = lostAfter

	// The restarted node must accept a new write, not only answer reads.
	const after = "proof/single/after"
	if _, err := m.cli.Put(ctx, after, "v"); err != nil {
		return fmt.Errorf("write after restart: %w", err)
	}
	back, ok, err := getKey(ctx, m.cli, after)
	if err != nil {
		return err
	}
	writable := ok && back == "v"

	digest, derr := s.env.VFSDigest()
	if derr == nil {
		s.d.VFSDigest = digest
	}
	s.checks = []runner.Verdict{
		check("lost_fsync_fired", s.d.LostSyncs == 1, fmt.Sprintf("%d lost sync(s) on %s", s.d.LostSyncs, lostPath)),
		check("pre_drop_acked_survived", len(lostPre) == 0, fmt.Sprintf("%d of %d pre-drop acknowledged key(s) survived", len(pre)-len(lostPre), len(pre))),
		check("post_drop_acked_survived", len(lostAfter) == 0, fmt.Sprintf("%d of %d at-or-after-drop acknowledged key(s) survived", len(ackedAfterDrop)-len(lostAfter), len(ackedAfterDrop))),
		check("restart_clean", true, "the restarted member became ready and elected itself"),
		check("post_restart_writable", writable, fmt.Sprintf("write %q read back %v", after, writable)),
	}
	return nil
}

// TestCrashCluster runs three members on three mounts: crash a follower and restart it, then
// drop a sync on the leader, crash it, wait for a new leader, write through the majority, and
// finally restart the old leader and compare its data with the new leader's.
func TestCrashCluster(t *testing.T) {
	runner.Run(t, runner.Bench[*crashSystem]{
		Name:                "etcd-crash-cluster",
		Seeds:               []int64{1},
		Budget:              15 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		SamplesNote:         "n/a: a crash proof reports acknowledged/kept/lost counts in details, not a time series",
		World: func(seed int64) any {
			w, _ := bootstrapConfig(4)
			return w
		},
		Build: func(rt *testing.T, e runner.Env) (*crashSystem, error) {
			w, err := bootstrapConfig(4)
			if err != nil {
				return nil, err
			}
			members := buildCluster(rt, clusterCfg{
				N: 3, PortBase: 42000,
				PreSync: presyncFromPin(w.BootstrapPresync),
				Dirs:    func(name string) (string, error) { return e.Mount(name) },
			})
			return &crashSystem{env: e, scenario: "cluster", members: members}, nil
		},
		Drive:    func(rt *testing.T, s *crashSystem) error { return s.driveCluster(rt) },
		Checks:   func(s *crashSystem) []runner.Verdict { return s.checks },
		Details:  func(s *crashSystem) any { return s.d },
		Stop:     func(rt *testing.T, s *crashSystem) { s.stop() },
		Describe: func(s *crashSystem) string { return s.describe() },
		Envelope: func(s *crashSystem) string {
			return "three members, three mounts, follower crash then leader lost fsync crash"
		},
	})
}

func (s *crashSystem) driveCluster(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	s.d.Scenario, s.d.Seed = s.scenario, s.env.Seed

	leader := waitLeader(t, s.members, 30*time.Second)
	if leader == nil {
		return errors.New("the cluster never agreed on a leader")
	}
	s.d.LeaderBefore, s.d.TermBefore = leader.name, termOf(leader)

	acked := map[string]string{}
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("proof/cluster/before/%02d", i)
		if _, err := leader.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("baseline put %s: %w", key, err)
		}
		acked[key] = "v"
	}

	var follower *clusterMember
	for _, m := range s.members {
		if m != leader && m.e != nil {
			follower = m
			break
		}
	}
	if follower == nil {
		return errors.New("no follower to crash")
	}
	s.d.Follower = follower.name
	if err := s.crash(follower); err != nil {
		return err
	}
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("proof/cluster/after-follower/%02d", i)
		if _, err := leader.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("put while the follower is down %s: %w", key, err)
		}
		acked[key] = "v"
	}
	if err := s.restart(t, follower); err != nil {
		return err
	}
	if err := waitCatchUp(leader, follower, 45*time.Second); err != nil {
		return fmt.Errorf("follower %s catch-up: %w", follower.name, err)
	}
	if err := verifyOn(follower, acked); err != nil {
		return fmt.Errorf("restarted follower: %w", err)
	}
	s.d.FollowerCaughtUp = true

	// Drop one fsync on the leader's mount while more writes are in flight, then crash it.
	sched, fired, err := s.armLostFsync(leader)
	if err != nil {
		return err
	}
	type outcome struct {
		key string
		err error
		at  time.Time
	}
	const inflight = 8
	results := make(chan outcome, inflight)
	start := make(chan struct{})
	wctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < inflight; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			key := fmt.Sprintf("proof/cluster/leader-inflight/%02d", i)
			_, err := leader.cli.Put(wctx, key, "v")
			results <- outcome{key: key, err: err, at: time.Now()}
		}(i)
	}
	close(start)

	lostPath, err := waitLost(fired, sched, 30*time.Second)
	if err != nil {
		return err
	}
	s.d.LostSyncPath = lostPath
	s.d.LostSyncs = firedCount(sched)
	faultAt := time.Now()
	oldID := uint64(leader.e.Server.MemberID())
	if err := s.env.Crash(leader.name, func() { leader.crashServer() }); err != nil {
		return err
	}
	cancel()
	afterDrop := map[string]string{}
	for i := 0; i < inflight; i++ {
		o := <-results
		if o.err != nil {
			continue
		}
		if o.at.Before(faultAt) {
			acked[o.key] = "v"
		} else {
			afterDrop[o.key] = "v"
		}
	}
	wg.Wait()
	if leader.cli != nil {
		_ = leader.cli.Close()
		leader.cli = nil
	}
	preDrop := subtract(acked, afterDrop)
	s.d.AckedBefore, s.d.AckedAfterDrop = len(preDrop), len(afterDrop)

	live := waitLeaderExcluding(t, s.members, oldID, 45*time.Second)
	if live == nil {
		return errors.New("no new leader after the old leader crashed")
	}
	s.d.LeaderAfter, s.d.TermAfter = live.name, termOf(live)

	postCrash := map[string]string{}
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("proof/cluster/after-leader/%02d", i)
		if _, err := live.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("put on the new leader %s: %w", key, err)
		}
		postCrash[key] = "v"
	}
	s.d.AckedAfterCrash = len(postCrash)
	allAcked := merge(acked, afterDrop, postCrash)

	// Every key acknowledged before the drop must be on both live members: that is the
	// majority that remains.
	var majority []*clusterMember
	for _, m := range s.members {
		if m.e != nil && m.name != leader.name {
			majority = append(majority, m)
		}
	}
	if len(majority) < 2 {
		return fmt.Errorf("only %d live members after the leader crash", len(majority))
	}
	for _, m := range majority {
		if err := verifyOn(m, preDrop); err != nil {
			return fmt.Errorf("majority member %s: %w", m.name, err)
		}
	}

	if err := s.restart(t, leader); err != nil {
		return err
	}
	if err := waitCatchUp(live, leader, 60*time.Second); err != nil {
		return fmt.Errorf("old leader %s rejoin: %w", leader.name, err)
	}
	s.d.OldLeaderRejoined = true
	newData, err := snapshot(ctx, live.cli)
	if err != nil {
		return err
	}
	oldData, err := snapshot(ctx, leader.cli)
	if err != nil {
		return err
	}
	div := diffSnapshots(newData, oldData)
	s.d.Divergence = div
	if err := verifyOn(leader, preDrop); err != nil {
		return fmt.Errorf("restarted old leader: %w", err)
	}

	got, err := readKeys(ctx, live.cli, sortedKeys(allAcked))
	if err != nil {
		return err
	}
	kept := 0
	var lostPre, lostAfter, lostPost []string
	for k, want := range allAcked {
		if got[k] == want {
			kept++
			continue
		}
		switch {
		case preDrop[k] != "":
			lostPre = append(lostPre, k)
		case afterDrop[k] != "":
			lostAfter = append(lostAfter, k)
		default:
			lostPost = append(lostPost, k)
		}
	}
	sort.Strings(lostPre)
	sort.Strings(lostAfter)
	sort.Strings(lostPost)
	s.d.Kept = kept
	s.d.Lost = append(s.d.Lost, lostPre...)
	s.d.Lost = append(s.d.Lost, lostAfter...)
	s.d.Lost = append(s.d.Lost, lostPost...)
	s.d.LostAfterDrop = lostAfter
	s.d.LostAfterCrash = lostPost

	digest, derr := s.env.VFSDigest()
	if derr == nil {
		s.d.VFSDigest = digest
	}
	s.checks = []runner.Verdict{
		check("lost_fsync_fired", s.d.LostSyncs == 1, fmt.Sprintf("%d lost sync(s) on %s", s.d.LostSyncs, lostPath)),
		check("follower_caught_up", s.d.FollowerCaughtUp, fmt.Sprintf("%s restarted and reached %s's raft index", follower.name, leader.name)),
		check("leader_elected", live.name != leader.name && s.d.TermAfter > s.d.TermBefore,
			fmt.Sprintf("leader %s term %d -> %s term %d", s.d.LeaderBefore, s.d.TermBefore, s.d.LeaderAfter, s.d.TermAfter)),
		check("pre_drop_acked_survived", len(lostPre) == 0, fmt.Sprintf("%d of %d pre-drop acknowledged key(s) survived on the majority", len(preDrop)-len(lostPre), len(preDrop))),
		check("post_drop_acked_survived", len(lostAfter) == 0, fmt.Sprintf("%d of %d at-or-after-drop acknowledged key(s) survived", len(afterDrop)-len(lostAfter), len(afterDrop))),
		check("post_crash_acked_survived", len(lostPost) == 0, fmt.Sprintf("%d of %d key(s) acknowledged on the new leader survived", len(postCrash)-len(lostPost), len(postCrash))),
		check("old_leader_rejoined", s.d.OldLeaderRejoined, leader.name+" restarted and caught up"),
		check("no_divergence", len(div) == 0, fmt.Sprintf("%d differing key(s)", len(div))),
	}
	return nil
}

func (s *crashSystem) armLostFsync(m *clusterMember) (*faults.Schedule, <-chan string, error) {
	sched, err := faults.New(uint64(s.env.Seed), 0, faults.Fault{
		Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 1000, Count: 1,
	})
	if err != nil {
		return nil, nil, err
	}
	fired := make(chan string, 1)
	if err := s.env.ArmDiskFaults(m.name, sched, func(path string) {
		select {
		case fired <- path:
		default:
		}
	}); err != nil {
		return nil, nil, err
	}
	return sched, fired, nil
}

func firedCount(sched *faults.Schedule) uint64 {
	if cov := sched.Coverage(); len(cov) == 1 {
		return cov[0].Fired
	}
	return 0
}

func waitLost(fired <-chan string, sched *faults.Schedule, within time.Duration) (string, error) {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		select {
		case p := <-fired:
			return p, nil
		case <-time.After(1 * time.Millisecond):
		}
	}
	if cov := sched.Coverage(); len(cov) == 1 && cov[0].Fired > 0 {
		return "", fmt.Errorf("a sync was lost (%d) but its path was not reported", cov[0].Fired)
	}
	return "", errors.New("no fsync was lost within the wait")
}

func (s *crashSystem) crash(m *clusterMember) error {
	if err := s.env.Crash(m.name, func() { m.crashServer() }); err != nil {
		return err
	}
	if m.cli != nil {
		_ = m.cli.Close()
		m.cli = nil
	}
	return nil
}

func (s *crashSystem) restart(t *testing.T, m *clusterMember) error {
	t.Helper()
	if err := s.env.Restart(m.name); err != nil {
		return err
	}
	if err := m.start(); err != nil {
		return err
	}
	if leader := waitLeader(t, s.members, 45*time.Second); leader == nil {
		return fmt.Errorf("%s restarted but the cluster has no leader", m.name)
	}
	return nil
}

// crashServer abandons the server after its disk is down and its network is cut. Its shutdown
// path may try to sync, but Env.Crash marked the mount first, so nothing it does can commit.
func (m *clusterMember) crashServer() {
	if m.e != nil {
		m.e.Close()
		m.e = nil
	}
}

func (s *crashSystem) stop() {
	for _, m := range s.members {
		m.stop()
	}
}

func (s *crashSystem) describe() string {
	return fmt.Sprintf("%s seed=%d members=%d leader=%s", s.scenario, s.env.Seed, len(s.members), s.d.LeaderBefore)
}

func termOf(m *clusterMember) uint64 {
	if st := m.status(); st != nil {
		return st.RaftTerm
	}
	return 0
}

// waitCatchUp waits until m's applied index reaches target's raft index. target is the member
// whose log the restarted one must match, and both are read from their own status endpoints.
func waitCatchUp(target, m *clusterMember, within time.Duration) error {
	deadline := time.Now().Add(within)
	var last string
	for time.Now().Before(deadline) {
		ts, ms := target.status(), m.status()
		if ts != nil && ms != nil {
			last = fmt.Sprintf("%s applied=%d raft=%d, %s applied=%d raft=%d",
				target.name, ts.RaftAppliedIndex, ts.RaftIndex, m.name, ms.RaftAppliedIndex, ms.RaftIndex)
			if ms.RaftAppliedIndex >= ts.RaftIndex {
				return nil
			}
		}
		time.Sleep(10 * time.Millisecond) // virtual
	}
	return fmt.Errorf("not caught up within %s: %s", within, last)
}

func readKeys(ctx context.Context, cli *clientv3.Client, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range keys {
		v, ok, err := getKey(ctx, cli, key)
		if err != nil {
			return nil, err
		}
		if ok {
			out[key] = v
		}
	}
	return out, nil
}

func getKey(ctx context.Context, cli *clientv3.Client, key string) (string, bool, error) {
	readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := cli.Get(readCtx, key)
	if err != nil {
		return "", false, err
	}
	if len(resp.Kvs) == 0 {
		return "", false, nil
	}
	return string(resp.Kvs[0].Value), true, nil
}

func verifyOn(m *clusterMember, keys map[string]string) error {
	got, err := readKeys(context.Background(), m.cli, sortedKeys(keys))
	if err != nil {
		return err
	}
	var missing []string
	for k, want := range keys {
		if got[k] != want {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%d key(s) missing or different: %s", len(missing), strings.Join(missing, ", "))
	}
	return nil
}

func snapshot(ctx context.Context, cli *clientv3.Client) (map[string]string, error) {
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := cli.Get(readCtx, "proof/", clientv3.WithPrefix())
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, kv := range resp.Kvs {
		out[string(kv.Key)] = string(kv.Value)
	}
	return out, nil
}

func waitLeaderExcluding(t *testing.T, members []*clusterMember, exclude uint64, within time.Duration) *clusterMember {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		counts := map[uint64]int{}
		for _, m := range members {
			st := m.status()
			if st == nil || st.Leader == 0 || st.Leader == exclude {
				continue
			}
			counts[st.Leader]++
		}
		for id, n := range counts {
			if n < 2 {
				continue
			}
			for _, m := range members {
				if m.e != nil && uint64(m.e.Server.MemberID()) == id {
					return m
				}
			}
		}
		time.Sleep(20 * time.Millisecond) // virtual
	}
	return nil
}

func diffSnapshots(a, b map[string]string) []string {
	var diff []string
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			diff = append(diff, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			diff = append(diff, k)
		}
	}
	sort.Strings(diff)
	return diff
}

func classify(all, got, pre map[string]string) (kept int, lostPre, lostAfter []string) {
	for k := range got {
		if all[k] == got[k] {
			kept++
		}
	}
	for k := range all {
		if got[k] == all[k] {
			continue
		}
		if _, wasPre := pre[k]; wasPre {
			lostPre = append(lostPre, k)
		} else {
			lostAfter = append(lostAfter, k)
		}
	}
	sort.Strings(lostPre)
	sort.Strings(lostAfter)
	return kept, lostPre, lostAfter
}

func subtract(all, remove map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range all {
		if _, gone := remove[k]; !gone {
			out[k] = v
		}
	}
	return out
}

func merge(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func check(name string, ok bool, detail string) runner.Verdict {
	if ok {
		return runner.Verdict{Name: name, State: runner.Pass, Detail: detail}
	}
	return runner.Verdict{Name: name, State: runner.Fail, Detail: detail}
}
