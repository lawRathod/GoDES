//go:build dstseam

package etcd

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

// TestPartitionLeaderOutbound cuts the leader's outbound links to both
// followers on a real three-member etcd cluster. The leader is moved to m0
// before the window, so the target is known and the partition is directed:
// m0's writes vanish, the followers' writes to m0 still arrive. Raft loses
// heartbeats, the followers elect a new leader, and every acknowledged key
// must survive the heal.
func TestPartitionLeaderOutbound(t *testing.T) {
	runner.Run(t, runner.Bench[*partitionSystem]{
		Name:                "etcd-partition",
		Seeds:               []int64{1},
		Budget:              10 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		SamplesNote:         "n/a: a partition proof reports leader terms and acknowledged/kept counts in details, not a time series",
		NodeNames:           []string{"m0", "m1", "m2"},
		// One instant after Drive marks "arm", for five virtual seconds, m0's
		// writes to each follower are dropped. Two rows because a fault names
		// one peer; the record keeps them separate.
		NodeFaults: []faults.Fault{
			{Site: faults.SiteWrite, Kind: faults.Drop, Node: "m0", Peer: "m1",
				Rate: 1000, Anchor: "arm", Start: 0, End: 5 * time.Second},
			{Site: faults.SiteWrite, Kind: faults.Drop, Node: "m0", Peer: "m2",
				Rate: 1000, Anchor: "arm", Start: 0, End: 5 * time.Second},
		},
		Build: func(rt *testing.T, e runner.Env) (*partitionSystem, error) {
			// The seam's clock starts just before Build; capturing now is what
			// puts the anchor mark on the same clock the transport reads.
			start := time.Now()
			members := buildCluster(rt, clusterCfg{
				N: 3, PortBase: 43000,
				Dirs: func(name string) (string, error) { return e.Mount(name) },
			})
			if err := moveLeaderTo(rt, members, members[0]); err != nil {
				return nil, err
			}
			return &partitionSystem{env: e, members: members, start: start}, nil
		},
		Drive:    func(rt *testing.T, s *partitionSystem) error { return s.drive(rt) },
		Checks:   func(s *partitionSystem) []runner.Verdict { return s.checks },
		Details:  func(s *partitionSystem) any { return s.d },
		Stop:     func(rt *testing.T, s *partitionSystem) { s.stop() },
		Describe: func(s *partitionSystem) string { return s.describe() },
		Envelope: func(s *partitionSystem) string { return "3 members, leader m0's outbound links dropped for 5s" },
	})
}

type partitionDetails struct {
	Seed int64 `json:"seed"`

	LeaderBefore string `json:"leader_before"`
	TermBefore   uint64 `json:"term_before"`
	LeaderAfter  string `json:"leader_after"`
	TermAfter    uint64 `json:"term_after"`

	ArmedAtMs     int64 `json:"armed_at_ms"`
	NewLeaderAtMs int64 `json:"new_leader_at_ms"`
	HealedAtMs    int64 `json:"healed_at_ms"`

	AckedBefore int      `json:"acked_before"`
	AckedDuring int      `json:"acked_during"`
	Kept        int      `json:"kept"`
	Lost        []string `json:"lost,omitempty"`

	OldLeaderSteppedDown bool   `json:"old_leader_stepped_down"`
	OldLeaderReports     uint64 `json:"old_leader_reports_leader,omitempty"`
}

type partitionSystem struct {
	env     runner.Env
	members []*clusterMember
	start   time.Time

	checks []runner.Verdict
	d      partitionDetails
}

// drive writes keys through m0 while it is leader, marks the window, waits for
// a new leader, writes through it, waits for the heal, and reads every
// acknowledged key back from the surviving cluster.
func (s *partitionSystem) drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	leader := s.members[0]
	if st := leader.status(); st == nil || st.Leader != uint64(leader.e.Server.MemberID()) {
		return fmt.Errorf("m0 is not the leader at the start of Drive")
	}
	s.d.Seed = s.env.Seed
	s.d.LeaderBefore = leader.name
	s.d.TermBefore = termOf(leader)

	// Acknowledged before the partition: these are the keys the proof must
	// find after the heal.
	want := map[string]string{}
	for i := 0; i < 5; i++ {
		key := fmt.Sprintf("proof/partition/before/%02d", i)
		value := fmt.Sprintf("v%d", i)
		if _, err := leader.cli.Put(ctx, key, value); err != nil {
			return fmt.Errorf("baseline put %s: %w", key, err)
		}
		want[key] = value
		s.d.AckedBefore++
	}

	// The window starts now: every heartbeat and append m0 sends to a follower
	// is dropped from this instant.
	s.env.Schedule.Mark("arm", time.Since(s.start))
	s.d.ArmedAtMs = time.Since(s.start).Milliseconds()

	oldID := uint64(leader.e.Server.MemberID())
	next := waitLeaderExcluding(t, s.members, oldID, 20*time.Second)
	if next == nil {
		return fmt.Errorf("no new leader after the leader's outbound links were dropped")
	}
	s.d.LeaderAfter = next.name
	s.d.TermAfter = termOf(next)
	s.d.NewLeaderAtMs = time.Since(s.start).Milliseconds()

	// A write through the new leader's client needs only the follower quorum,
	// which the partition leaves intact.
	key := "proof/partition/during/00"
	if _, err := next.cli.Put(ctx, key, "during"); err != nil {
		return fmt.Errorf("put through the new leader %s: %w", next.name, err)
	}
	want[key] = "during"
	s.d.AckedDuring++

	// Let the five-second window close, then give the old leader time to hear
	// the new one and step down.
	time.Sleep(6 * time.Second)
	s.d.HealedAtMs = time.Since(s.start).Milliseconds()
	stepDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(stepDeadline) {
		st := leader.status()
		if st != nil {
			s.d.OldLeaderReports = st.Leader
			if _, leads := leader.selfLeads(); !leads && st.Leader == uint64(next.e.Server.MemberID()) {
				s.d.OldLeaderSteppedDown = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond) // virtual
	}

	got, err := snapshot(ctx, next.cli)
	if err != nil {
		return fmt.Errorf("read back through %s: %w", next.name, err)
	}
	var lost []string
	for key, value := range want {
		if got[key] != value {
			lost = append(lost, key)
		}
	}
	sort.Strings(lost)
	s.d.Lost = lost
	s.d.Kept = len(want) - len(lost)

	s.checks = s.verdicts()
	// The drive is the window this bench owns. etcd's Close stops its server
	// contexts by iterating a map, and the last stop can release two HTTP
	// server chains in either order; that teardown tail is the system's, not
	// the partition's, so the compared trace ends here. The record, checks and
	// Stop still run in full.
	rtseam.SeamTraceDisable()
	return nil
}

func (s *partitionSystem) verdicts() []runner.Verdict {
	reached, fired := 0, uint64(0)
	for _, c := range s.env.Schedule.Coverage() {
		f := c.Fault
		if f.Site != faults.SiteWrite || f.Kind != faults.Drop || f.Node != "m0" || (f.Peer != "m1" && f.Peer != "m2") {
			continue
		}
		if c.Reached {
			reached++
		}
		fired += c.Fired
	}
	return []runner.Verdict{
		partitionReached(reached, fired),
		partitionLeaderChanged(s.d),
		partitionKeysKept(s.d),
		partitionOldLeaderSteppedDown(s.d),
	}
}

func partitionReached(reached int, fired uint64) runner.Verdict {
	return runner.Verdict{
		Name:   "fault_partition_reached",
		State:  verdictState(reached == 2),
		Detail: fmt.Sprintf("%d of 2 directed links reached, %d message(s) dropped", reached, fired),
	}
}

func partitionLeaderChanged(d partitionDetails) runner.Verdict {
	return runner.Verdict{
		Name:  "leader_changed",
		State: verdictState(d.LeaderAfter != "" && d.LeaderAfter != d.LeaderBefore),
		Detail: fmt.Sprintf("%s -> %s at %dms (term %d -> %d)",
			orNone(d.LeaderBefore), orNone(d.LeaderAfter), d.NewLeaderAtMs, d.TermBefore, d.TermAfter),
	}
}

func partitionKeysKept(d partitionDetails) runner.Verdict {
	total := d.AckedBefore + d.AckedDuring
	return runner.Verdict{
		Name:  "acked_keys_kept",
		State: verdictState(len(d.Lost) == 0),
		Detail: func() string {
			if len(d.Lost) == 0 {
				return fmt.Sprintf("%d of %d acknowledged key(s) survived", d.Kept, total)
			}
			return fmt.Sprintf("%d key(s) lost: %s", len(d.Lost), strings.Join(d.Lost, ", "))
		}(),
	}
}

func partitionOldLeaderSteppedDown(d partitionDetails) runner.Verdict {
	return runner.Verdict{
		Name:   "old_leader_stepped_down",
		State:  verdictState(d.OldLeaderSteppedDown),
		Detail: fmt.Sprintf("m0 reports leader %d after the heal", d.OldLeaderReports),
	}
}

func (s *partitionSystem) stop() {
	for _, m := range s.members {
		m.stop()
	}
}

func (s *partitionSystem) describe() string {
	if s.d.LeaderAfter == "" {
		return fmt.Sprintf("%d members, m0 leader, partition armed at %dms", len(s.members), s.d.ArmedAtMs)
	}
	return fmt.Sprintf("%d members, %s -> %s, %d/%d acked kept",
		len(s.members), s.d.LeaderBefore, s.d.LeaderAfter, s.d.Kept, s.d.AckedBefore+s.d.AckedDuring)
}

func verdictState(ok bool) runner.State {
	if ok {
		return runner.Pass
	}
	return runner.Fail
}

// TestPartitionChecksHaveFailingControls is the gate that each of this bench's
// four checks is a measurement: its broken control must fail and name its
// evidence.
func TestPartitionChecksHaveFailingControls(t *testing.T) {
	healthy := partitionDetails{
		LeaderBefore: "m0", LeaderAfter: "m1", TermBefore: 3, TermAfter: 4,
		AckedBefore: 5, AckedDuring: 1, Kept: 6, OldLeaderSteppedDown: true,
	}
	brokenLeader := healthy
	brokenLeader.LeaderAfter = "m0"
	brokenKeys := healthy
	brokenKeys.Kept = 5
	brokenKeys.Lost = []string{"proof/partition/during/00"}
	brokenStep := healthy
	brokenStep.OldLeaderSteppedDown = false

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{"fault_partition_reached", "1 of 2", partitionReached(2, 81), partitionReached(1, 81)},
		{"leader_changed", "m0 -> m0", partitionLeaderChanged(healthy), partitionLeaderChanged(brokenLeader)},
		{"acked_keys_kept", "key(s) lost", partitionKeysKept(healthy), partitionKeysKept(brokenKeys)},
		{"old_leader_stepped_down", "m0 reports leader", partitionOldLeaderSteppedDown(healthy), partitionOldLeaderSteppedDown(brokenStep)},
	}
	for _, c := range cases {
		if c.healthy.Name != c.name || c.healthy.State != runner.Pass {
			t.Errorf("%s: healthy control = %+v, want a PASS under that name", c.name, c.healthy)
		}
		if c.broken.Name != c.name {
			t.Errorf("%s: broken control names itself %q", c.name, c.broken.Name)
		}
		if c.broken.State != runner.Fail {
			t.Errorf("%s: broken control = %s, want FAIL", c.name, c.broken.State)
		}
		if !strings.Contains(c.broken.Detail, c.token) {
			t.Errorf("%s: broken detail does not name its evidence: want %q in %q", c.name, c.token, c.broken.Detail)
		}
	}
}

func orNone(name string) string {
	if name == "" {
		return "<none>"
	}
	return name
}

// moveLeaderTo makes target the raft leader. MoveLeader is a normal proposal,
// so the cluster has to be healthy first; the target then asserts leadership
// itself, which is what the partition's node target names.
func moveLeaderTo(t *testing.T, members []*clusterMember, target *clusterMember) error {
	t.Helper()
	leader := waitLeader(t, members, 20*time.Second)
	if leader == nil {
		return errors.New("no leader before moving leadership")
	}
	if leader.name == target.name {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := leader.cli.MoveLeader(ctx, uint64(target.e.Server.MemberID())); err != nil {
		return fmt.Errorf("move leadership from %s to %s: %w", leader.name, target.name, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if st := target.status(); st != nil {
			if _, leads := target.selfLeads(); leads {
				return nil
			}
		}
		time.Sleep(20 * time.Millisecond) // virtual
	}
	return fmt.Errorf("%s did not become leader after MoveLeader", target.name)
}
