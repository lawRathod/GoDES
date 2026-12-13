//go:build dstseam

package kvstore

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// TestBench is the whole of the example's runner entry point. Every other
// test in this package is a unit test or the godes.Run variant.
func TestBench(t *testing.T) {
	fault := faultSelection()
	nf := nodeFaults(fault)
	runner.Run(t, runner.Bench[*System]{
		Name:        "kvstore",
		Seeds:       []int64{1},
		Budget:      30 * time.Second,
		RequiresNet: true,
		Determinism: false,
		NodeNames:   Names[:],
		NodeFaults:  nf,
		NodeControl: func(s *System) map[string]runner.NodeControl { return s.NodeControl() },
		// KVSTORE_FAULT is a host selector for the node-fault cell. Pins win;
		// declaring it here makes the value part of the row and restores it on
		// replay.
		Env: []string{"KVSTORE_FAULT"},
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			cfg := SampleConfig(e.Seed)
			cfg.Fault = fault
			return Build(rt, e, e.Seed, cfg)
		},
		// The record's world is how the world is reported and pinned, so a
		// configuration that fails bring-up is still a row.
		World: func(seed int64) any {
			cfg := SampleConfig(seed)
			cfg.Fault = fault
			return cfg
		},
		Drive:      func(rt *testing.T, s *System) error { return s.Drive() },
		Checks:     func(s *System) []runner.Verdict { return s.Checks() },
		Details:    func(s *System) any { return s.Details() },
		Envelope:   func(s *System) string { return s.Envelope() },
		Describe:   func(s *System) string { return s.Describe() },
		Samples:    func(s *System) []runner.Sample { return s.Samples() },
		Phases:     func(s *System) []runner.Phase { return s.Phases() },
		PushWindow: func(s *System) runner.RegimeWindow { return s.PushWindow() },
		Tolerance: func(s *System) runner.RegimeTolerance {
			return runner.RegimeTolerance{Abs: 1, Rel: 0.10}
		},
		// The compact story panel: open-loop demand, useful completions, the
		// client backlog, retry pressure, tail latency and how many nodes
		// currently believe they are leader.
		Story: []runner.StoryLane{
			{Name: "offered", Rate: true},
			{Name: "goodput", Rate: true},
			{Name: "backlog"},
			{Name: "retries", Rate: true},
			{Name: "queue_depth"},
			{Name: "queue_wait_p99_ms"},
			{Name: "expired_work", Rate: true},
			{Name: "applied", Rate: true},
			{Name: "p99_ms"},
			{Name: "leader"},
		},
		Units: map[string]string{
			"offered": "count", "goodput": "count", "backlog": "count",
			"retries": "count", "queue_depth": "count", "queue_wait_p99_ms": "ms",
			"expired_work": "count", "applied": "count", "p99_ms": "ms", "leader": "count",
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{
				"horizon":         s.cfg.HorizonMs,
				"offer_until":     s.cfg.OfferUntilMs,
				"request_ttl":     s.cfg.RequestTTLMs,
				"attempt_timeout": s.cfg.AttemptTimeoutMs,
				"election":        s.cfg.ElectionMs,
				"lease":           s.cfg.LeaseMs,
				"heartbeat":       s.cfg.HeartbeatMs,
			}
		},
		Stop: func(rt *testing.T, s *System) { s.Stop() },
	})
}

// faultSelection reads the one host selector this bench understands: the pin
// wins, then KVSTORE_FAULT, then the fixed default. The pin is already in the
// row's resolved pins; the env fallback is in the row's env.
func faultSelection() string {
	if ps, err := runner.Pins(); err == nil {
		for _, p := range ps {
			if p.Name == "fault" {
				return p.Value
			}
		}
	}
	if v := runner.Getenv("KVSTORE_FAULT"); v != "" {
		return v
	}
	return "none"
}

// nodeFaults maps the fault selector to the node-targeted schedule the runner
// installs before Build. A race or retry arm arms no fault at all: its trigger
// is the workload, not the network.
func nodeFaults(name string) []faults.Fault {
	switch name {
	case "crash":
		cfg := SampleConfig(1)
		start := time.Duration(cfg.CrashAtMs) * time.Millisecond
		end := start + time.Duration(cfg.CrashForMs)*time.Millisecond
		var out []faults.Fault
		for _, n := range Names {
			out = append(out, faults.Fault{
				Site: faults.SiteNode, Kind: faults.CrashHost, Node: n,
				Rate: 1000, Start: start, End: end,
			})
		}
		return out
	case "clock":
		return []faults.Fault{{
			Site: faults.SiteClock, Kind: faults.Skew, Node: "n2",
			Rate: 1000, Offset: time.Duration(SampleConfig(1).ClockOffsetMs) * time.Millisecond,
			// A step at the window's start; the offset persists, as a
			// settimeofday does.
			Start: 900 * time.Millisecond, End: 1000 * time.Millisecond,
		}}
	default:
		return nil
	}
}

// TestBenchStorm is the armed retry-storm cell. The pin that plants it is
// fixed here so `godes bench determinism -run '^TestBenchStorm$'` can select the
// cell without the determinism command needing pin flags (it has none).
func TestBenchStorm(t *testing.T) {
	runFixed(t, func(c *Config) {
		c.BugRetryBackoff = true
		c.BurstRequests = 100
	}, nil)
}

// TestBenchClock is the armed lease-clock cell: n2's wall clock steps forward
// while n1 still holds its lease. The correct lease reads the monotonic clock
// and ignores the step; the buggy one compares wall deadlines and lets n2 win
// an election before n1 has stopped serving.
func TestBenchClock(t *testing.T) {
	runFixed(t, func(c *Config) {
		c.Fault = "clock"
		c.BugLeaseClock = true
	}, nodeFaults("clock"))
}

// TestBenchCrash is the armed directory-fsync cell: every node's host crashes
// once. The fixed log's directory entry is durable; the buggy one skips that
// sync, so the acknowledged writes disappear with the crash.
func TestBenchCrash(t *testing.T) {
	runFixed(t, func(c *Config) {
		c.Fault = "crash"
		c.BugDirFsync = true
	}, nodeFaults("crash"))
}

// TestBenchClean is the same fixed world the armed cells use, with no bug and
// no node fault. It is the control for the determinism command.
func TestBenchClean(t *testing.T) {
	runFixed(t, func(c *Config) {}, nil)
}

// TestBenchBurst is the clean burst cell: the same overload that triggers the
// storm, with the backoff in place. The goodput check must pass.
func TestBenchBurst(t *testing.T) {
	runFixedCell(t, func(c *Config) {
		c.BurstRequests = 100
	}, nil, "", 0)
}

// TestBenchQueue is the armed zombie-queue cell: the burst fills the queue and
// the workers keep applying requests whose client deadline has passed. The
// fixed system drops them at dequeue; the zombie arm spends its capacity on
// them, so goodput collapses and stays down after the burst.
func TestBenchQueue(t *testing.T) {
	runFixed(t, func(c *Config) {
		c.BugQueueZombie = true
		c.BurstRequests = 800
	}, nil)
}

// TestBenchQueueStorm arms the zombie queue and the no-backoff retry bug
// together. The queue spends its capacity on expired work while the retry
// flood keeps refilling it, so both the work bound and recovery fail.
func TestBenchQueueStorm(t *testing.T) {
	runFixed(t, func(c *Config) {
		c.BugQueueZombie = true
		c.BugRetryBackoff = true
		c.BurstRequests = 800
	}, nil)
}

// TestBenchRace is the armed check-then-act cell. Its workload hedges every
// request, so two attempts for the same request can return together; the buggy
// finish has no lock between the check and the act.
func TestBenchRace(t *testing.T) {
	runFixedCell(t, func(c *Config) {
		c.BugRace = true
		c.HedgeMs = 5
	}, nil, "pct:2", 2000000)
}

// TestBenchRaceClean is the same hedged workload and PCT schedule with the
// lock in place. It is the control the race cell is compared against.
func TestBenchRaceClean(t *testing.T) {
	runFixedCell(t, func(c *Config) {
		// The same hedged workload the race cell uses, with the bug off.
		c.HedgeMs = 5
	}, nil, "pct:2", 2000000)
}

// runFixed is the bench entry for a cell with its world fixed in code. It is
// the same bench, the same checks and the same wiring; only the knobs differ.
func runFixed(t *testing.T, mutate func(*Config), nf []faults.Fault) {
	runFixedCell(t, mutate, nf, "", 0)
}

func runFixedCell(t *testing.T, mutate func(*Config), nf []faults.Fault, sched string, pctSteps int) {
	runner.Run(t, runner.Bench[*System]{
		Name:        "kvstore",
		Seeds:       []int64{1},
		Budget:      30 * time.Second,
		RequiresNet: true,
		Determinism: false,
		NodeNames:   Names[:],
		NodeFaults:  nf,
		Sched:       sched,
		PCTSteps:    pctSteps,
		NodeControl: func(s *System) map[string]runner.NodeControl { return s.NodeControl() },
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			cfg := SampleConfig(e.Seed)
			mutate(&cfg)
			cfg.applyBugDefaults()
			return Build(rt, e, e.Seed, cfg)
		},
		World: func(seed int64) any {
			cfg := SampleConfig(seed)
			mutate(&cfg)
			cfg.applyBugDefaults()
			return cfg
		},
		Drive:      func(rt *testing.T, s *System) error { return s.Drive() },
		Checks:     func(s *System) []runner.Verdict { return s.Checks() },
		Details:    func(s *System) any { return s.Details() },
		Envelope:   func(s *System) string { return s.Envelope() },
		Describe:   func(s *System) string { return s.Describe() },
		Samples:    func(s *System) []runner.Sample { return s.Samples() },
		Phases:     func(s *System) []runner.Phase { return s.Phases() },
		PushWindow: func(s *System) runner.RegimeWindow { return s.PushWindow() },
		Tolerance: func(s *System) runner.RegimeTolerance {
			return runner.RegimeTolerance{Abs: 1, Rel: 0.10}
		},
		Story: []runner.StoryLane{
			{Name: "offered", Rate: true},
			{Name: "goodput", Rate: true},
			{Name: "backlog"},
			{Name: "retries", Rate: true},
			{Name: "queue_depth"},
			{Name: "queue_wait_p99_ms"},
			{Name: "expired_work", Rate: true},
			{Name: "applied", Rate: true},
			{Name: "p99_ms"},
			{Name: "leader"},
		},
		Units: map[string]string{
			"offered": "count", "goodput": "count", "backlog": "count",
			"retries": "count", "queue_depth": "count", "queue_wait_p99_ms": "ms",
			"expired_work": "count", "applied": "count", "p99_ms": "ms", "leader": "count",
		},
		Deadlines: func(s *System) map[string]int {
			return map[string]int{
				"horizon": s.cfg.HorizonMs, "offer_until": s.cfg.OfferUntilMs,
				"request_ttl": s.cfg.RequestTTLMs, "attempt_timeout": s.cfg.AttemptTimeoutMs,
				"election": s.cfg.ElectionMs, "lease": s.cfg.LeaseMs,
				"heartbeat": s.cfg.HeartbeatMs,
			}
		},
		Stop: func(rt *testing.T, s *System) { s.Stop() },
	})
}
