//go:build dstseam

package etcd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// The bootstrap crash probe measures etcd's own directory-durability boundary. The crash
// proofs pre-sync the names etcd created while bootstrapping (see clusterCfg.PreSync and
// the `bootstrap_presync` pin): etcd fsyncs a WAL segment's bytes and a later segment's
// parent on a cut, but it never fsyncs the data dir that names member/, nor the WAL
// directory that names the initial WAL file, and bbolt never fsyncs snap/. With the
// pre-sync off, a crash.host therefore rolls the mount back to a durable image that may not
// name member/ at all.
//
// What the restarted member does is the measurement, not an assertion invented here:
//
//   - a single member has no peer to fetch the cluster from, so it refuses to start and
//     every acknowledged key is gone with the member directory;
//   - a three-member cluster can assign the old member ID from a peer's cluster view, so
//     the same member rejoins with a new empty WAL and catches up from the surviving
//     quorum; acknowledged keys survive because the quorum has them, not because the
//     crashed member's disk did.
//
// That makes these finding cells: their checks state the etcd contract (names durable,
// restart clean, same identity, acknowledged keys kept) and fail, loudly, when etcd relies
// on the filesystem to have persisted a directory it never fsynced. They are gated behind
// GODES_EXPERIMENT=crash-bootstrap because a finding cell is run deliberately, not as part
// of `make all`.

type bootstrapDetails struct {
	Scenario     string `json:"scenario"`
	Seed         int64  `json:"seed"`
	CrashAfterMs int64  `json:"crash_after_ms"`

	Crashed        string   `json:"crashed"`
	Missing        []string `json:"missing,omitempty"`
	WALFiles       []string `json:"wal_files,omitempty"`
	MemberIDBefore uint64   `json:"member_id_before"`
	MemberIDAfter  uint64   `json:"member_id_after,omitempty"`
	StartError     string   `json:"start_error,omitempty"`

	LeaderBefore      string `json:"leader_before,omitempty"`
	LeaderAfter       string `json:"leader_after,omitempty"`
	RestartedCaughtUp bool   `json:"restarted_caught_up"`
	RestartedServes   bool   `json:"restarted_serves"`

	Acked     int      `json:"acked"`
	Kept      int      `json:"kept"`
	Lost      []string `json:"lost,omitempty"`
	ReadError string   `json:"read_error,omitempty"`

	VFSDigest string `json:"vfs_digest,omitempty"`
}

type bootstrapSystem struct {
	env     runner.Env
	members []*clusterMember
	w       bootstrapWorld
	checks  []runner.Verdict
	d       bootstrapDetails
}

// bootstrapWorld is the probe's pinnable world. The default is the vulnerable shape: no
// pre-sync, crash as soon as the cluster is ready. -pin bootstrap_presync=0..4 selects a
// staged pre-sync (0 none, 1 data dir, 2 member, 3 member/wal, 4 full, the control arm for
// the vfs finding); -pin crash_after_ms=N moves the crash.
type bootstrapWorld struct {
	BootstrapPresync int
	CrashAfterMs     int64
}

// presyncFromPin maps the world's 0..4 onto the staged pre-sync: 0 leaves every bootstrap
// name to etcd, 4 is the full pre-sync (the crash proofs' default).
func presyncFromPin(v int) presyncLevel {
	switch v {
	case 0:
		return presyncNone
	case 1:
		return presyncDataDir
	case 2:
		return presyncMember
	case 3:
		return presyncWal
	default:
		return presyncSnap
	}
}

func bootstrapConfig(defaultPresync int) (bootstrapWorld, error) {
	w := bootstrapWorld{BootstrapPresync: defaultPresync}
	if _, err := runner.ApplyPins(&w); err != nil {
		return w, err
	}
	return w, nil
}

func TestCrashBootstrapSingle(t *testing.T) {
	if runner.Getenv("GODES_EXPERIMENT") != "crash-bootstrap" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=crash-bootstrap (a finding cell: its checks fail while etcd does not fsync the bootstrap names)")
	}
	runBootstrapProbe(t, 1, 46000)
}

func TestCrashBootstrapCluster(t *testing.T) {
	if runner.Getenv("GODES_EXPERIMENT") != "crash-bootstrap" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=crash-bootstrap (a finding cell: its checks fail while etcd does not fsync the bootstrap names)")
	}
	runBootstrapProbe(t, 3, 47000)
}

func runBootstrapProbe(t *testing.T, n, portBase int) {
	t.Helper()
	runner.Run(t, runner.Bench[*bootstrapSystem]{
		Name:                fmt.Sprintf("etcd-bootstrap-crash-%d", n),
		Seeds:               []int64{1},
		Budget:              10 * time.Minute,
		RequiresNet:         true,
		OneBubblePerProcess: true,
		Determinism:         true,
		SamplesNote:         "n/a: a bootstrap crash probe reports the durable names, the restart result and acknowledged/kept counts in details",
		NodeNames:           memberNames(n),
		World: func(seed int64) any {
			w, _ := bootstrapConfig(0)
			return w
		},
		Build: func(rt *testing.T, e runner.Env) (*bootstrapSystem, error) {
			w, err := bootstrapConfig(0)
			if err != nil {
				return nil, err
			}
			members := buildCluster(rt, clusterCfg{
				N: n, PortBase: portBase, PreSync: presyncFromPin(w.BootstrapPresync),
				Dirs: func(name string) (string, error) { return e.Mount(name) },
			})
			return &bootstrapSystem{env: e, members: members, w: w}, nil
		},
		Drive:   func(rt *testing.T, s *bootstrapSystem) error { return s.drive(rt) },
		Checks:  func(s *bootstrapSystem) []runner.Verdict { return s.checks },
		Details: func(s *bootstrapSystem) any { return s.d },
		Stop:    func(rt *testing.T, s *bootstrapSystem) { s.stop() },
		Describe: func(s *bootstrapSystem) string {
			return fmt.Sprintf("%d members seed=%d crash=%s after %dms", len(s.members), s.env.Seed, s.d.Crashed, s.d.CrashAfterMs)
		},
		Envelope: func(s *bootstrapSystem) string {
			return fmt.Sprintf("%d members, crash.host %s %dms after bootstrap, bootstrap_presync=%v",
				len(s.members), s.d.Crashed, s.d.CrashAfterMs, s.w.BootstrapPresync)
		},
	})
}

func memberNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("m%d", i)
	}
	return names
}

func (s *bootstrapSystem) drive(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	s.d.Scenario, s.d.Seed, s.d.CrashAfterMs = fmt.Sprintf("bootstrap-%d", len(s.members)), s.env.Seed, s.w.CrashAfterMs

	leader := waitLeader(t, s.members, 30*time.Second)
	if leader == nil {
		return errors.New("the cluster never agreed on a leader")
	}
	s.d.LeaderBefore = leader.name

	acked := map[string]string{}
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("proof/bootstrap/%02d", i)
		if _, err := leader.cli.Put(ctx, key, "v"); err != nil {
			return fmt.Errorf("put %s: %w", key, err)
		}
		acked[key] = "v"
	}
	s.d.Acked = len(acked)
	s.d.Crashed = leader.name
	s.d.MemberIDBefore = uint64(leader.e.Server.MemberID())
	if d := time.Duration(s.d.CrashAfterMs) * time.Millisecond; d > 0 {
		time.Sleep(d) // virtual
	}

	if err := s.env.CrashHost(leader.name, func() {
		leader.crashServer()
		if leader.cli != nil {
			_ = leader.cli.Close()
			leader.cli = nil
		}
	}); err != nil {
		return err
	}
	if err := s.env.Restart(leader.name); err != nil {
		return err
	}
	for _, p := range []string{"member", "member/wal", "member/snap", "member/snap/db"} {
		full := filepath.Join(leader.cfg.Dir, p)
		var err error
		runner.WithNode(leader.name, func() { _, err = os.Stat(full) })
		if err != nil {
			s.d.Missing = append(s.d.Missing, p)
		}
	}
	sort.Strings(s.d.Missing)
	var wals []string
	runner.WithNode(leader.name, func() {
		ents, err := os.ReadDir(filepath.Join(leader.cfg.Dir, "member", "wal"))
		if err != nil {
			return
		}
		for _, e := range ents {
			wals = append(wals, e.Name())
		}
	})
	sort.Strings(wals)
	s.d.WALFiles = wals

	// A three-member cluster reads through a surviving member while the crashed one is still
	// down, so the reader cannot be the crashed member by accident. The single member has no
	// other reader: it must come back before anything can be read.
	var reader *clusterMember
	if len(s.members) == 1 {
		if err := leader.start(); err != nil {
			s.d.StartError = err.Error()
		} else {
			s.d.MemberIDAfter = uint64(leader.e.Server.MemberID())
			reader = leader
		}
	} else {
		reader = waitLeaderExcluding(t, s.members, s.d.MemberIDBefore, 45*time.Second)
		if reader == nil {
			reader = waitLeader(t, s.members, 30*time.Second)
		}
	}
	if reader != nil {
		s.d.LeaderAfter = reader.name
		got, err := readKeys(ctx, reader.cli, sortedKeys(acked))
		if err != nil {
			s.d.ReadError = err.Error()
		} else {
			for k, want := range acked {
				if got[k] == want {
					s.d.Kept++
				} else {
					s.d.Lost = append(s.d.Lost, k)
				}
			}
		}
	} else {
		s.d.ReadError = "no live member could answer after the crash"
	}
	if s.d.ReadError != "" {
		s.d.Lost = nil
		for k := range acked {
			s.d.Lost = append(s.d.Lost, k)
		}
		s.d.Kept = 0
	}
	sort.Strings(s.d.Lost)

	if len(s.members) > 1 {
		if err := leader.start(); err != nil {
			s.d.StartError = err.Error()
		} else {
			s.d.MemberIDAfter = uint64(leader.e.Server.MemberID())
			if reader != nil {
				if err := waitCatchUp(reader, leader, 60*time.Second); err == nil {
					s.d.RestartedCaughtUp = true
				}
				const fresh = "proof/bootstrap/after"
				if _, err := leader.cli.Put(ctx, fresh, "v"); err == nil {
					if back, ok, err := getKey(ctx, leader.cli, fresh); err == nil && ok && back == "v" {
						s.d.RestartedServes = true
					}
				}
			}
		}
	}

	if digest, err := s.env.VFSDigest(); err == nil {
		s.d.VFSDigest = digest
	}
	s.checks = bootstrapVerdicts(s.d)
	return nil
}

func bootstrapVerdicts(d bootstrapDetails) []runner.Verdict {
	return []runner.Verdict{
		bootstrapWindowReached(d),
		bootstrapRestartClean(d),
		bootstrapIdentityKept(d),
		bootstrapAckedSurvived(d),
	}
}

// bootstrapWindowReached is the probe's own gate: a name etcd never fsynced must be missing
// from the durable image, or the run did not exercise the window this cell exists for.
func bootstrapWindowReached(d bootstrapDetails) runner.Verdict {
	if len(d.Missing) == 0 {
		return runner.Verdict{Name: "bootstrap_window_reached", State: runner.Fail,
			Detail: "the crash left member/, member/wal/ and snap/db durable: the pre-sync is on or the vfs no longer drops an unsynced name"}
	}
	return runner.Verdict{Name: "bootstrap_window_reached", State: runner.Pass,
		Detail: fmt.Sprintf("crash.host lost %s from the durable image; member/wal holds %v",
			strings.Join(d.Missing, ", "), d.WALFiles)}
}

func bootstrapRestartClean(d bootstrapDetails) runner.Verdict {
	if d.StartError != "" {
		return runner.Verdict{Name: "bootstrap_restart_clean", State: runner.Fail,
			Detail: fmt.Sprintf("%s refused to start over its durable image: %s", d.Crashed, d.StartError)}
	}
	return runner.Verdict{Name: "bootstrap_restart_clean", State: runner.Pass,
		Detail: fmt.Sprintf("%s restarted and became ready", d.Crashed)}
}

func bootstrapIdentityKept(d bootstrapDetails) runner.Verdict {
	if d.StartError != "" {
		return runner.Verdict{Name: "bootstrap_identity_kept", State: runner.Fail,
			Detail: fmt.Sprintf("%s did not start, so it has no member identity; it was %d", d.Crashed, d.MemberIDBefore)}
	}
	if d.MemberIDAfter != d.MemberIDBefore {
		return runner.Verdict{Name: "bootstrap_identity_kept", State: runner.Fail,
			Detail: fmt.Sprintf("%s rejoined as member %d, was %d", d.Crashed, d.MemberIDAfter, d.MemberIDBefore)}
	}
	return runner.Verdict{Name: "bootstrap_identity_kept", State: runner.Pass,
		Detail: fmt.Sprintf("%s kept member %d", d.Crashed, d.MemberIDAfter)}
}

func bootstrapAckedSurvived(d bootstrapDetails) runner.Verdict {
	if len(d.Lost) > 0 {
		return runner.Verdict{Name: "bootstrap_acked_survived", State: runner.Fail,
			Detail: fmt.Sprintf("%d of %d acknowledged key(s) lost: %s", len(d.Lost), d.Acked, strings.Join(d.Lost, ", "))}
	}
	return runner.Verdict{Name: "bootstrap_acked_survived", State: runner.Pass,
		Detail: fmt.Sprintf("%d of %d acknowledged key(s) survived", d.Kept, d.Acked)}
}

func (s *bootstrapSystem) stop() {
	for _, m := range s.members {
		m.stop()
	}
}

// TestBootstrapChecksHaveFailingControls is the gate that each check is a measurement: its
// broken input must fail and name the evidence.
func TestBootstrapChecksHaveFailingControls(t *testing.T) {
	healthy := bootstrapDetails{
		Crashed: "m0", Acked: 6, Kept: 6, MemberIDBefore: 7, MemberIDAfter: 7,
		Missing: []string{"member"},
	}
	noWindow := healthy
	noWindow.Missing = nil
	refused := healthy
	refused.StartError = "cannot fetch cluster info from peer urls"
	refused.MemberIDAfter = 0
	newID := healthy
	newID.MemberIDAfter = 8
	lost := healthy
	lost.Kept = 5
	lost.Lost = []string{"proof/bootstrap/05"}

	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{"bootstrap_window_reached", "durable", bootstrapWindowReached(healthy), bootstrapWindowReached(noWindow)},
		{"bootstrap_restart_clean", "refused to start", bootstrapRestartClean(healthy), bootstrapRestartClean(refused)},
		{"bootstrap_identity_kept", "rejoined as member 8", bootstrapIdentityKept(healthy), bootstrapIdentityKept(newID)},
		{"bootstrap_acked_survived", "1 of 6 acknowledged key(s) lost", bootstrapAckedSurvived(healthy), bootstrapAckedSurvived(lost)},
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
}
