package raft

import (
	"testing"
	"time"

	hraft "github.com/hashicorp/raft"

	"github.com/lawRathod/GoDES/core"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestRetriedTransferRefused(t *testing.T) {
	cfg := Config{Nodes: 3, HeartbeatMs: 50, ElectionMs: 250, CommitMs: 10, LeaseMs: 25,
		Commands: 20, SnapshotThreshold: 10, TrailingLogs: 4}
	runner.Run(t, runner.Bench[*System]{
		Name: "raft",
		Exp:  "retried-transfer",
		// Units: six bare counts; declared, because absent means UNDECLARED (not dimensionless).
		Units:       raftUnits(),
		Horizon:     core.SimTime(4000), // intended VIRTUAL length, not the observed span
		Seeds:       []int64{7},
		Budget:      90 * time.Second,
		RequiresNet: true,
		StreamDrop:  true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, cfg)
		},
		Determinism: false,
		Deadlines: func(s *System) map[string]int {
			return map[string]int{"heartbeat": s.cfg.HeartbeatMs, "election": s.cfg.ElectionMs,
				"commit": s.cfg.CommitMs, "lease": s.cfg.LeaseMs}
		},
		Envelope:  func(s *System) string { return s.Envelope() },
		Samples:   func(s *System) []runner.Sample { return s.RegimeSamples() },
		Tolerance: func(s *System) runner.RegimeTolerance { return runner.RegimeTolerance{Abs: 0.5, Rel: 0.10} },
		World:     func(seed int64) any { return cfg },
		Details:   func(s *System) any { return s.Summary() },
		Drive: func(rt *testing.T, s *System) error {
			if err := s.Drive(rt); err != nil {
				return err
			}
			leader := s.nodes[0]
			for _, n := range s.nodes {
				if n.raft.State() == hraft.Leader {
					leader = n
				}
			}
			target := s.nodes[2]
			term0 := target.raft.CurrentTerm()
			err := leader.raft.LeadershipTransferToServer(target.id, target.addr).Error()
			rt.Logf("first transfer: err=%v; target term %d -> %d", err, term0, target.raft.CurrentTerm())

			if err == nil {
				// Control arm: a completed transfer, and nothing else.
				time.Sleep(2 * time.Second)
				delta := target.raft.CurrentTerm() - term0
				rt.Logf("control: after 2s target state=%s term delta=%d (want 1)", target.raft.State(), delta)
				if delta != 1 {
					rt.Errorf("control arm moved the term by %d, want exactly 1: the cell is not stable", delta)
				}
				return nil
			}

			// Armed arm: the future timed out while the request was still in flight. Retry like automation
			// does, and record what raft answers -- the answer is the pin.
			attempts, inProgress, notLeader, accepted := 0, 0, 0, 0
			loopDeadline := time.Now().Add(1200 * time.Millisecond)
			for time.Now().Before(loopDeadline) && target.raft.State() != hraft.Leader {
				attempts++
				switch e := leader.raft.LeadershipTransferToServer(target.id, target.addr).Error(); {
				case e == nil:
					accepted++
				case hraft.ErrLeadershipTransferInProgress == e:
					inProgress++
				case hraft.ErrNotLeader == e:
					notLeader++
				default:
					rt.Logf("retry %d: %v", attempts, e)
				}
				time.Sleep(5 * time.Millisecond)
			}
			rt.Logf("retries: attempts=%d accepted=%d in_progress=%d not_leader=%d",
				attempts, accepted, inProgress, notLeader)

			time.Sleep(2 * time.Second)
			delta := target.raft.CurrentTerm() - term0
			rt.Logf("armed: after settle target state=%s term=%d (delta %d)", target.raft.State(), target.raft.CurrentTerm(), delta)
			if accepted != 0 {
				rt.Errorf("a retry was ACCEPTED (%d of %d): the caller-side second delivery is reachable, and this pin is wrong", accepted, attempts)
			}
			if delta != 1 {
				rt.Errorf("armed arm moved the term by %d, want exactly 1 (the election the slow first copy started): a retry added an election", delta)
			}
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}
