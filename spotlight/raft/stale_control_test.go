package raft

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	hraft "github.com/hashicorp/raft"

	"github.com/lawRathod/GoDES/core"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestStaleControlCell(t *testing.T) {
	cell := envStr("SC_CELL", "cell")
	state := envStr("SC_STATE", "healthy")
	guard := envStr("SC_GUARD", "0") == "1"
	transfers := envInt("SC_TRANSFERS", 1)
	// SC_COPIES is recorded in the row only; it does not change the run.
	copies := envInt("SC_COPIES", 1)
	settle := time.Duration(envInt("SC_SETTLE", 2500)) * time.Millisecond
	gap := time.Duration(envInt("SC_GAP", 1300)) * time.Millisecond
	cfg := Config{Nodes: 3, HeartbeatMs: envInt("SC_HB", 50), ElectionMs: envInt("SC_EL", 250),
		MaxLeadershipChanges: -1,
		CommitMs:             10, LeaseMs: envInt("SC_LEASE", 25),
		Commands: 20, SnapshotThreshold: 10, TrailingLogs: 4}

	runner.Run(t, runner.Bench[*System]{
		Name: "raft",
		Exp:  "stale-control-" + cell,
		// The horizon is the cell's own plan: one drive, the transfers with their gaps, then the settle.
		Horizon:     core.SimTime(4000 + transfers*int(gap/time.Millisecond) + int(settle/time.Millisecond)),
		Units:       raftUnits(),
		Seeds:       []int64{7},
		Budget:      180 * time.Second,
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
			arm := "armed"
			if len(s.messages) == 0 {
				arm = "control"
			}
			if guard {
				s.SetReceiverGuard()
			}
			if state == "cdown" || state == "heal" {
				s.SetUnavailable("node-2", true)
			}

			leader := leaderOf(s)
			if leader == nil {
				return fmt.Errorf("no leader at drive time")
			}
			start := time.Now()
			term0 := maxTerm(s)
			changes0 := s.leadershipChanges
			targets := followersOf(s, leader)
			if len(targets) < 2 {
				return fmt.Errorf("need two followers, got %d", len(targets))
			}

			tr := startTracker(s, rt.Logf)
			stop := make(chan struct{})
			done := make(chan observeResult, 1)
			go observe(s, stop, done, rt.Logf)

			var transferErrs []string
			var firstErr error
			for i := 0; i < transfers; i++ {
				cur := leaderOf(s)
				if cur == nil {
					transferErrs = append(transferErrs, "no leader before transfer")
					break
				}
				tgt := nextTarget(s, cur)
				if err := cur.raft.LeadershipTransferToServer(tgt.id, tgt.addr).Error(); err != nil {
					transferErrs = append(transferErrs, err.Error())
					if firstErr == nil {
						firstErr = err
					}
				}
				if i == 0 && state == "heal" {
					time.Sleep(150 * time.Millisecond)
					s.SetUnavailable("node-2", false)
				}
				time.Sleep(gap)
			}
			time.Sleep(settle)
			close(stop)
			res := <-done
			res.leaderlessMs = tr.stop()
			s.CloseGate()

			termEnd := maxTerm(s)
			row := map[string]any{
				"cell": cell, "arm": arm, "profile": os.Getenv("DSTFAULTS"),
				"copies": copies, "state": state, "guard": guard, "transfers": transfers,
				"transfers_err": transferErrs, "first_transfer_err": errString(firstErr),
				"term0": term0, "term_end": termEnd, "term_delta": termEnd - term0,
				"leadership_changes": s.leadershipChanges - changes0,
				"leaderless_ms":      res.leaderlessMs,
				"write_attempts":     res.attempts,
				"write_ok":           res.ok,
				"write_fail":         res.attempts - res.ok,
				"stable_after_ms":    res.stableAfterMs,
				"guard_dropped":      s.GuardDropped(),
				"final_leader":       leaderID(s),
				"applied":            s.applied,
				"window_ms":          time.Since(start).Milliseconds(),
			}
			outDir := os.Getenv("SC_OUT")
			if outDir != "" {
				b, _ := json.MarshalIndent(row, "", "  ")
				name := fmt.Sprintf("%s-%s.json", cell, arm)
				if err := os.WriteFile(filepath.Join(outDir, "cells", name), append(b, '\n'), 0o644); err != nil {
					rt.Logf("write cell: %v", err)
				}
			}
			line, _ := json.Marshal(row)
			rt.Logf("CELL %s", line)
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}

// leaderTracker accumulates the time the cluster had NO leader, from LeaderCh events rather than from samples.
type leaderTracker struct {
	mu       sync.Mutex
	current  string
	gapStart time.Time
	total    time.Duration
	logf     func(string, ...any)
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

func startTracker(s *System, logf func(string, ...any)) *leaderTracker {
	tr := &leaderTracker{logf: logf, stopCh: make(chan struct{})}
	if l := leaderOf(s); l != nil {
		tr.set(string(l.id))
	}
	for _, n := range s.nodes {
		n := n
		tr.wg.Add(1)
		go func() {
			defer tr.wg.Done()
			for {
				select {
				case <-tr.stopCh:
					return
				case isLeader, ok := <-n.raft.LeaderCh():
					if !ok {
						return
					}
					if isLeader {
						tr.set(string(n.id))
					} else {
						tr.clear(string(n.id))
					}
				}
			}
		}()
	}
	return tr
}

func (t *leaderTracker) set(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.gapStart.IsZero() {
		t.total += time.Since(t.gapStart)
		t.gapStart = time.Time{}
	}
	if t.current != id {
		t.logf("leader-event: %s -> %s", dash(t.current), id)
		t.current = id
	}
}

func (t *leaderTracker) clear(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current != id {
		return
	}
	t.current = ""
	if t.gapStart.IsZero() {
		t.gapStart = time.Now()
	}
}

func (t *leaderTracker) stop() int64 {
	close(t.stopCh)
	t.wg.Wait()
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.gapStart.IsZero() {
		t.total += time.Since(t.gapStart)
		t.gapStart = time.Time{}
	}
	return t.total.Milliseconds()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// observeResult is what the sampling goroutine saw: how long the cluster had no leader, and how the
// client-side write availability behaved while it did not.
type observeResult struct {
	leaderlessMs int64
	attempts     int
	ok           int
	// stableAfterMs is the first instant after which a leader existed continuously for 200ms.
	stableAfterMs int64
}

// observe samples leadership every 5ms and probes a write every 20ms. Both cadences are well below the
// 250ms election timeout, so a leaderless window cannot hide between samples.
func observe(s *System, stop <-chan struct{}, done chan<- observeResult, logf func(string, ...any)) {
	t0 := time.Now()
	var res observeResult
	var continuousFrom int64 = -1
	prev := idOrDash(leaderOf(s))
	for i := 0; ; i++ {
		select {
		case <-stop:
			done <- res
			return
		case <-time.After(5 * time.Millisecond):
		}
		now := time.Since(t0).Milliseconds()
		leader := leaderOf(s)
		if id := idOrDash(leader); id != prev {
			logf("timeline t=%dms leader=%s terms=%s", now, id, terms(s))
			prev = id
		}
		if leader == nil {
			res.leaderlessMs += 5
			continuousFrom = -1
		} else {
			if continuousFrom < 0 {
				continuousFrom = now
			} else if res.stableAfterMs == 0 && now-continuousFrom >= 200 {
				res.stableAfterMs = continuousFrom
			}
		}
		if i%4 == 0 {
			res.attempts++
			if leader != nil {
				if err := leader.raft.Apply([]byte("probe"), 50*time.Millisecond).Error(); err == nil {
					res.ok++
				}
			}
		}
	}
}

func idOrDash(n *node) string {
	if n == nil {
		return "-"
	}
	return string(n.id)
}

func terms(s *System) string {
	out := ""
	for _, n := range s.nodes {
		out += fmt.Sprintf("%s:%d/%s ", n.id, n.raft.CurrentTerm(), n.raft.State())
	}
	return out
}

func leaderOf(s *System) *node {
	for _, n := range s.nodes {
		if n.raft.State() == hraft.Leader {
			return n
		}
	}
	return nil
}

func leaderID(s *System) string {
	if n := leaderOf(s); n != nil {
		return string(n.id)
	}
	return ""
}

// followersOf returns every node that is not the leader, in id order.
func followersOf(s *System, leader *node) []*node {
	out := make([]*node, 0, len(s.nodes))
	for _, n := range s.nodes {
		if n.id != leader.id {
			out = append(out, n)
		}
	}
	return out
}

// nextTarget picks the follower a transfer should go to: the first live follower that is not the
// current leader, in id order. It keeps the cell deterministic for any number of sequential transfers.
func nextTarget(s *System, cur *node) *node {
	for _, n := range s.nodes {
		if n.id == cur.id || s.gate.isDown(n.id) {
			continue
		}
		return n
	}
	return cur
}

func maxTerm(s *System) uint64 {
	var m uint64
	for _, n := range s.nodes {
		if t := n.raft.CurrentTerm(); t > m {
			m = t
		}
	}
	return m
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func envStr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
