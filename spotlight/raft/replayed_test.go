package raft

import (
	"testing"
	"time"

	hraft "github.com/hashicorp/raft"

	"github.com/lawRathod/GoDES/core"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestReplayedTransfer(t *testing.T) {
	cfg := Config{Nodes: 3, HeartbeatMs: 50, ElectionMs: 250, CommitMs: 10, LeaseMs: 25,
		Commands: 20, SnapshotThreshold: 10, TrailingLogs: 4}
	runner.Run(t, runner.Bench[*System]{
		Name: "raft",
		Exp:  "replayed-transfer",
		// Units: six bare counts; declared, because absent means UNDECLARED (not dimensionless).
		Units:       raftUnits(),
		Horizon:     core.SimTime(2000), // intended VIRTUAL length, not the observed span
		Seeds:       []int64{7},
		Budget:      60 * time.Second,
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
			err := leader.raft.LeadershipTransferToServer(target.id, target.addr).Error()
			termAfterTransfer := target.raft.CurrentTerm()
			rt.Logf("transfer to %s: err=%v term=%d", target.id, err, termAfterTransfer)
			// Past the declared +100ms replay and the election it starts.
			time.Sleep(500 * time.Millisecond)
			st, term := target.raft.State(), target.raft.CurrentTerm()
			rt.Logf("500ms after transfer: %s state=%s term=%d (was %d) leadership_changes=%d",
				target.id, st, term, termAfterTransfer, s.leadershipChanges)
			if term != termAfterTransfer {
				rt.Errorf("%s term moved %d -> %d after the transfer: a replayed TimeoutNow forced an unnecessary election (no term check in the handler)",
					target.id, termAfterTransfer, term)
			}
			if st != hraft.Leader {
				rt.Errorf("%s is %s 500ms after a successful transfer", target.id, st)
			}
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}
