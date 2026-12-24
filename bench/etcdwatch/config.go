package etcdwatch

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

const (
	// EnvFaults selects the bench's fault trigger. It is read through
	// runner.Getenv before Run so replay restores it from the record.
	EnvFaults = "ETCDWATCH_FAULTS"

	// ClientNode is the node whose clientv3 processes carry the watch traffic.
	ClientNode = "client"

	// Prefix is the Kubernetes-like key prefix every watcher watches.
	Prefix = "/registry/pods/"

	// MemberCount is the number of embedded etcd members.
	MemberCount = 3

	// MemberWatcherClients is etcd robustness's WatchDefault.MemberClientCount:
	// six watcher clients, each connected to one member.
	MemberWatcherClients = 6
	// ClusterWatcherClients is WatchDefault.ClusterClientCount: two watcher
	// clients connected to all three member endpoints.
	ClusterWatcherClients = 2
	// MemberWriterClients and ClusterWriterClients mirror the etcd put traffic
	// clients: six pointed at one member and two at the whole cluster.
	MemberWriterClients  = 6
	ClusterWriterClients = 2

	// FollowMember is the follower cut off from its peers for the snapshot
	// trigger. It is kept as etcd-2 and the leader is moved to etcd-0 so it is
	// a follower before the fault.
	FollowMember = "etcd-2"
	LeaderMember = "etcd-0"
)

// MemberNodes names the three embedded etcd members. Their names are both
// GoDES node labels and etcd member names.
var MemberNodes = [MemberCount]string{"etcd-0", "etcd-1", "etcd-2"}

// Config is the world a seed draws, following etcd's Issue20221 regression
// scenario: a high-rate put stream and future-revision watches on members that
// can fall behind.
type Config struct {
	RunMs             int
	ArmAtMs           int
	BlackholeMs       int
	PutQPS            int
	PutBurst          int
	SessionMs         int
	RequestProgressMs int
	Pods              int
	SnapshotCount     int
	SnapshotCatchUp   int
	TickMs            int
	ElectionMs        int
	PortBase          int
	ProgressNotifyMs  int
	FaultMode         string
	faultErr          string
}

func defaultConfig() Config {
	return Config{
		RunMs:             2500,
		ArmAtMs:           1000,
		BlackholeMs:       575,
		PutQPS:            1000,
		PutBurst:          1000,
		SessionMs:         500,
		RequestProgressMs: 100,
		Pods:              10,
		SnapshotCount:     10,
		SnapshotCatchUp:   10,
		TickMs:            20,
		ElectionMs:        200,
		PortBase:          41000,
		ProgressNotifyMs:  10,
		FaultMode:         "quiet",
	}
}

func (c Config) String() string {
	return fmt.Sprintf(
		"run_ms=%d arm_ms=%d blackhole_ms=%d qps=%d burst=%d session_ms=%d request_progress_ms=%d pods=%d snapshot_count=%d snapshot_catchup=%d tick_ms=%d election_ms=%d progress_notify_ms=%d",
		c.RunMs, c.ArmAtMs, c.BlackholeMs, c.PutQPS, c.PutBurst, c.SessionMs,
		c.RequestProgressMs, c.Pods, c.SnapshotCount, c.SnapshotCatchUp,
		c.TickMs, c.ElectionMs, c.ProgressNotifyMs)
}

func (c Config) validate() error {
	if c.faultErr != "" {
		return fmt.Errorf("%s", c.faultErr)
	}
	switch {
	case c.RunMs <= 0:
		return fmt.Errorf("run_ms=%d must be positive", c.RunMs)
	case c.ArmAtMs <= 0:
		return fmt.Errorf("arm_ms=%d must be positive", c.ArmAtMs)
	case c.BlackholeMs <= 0:
		return fmt.Errorf("blackhole_ms=%d must be positive", c.BlackholeMs)
	case c.RunMs <= c.ArmAtMs+c.BlackholeMs:
		return fmt.Errorf("run_ms=%d must outlast arm_ms+blackhole_ms=%d", c.RunMs, c.ArmAtMs+c.BlackholeMs)
	case c.PutQPS < 1 || c.PutQPS > 1000:
		return fmt.Errorf("qps=%d must be in 1..1000", c.PutQPS)
	case c.PutBurst < 0:
		return fmt.Errorf("burst=%d must not be negative", c.PutBurst)
	case c.SessionMs <= 0:
		return fmt.Errorf("session_ms=%d must be positive", c.SessionMs)
	case c.RequestProgressMs <= 0:
		return fmt.Errorf("request_progress_ms=%d must be positive", c.RequestProgressMs)
	case c.Pods < 1:
		return fmt.Errorf("pods=%d must be at least 1", c.Pods)
	case c.SnapshotCount < 1:
		return fmt.Errorf("snapshot_count=%d must be at least 1", c.SnapshotCount)
	case c.SnapshotCatchUp < 0:
		return fmt.Errorf("snapshot_catchup=%d must not be negative", c.SnapshotCatchUp)
	case c.TickMs < 1:
		return fmt.Errorf("tick_ms=%d must be positive", c.TickMs)
	case c.ElectionMs < 5*c.TickMs:
		return fmt.Errorf("election_ms=%d must be at least 5*tick_ms=%d", c.ElectionMs, 5*c.TickMs)
	case c.ProgressNotifyMs <= 0:
		return fmt.Errorf("progress_notify_ms=%d must be positive", c.ProgressNotifyMs)
	}
	return nil
}

func (c Config) healAtMs() int { return c.ArmAtMs + c.BlackholeMs }

// resetTimesMs are the absolute instants (from the run origin) at which the
// client->healthy-member links are reset. They sit in the last blackhole
// quarter and at the heal, so multi-endpoint watchers have failed over to the
// lagging follower while the leader sends it a snapshot.
func (c Config) resetTimesMs() []int {
	heal := c.healAtMs()
	out := make([]int, 0, 8)
	// The watcher sessions time out every 500ms. Break the two healthy links
	// just after the session that starts ~70ms after the arm (so a future watch
	// sits on the lagging follower and receives its low progress notification,
	// Fix A), and again just after the session that starts ~5ms before the heal
	// and just before the server's 100ms syncWatchers tick (Fix B).
	for _, at := range []int{
		c.ArmAtMs + 80, c.ArmAtMs + 90, c.ArmAtMs + 100, c.ArmAtMs + 300,
		heal - 2, heal + 3, heal + 8,
	} {
		if at > 0 {
			out = append(out, at)
		}
	}
	return out
}

// loadConfig reads the environment knobs before Run. DST_WATCH_* is in the
// runner-owned DST namespace, so captureEnv records it and replay restores it;
// ETCDWATCH_FAULTS is declared in Bench.Env.
func loadConfig() Config {
	c := defaultConfig()
	c.RunMs = envInt("DST_WATCH_RUN_MS", c.RunMs)
	c.ArmAtMs = envInt("DST_WATCH_ARM_MS", c.ArmAtMs)
	c.BlackholeMs = envInt("DST_WATCH_BLACKHOLE_MS", c.BlackholeMs)
	c.PutQPS = envInt("DST_WATCH_QPS", c.PutQPS)
	c.PutBurst = envInt("DST_WATCH_BURST", c.PutBurst)
	c.SessionMs = envInt("DST_WATCH_SESSION_MS", c.SessionMs)
	c.RequestProgressMs = envInt("DST_WATCH_REQUEST_MS", c.RequestProgressMs)
	c.Pods = envInt("DST_WATCH_PODS", c.Pods)
	c.SnapshotCount = envInt("DST_WATCH_SNAPSHOT", c.SnapshotCount)
	c.SnapshotCatchUp = envInt("DST_WATCH_CATCHUP", c.SnapshotCatchUp)
	c.TickMs = envInt("DST_WATCH_TICK_MS", c.TickMs)
	c.ElectionMs = envInt("DST_WATCH_ELECTION_MS", c.ElectionMs)
	c.PortBase = envInt("DST_WATCH_PORT_BASE", c.PortBase)
	c.ProgressNotifyMs = envInt("DST_WATCH_PROGRESS_NOTIFY_MS", c.ProgressNotifyMs)

	mode := strings.TrimSpace(strings.ToLower(runner.Getenv(EnvFaults)))
	if mode == "" {
		mode = "quiet"
	}
	c.FaultMode = mode
	if _, err := faultSchedule(c); err != nil {
		c.faultErr = err.Error()
	}
	return c
}

func envInt(name string, def int) int {
	if v := runner.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// faultSchedule maps the command-line selector to the node-targeted schedule
// the runner installs before Build.
//
//	handoff (or blackhole): directed transport.write drops both ways between
//	  the follower etcd-2 and its two peers, from arm to arm+BlackholeMs, plus
//	  client->healthy-member connection resets while the follower is lagging.
//	resets: only the connection resets.
//	pause: a node pause of the follower anchored at arm (an acceptable second
//	  fault when layered with the blackhole or run alone).
func faultSchedule(c Config) ([]faults.Fault, error) {
	var blackhole, resets, pause bool
	for _, token := range strings.Split(c.FaultMode, ",") {
		switch strings.TrimSpace(strings.ToLower(token)) {
		case "", "none", "quiet", "off", "0":
		case "handoff", "both", "all", "blackhole":
			blackhole = true
			if strings.TrimSpace(strings.ToLower(token)) != "blackhole" {
				resets = true
			}
		case "resets", "reset", "conn", "conn-reset":
			resets = true
		case "pause":
			pause = true
		default:
			return nil, fmt.Errorf("invalid %s=%q: want quiet, handoff, blackhole, resets or pause (comma-separated)", EnvFaults, c.FaultMode)
		}
	}
	var out []faults.Fault
	if blackhole {
		others := []string{}
		for _, name := range MemberNodes {
			if name != FollowMember {
				others = append(others, name)
			}
		}
		for _, peer := range others {
			out = append(out, faults.Fault{
				Site: faults.SiteWrite, Kind: faults.Drop,
				Node: FollowMember, Peer: peer, Rate: 1000,
				Anchor: "arm", Start: 0, End: time.Duration(c.BlackholeMs) * time.Millisecond,
			})
			out = append(out, faults.Fault{
				Site: faults.SiteWrite, Kind: faults.Drop,
				Node: peer, Peer: FollowMember, Rate: 1000,
				Anchor: "arm", Start: 0, End: time.Duration(c.BlackholeMs) * time.Millisecond,
			})
		}
	}
	if resets {
		for _, atMs := range c.resetTimesMs() {
			for _, peer := range MemberNodes {
				out = append(out, faults.Fault{
					Site: faults.SiteConn, Kind: faults.Reset,
					Node: ClientNode, Peer: peer,
					Rate: 1000, Start: time.Duration(atMs) * time.Millisecond,
				})
			}
		}
		// A follower-link reset in the middle of the long watcher session,
		// followed by the healthy links reset later in the same session,
		// makes multi-endpoint watches observe a response from a different
		// member without masking the lagging-follower window.
		for _, atMs := range []int{c.ArmAtMs + 190} {
			out = append(out, faults.Fault{
				Site: faults.SiteConn, Kind: faults.Reset,
				Node: ClientNode, Peer: FollowMember,
				Rate: 1000, Start: time.Duration(atMs) * time.Millisecond,
			})
		}
	}
	if pause {
		out = append(out, faults.Fault{
			Site: faults.SiteNode, Kind: faults.Pause, Node: FollowMember,
			Rate: 1000, Anchor: "arm", Start: 0, End: time.Duration(c.BlackholeMs) * time.Millisecond,
		})
	}
	return out, nil
}

func nodeNames() []string {
	out := make([]string, 0, MemberCount+1)
	out = append(out, ClientNode)
	out = append(out, MemberNodes[:]...)
	return out
}
