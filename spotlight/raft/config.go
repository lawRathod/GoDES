package raft

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// Config is the world a seed draws: the cluster's own raft timers, its size, and what it is asked to do.
type Config struct {
	// Nodes is the number of VOTERS. A single node is a legitimate world (a cluster of one involves
	// no consensus), but most invariants here are about AGREEMENT, so they recuse themselves below two.
	Nodes     int
	Nonvoters int
	// HeartbeatMs is raft's HeartbeatTimeout.
	HeartbeatMs int
	// ElectionMs is raft's ElectionTimeout; it must exceed HeartbeatMs.
	ElectionMs int
	// CommitMs is raft's CommitTimeout.
	CommitMs int
	LeaseMs  int
	// Commands is how many entries the run applies through the leader.
	Commands          int
	SnapshotThreshold int
	TrailingLogs      int
	// PreVoteDisabled turns off raft's Pre-Vote extension on every node.
	PreVoteDisabled      bool
	MaxLeadershipChanges int
}

func (c Config) String() string {
	preVote := "on"
	if c.PreVoteDisabled {
		preVote = "off"
	}
	return fmt.Sprintf("nodes=%d nonvoters=%d heartbeat_ms=%d election_ms=%d commit_ms=%d lease_ms=%d commands=%d "+
		"snapshot_threshold=%d trailing_logs=%d pre_vote=%s",
		c.Nodes, c.Nonvoters, c.HeartbeatMs, c.ElectionMs, c.CommitMs, c.LeaseMs, c.Commands,
		c.SnapshotThreshold, c.TrailingLogs, preVote)
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	heartbeat := pick(core.NewSubstreamRNG(root, "raft.heartbeat_ms"), 50, 100, 200)
	election := heartbeat * pick(core.NewSubstreamRNG(root, "raft.election_mult"), 5, 10)
	commit := pick(core.NewSubstreamRNG(root, "raft.commit_ms"), 10, 50, 200)
	if commit > election {
		commit = election / 2
	}
	commands := pick(core.NewSubstreamRNG(root, "raft.commands"), 5, 20, 50)
	divisor := pick(core.NewSubstreamRNG(root, "raft.snapshot_divisor"), 0, 2, 5)
	threshold, trailing := 0, 0
	if divisor > 0 {
		threshold = commands / divisor
		if threshold < 1 {
			threshold = 1
		}
		trailing = pick(core.NewSubstreamRNG(root, "raft.trailing_logs"), 1, 4)
	}
	c := Config{
		Nodes:             pick(core.NewSubstreamRNG(root, "raft.nodes"), 1, 3),
		HeartbeatMs:       heartbeat,
		ElectionMs:        election,
		CommitMs:          commit,
		LeaseMs:           heartbeat / pick(core.NewSubstreamRNG(root, "raft.lease_div"), 1, 2),
		Commands:          commands,
		SnapshotThreshold: threshold,
		TrailingLogs:      trailing,
		PreVoteDisabled:   pick(core.NewSubstreamRNG(root, "raft.prevote"), 0, 1) == 1,
	}
	// Pins force one knob's value while the rest of the world stays the seed's draw (runner/pins.go).
	// A refused pin surfaces at the runner's VerifyPins gate, which reads the world this returns.
	_, _ = runner.ApplyPins(&c)
	return c
}

// pick draws one of xs.
func pick(r core.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }
