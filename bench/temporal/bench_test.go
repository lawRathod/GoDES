//go:build integration && (dstnet || dstseam)

package temporal

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// TestBench is this bench's drawn arm: the seed chooses the load, and the run is bounded by a clock rather than by a workload size.
func TestBench(t *testing.T) {
	runner.Run(t, benchFor("temporal", nil))
}

// TestBenchPinned is the narrow-intent arm: every axis fixed, including the behaviour.
func TestBenchPinned(t *testing.T) {
	workload := "charge"
	every, activity := int64(20), int64(10)
	runner.Run(t, benchFor("temporal-pinned", &Pins{
		Workload:   &workload,
		EveryMs:    &every,
		ActivityMs: &activity,
	}))
}

func TestBenchDeadlineCollapse(t *testing.T) {
	if runner.Getenv(PinsEnv) == "" {
		t.Skipf("%s is unset: a finding arm has to be asked for, e.g. %s=\"workload=charge,every_ms=100,"+
			"activity_ms=200,act_conc=5,wft_timeout_ms=10000,restart=5000/15000,s2s_ms=1000\"", PinsEnv, PinsEnv)
	}
	fixed, err := PinsFromEnv(runner.Getenv)
	if err != nil {
		t.Fatalf("%v", err)
	}
	conc, wft := 5, int64(10000)
	fixed = deadlineCollapsePins(fixed)
	if fixed.ActivityConcurrency == nil {
		fixed.ActivityConcurrency = &conc
	}
	fixed.WorkflowTaskTimeoutMs = &wft
	b := benchFor("temporal", &fixed)
	b.Exp = "deadline-collapse-2026-11-03"
	b.Units = map[string]string{
		"task_rate": "count/ms",
		"backlog":   "count",
		"pending":   "count",
		"started":   "count",
		"completed": "count",
	}
	runner.Run(t, b)
}

// deadlineCollapsePins applies the arm's fixed knobs; a pinned every_ms wins because λ is the axis.
func deadlineCollapsePins(fixed Pins) Pins {
	workload, every, activity := "charge", int64(100), int64(200)
	fixed.Workload, fixed.ActivityMs = &workload, &activity
	if fixed.EveryMs == nil {
		fixed.EveryMs = &every
	}
	return fixed
}

func TestDeadlineCollapseKeepsPinnedEvery(t *testing.T) {
	every := int64(100)
	got := deadlineCollapsePins(Pins{EveryMs: &every})
	if got.EveryMs == nil || *got.EveryMs != every {
		t.Fatalf("every_ms=%v after the arm, want %d", got.EveryMs, every)
	}
}

func TestBenchImpatientCaller(t *testing.T) {
	if runner.Getenv(PinsEnv) == "" {
		t.Skipf("%s is unset: the R5 arm has to be asked for", PinsEnv)
	}
	expect := runner.Getenv("TEMPORAL_R5_EXPECT")
	if expect == "" {
		t.Fatalf("TEMPORAL_R5_EXPECT must name what this cell asserts: control|timeout|reuse|kill")
	}
	fixed, err := PinsFromEnv(runner.Getenv)
	if err != nil {
		t.Fatalf("%v", err)
	}
	b := benchFor("temporal", &fixed)
	b.Exp = "r5-impatient-caller-2026-11-09"
	baseChecks := b.Checks
	b.Checks = func(s *System) []runner.Verdict {
		return append(baseChecks(s), r5Verdict(s, expect))
	}
	runner.Run(t, b)
}

// r5Verdict is the arm's own check: it reads the caller's counters rather than the record, because
// the runner's Checks run while the system is still up (Details comes later).
func r5Verdict(s *System, expect string) runner.Verdict {
	name := "caller_arm_" + expect
	s.callerMu.Lock()
	resubmissions := s.callerResubmissions
	rejected := s.callerRejected
	killed := s.callerKilled
	s.callerMu.Unlock()
	fail := func(format string, args ...any) runner.Verdict {
		return runner.Verdict{Name: name, State: runner.Fail, Detail: fmt.Sprintf(format, args...)}
	}
	switch expect {
	case "control":
		if resubmissions == 0 {
			return runner.Verdict{Name: name, State: runner.Pass, Detail: "no resubmission: the wait outlasted the work"}
		}
		return fail("%d resubmissions with the timeout above the work", resubmissions)
	case "timeout":
		if resubmissions > 0 {
			return runner.Verdict{Name: name, State: runner.Pass, Detail: fmt.Sprintf("%d resubmissions", resubmissions)}
		}
		return fail("no resubmission: the arm did not fire")
	case "reuse":
		if rejected > 0 {
			return runner.Verdict{Name: name, State: runner.Pass, Detail: fmt.Sprintf("%d id reuses refused", rejected)}
		}
		return fail("no refused start: an id-reuse world must be refused as already started")
	case "kill":
		if resubmissions > 0 && killed > 0 {
			return runner.Verdict{Name: name, State: runner.Pass,
				Detail: fmt.Sprintf("%d resubmissions, %d chains stopped by the kill switch", resubmissions, killed)}
		}
		return fail("%d resubmissions, %d killed: want both non-zero", resubmissions, killed)
	default:
		return runner.Verdict{Name: name, State: runner.Na, Detail: "unknown TEMPORAL_R5_EXPECT " + expect}
	}
}

// benchEnv is every host variable this bench reads before Run. The runner
// captures these values outside the synctest bubble, records them in the row's
// inputs, and replay restores exactly them: a cell pinned with TEMPORAL_PINS or
// a longer run window does not depend on the shell that recorded it. A read
// that is missing here fails the run rather than writing an unreplayable row.
var benchEnv = []string{
	"TEMPORAL_ARRIVAL",
	"TEMPORAL_BUDGET_MS",
	"TEMPORAL_DRAIN_MS",
	"TEMPORAL_DUMP_HISTORY",
	"TEMPORAL_DUMP_METRICS",
	"TEMPORAL_DUMP_OPENERS",
	"TEMPORAL_PINS",
	"TEMPORAL_R5_EXPECT",
	"TEMPORAL_RUN_MS",
	"TEMPORAL_SAMPLE_MS",
	"TEMPORAL_STORE_SETTLE_MS",
	"TEMPORAL_ZOMBIE_EXP",
}

// benchFor builds the declaration for one arm.
func benchFor(name string, pins *Pins) runner.Bench[*System] {
	envPins, pinErr := PinsFromEnv(runner.Getenv)
	// The instrument's windows are read here, before the runner enters its synctest bubble: inside
	// the bubble runner.Getenv is the node's environment, which is empty for the harness.
	runMs, drainMs, sampleMs, settleMs := windowEnv()
	world := func(seed int64) Config {
		cfg := SampleConfig(seed)
		cfg.RunMs, cfg.DrainMs = runMs, drainMs
		cfg.SampleMs, cfg.StoreSettleMs = sampleMs, settleMs
		cfg.Pins = envPins
		cfg = cfg.WithPins()
		if pins != nil {
			cfg.Pins = *pins
			cfg = cfg.WithPins()
		}
		return cfg
	}
	return runner.Bench[*System]{
		Name:  name,
		Env:   benchEnv,
		Seeds: []int64{1},
		// The wall bound is headroom, not the world's length: a drawn world on
		// one P can take minutes of real time to advance its 15 s of virtual
		// time, and the budget only has to end a genuinely stuck bubble.
		Budget:  5 * time.Minute,
		Horizon: time.Duration(runMs+drainMs) * time.Millisecond,
		Phases: func(s *System) []runner.Phase {
			out := []runner.Phase{
				{Name: "offering", StartMs: 0, EndMs: s.cfg.runWindowMs()},
				{Name: "drain", StartMs: s.cfg.runWindowMs(), EndMs: s.cfg.runWindowMs() + s.cfg.drainWindowMs()},
			}
			for i, r := range s.cfg.Restarts {
				out = append(out, runner.Phase{
					Name:    "worker-down-" + strconv.Itoa(i+1),
					StartMs: r.AtMs,
					EndMs:   r.AtMs + r.PauseMs,
				})
			}
			return out
		},
		RequiresNet:         true,
		OneBubblePerProcess: true,
		StreamDrop:          true,
		Settle:              500 * time.Millisecond,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			if pinErr != nil {
				rt.Fatalf("%v", pinErr)
			}
			return Build(rt, e, world(e.Seed))
		},
		Drive:   func(rt *testing.T, s *System) error { return s.Drive(rt) },
		Checks:  func(s *System) []runner.Verdict { return s.Checks() },
		Stop:    func(rt *testing.T, s *System) { s.Stop(rt) },
		World:   func(seed int64) any { return world(seed) },
		Details: func(s *System) any { return s.Summary() },
		// The state series, judged by the runner's regime channel under its own verdict.
		// The drain is excluded by Samples itself; see state.go.
		Samples: func(s *System) []runner.Sample { return s.Samples() },
		Deadlines: func(s *System) map[string]int {
			return map[string]int{
				"offering":              int(s.cfg.runWindowMs()),
				"drain":                 int(s.cfg.drainWindowMs()),
				"start_timeout":         startTimeoutMs,
				"workflow_task_timeout": int(s.cfg.workflowTaskTimeoutMs()),
			}
		},
		Envelope: func(s *System) string { return s.cfg.String() },
		Describe: func(s *System) string { return s.Describe() },
	}
}

func TestBenchBystander(t *testing.T) {
	if runner.Getenv("GODES_EXPERIMENT") != "bystander" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=bystander (mixed heartbeat/simple worker)")
	}
	fixed, err := PinsFromEnv(runner.Getenv)
	if err != nil {
		t.Fatalf("%v", err)
	}
	workload := workloadBystander
	every, activity, conc, runs := int64(2000), int64(16000), 8, 8
	wft, hbTimeout, s2s, hbCount := int64(10000), int64(1000), int64(1000), 2
	bystanderEvery, blackoutAt, blackoutMs := int64(500), int64(0), int64(15000)
	fixed.Workload = &workload
	if fixed.EveryMs == nil {
		fixed.EveryMs = &every
	}
	if fixed.ActivityMs == nil {
		fixed.ActivityMs = &activity
	}
	if fixed.MaxRuns == nil {
		fixed.MaxRuns = &runs
	}
	if fixed.WorkflowTaskTimeoutMs == nil {
		fixed.WorkflowTaskTimeoutMs = &wft
	}
	if fixed.ActivityConcurrency == nil {
		fixed.ActivityConcurrency = &conc
	}
	if fixed.HeartbeatTimeoutMs == nil {
		fixed.HeartbeatTimeoutMs = &hbTimeout
	}
	if fixed.ScheduleToStartMs == nil {
		fixed.ScheduleToStartMs = &s2s
	}
	if fixed.BystanderHeartbeats == nil {
		fixed.BystanderHeartbeats = &hbCount
	}
	if fixed.HeartbeatBlackoutAtMs == nil {
		fixed.HeartbeatBlackoutAtMs = &blackoutAt
	}
	if fixed.HeartbeatBlackoutMs == nil {
		fixed.HeartbeatBlackoutMs = &blackoutMs
	}
	if fixed.BystanderHeartbeatEveryMs == nil {
		fixed.BystanderHeartbeatEveryMs = &bystanderEvery
	}
	fixed.NoRestarts = true
	b := benchFor("temporal", &fixed)
	b.Exp = "bystander-heartbeat-2026-12-01"
	b.Budget = 8 * time.Minute
	base := b.Checks
	b.Checks = func(s *System) []runner.Verdict {
		return append(base(s), s.bystanderCheck())
	}
	// The blackout is the episode the result is read against.
	b.PushWindow = func(s *System) runner.RegimeWindow {
		return runner.RegimeWindow{StartMs: s.cfg.HeartbeatBlackoutAtMs,
			EndMs: s.cfg.HeartbeatBlackoutAtMs + s.cfg.HeartbeatBlackoutMs}
	}
	b.Units = map[string]string{
		"task_rate": "count/ms",
		"backlog":   "count",
		"pending":   "count",
		"started":   "count",
		"completed": "count",
	}
	runner.Run(t, b)
}

func TestBenchZombie(t *testing.T) {
	runner.Run(t, zombieBench(t))
}

// zombieBench is the zombie-activity arm's whole declaration, so an evaluation
// cell can take the same world and add a fault to it without restating the
// arm's premises.
func zombieBench(t *testing.T) runner.Bench[*System] {
	t.Helper()
	if runner.Getenv(PinsEnv) == "" {
		t.Skipf("%s is unset: the zombie-activity arm has to be asked for, e.g. %s=\"workload=downstream,"+
			"every_ms=208,act_conc=16,stc_ms=2600,ds_c=14,ds_l0_ms=2000,ds_slow_at_ms=30000,ds_slow_ms=15000\"",
			PinsEnv, PinsEnv)
	}
	fixed, err := PinsFromEnv(runner.Getenv)
	if err != nil {
		t.Fatalf("%v", err)
	}
	// λ is the CALLER's axis (`every_ms`), so the arm refuses to invent one: a drawn cadence would make the
	// cell a different load from the one its name claims. The premises are the world's shape, not its load.
	if fixed.EveryMs == nil {
		t.Fatalf("the arm requires every_ms: λ is the axis under study, so the caller states it")
	}
	workload, activity := workloadDownstream, int64(8000)
	conc, stc, wft := 16, int64(defaultDownstreamStcMs), int64(10000)
	fixed.Workload, fixed.ActivityMs = &workload, &activity
	if fixed.ActivityConcurrency == nil {
		fixed.ActivityConcurrency = &conc
	}
	fixed.WorkflowTaskTimeoutMs = &wft
	if fixed.StartToCloseMs == nil {
		fixed.StartToCloseMs = &stc
	}
	fixed.NoRestarts = true
	b := benchFor("temporal", &fixed)
	b.Exp = "zombie-activities-2026-11-10"
	if e := runner.Getenv("TEMPORAL_ZOMBIE_EXP"); e != "" {
		// The cell's own name in the canonical tree, so the reply's cell -> path table needs no join.
		b.Exp = e
	}
	// One seed is one cell, and a cell can be a 690 s virtual world (T_trig 60 s). The budget is the WALL bound:
	// a wedged bubble cannot advance virtual time, so only a real timer ends it.
	b.Budget = 5 * time.Minute
	if v := runner.Getenv("TEMPORAL_BUDGET_MS"); v != "" {
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil && ms > 0 {
			b.Budget = time.Duration(ms) * time.Millisecond
		}
	}
	// The push is the trigger window, stated by the world rather than derived from a fault schedule: the
	// question is what the state does AFTER the service is fast again.
	b.PushWindow = func(s *System) runner.RegimeWindow {
		w := s.cfg.Downstream.withDefaults()
		if w.SlowAtMs <= 0 {
			return runner.RegimeWindow{}
		}
		return runner.RegimeWindow{StartMs: w.SlowAtMs, EndMs: w.SlowAtMs + w.SlowMs}
	}
	b.Phases = func(s *System) []runner.Phase {
		out := []runner.Phase{
			{Name: "offering", StartMs: 0, EndMs: s.cfg.runWindowMs()},
			{Name: "drain", StartMs: s.cfg.runWindowMs(), EndMs: s.cfg.runWindowMs() + s.cfg.drainWindowMs()},
		}
		w := s.cfg.Downstream.withDefaults()
		if w.SlowAtMs > 0 {
			out = append(out, runner.Phase{Name: "slowdown", StartMs: w.SlowAtMs, EndMs: w.SlowAtMs + w.SlowMs})
		}
		return out
	}
	b.Story = []runner.StoryLane{
		{Name: "offered", Rate: true},
		{Name: "goodput", Rate: true},
		{Name: "downstream_inflight"},
		{Name: "zombie_slots"},
		{Name: "attempts", Rate: true},
		{Name: "downstream_p99_ms"},
	}
	// What each sampled measure is IN. The counters are counts; the two percentiles are service times.
	b.Units = map[string]string{
		"task_rate":           "count/ms",
		"backlog":             "count",
		"pending":             "count",
		"started":             "count",
		"completed":           "count",
		"goodput":             "count",
		"offered":             "count",
		"attempts":            "count",
		"throughput":          "count",
		"zombie_slots":        "count",
		"downstream_inflight": "count",
		"downstream_p50_ms":   "ms",
		"downstream_p99_ms":   "ms",
	}
	return b
}
