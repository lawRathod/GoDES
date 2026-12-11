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

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

// The scheduled node proofs put a real three-member etcd behind one node fault:
//
//   - crash.host of the leader at 100ms after the drive marks its window, for
//     five virtual seconds. The followers elect a new leader, acknowledged keys
//     stay on the surviving quorum, and the old leader restarts over its
//     durable image and catches up.
//   - pause of the leader for five seconds, longer than the 1s election
//     timeout. The followers elect a new leader while the old one cannot run,
//     and when it resumes it must step down.
//
// Every acknowledged key is written before the window and through the new
// leader during it, then read back from every member that should hold it. A
// lost key or two self-leading members in one term is a finding, recorded in
// the row's details.

type scheduledDetails struct {
	Scenario string `json:"scenario"`
	Seed     int64  `json:"seed"`
	Kind     string `json:"kind"`
	Node     string `json:"node"`

	LeaderBefore string `json:"leader_before"`
	TermBefore   uint64 `json:"term_before"`
	LeaderAfter  string `json:"leader_after,omitempty"`
	TermAfter    uint64 `json:"term_after,omitempty"`

	FiredAtMs  int64 `json:"fired_at_ms,omitempty"`
	HealedAtMs int64 `json:"healed_at_ms,omitempty"`

	OldLeaderRejoined    bool   `json:"old_leader_rejoined,omitempty"`
	OldLeaderSteppedDown bool   `json:"old_leader_stepped_down,omitempty"`
	OldLeaderReports     uint64 `json:"old_leader_reports,omitempty"`
	OldLeaderTerm        uint64 `json:"old_leader_term,omitempty"`
	LeaderAfterID        uint64 `json:"leader_after_id,omitempty"`
	OldLeaderID          uint64 `json:"old_leader_id,omitempty"`

	AckedBefore int      `json:"acked_before"`
	AckedDuring int      `json:"acked_during"`
	Kept        int      `json:"kept"`
	Lost        []string `json:"lost,omitempty"`

	// Twins names members that reported themselves leader in the same term
	// while the scheduled node was down or paused. An empty list is the
	// no-split-brain evidence.
	Twins []string `json:"twins,omitempty"`
	// Members is every member's raft view at the end of Drive, read from its
	// own server, so a disagreement names itself in the row.
	Members []memberView `json:"members,omitempty"`

	VFSDigest string `json:"vfs_digest,omitempty"`
}

type scheduledSystem struct {
	env     runner.Env
	kind    faults.Kind
	members []*clusterMember
	start   time.Time
	checks  []runner.Verdict
	d       scheduledDetails
}

// TestScheduledLeaderCrashHost crashes the leader's host at 100ms after the
// window is marked, for five virtual seconds, and requires every acknowledged
// key to survive the election and the restart.
func TestScheduledLeaderCrashHost(t *testing.T) {
	runner.Run(t, runner.Bench[*scheduledSystem]{
		Name:                "etcd-node-crash-host",
		Seeds:               []int64{1},
		Budget:              20 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		NodeNames:           []string{"m0", "m1", "m2"},
		NodeFaults: []faults.Fault{{
			Site: faults.SiteNode, Kind: faults.CrashHost, Node: "m0",
			Rate: 1000, Anchor: "arm", Start: 100 * time.Millisecond, End: 5 * time.Second,
		}},
		SamplesNote: "n/a: a scheduled node proof reports leader terms and acknowledged/kept counts in details, not a series",
		Build: func(rt *testing.T, e runner.Env) (*scheduledSystem, error) {
			start := time.Now()
			members := buildCluster(rt, clusterCfg{
				N: 3, PortBase: 44000,
				Dirs: func(name string) (string, error) { return e.Mount(name) },
			})
			if err := moveLeaderTo(rt, members, members[0]); err != nil {
				return nil, err
			}
			return &scheduledSystem{env: e, kind: faults.CrashHost, members: members, start: start}, nil
		},
		Drive:   func(rt *testing.T, s *scheduledSystem) error { return s.drive(rt) },
		Checks:  func(s *scheduledSystem) []runner.Verdict { return s.checks },
		Details: func(s *scheduledSystem) any { return s.d },
		NodeControl: func(s *scheduledSystem) map[string]runner.NodeControl {
			m := s.members[0]
			return map[string]runner.NodeControl{"m0": {
				Stop: func() {
					m.crashServer()
					if m.cli != nil {
						_ = m.cli.Close()
						m.cli = nil
					}
				},
				Start: m.start,
			}}
		},
		Stop:     func(rt *testing.T, s *scheduledSystem) { s.stop() },
		Describe: func(s *scheduledSystem) string { return s.describe() },
		Envelope: func(s *scheduledSystem) string { return "3 members, leader m0 crash.host for 5s, every acked key kept" },
	})
}

// TestScheduledLeaderPause pauses the leader for five virtual seconds, longer
// than the 1s election timeout. The followers must elect a new leader while the
// old one cannot run, every acknowledged key must survive, and the old leader
// must step down when its window ends.
func TestScheduledLeaderPause(t *testing.T) {
	runner.Run(t, runner.Bench[*scheduledSystem]{
		Name:                "etcd-node-pause",
		Seeds:               []int64{1},
		Budget:              20 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		NodeNames:           []string{"m0", "m1", "m2"},
		NodeFaults: []faults.Fault{{
			Site: faults.SiteNode, Kind: faults.Pause, Node: "m0",
			Rate: 1000, Anchor: "arm", Start: 100 * time.Millisecond, End: 5 * time.Second,
		}},
		SamplesNote: "n/a: a scheduled node proof reports leader terms and acknowledged/kept counts in details, not a series",
		Build: func(rt *testing.T, e runner.Env) (*scheduledSystem, error) {
			start := time.Now()
			members := buildCluster(rt, clusterCfg{
				N: 3, PortBase: 45000,
				Dirs: func(name string) (string, error) { return e.Mount(name) },
			})
			if err := moveLeaderTo(rt, members, members[0]); err != nil {
				return nil, err
			}
			return &scheduledSystem{env: e, kind: faults.Pause, members: members, start: start}, nil
		},
		Drive:    func(rt *testing.T, s *scheduledSystem) error { return s.drive(rt) },
		Checks:   func(s *scheduledSystem) []runner.Verdict { return s.checks },
		Details:  func(s *scheduledSystem) any { return s.d },
		Stop:     func(rt *testing.T, s *scheduledSystem) { s.stop() },
		Describe: func(s *scheduledSystem) string { return s.describe() },
		Envelope: func(s *scheduledSystem) string { return "3 members, leader m0 paused for 5s, every acked key kept" },
	})
}

func (s *scheduledSystem) drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	s.d.Scenario, s.d.Seed, s.d.Kind, s.d.Node = "scheduled", s.env.Seed, string(s.kind), "m0"
	if s.env.Schedule == nil {
		// Control arm: the same cluster and writes, no node fault. The node
		// checks are NA; the run exists to give the fingerprint a control.
		leader := waitLeader(t, s.members, 30*time.Second)
		if leader == nil {
			return errors.New("control: no leader")
		}
		key := "proof/scheduled/control"
		if _, err := leader.cli.Put(ctx, key, "v"); err != nil {
			return err
		}
		s.checks = []runner.Verdict{{Name: "node_fault_armed", State: runner.Na,
			Detail: "the control arm arms no node fault, so there is no crash or pause to judge"}}
		return nil
	}
	leader := s.members[0]
	if st := leader.status(); st == nil || st.Leader != uint64(leader.e.Server.MemberID()) {
		return fmt.Errorf("m0 is not the leader at the start of Drive")
	}
	s.d.LeaderBefore, s.d.TermBefore = leader.name, termOf(leader)

	acked := map[string]string{}
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("proof/scheduled/before/%02d", i)
		if _, err := leader.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("baseline put %s: %w", key, err)
		}
		acked[key] = "v"
	}
	s.d.AckedBefore = len(acked)

	s.env.Schedule.Mark("arm", time.Since(s.start))
	if err := waitNodeWindow(s.env.Schedule, s.kind, "m0", func(c faults.Coverage) bool { return c.Fired > 0 }, 30*time.Second); err != nil {
		return fmt.Errorf("window never fired: %w", err)
	}
	s.d.FiredAtMs = time.Since(s.start).Milliseconds()

	live := waitLeaderAmong(t, s.members[1:], 20*time.Second)
	if live == nil {
		return errors.New("no new leader while m0 was down")
	}
	s.d.LeaderAfter, s.d.TermAfter = live.name, termOf(live)
	s.d.Twins = twinsDuring(s.members, s.kind, s.d.TermAfter)

	// A write through the new leader must survive on the quorum, and on the old
	// leader after it comes back.
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("proof/scheduled/during/%02d", i)
		if _, err := live.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("put through new leader %s: %w", live.name, err)
		}
		acked[key] = "v"
	}
	s.d.AckedDuring = 6
	s.d.LeaderAfter, s.d.TermAfter = live.name, termOf(live)

	if err := waitNodeWindow(s.env.Schedule, s.kind, "m0", func(c faults.Coverage) bool { return c.Healed }, 30*time.Second); err != nil {
		return fmt.Errorf("window never healed: %w", err)
	}
	s.d.HealedAtMs = time.Since(s.start).Milliseconds()

	switch s.kind {
	case faults.CrashHost:
		if err := waitCatchUp(live, leader, 60*time.Second); err != nil {
			return fmt.Errorf("old leader rejoin: %w", err)
		}
		s.d.OldLeaderRejoined = true
	case faults.Pause:
		deadline := time.Now().Add(30 * time.Second)
		selfID := uint64(leader.e.Server.MemberID())
		liveID := uint64(live.e.Server.MemberID())
		s.d.OldLeaderID, s.d.LeaderAfterID = selfID, liveID
		for time.Now().Before(deadline) {
			if term, lid, ok := raftLeads(leader); ok {
				s.d.OldLeaderReports, s.d.OldLeaderTerm = lid, term
				if lid != 0 && lid != selfID && lid == liveID {
					s.d.OldLeaderSteppedDown = true
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// Every acknowledged key must be readable from the new leader and the old
	// one. The old one may need to catch up after a pause too.
	if err := waitCatchUp(live, leader, 60*time.Second); err != nil {
		return fmt.Errorf("old leader catch-up: %w", err)
	}
	for _, m := range []*clusterMember{live, leader} {
		if err := verifyScheduled(m, acked); err != nil {
			return fmt.Errorf("%s: %w", m.name, err)
		}
	}
	got, err := readKeys(ctx, live.cli, sortedKeys(acked))
	if err != nil {
		return fmt.Errorf("read back through %s: %w", live.name, err)
	}
	var lost []string
	for k := range acked {
		if got[k] != acked[k] {
			lost = append(lost, k)
		}
	}
	sort.Strings(lost)
	s.d.Lost = lost
	s.d.Kept = len(acked) - len(lost)
	if digest, derr := s.env.VFSDigest(); derr == nil {
		s.d.VFSDigest = digest
	}
	s.d.Members = memberViews(s.members)
	total := s.d.AckedBefore + s.d.AckedDuring
	s.checks = []runner.Verdict{
		scheduledWindowVerdict(s.env.Schedule, s.kind, s.d.FiredAtMs),
		scheduledLeaderChanged(s.d),
		scheduledNoTwoLeaders(s.d),
		scheduledKeysKept(s.d, total),
	}
	switch s.kind {
	case faults.CrashHost:
		s.checks = append(s.checks, scheduledOldLeaderRejoined(s.d))
	case faults.Pause:
		s.checks = append(s.checks, scheduledOldLeaderSteppedDown(s.d))
	}
	rtseam.SeamTraceDisable()
	return nil
}

// waitNodeWindow waits until the named node fault's coverage satisfies phase.
func waitNodeWindow(s *faults.Schedule, kind faults.Kind, node string, phase func(faults.Coverage) bool, within time.Duration) error {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		for _, c := range s.Coverage() {
			if c.Fault.Site == faults.SiteNode && c.Fault.Kind == kind && c.Fault.Node == node && phase(c) {
				return nil
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("no %s window on %s within %s", kind, node, within)
}

func reachedFired(s *faults.Schedule, kind faults.Kind, node string) bool {
	for _, c := range s.Coverage() {
		if c.Fault.Site == faults.SiteNode && c.Fault.Kind == kind && c.Fault.Node == node {
			return c.Reached && c.Fired > 0
		}
	}
	return false
}

// The scheduled cells' verdicts are separate functions so each has a failing
// control in scheduled_node_checks_test.go. A check that cannot name its own
// broken input is an assertion, not a measurement.

func scheduledWindowVerdict(s *faults.Schedule, kind faults.Kind, firedAt int64) runner.Verdict {
	reached := reachedFired(s, kind, "m0")
	detail := fmt.Sprintf("%s on m0 did not reach or fire (at %dms)", kind, firedAt)
	if reached {
		detail = fmt.Sprintf("%s on m0 reached and fired at %dms", kind, firedAt)
	}
	return check("node_window_reached", reached, detail)
}

func scheduledLeaderChanged(d scheduledDetails) runner.Verdict {
	return check("leader_changed", d.LeaderAfter != "" && d.LeaderAfter != d.LeaderBefore,
		fmt.Sprintf("%s term %d -> %s term %d", d.LeaderBefore, d.TermBefore, orNone(d.LeaderAfter), d.TermAfter))
}

func scheduledNoTwoLeaders(d scheduledDetails) runner.Verdict {
	return check("no_two_leaders_same_term", len(d.Twins) == 0,
		fmt.Sprintf("twins=%v", d.Twins))
}

func scheduledKeysKept(d scheduledDetails, total int) runner.Verdict {
	detail := fmt.Sprintf("%d of %d acknowledged key(s) survived", d.Kept, total)
	if len(d.Lost) > 0 {
		detail = fmt.Sprintf("%d key(s) lost: %s", len(d.Lost), strings.Join(d.Lost, ", "))
	}
	return check("acked_keys_kept", len(d.Lost) == 0, detail)
}

func scheduledOldLeaderRejoined(d scheduledDetails) runner.Verdict {
	detail := "m0 did not restart over its durable image or catch up"
	if d.OldLeaderRejoined {
		detail = "m0 restarted over its durable image and caught up"
	}
	return check("old_leader_rejoined", d.OldLeaderRejoined, detail)
}

func scheduledOldLeaderSteppedDown(d scheduledDetails) runner.Verdict {
	detail := fmt.Sprintf("m0 resumed and still reports leader %d", d.OldLeaderReports)
	if d.OldLeaderSteppedDown {
		detail = "m0 resumed and reports the new leader"
	}
	return check("old_leader_stepped_down", d.OldLeaderSteppedDown, detail)
}

// waitLeaderAmong polls only the named members, so a paused leader's HTTP
// client is never asked for a status it cannot answer. A member counts as
// leader only when its own raft state says it leads AND a quorum of the
// sampled members report that same id; a candidate that has not won yet
// reports itself but has no second vote, and is not a leader.
func waitLeaderAmong(t *testing.T, members []*clusterMember, within time.Duration) *clusterMember {
	t.Helper()
	quorum := len(members)/2 + 1
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		reports := map[uint64]int{}
		for _, m := range members {
			if _, lid, ok := raftLeads(m); ok && lid != 0 {
				reports[lid]++
			}
		}
		for _, m := range members {
			_, lid, ok := raftLeads(m)
			if ok && lid != 0 && lid == uint64(m.e.Server.MemberID()) && reports[lid] >= quorum {
				return m
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

// twinsDuring samples the self-reported leaders while the old leader is down or
// paused and reports any term two members both claim.
func twinsDuring(members []*clusterMember, kind faults.Kind, duringTerm uint64) []string {
	var out []string
	seen := map[uint64][]string{}
	for _, m := range members {
		if kind == faults.Pause && m.name == "m0" {
			continue // a paused leader cannot answer, and must not be sampled
		}
		term, leader, ok := raftLeads(m)
		if !ok || leader == 0 || leader != uint64(m.e.Server.MemberID()) {
			continue
		}
		seen[term] = append(seen[term], m.name)
	}
	for term, names := range seen {
		if len(names) > 1 && (duringTerm == 0 || term == duringTerm) {
			sort.Strings(names)
			out = append(out, fmt.Sprintf("term %d: %s", term, strings.Join(names, ", ")))
		}
	}
	sort.Strings(out)
	return out
}

// raftLeads reads a member's raft view from its in-memory server, not through
// its client. A paused or reconnecting client cannot answer, but the raft
// state a resumed node holds is the fact the step-down check is about.
func raftLeads(m *clusterMember) (term, leader uint64, ok bool) {
	if m == nil || m.e == nil {
		return 0, 0, false
	}
	return m.e.Server.Term(), uint64(m.e.Server.Leader()), true
}

type memberView struct {
	Name    string `json:"name"`
	ID      uint64 `json:"id,omitempty"`
	Term    uint64 `json:"term,omitempty"`
	Leader  uint64 `json:"leader,omitempty"`
	Applied uint64 `json:"applied,omitempty"`
	Present bool   `json:"present"`
}

func memberViews(members []*clusterMember) []memberView {
	out := make([]memberView, 0, len(members))
	for _, m := range members {
		v := memberView{Name: m.name}
		if m.e != nil {
			v.Present = true
			v.ID = uint64(m.e.Server.MemberID())
			v.Term = m.e.Server.Term()
			v.Leader = uint64(m.e.Server.Leader())
			v.Applied = m.e.Server.AppliedIndex()
		}
		out = append(out, v)
	}
	return out
}

func verifyScheduled(m *clusterMember, keys map[string]string) error {
	got, err := readKeys(context.Background(), m.cli, sortedKeys(keys))
	if err != nil {
		return err
	}
	var lost []string
	for k := range keys {
		if got[k] != keys[k] {
			lost = append(lost, k)
		}
	}
	if len(lost) > 0 {
		sort.Strings(lost)
		return fmt.Errorf("%d acknowledged key(s) missing: %s", len(lost), strings.Join(lost, ", "))
	}
	return nil
}

func (s *scheduledSystem) stop() {
	for _, m := range s.members {
		m.stop()
	}
}

func (s *scheduledSystem) describe() string {
	kind := strings.TrimPrefix(string(s.kind), "crash.")
	if s.d.LeaderAfter == "" {
		return fmt.Sprintf("%s seed=%d members=%d leader=%s", kind, s.env.Seed, len(s.members), s.d.LeaderBefore)
	}
	return fmt.Sprintf("%s seed=%d %s -> %s kept=%d/%d", kind, s.env.Seed,
		s.d.LeaderBefore, s.d.LeaderAfter, s.d.Kept, s.d.AckedBefore+s.d.AckedDuring)
}

// Keep clientv3 imported for the status types used through clusterMember.
var _ = clientv3.StatusResponse{}
