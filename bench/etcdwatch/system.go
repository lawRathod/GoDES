package etcdwatch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/lifecycle"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/embed"

	"github.com/lawRathod/GoDES/runner"
)

// member is one embedded etcd server on its own simulated node and mount.
type member struct {
	name string
	dir  string
	cfg  *embed.Config
	e    *embed.Etcd
	id   uint64
}

// System is one 3-member etcd world and the client node that drives the
// multi-endpoint watch workload.
type System struct {
	env  runner.Env
	cfg  Config
	seed int64

	start time.Time

	members   []*member
	client    *clientv3.Client
	extra     []*clientv3.Client
	endpoints []string
	byID      map[uint64]string

	buildMs   int64
	armMs     int64
	maxLag    int64
	healLag   int64
	ran       bool
	putTokens <-chan struct{}

	putsAttempted atomic.Int64
	putsOK        atomic.Int64
	putsFailed    atomic.Int64
	watchSessions atomic.Int64
	watchGetErrs  atomic.Int64
	watchEvents   atomic.Int64
	progressNotes atomic.Int64
	memberChanges atomic.Int64
	watchCanceled atomic.Int64
	watchErrors   atomic.Int64

	stopOnce sync.Once
}

// Build brings up three embedded etcd members on mounted disks, then creates
// the client on the client node with all three endpoints.
func Build(t *testing.T, e runner.Env, seed int64, cfg Config) (*System, error) {
	t.Helper()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("etcdwatch: %w", err)
	}
	s := &System{
		env:   e,
		cfg:   cfg,
		seed:  seed,
		start: time.Now(),
		byID:  map[uint64]string{},
	}

	base := cfg.PortBase
	if base == 0 {
		base = 41000
	}
	var initial []string
	for i, name := range MemberNodes {
		clientURL := fmt.Sprintf("http://127.0.0.1:%d", base+10*i)
		peerHost := fmt.Sprintf("127.0.0.1:%d", base+3+10*i)
		s.endpoints = append(s.endpoints, clientURL)
		initial = append(initial, fmt.Sprintf("%s=http://%s", name, peerHost))
	}
	initialCluster := strings.Join(initial, ",")

	for i, name := range MemberNodes {
		dir, err := e.Mount(name)
		if err != nil {
			s.closeMembers()
			return nil, fmt.Errorf("etcdwatch: mount %s: %w", name, err)
		}
		clientURLs := []url.URL{{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", base+10*i)}}
		peerURLs := []url.URL{{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", base+3+10*i)}}
		ec := embed.NewConfig()
		ec.Name = name
		ec.Dir = dir
		ec.ListenClientUrls, ec.AdvertiseClientUrls = clientURLs, clientURLs
		ec.ListenPeerUrls, ec.AdvertisePeerUrls = peerURLs, peerURLs
		ec.InitialCluster = initialCluster
		ec.ClusterState = embed.ClusterStateFlagNew
		ec.TickMs = uint(cfg.TickMs)
		ec.ElectionMs = uint(cfg.ElectionMs)
		ec.SnapshotCount = uint64(cfg.SnapshotCount)
		ec.SnapshotCatchUpEntries = uint64(cfg.SnapshotCatchUp)
		ec.WatchProgressNotifyInterval = time.Duration(cfg.ProgressNotifyMs) * time.Millisecond
		ec.LogLevel = "error"
		s.members = append(s.members, &member{name: name, dir: dir, cfg: ec})
	}

	// Start every member first: a three-member cluster cannot elect a leader
	// (and no member can become ready) until all peers are listening.
	for _, m := range s.members {
		if err := m.launch(e); err != nil {
			s.closeMembers()
			return nil, fmt.Errorf("etcdwatch: start %s: %w", m.name, err)
		}
	}
	for _, m := range s.members {
		if err := m.waitReady(); err != nil {
			s.closeMembers()
			return nil, fmt.Errorf("etcdwatch: ready %s: %w", m.name, err)
		}
		s.byID[m.id] = m.name
	}

	var cli *clientv3.Client
	var clientErr error
	e.Node(ClientNode, func() {
		cli, clientErr = clientv3.New(clientv3.Config{
			Endpoints:   s.endpoints,
			DialTimeout: 10 * time.Second,
		})
	})
	if clientErr != nil {
		s.closeMembers()
		return nil, fmt.Errorf("etcdwatch: client: %w", clientErr)
	}
	s.client = cli

	if err := s.bootstrapKeys(); err != nil {
		s.Stop(t)
		return nil, err
	}
	if err := s.moveLeaderToEtcd0(); err != nil {
		s.Stop(t)
		return nil, err
	}
	e.Node(ClientNode, func() {
		lifecycle.SetupComplete(map[string]any{
			"members":   MemberNodes[:],
			"endpoints": s.endpoints,
			"prefix":    Prefix,
			"follower":  FollowMember,
		})
	})
	s.buildMs = time.Since(s.start).Milliseconds()
	return s, nil
}

// bootstrapKeys waits for a writable quorum (a linearizable Put through the
// multi-endpoint client) and seeds the pod keys watchers will update.
func (s *System) bootstrapKeys() error {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for i := 0; i < s.cfg.Pods; i++ {
		key := fmt.Sprintf("%sdefault/pod-%02d", Prefix, i)
		ok := false
		for time.Now().Before(deadline) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, err := s.client.Put(ctx, key, "0")
			cancel()
			if err == nil {
				ok, lastErr = true, nil
				break
			}
			lastErr = err
			time.Sleep(20 * time.Millisecond)
		}
		if !ok {
			return fmt.Errorf("etcdwatch: cluster never accepted bootstrap write %s: %w", key, lastErr)
		}
	}
	return nil
}

// moveLeaderToEtcd0 puts leadership on etcd-0 so etcd-2 is a follower before
// the blackhole fault.
func (s *System) moveLeaderToEtcd0() error {
	var target *member
	for _, m := range s.members {
		if m.name == LeaderMember {
			target = m
			break
		}
	}
	if target == nil {
		return fmt.Errorf("etcdwatch: no %s member", LeaderMember)
	}
	targetID := uint64(target.e.Server.MemberID())
	for _, m := range s.members {
		if uint64(m.e.Server.MemberID()) == uint64(m.e.Server.Lead()) {
			if uint64(m.e.Server.MemberID()) == targetID {
				return nil
			}
			var moveErr error
			s.env.Node(m.name, func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				moveErr = m.e.Server.MoveLeader(ctx, uint64(m.e.Server.Lead()), targetID)
			})
			if moveErr != nil {
				return fmt.Errorf("etcdwatch: move leadership to %s: %w", LeaderMember, moveErr)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if uint64(target.e.Server.Lead()) == targetID {
					return nil
				}
				time.Sleep(5 * time.Millisecond)
			}
			return fmt.Errorf("etcdwatch: %s never reported itself leader", LeaderMember)
		}
	}
	return errors.New("etcdwatch: the cluster has no leader to move")
}

// launch starts the member's listeners and server goroutines without waiting
// for quorum; a bootstrap cluster needs all three listening first.
func (m *member) launch(e runner.Env) error {
	var node *embed.Etcd
	var err error
	e.Node(m.name, func() {
		node, err = embed.StartEtcd(m.cfg)
	})
	if err != nil {
		return err
	}
	m.e = node
	m.id = uint64(node.Server.MemberID())
	return nil
}

func (m *member) waitReady() error {
	if m.e == nil {
		return errors.New("member was not started")
	}
	select {
	case <-m.e.Server.ReadyNotify():
		return nil
	case <-time.After(30 * time.Second):
		return errors.New("member never became ready")
	}
}

func (m *member) start(e runner.Env) error {
	if err := m.launch(e); err != nil {
		return err
	}
	if err := m.waitReady(); err != nil {
		e.Node(m.name, func() { m.e.Close() })
		m.e = nil
		return err
	}
	return nil
}

func (m *member) stop(e runner.Env) {
	if m.e == nil {
		return
	}
	node := m.e
	m.e = nil
	e.Node(m.name, func() { node.Close() })
}

func (s *System) closeMembers() {
	for _, m := range s.members {
		m.stop(s.env)
	}
}

func (s *System) memberName(id uint64) string {
	if name, ok := s.byID[id]; ok {
		return name
	}
	return ""
}

// newClient makes one clientv3 client on the client node and keeps it for Stop.
func (s *System) newClient(endpoints []string) (*clientv3.Client, error) {
	var cli *clientv3.Client
	var err error
	s.env.Node(ClientNode, func() {
		cli, err = clientv3.New(clientv3.Config{
			Endpoints:   append([]string(nil), endpoints...),
			DialTimeout: 10 * time.Second,
		})
	})
	if err != nil {
		return nil, err
	}
	s.extra = append(s.extra, cli)
	return cli, nil
}

// NodeControl is what the runner's node director uses for scheduled crash or
// pause faults. A restart reuses the same member configuration and mount.
func (s *System) NodeControl() map[string]runner.NodeControl {
	out := make(map[string]runner.NodeControl, len(s.members))
	for _, m := range s.members {
		m := m
		out[m.name] = runner.NodeControl{
			Stop: func() { m.stop(s.env) },
			Start: func() error {
				m.cfg.ClusterState = embed.ClusterStateFlagExisting
				err := m.start(s.env)
				if err == nil {
					s.byID[m.id] = m.name
				}
				return err
			},
		}
	}
	return out
}

// Drive starts the watchers and put traffic, marks the "arm" anchor at
// ArmAtMs, and lets the world run to RunMs.
func (s *System) Drive(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var baseErr error
	var wg sync.WaitGroup
	s.env.Node(ClientNode, func() {
		// Six watchers on single-member clients (two per member) and two on
		// clients with all three endpoints.
		for i := 0; i < MemberWatcherClients; i++ {
			cli, err := s.newClient([]string{s.endpoints[i%len(s.endpoints)]})
			if err != nil {
				baseErr = err
				return
			}
			wg.Add(1)
			go func(idx int, cli *clientv3.Client) {
				defer wg.Done()
				s.runWatcher(ctx, idx, cli)
			}(i, cli)
		}
		for i := 0; i < ClusterWatcherClients; i++ {
			cli, err := s.newClient(s.endpoints)
			if err != nil {
				baseErr = err
				return
			}
			wg.Add(1)
			go func(idx int, cli *clientv3.Client) {
				defer wg.Done()
				s.runWatcher(ctx, MemberWatcherClients+idx, cli)
			}(i, cli)
		}
	})
	if baseErr != nil {
		return fmt.Errorf("etcdwatch: watcher clients: %w", baseErr)
	}

	s.putTokens = s.startPutPacer(ctx)
	s.env.Node(ClientNode, func() {
		for i := 0; i < MemberWriterClients; i++ {
			cli, err := s.newClient([]string{s.endpoints[i%len(s.endpoints)]})
			if err != nil {
				baseErr = err
				return
			}
			wg.Add(1)
			go func(idx int, cli *clientv3.Client) {
				defer wg.Done()
				s.runWriter(ctx, idx, cli)
			}(i, cli)
		}
		for i := 0; i < ClusterWriterClients; i++ {
			cli, err := s.newClient(s.endpoints)
			if err != nil {
				baseErr = err
				return
			}
			wg.Add(1)
			go func(idx int, cli *clientv3.Client) {
				defer wg.Done()
				s.runWriter(ctx, MemberWriterClients+idx, cli)
			}(i, cli)
		}
	})
	if baseErr != nil {
		return fmt.Errorf("etcdwatch: writer clients: %w", baseErr)
	}

	// Mark "arm" at a fixed virtual instant so the anchored blackhole window
	// and the absolute connection resets line up with the same timeline.
	if elapsed := time.Since(s.start); elapsed < time.Duration(s.cfg.ArmAtMs)*time.Millisecond {
		time.Sleep(time.Duration(s.cfg.ArmAtMs)*time.Millisecond - elapsed)
	}
	if s.env.Schedule != nil {
		s.armMs = time.Since(s.start).Milliseconds()
		s.env.Schedule.Mark("arm", time.Since(s.start))
	}

	healAt := time.Duration(s.cfg.healAtMs()) * time.Millisecond
	healSampled := false
	for {
		elapsed := time.Since(s.start)
		if elapsed >= time.Duration(s.cfg.RunMs)*time.Millisecond {
			break
		}
		if s.env.Schedule != nil {
			if leader, follower := s.lagPair(); leader != nil && follower != nil {
				lag := leader.e.Server.KV().Rev() - follower.e.Server.KV().Rev()
				if lag > s.maxLag {
					s.maxLag = lag
				}
				if !healSampled && elapsed >= healAt {
					s.healLag = lag
					healSampled = true
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	s.ran = true
	return nil
}

func (s *System) lagPair() (leader, follower *member) {
	for _, m := range s.members {
		if m.name == LeaderMember {
			leader = m
		}
		if m.name == FollowMember {
			follower = m
		}
	}
	return leader, follower
}

// Stop closes every client and embedded member. It is safe to call twice.
func (s *System) Stop(t *testing.T) {
	t.Helper()
	s.stopOnce.Do(func() {
		s.env.Node(ClientNode, func() {
			for _, cli := range s.extra {
				if err := cli.Close(); err != nil {
					t.Logf("etcdwatch: client close: %v", err)
				}
			}
			s.extra = nil
			if s.client != nil {
				if err := s.client.Close(); err != nil {
					t.Logf("etcdwatch: client close: %v", err)
				}
				s.client = nil
			}
		})
		s.closeMembers()
	})
}
