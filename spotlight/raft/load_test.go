package raft

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	hraft "github.com/hashicorp/raft"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestDelayedTransferUnderLoad: continuous writes, periodic leadership transfers, and a transport that delivers the transfer RPC late (once).
func TestDelayedTransferUnderLoad(t *testing.T) {
	cell := envStr("LD_CELL", "")
	if cell == "" {
		t.Skip("load experiment: set LD_CELL (and LD_CONC/LD_XFER) to run")
	}
	// LD_RATE, LD_DUPS and LD_LINK are recorded in the LOAD line only; they do not change the run.
	rate := envInt("LD_RATE", 8)
	dur := time.Duration(envInt("LD_MS", 2000)) * time.Millisecond
	ct := time.Duration(envInt("LD_CT", 300)) * time.Millisecond
	xfer := time.Duration(envInt("LD_XFER", 500)) * time.Millisecond
	nodes := envInt("LD_NODES", 3)
	conc := envInt("LD_CONC", 8)
	dups := envInt("LD_DUPS", 0)
	link := envInt("LD_LINK", 10)
	maxW := envInt("LD_MAX", 30)
	cfg := Config{Nodes: nodes, HeartbeatMs: envInt("LD_HB", 200), ElectionMs: envInt("LD_EL", 1000),
		MaxLeadershipChanges: -1,
		CommitMs:             10, LeaseMs: envInt("LD_LEASE", 100), Commands: 3}

	runner.Run(t, runner.Bench[*System]{
		Name: "raft", Exp: cell, Units: raftUnits(), Horizon: core.SimTime(int64(dur/time.Millisecond) + 4000),
		Seeds: []int64{7}, Budget: 240 * time.Second, RequiresNet: true, StreamDrop: true,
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
			if leaderOf(s) == nil {
				return fmt.Errorf("no leader after drive")
			}
			if d := envInt("LD_IOMS", 0); d > 0 {
				for _, n := range s.nodes {
					s.SetLogDelay(n.id, d)
				}
			}
			tracker := startTracker(s, rt.Logf)
			var mu sync.Mutex
			var attempts, ok, timeouts, notLeader, retries, pending, maxPending, dropped, transfers, xferErr int
			var lat []int64
			const backlogCap = 20000
			enqueue := func() {
				if pending >= backlogCap {
					dropped++
					return
				}
				pending++
				if pending > maxPending {
					maxPending = pending
				}
			}
			write := func() (ok bool, noLeader bool) {
				l := leaderOf(s)
				if l == nil {
					return false, true
				}
				err := l.raft.Apply([]byte("load"), ct).Error()
				return err == nil, err == hraft.ErrNotLeader
			}

			stop := make(chan struct{})
			var wg sync.WaitGroup

			// Clients: closed loop, one write at a time, a failure becomes backlog work (the retry loop).
			for w := 0; w < conc; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := 0; i < maxW; i++ {
						select {
						case <-stop:
							return
						default:
						}
						t0 := time.Now()
						good, nl := write()
						d := time.Since(t0).Milliseconds()
						mu.Lock()
						attempts++
						lat = append(lat, d)
						switch {
						case good:
							ok++
						case nl:
							notLeader++
							enqueue()
						default:
							timeouts++
							enqueue()
						}
						mu.Unlock()
					}
				}()
			}

			// Retry pool: drains the backlog. Offered load = clients + this, which is the feedback term.
			for w := 0; w < conc; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						case <-time.After(5 * time.Millisecond):
						}
						mu.Lock()
						if pending == 0 {
							mu.Unlock()
							continue
						}
						pending--
						retries++
						mu.Unlock()
						if good, _ := write(); good {
							mu.Lock()
							ok++
							mu.Unlock()
						} else {
							mu.Lock()
							enqueue()
							mu.Unlock()
						}
					}
				}()
			}

			wg.Add(1)
			go func() {
				defer wg.Done()
				budget := envInt("LD_XFERS", 4)
				succeeded := 0
				for succeeded < budget {
					select {
					case <-stop:
						return
					default:
					}
					l := leaderOf(s)
					if l == nil {
						time.Sleep(5 * time.Millisecond)
						continue
					}
					mu.Lock()
					transfers++
					mu.Unlock()
					if err := l.raft.LeadershipTransfer().Error(); err == nil {
						succeeded++
					} else {
						mu.Lock()
						xferErr++
						mu.Unlock()
					}
					select {
					case <-stop:
						return
					case <-time.After(xfer):
					}
				}
				<-stop
			}()

			time.Sleep(dur)
			close(stop)
			wg.Wait()
			leaderless := tracker.stop()
			s.CloseGate()

			mu.Lock()
			defer mu.Unlock()
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			p := func(q float64) int64 {
				if len(lat) == 0 {
					return 0
				}
				return lat[int(q*float64(len(lat)-1))]
			}
			achieved := int(float64(ok) / (float64(dur) / float64(time.Second)))
			rt.Logf("LOAD cell=%s link_ms=%d conc=%d dups=%d xfer_ms=%d rate=%d achieved=%d/s attempts=%d ok=%d timeout=%d not_leader=%d retries=%d backlog=%d max_backlog=%d dropped=%d transfers=%d xfer_err=%d leaderless_ms=%d p50=%d p99=%d",
				cell, link, conc, dups, int(xfer/time.Millisecond), rate, achieved, attempts, ok, timeouts, notLeader,
				retries, pending, maxPending, dropped, transfers, xferErr, leaderless, p(0.50), p(0.99))
			return nil
		},
		Checks:   func(s *System) []runner.Verdict { return s.Checks() },
		Stop:     func(rt *testing.T, s *System) { s.Stop(rt) },
		Describe: func(s *System) string { return s.Describe() },
	})
}
