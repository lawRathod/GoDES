package raft

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestLeaseBoundary is the pinned-world ladder for the leader-lease absorption boundary.
func TestLeaseBoundary(t *testing.T) {
	cell := envStr("LB_CELL", "")
	if cell == "" {
		t.Skip("lease-boundary ladder: set LB_CELL (and the LB_* world) to run")
	}
	hb, el, cm, lease := envInt("LB_HB", 50), envInt("LB_EL", 250), envInt("LB_CM", 10), envInt("LB_LEASE", 25)
	nodes, cmds := envInt("LB_NODES", 3), envInt("LB_CMDS", 50)
	delay := envInt("LB_DELAY", 0)
	cfg := Config{Nodes: nodes, HeartbeatMs: hb, ElectionMs: el, CommitMs: cm, LeaseMs: lease,
		Commands: cmds, SnapshotThreshold: 10, TrailingLogs: 4}

	ageRe := regexp.MustCompile(`server-id=(\S+) time=([0-9.]+)(ns|µs|us|ms|s)\b`)

	runner.Run(t, runner.Bench[*System]{
		Name: "raft", Exp: cell, Units: raftUnits(), Horizon: core.SimTime(6000),
		Seeds: []int64{7}, Budget: 120 * time.Second, RequiresNet: true, StreamDrop: true,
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
			trickleMs, trickleN := envInt("LB_TRICKLE_MS", 0), envInt("LB_TRICKLE_N", 0)
			trickleOK := 0
			if trickleMs > 0 {
				for i := 0; i < trickleN; i++ {
					time.Sleep(time.Duration(trickleMs) * time.Millisecond)
					l := leaderOf(s)
					if l == nil {
						continue
					}
					if l.raft.Apply([]byte("trickle"), 300*time.Millisecond).Error() == nil {
						trickleOK++
					}
				}
			}
			// Opt-in tail: a resignation caused by the delay needs up to lease+check+election to appear, so
			// reporting the instant the workload stops would miss the mechanism.
			time.Sleep(time.Duration(envInt("LB_TAIL_MS", 0)) * time.Millisecond)
			// Directional cells: LD_DIR = all (every node delays its outbound RPCs: round trip = d),
			// followers (only nodes 1..n-1 do: no contact change expected), or leader (only node 0 does).
			dirMs := envInt("LB_PEER_DELAY", 0)
			dir := envStr("LB_DIR", "off")
			switch dir {
			case "all", "followers":
				for i, n := range s.nodes {
					if dir == "followers" && i == 0 {
						continue
					}
					for _, m := range s.nodes {
						if m.id != n.id {
							s.SetPeerDelay(n.id, m.id, dirMs)
						}
					}
				}
			case "leader":
				for _, m := range s.nodes[1:] {
					s.SetPeerDelay(s.nodes[0].id, m.id, dirMs)
				}
			case "one-peer":
				idx := envInt("LB_TARGET", len(s.nodes)-1)
				if idx > 0 && idx < len(s.nodes) {
					s.SetPeerDelay(s.nodes[0].id, s.nodes[idx].id, dirMs)
				}
			}
			if err := s.Drive(rt); err != nil {
				// A drive that fails because the cluster stopped committing is the RESULT here, not a
				// harness failure: report the cell and continue to the evidence.
				rt.Logf("drive: %v", err)
			}
			log := s.RaftLog()
			// The three step-down reasons raft distinguishes in its own words. No metric carries this.
			leaseDowns := strings.Count(log, "failed to contact quorum of nodes, stepping down")
			staleTerm := strings.Count(log, "peer has newer term, stopping replication")
			newLeader := strings.Count(log, "new leader elected, stepping down")
			stale := 0
			maxAge := 0.0
			perNode := map[string]float64{}
			for _, m := range ageRe.FindAllStringSubmatch(log, -1) {
				v, _ := strconv.ParseFloat(m[2], 64)
				switch m[3] {
				case "s":
					v *= 1000
				case "ms":
				case "µs", "us":
					v /= 1000
				case "ns":
					v /= 1e6
				}
				stale++
				if v > maxAge {
					maxAge = v
				}
				if v > perNode[m[1]] {
					perNode[m[1]] = v
				}
			}
			firstDown := int64(-1)
			reDown := regexp.MustCompile(`t=([0-9]+)ms .*failed to contact quorum of nodes`)
			if m := reDown.FindStringSubmatch(log); m != nil {
				firstDown, _ = strconv.ParseInt(m[1], 10, 64)
			}
			names := make([]string, 0, len(perNode))
			for k := range perNode {
				names = append(names, k)
			}
			sort.Strings(names)
			per := ""
			for _, k := range names {
				per += fmt.Sprintf("%s=%.1f ", k, perNode[k])
			}
			var episode map[string]any
			if healMs := envInt("LB_HEAL_MS", 0); healMs > 0 {
				arm := func(ms int) {
					for i := range s.nodes {
						for j := range s.nodes {
							if i != j {
								s.SetPeerDelay(s.nodes[i].id, s.nodes[j].id, ms)
							}
						}
					}
				}
				arm(dirMs)
				healAt := time.Duration(healMs) * time.Millisecond
				time.AfterFunc(healAt, func() { arm(0) })

				horizon := time.Duration(envInt("LB_HORIZON", 10*healMs)) * time.Millisecond
				offer := time.Duration(envInt("LB_OFFER", 100)) * time.Millisecond
				policy := envStr("LB_RETRY", "none")
				t0 := time.Now()
				type ev struct {
					at time.Duration
					ok bool
				}
				var evs []ev
				var pending []int // queued retries
				fire := func() bool {
					l := leaderOf(s)
					if l == nil {
						return false
					}
					return l.raft.Apply([]byte("heal"), 50*time.Millisecond).Error() == nil
				}
				seq := 0
				for time.Since(t0) < horizon {
					at := time.Since(t0)
					ok := fire()
					evs = append(evs, ev{at, ok})
					switch {
					case ok:
					case policy == "immediate":
						pending = append(pending, seq)
					case policy == "backoff":
						pending = append(pending, seq)
						// deterministic jitter: 20..120 ms, no rand (the bubble must stay reproducible)
						time.Sleep(time.Duration(20+(seq*7919)%100) * time.Millisecond)
					}
					// drain retries with a tiny deadline; a failure re-queues once more
					if len(pending) > 0 && policy != "none" {
						n := len(pending)
						pending = pending[:0]
						for k := 0; k < n; k++ {
							if !fire() {
								pending = append(pending, k)
							}
						}
					}
					seq++
					time.Sleep(offer)
				}
				var tRec, tFirst time.Duration = -1, -1
				run := 0
				for _, e := range evs {
					if e.at < healAt {
						continue
					}
					if e.ok && tFirst < 0 {
						tFirst = e.at - healAt
					}
					if e.ok {
						run++
						if run == 3 && tRec < 0 {
							tRec = e.at - healAt
						}
					} else {
						run = 0
					}
				}
				sentPre, okPre, sentPost, okPost := 0, 0, 0, 0
				for _, e := range evs {
					if e.at < healAt {
						sentPre++
						if e.ok {
							okPre++
						}
					} else {
						sentPost++
						if e.ok {
							okPost++
						}
					}
				}
				ratio := -1.0
				if tRec >= 0 && healAt > 0 {
					ratio = float64(tRec) / float64(healAt)
				}
				rt.Logf("HEAL cell=%s delay=%d heal_ms=%d horizon_ms=%d offer_ms=%d retry=%s pre=%d/%d post=%d/%d t_first_ok_ms=%d t_rec_ms=%d t_rec_over_D=%.3f pending_at_end=%d",
					cell, dirMs, healMs, int(horizon/time.Millisecond), int(offer/time.Millisecond), policy,
					okPre, sentPre, okPost, sentPost, tFirst.Milliseconds(), tRec.Milliseconds(), ratio, len(pending))
				offers := make([]map[string]any, 0, len(evs))
				for _, e := range evs {
					offers = append(offers, map[string]any{"at_ms": e.at.Milliseconds(), "ok": e.ok})
				}
				episode = map[string]any{
					"delay_ms": dirMs, "heal_ms": healMs, "offer_ms": int(offer / time.Millisecond),
					"policy": policy, "offers": offers,
				}
			}
			// Diagnostics for the RECORD (brief 02 precondition): the trickle outcome and the reason counts
			// must be in Details, not only on this line.
			s.diag = map[string]any{
				"trickle_ms": trickleMs, "trickle_ok": trickleOK, "trickle_n": trickleN,
				"lease_stepdowns": leaseDowns, "stale_term_stepdowns": staleTerm,
				"new_leader_stepdowns": newLeader, "stale_contact_lines": stale,
				"max_contact_age_ms": maxAge, "first_stepdown_ms": firstDown,
				"per_node_max_age_ms": perNode,
			}
			if episode != nil {
				s.diag["episode"] = episode
			}
			rt.Logf("BOUNDARY cell=%s lease_down=%d stale_term=%d new_leader=%d delay=%d hb=%d el=%d cm=%d lease=%d applied=%d/%d changes=%d term=%d trickle_ms=%d trickle_ok=%d first_stepdown_ms=%d per_node_max_age_ms=%q stale_contact_lines=%d max_contact_age_ms=%.1f",
				cell, leaseDowns, staleTerm, newLeader, delay, hb, el, cm, lease, s.applied, cmds, s.leadershipChanges, maxTerm(s),
				trickleMs, trickleOK, firstDown, per, stale, maxAge)
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}
