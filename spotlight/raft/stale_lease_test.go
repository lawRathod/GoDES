package raft

import (
	"fmt"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestStaleLeaseTransfer(t *testing.T) {
	nodes := envInt("SL_NODES", 3)
	lag := envStr("SL_LAG", "0") == "1"
	prevote := envStr("SL_PREVOTE", "0") == "1"
	cell := envStr("SL_CELL", "")
	if cell == "" {
		t.Skip("stale-lease cell needs a bootstrap-all bring-up (or a blockable log store); set SL_CELL to run")
	}
	cfg := Config{Nodes: nodes, HeartbeatMs: 50, ElectionMs: 250, CommitMs: 10, LeaseMs: 25,
		Commands: 3, PreVoteDisabled: prevote}

	runner.Run(t, runner.Bench[*System]{
		Name:        "raft",
		Exp:         cell,
		Units:       raftUnits(),
		Horizon:     core.SimTime(6000),
		Seeds:       []int64{7},
		Budget:      180 * time.Second,
		RequiresNet: true,
		StreamDrop:  true,
		Build:       func(rt *testing.T, e runner.Env) (*System, error) { return Build(rt, e, cfg) },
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
			old := leaderOf(s)
			if old == nil {
				return fmt.Errorf("no leader after drive")
			}
			if lag {
				// Make one follower lag behind a leader that keeps serving the rest.
				tgt := s.nodes[len(s.nodes)-1]
				if tgt.id == old.id {
					tgt = s.nodes[len(s.nodes)-2]
				}
				s.BlockAppendFrom(old.id, tgt.id, true)
				for i := 0; i < 3; i++ {
					if err := old.raft.Apply([]byte("lag"), 5*time.Second).Error(); err != nil {
						rt.Logf("lag write %d: %v", i, err)
					}
				}
				rt.Logf("lag: %s blocked; old leader applied 3 entries it will not see", tgt.id)
			}

			// The #666 shape: the old leader hears no AppendEntries, so it never learns the new term, while its
			// heartbeats to the others are answered (with rejections) and count as contacts.
			s.StallLog(old.id, true)      // replicate() blocks on "disk", so the stale-term check cannot run
			s.DropInboundAt(old.id, true) // and it never hears the new leader's AppendEntries
			for _, n := range s.nodes {
				if n.id != old.id {
					s.BlockAppendFrom(old.id, n.id, true)
				}
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if fresh := leaderOf(s); fresh != nil && fresh.id != old.id {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			fresh := leaderOf(s)
			for _, n := range s.nodes {
				if n.id != old.id {
					s.BlockAppendFrom(old.id, n.id, false)
				}
			}
			time.Sleep(300 * time.Millisecond) // let the restored heartbeats be rejected and counted
			two := fresh != nil && fresh.id != old.id && old.raft.State().String() == "Leader"
			rt.Logf("split: old=%s state=%s term=%d | new=%s term=%d | two leaders=%v",
				old.id, old.raft.State(), old.raft.CurrentTerm(), idOrDash(fresh), termOf(fresh), two)
			if !two {
				rt.Logf("RESULT no second leader: the phantom-contact state was not reached")
				return nil
			}

			// What the operator would do: ask the STALE node to hand over.
			tr := startTracker(s, rt.Logf)
			t0 := time.Now()
			err := old.raft.LeadershipTransferToServer(fresh.id, fresh.addr).Error()
			elapsed := time.Since(t0)
			// Watch until a leader has existed continuously for 300ms.
			var leaderless int64
			stableFrom := time.Time{}
			for time.Since(t0) < 4*time.Second {
				if leaderOf(s) != nil {
					if stableFrom.IsZero() {
						stableFrom = time.Now()
					}
					if time.Since(stableFrom) >= 300*time.Millisecond {
						break
					}
				} else {
					stableFrom = time.Time{}
				}
				time.Sleep(2 * time.Millisecond)
			}
			leaderless = tr.stop()
			rt.Logf("RESULT transfer_err=%q transfer_ms=%d leaderless_ms=%d recovered=%v old_term=%d new_term=%d",
				errString(err), elapsed.Milliseconds(), leaderless,
				leaderOf(s) != nil, old.raft.CurrentTerm(), termOf(leaderOf(s)))
			s.CloseGate()
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}

func termOf(n *node) uint64 {
	if n == nil {
		return 0
	}
	return n.raft.CurrentTerm()
}
