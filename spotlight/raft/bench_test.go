package raft

import (
	"testing"
	"time"

	hraft "github.com/hashicorp/raft"

	"github.com/lawRathod/GoDES/core"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestBench is the whole of this bench's entry point: one Run, and no lifecycle of its own.
func TestBench(t *testing.T) {
	runner.Run(t, runner.Bench[*System]{
		Name: "raft",
		Exp:  "world",
		// Units: six bare counts; declared, because absent means UNDECLARED (not dimensionless).
		Units:       raftUnits(),
		Horizon:     core.SimTime(5000), // intended VIRTUAL length, not the observed span
		Seeds:       []int64{1},
		Budget:      3 * time.Minute,
		RequiresNet: true,
		StreamDrop:  true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		// The clock is virtual, so two runs of one seed must produce identical evidence; the gate
		// below checks it rather than assuming it.
		Determinism: true,
		Deadlines: func(s *System) map[string]int {
			out := map[string]int{}
			for name, ms := range map[string]int{
				"heartbeat": s.cfg.HeartbeatMs, "election": s.cfg.ElectionMs,
				"commit": s.cfg.CommitMs, "lease": s.cfg.LeaseMs,
			} {
				if ms != 0 {
					out[name] = ms
				}
			}
			return out
		},
		Envelope: func(s *System) string { return s.Envelope() },
		// The regime channel: what the cluster's own state did, judged against its own baseline. The
		// window is derived from the armed schedule, so a partition's aftermath is the episode.
		Samples: func(s *System) []runner.Sample { return s.RegimeSamples() },
		Tolerance: func(s *System) runner.RegimeTolerance {
			return runner.RegimeTolerance{Abs: 0.5, Rel: 0.10}
		},
		World:    func(seed int64) any { return SampleConfig(seed) },
		Details:  func(s *System) any { return s.Summary() },
		Drive:    func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}

func TestNonvoterTransfer(t *testing.T) {
	cfg := Config{Nodes: 3, Nonvoters: 1, HeartbeatMs: 50, ElectionMs: 250, CommitMs: 10,
		LeaseMs: 25, Commands: 5, SnapshotThreshold: 10, TrailingLogs: 4}
	runner.Run(t, runner.Bench[*System]{
		Name: "raft",
		Exp:  "nonvoter-transfer",
		// Units: six bare counts; declared, because absent means UNDECLARED (not dimensionless).
		Units:       raftUnits(),
		Horizon:     core.SimTime(3000), // intended VIRTUAL length, not the observed span
		Seeds:       []int64{1},
		Budget:      30 * time.Second,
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
		Envelope: func(s *System) string { return s.Envelope() },
		Samples:  func(s *System) []runner.Sample { return s.RegimeSamples() },
		Tolerance: func(s *System) runner.RegimeTolerance {
			return runner.RegimeTolerance{Abs: 0.5, Rel: 0.10}
		},
		World:   func(seed int64) any { return cfg },
		Details: func(s *System) any { return s.Summary() },
		Drive: func(rt *testing.T, s *System) error {
			if err := s.Drive(rt); err != nil {
				return err
			}
			// s.nodes[cfg.Nodes] is the non-voter; the voters are 0..cfg.Nodes-1.
			non := s.nodes[s.cfg.Nodes]
			leader, err := s.waitLeader()
			if err != nil {
				return err
			}
			err = leader.raft.LeadershipTransferToServer(non.id, non.addr).Error()
			if err == nil {
				rt.Errorf("explicit LeadershipTransferToServer to non-voter %s returned nil; want an error "+
					"(ErrNotVoter) -- the leader initiated an election on a non-voter and stepped down", non.id)
			} else {
				rt.Logf("explicit transfer to non-voter %s rejected: %v", non.id, err)
			}
			if st := non.raft.State(); st == hraft.Candidate || st == hraft.Leader {
				rt.Errorf("non-voter %s entered %s: AddNonvoter says it must not participate in elections", non.id, st)
			}
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}

func raftUnits() map[string]string {
	return map[string]string{
		"applied_spread": "count", "fsm_diverged": "count", "fsm_variants": "count",
		"leader_beliefs": "count", "max_term": "count", "self_declared": "count",
		// The runner folds the transport account in under these names; they are counts too, and a
		// series without a unit is the UNDECLARED gap this map exists to close.
		"network.messages": "count", "network.max_queue": "count",
	}
}
