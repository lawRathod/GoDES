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

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// The dropped-fsync window proof puts acknowledged writes inside a vfs.disk drop on fsync,
// then cuts the target's host. It is the at-risk shape the single-fsync crash proofs do not
// reach: a write is acknowledged while the only durability barrier it depends on returned
// success without committing.
//
// The window is anchored at "arm" on the leader's (or follower's) mount. Baseline writes
// finish before the mark; eight writers then put three keys each, immediately and with no
// sleep (a continuously runnable writer would keep the bubble's virtual clock from advancing
// to a timer), and the crash follows the last ack. The writers run at one virtual instant
// inside the 200ms window, so every acknowledged writer key had at least one dropped fsync on
// the target's mount before the ack.
//
// Expected results, stated as checks:
//
//   - a single member is its own quorum. Its acknowledged writes are durable only on the
//     mount whose fsync lied, so the in-window keys are expected to be lost: the record's
//     acked_keys_survived check FAILS, with the keys named.
//   - a three-member cluster has the other two members' durable copies. Raft's vote rule
//     keeps an entry that reached one surviving follower, so a leader crash and a follower
//     crash both keep every acknowledged key; a restarted leader catches up.
//   - restarting the crashed *follower* is the one case that does not recover: its WAL lost
//     entries the leader counted, so the leader's next heartbeat carries a commit index past
//     the follower's truncated log and raft panics ("tocommit(N) is out of range
//     [lastIndex(M)]"). The committed cell leaves the follower down; -pin restart_crashed=1
//     reproduces the panic, which is a finding with a log rather than a record because the
//     process dies.
//
// Losing an acknowledged write whose own fsync was dropped is the disk lying about a
// completed sync, not etcd forgetting a durability barrier it could have kept: fsync(2)
// promises the bytes are durable, and the vfs drop breaks that promise. The check still
// fails so the loss is never silent, and the details name the class of each lost key.

type fsyncWindowDetails struct {
	Scenario string `json:"scenario"`
	Seed     int64  `json:"seed"`
	Target   string `json:"target"`
	WindowMs int64  `json:"window_ms"`
	CrashMs  int64  `json:"crash_ms"`

	LeaderBefore   string `json:"leader_before"`
	LeaderAfter    string `json:"leader_after,omitempty"`
	MemberIDBefore uint64 `json:"member_id_before"`

	DroppedSyncs  uint64 `json:"dropped_syncs"`
	AckedBefore   int    `json:"acked_before"`
	AckedInWindow int    `json:"acked_in_window"`

	Kept         int      `json:"kept"`
	Lost         []string `json:"lost,omitempty"`
	LostBefore   []string `json:"lost_before,omitempty"`
	LostInWindow []string `json:"lost_in_window,omitempty"`

	RestartedCaughtUp bool   `json:"restarted_caught_up,omitempty"`
	RestartedServes   bool   `json:"restarted_serves,omitempty"`
	ReadError         string `json:"read_error,omitempty"`

	VFSDigest string `json:"vfs_digest,omitempty"`
}

type fsyncWindowSystem struct {
	env     runner.Env
	members []*clusterMember
	target  *clusterMember
	start   time.Time
	w       fsyncWindowWorld
	checks  []runner.Verdict
	d       fsyncWindowDetails
}

type fsyncWindowWorld struct {
	// CrashMs is when the crash lands after the arm mark. It must be inside the fault's
	// fixed 200ms window; the committed cells use 120ms.
	CrashMs int64
	// RestartCrashed brings a crashed cluster member back after the surviving quorum has
	// been read. The follower cell leaves it down: a follower whose WAL lost acknowledged
	// entries panics raft when the leader's next heartbeat carries a commit index past its
	// truncated log (see the header), so the default cell records the acknowledged-key
	// contract and the restart is a separate, documented probe.
	RestartCrashed int
}

const fsyncWindowMs = 200

func fsyncWindowConfig(restartDefault int) (fsyncWindowWorld, error) {
	w := fsyncWindowWorld{CrashMs: 120, RestartCrashed: restartDefault}
	if _, err := runner.ApplyPins(&w); err != nil {
		return w, err
	}
	return w, nil
}

func TestCrashFsyncWindowSingle(t *testing.T) {
	runFsyncWindow(t, 1, "m0", 48000, "single", 1)
}

func TestCrashFsyncWindowLeader(t *testing.T) {
	runFsyncWindow(t, 3, "m0", 49000, "leader", 1)
}

func TestCrashFsyncWindowFollower(t *testing.T) {
	runFsyncWindow(t, 3, "m1", 50000, "follower", 0)
}

func runFsyncWindow(t *testing.T, n int, targetName string, portBase int, scenario string, restartDefault int) {
	t.Helper()
	runner.Run(t, runner.Bench[*fsyncWindowSystem]{
		Name:                "etcd-fsync-window-" + scenario,
		Seeds:               []int64{1},
		Budget:              10 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		SamplesNote:         "n/a: a dropped-fsync crash proof reports acknowledged/kept counts and lost keys in details",
		NodeNames:           memberNames(n),
		// Every fsync on the target's mount is dropped for the 200ms window. The window
		// starts at the driver's "arm" mark.
		NodeFaults: []faults.Fault{{
			Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Node: targetName,
			Rate: 1000, Anchor: "arm", Start: 0, End: fsyncWindowMs * time.Millisecond,
		}},
		World: func(seed int64) any {
			w, _ := fsyncWindowConfig(restartDefault)
			return w
		},
		Build: func(rt *testing.T, e runner.Env) (*fsyncWindowSystem, error) {
			w, err := fsyncWindowConfig(restartDefault)
			if err != nil {
				return nil, err
			}
			// Capture the arm clock before etcd starts, as the partition proof does: the
			// runner's clock and the disk's zero do not advance between the bubble's start
			// and Build, so this is the same origin the schedule resolves against.
			start := time.Now()
			members := buildCluster(rt, clusterCfg{
				N: n, PortBase: portBase,
				Dirs: func(name string) (string, error) { return e.Mount(name) },
			})
			if n > 1 {
				// The leader is m0, so "leader" and "follower" name a known member before
				// the fault is armed.
				if err := moveLeaderTo(rt, members, members[0]); err != nil {
					return nil, err
				}
			}
			var target *clusterMember
			for _, m := range members {
				if m.name == targetName {
					target = m
				}
			}
			if target == nil {
				return nil, fmt.Errorf("no member %q", targetName)
			}
			return &fsyncWindowSystem{env: e, members: members, target: target, start: start, w: w}, nil
		},
		Drive:   func(rt *testing.T, s *fsyncWindowSystem) error { return s.drive(rt) },
		Checks:  func(s *fsyncWindowSystem) []runner.Verdict { return s.checks },
		Details: func(s *fsyncWindowSystem) any { return s.d },
		Stop:    func(rt *testing.T, s *fsyncWindowSystem) { s.stop() },
		Describe: func(s *fsyncWindowSystem) string {
			return fmt.Sprintf("%d members seed=%d target=%s lost=%d", len(s.members), s.env.Seed, s.d.Target, len(s.d.Lost))
		},
		Envelope: func(s *fsyncWindowSystem) string {
			return fmt.Sprintf("%d members, drop every fsync on %s for %dms, crash.host at %dms",
				len(s.members), s.d.Target, fsyncWindowMs, s.d.CrashMs)
		},
	})
}

func (s *fsyncWindowSystem) drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	s.d.Scenario, s.d.Seed, s.d.Target = "fsync-window", s.env.Seed, s.target.name
	s.d.WindowMs, s.d.CrashMs = fsyncWindowMs, s.w.CrashMs

	leader := waitLeader(t, s.members, 30*time.Second)
	if leader == nil {
		return errors.New("the cluster never agreed on a leader")
	}
	s.d.LeaderBefore = leader.name
	s.d.MemberIDBefore = uint64(s.target.e.Server.MemberID())

	// Durable before the window: these have no dropped fsync in their history.
	before := map[string]string{}
	for i := 0; i < 4; i++ {
		key := fmt.Sprintf("proof/fsync-window/before/%02d", i)
		if _, err := leader.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("baseline put %s: %w", key, err)
		}
		before[key] = "v"
	}
	s.d.AckedBefore = len(before)

	s.env.Schedule.Mark("arm", time.Since(s.start))
	armAt := time.Now()

	// The writers are bounded: eight goroutines, three Puts each. No sleep runs while they
	// write, because a continuously runnable writer would keep the bubble's virtual clock
	// from advancing to a timer. The arm mark opens the 200ms window and the crash follows
	// the last ack, so every counted ack is one whose fsync returned during the window.
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	const writers, perWriter = 8, 3
	type writerAcks struct{ keys []string }
	results := make(chan writerAcks, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var keys []string
			defer func() { results <- writerAcks{keys: keys} }()
			for seq := 0; seq < perWriter; seq++ {
				key := fmt.Sprintf("proof/fsync-window/during/%02d/%04d", i, seq)
				if _, err := leader.cli.Put(wctx, key, "v"); err != nil {
					return
				}
				if time.Since(armAt) < fsyncWindowMs*time.Millisecond {
					keys = append(keys, key)
				}
			}
		}(i)
	}
	wg.Wait()
	close(results)
	during := map[string]string{}
	for r := range results {
		for _, k := range r.keys {
			during[k] = "v"
		}
	}
	s.d.AckedInWindow = len(during)
	t.Logf("PROBE arm=%v acked_before=%d acked_in_window=%d since_arm=%v",
		armAt, len(before), len(during), time.Since(armAt))

	if err := s.env.CrashHost(s.target.name, func() {
		s.target.crashServer()
		if s.target.cli != nil {
			_ = s.target.cli.Close()
			s.target.cli = nil
		}
	}); err != nil {
		return err
	}
	s.d.DroppedSyncs = diskFired(s.env.Schedule, s.target.name)
	if err := s.env.Restart(s.target.name); err != nil {
		return err
	}

	var reader *clusterMember
	if len(s.members) == 1 {
		if err := s.target.start(); err != nil {
			s.d.ReadError = "the single member did not restart: " + err.Error()
		} else {
			reader = s.target
		}
	} else {
		reader = waitLeaderExcluding(t, s.members, s.d.MemberIDBefore, 45*time.Second)
		if reader == nil {
			reader = waitLeader(t, s.members, 30*time.Second)
		}
	}
	if reader != nil {
		s.d.LeaderAfter = reader.name
		acked := map[string]string{}
		for k, v := range before {
			acked[k] = v
		}
		for k, v := range during {
			acked[k] = v
		}
		got, err := readKeys(ctx, reader.cli, sortedKeys(acked))
		if err != nil {
			s.d.ReadError = err.Error()
		} else {
			for k, want := range acked {
				if got[k] == want {
					s.d.Kept++
					continue
				}
				s.d.Lost = append(s.d.Lost, k)
				if before[k] != "" {
					s.d.LostBefore = append(s.d.LostBefore, k)
				} else {
					s.d.LostInWindow = append(s.d.LostInWindow, k)
				}
			}
		}
	}
	if s.d.ReadError != "" {
		s.d.Lost = s.d.Lost[:0]
		for k := range before {
			s.d.Lost = append(s.d.Lost, k)
			s.d.LostBefore = append(s.d.LostBefore, k)
		}
		for k := range during {
			s.d.Lost = append(s.d.Lost, k)
			s.d.LostInWindow = append(s.d.LostInWindow, k)
		}
		s.d.Kept = 0
	}
	sort.Strings(s.d.Lost)
	sort.Strings(s.d.LostBefore)
	sort.Strings(s.d.LostInWindow)

	if len(s.members) > 1 && reader != nil && s.w.RestartCrashed != 0 {
		if err := s.target.start(); err != nil {
			s.d.ReadError = strings.TrimSpace(s.d.ReadError + "; restarted member: " + err.Error())
		} else {
			if err := waitCatchUp(reader, s.target, 60*time.Second); err == nil {
				s.d.RestartedCaughtUp = true
			}
			const fresh = "proof/fsync-window/after"
			if _, err := s.target.cli.Put(ctx, fresh, "v"); err == nil {
				if back, ok, err := getKey(ctx, s.target.cli, fresh); err == nil && ok && back == "v" {
					s.d.RestartedServes = true
				}
			}
		}
	}
	if digest, err := s.env.VFSDigest(); err == nil {
		s.d.VFSDigest = digest
	}
	s.checks = fsyncWindowVerdicts(s.d)
	return nil
}

func diskFired(s *faults.Schedule, node string) uint64 {
	var fired uint64
	for _, c := range s.Coverage() {
		if c.Fault.Site == faults.SiteDisk && c.Fault.Kind == faults.Drop && c.Fault.Node == node {
			fired += c.Fired
		}
	}
	return fired
}

func fsyncWindowVerdicts(d fsyncWindowDetails) []runner.Verdict {
	return []runner.Verdict{
		fsyncWindowDose(d),
		fsyncWindowAckInside(d),
		fsyncWindowAckedSurvived(d),
	}
}

func fsyncWindowDose(d fsyncWindowDetails) runner.Verdict {
	if d.DroppedSyncs == 0 {
		return runner.Verdict{Name: "fsync_drop_fired", State: runner.Fail,
			Detail: fmt.Sprintf("no fsync on %s was dropped: the window never reached the disk", d.Target)}
	}
	return runner.Verdict{Name: "fsync_drop_fired", State: runner.Pass,
		Detail: fmt.Sprintf("%d fsync(s) dropped on %s", d.DroppedSyncs, d.Target)}
}

func fsyncWindowAckInside(d fsyncWindowDetails) runner.Verdict {
	if d.AckedInWindow == 0 {
		return runner.Verdict{Name: "ack_inside_fsync_window", State: runner.Fail,
			Detail: "no write was acknowledged inside the dropped-fsync window: the scenario did not happen"}
	}
	return runner.Verdict{Name: "ack_inside_fsync_window", State: runner.Pass,
		Detail: fmt.Sprintf("%d write(s) acknowledged inside the dropped-fsync window", d.AckedInWindow)}
}

// fsyncWindowAckedSurvived is the requested end-to-end check: every key the client was told
// was committed must read back. LostBefore names a loss that no fault can explain; a loss in
// LostInWindow is the dropped fsync itself.
func fsyncWindowAckedSurvived(d fsyncWindowDetails) runner.Verdict {
	if len(d.Lost) > 0 {
		detail := fmt.Sprintf("%d of %d acknowledged key(s) lost: %s",
			len(d.Lost), d.AckedBefore+d.AckedInWindow, strings.Join(d.Lost, ", "))
		if len(d.LostBefore) > 0 {
			detail += "; durable-before-the-window: " + strings.Join(d.LostBefore, ", ")
		}
		return runner.Verdict{Name: "acked_keys_survived", State: runner.Fail, Detail: detail}
	}
	return runner.Verdict{Name: "acked_keys_survived", State: runner.Pass,
		Detail: fmt.Sprintf("%d of %d acknowledged key(s) survived",
			d.Kept, d.AckedBefore+d.AckedInWindow)}
}

func (s *fsyncWindowSystem) stop() {
	for _, m := range s.members {
		m.stop()
	}
}

// TestFsyncWindowChecksHaveFailingControls is the gate that each check is a measurement.
func TestFsyncWindowChecksHaveFailingControls(t *testing.T) {
	healthy := fsyncWindowDetails{
		Target: "m0", DroppedSyncs: 12, AckedBefore: 4, AckedInWindow: 9, Kept: 13,
	}
	noDrop := healthy
	noDrop.DroppedSyncs = 0
	noAck := healthy
	noAck.AckedInWindow = 0
	lost := healthy
	lost.Kept = 12
	lost.Lost = []string{"proof/fsync-window/before/00"}
	lost.LostBefore = []string{"proof/fsync-window/before/00"}

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{"fsync_drop_fired", "no fsync on m0 was dropped", fsyncWindowDose(healthy), fsyncWindowDose(noDrop)},
		{"ack_inside_fsync_window", "no write was acknowledged", fsyncWindowAckInside(healthy), fsyncWindowAckInside(noAck)},
		{"acked_keys_survived", "durable-before-the-window", fsyncWindowAckedSurvived(healthy), fsyncWindowAckedSurvived(lost)},
	}
	for _, c := range cases {
		if c.healthy.Name != c.name || c.healthy.State != runner.Pass {
			t.Errorf("%s: healthy control = %+v, want a PASS under that name", c.name, c.healthy)
		}
		if c.broken.Name != c.name || c.broken.State != runner.Fail {
			t.Errorf("%s: broken control = %+v, want a FAIL under that name", c.name, c.broken)
		}
		if !strings.Contains(c.broken.Detail, c.token) {
			t.Errorf("%s: broken detail does not name its evidence: want %q in %q", c.name, c.token, c.broken.Detail)
		}
	}
	// The in-window class is called out separately from a loss no fault explains.
	if !strings.Contains(fsyncWindowAckedSurvived(lost).Detail, "1 of 13 acknowledged key(s) lost") {
		t.Errorf("the lost-key detail does not state the loss count: %q", fsyncWindowAckedSurvived(lost).Detail)
	}
}
