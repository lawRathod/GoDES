package etcd

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/bench/etcd/storm"
	"github.com/lawRathod/GoDES/runner"
)

func TestRecovery(t *testing.T) {
	if runner.Getenv("GODES_EXPERIMENT") != "recovery-bench" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=recovery-bench (it measures, it asserts nothing beyond its own check)")
	}
	runner.Run(t, runner.Bench[*System]{
		Name: "etcd", Exp: fmt.Sprintf("recovery-%s-q%d", recoveryArm(), envInt("DST_QUEUE", 1500)),
		Seeds:       []int64{1},
		Budget:      5 * time.Minute,
		RequiresNet: true,
		FileCost:    SampleConfig(0).FileCost(),
		Horizon:     time.Duration(envInt("DST_STORM", 10)*1000) * time.Millisecond, // the plan's length in VIRTUAL ms
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
		World:   func(seed int64) any { return SampleConfig(seed) },
		Details: func(s *System) any { return s.recoveryReport() },
		Drive:   func(rt *testing.T, s *System) error { return s.RunRecovery() },
		Checks:  func(s *System) []runner.Verdict { return s.RecoveryChecks() },
		// The plan: the recovery marks its three phase boundaries on the run's virtual clock, so the record
		// carries WHEN each happened rather than leaving a reader to infer it from a log.
		Script: func(s *System) ([]runner.Step, error) { return s.RecoveryPlan() },
		Stop:   func(rt *testing.T, s *System) { s.Stop(rt) },
		Envelope: func(s *System) string {
			return s.cfg.String() + " storm=" + s.stormPolicy()
		},
		Monitor: func(s *System) string { return s.Monitor() },
		// The reversal is a TIME claim ("NOSPACE came back 500 ms after the release"), so it needs a series,
		// not just two scalars. Sampled at each phase boundary by RunRecovery.
		Samples: func(s *System) []runner.Sample { return s.recoverySamples },
		Units: map[string]string{
			"alloc_bytes":  "bytes",
			"in_use_bytes": "bytes",
			"alarm":        "0/1",
			"attempts":     "count",
		},
		// The cell's own timings, as EFFECTIVE values: how long the workload is held, how long the storm runs.
		Deadlines: func(s *System) map[string]int {
			return map[string]int{
				"hold":      envInt("DST_HOLD", 3) * 1000,
				"storm":     envInt("DST_STORM", 10) * 1000,
				"hold_rate": envInt("DST_HOLD_EVERY_MS", 20),
			}
		},
	})
}

func recoveryArm() string {
	if v := runner.Getenv("DST_STORM_RETRY"); v != "" {
		return v
	}
	return "sync"
}

func durationMs(seconds int) time.Duration { return time.Duration(seconds) * time.Second }

// RunRecovery is the cell: fill past the quota, recover the member the way the runbook says, then release a bounded backlog under the arm's retry discipline.
func (s *System) RunRecovery() error {
	cfg := storm.Config{
		Policy:     storm.Policy(s.stormPolicy()),
		Workers:    envInt("DST_WORKERS", 8),
		Queue:      envInt("DST_QUEUE", 1500),
		ValueBytes: envInt("DST_VALUE", 4096),
		StormFor:   durationMs(envInt("DST_STORM", 10)),
		// A live workload arriving at the read-only member BEFORE any recovery, so the cell can say what the
		// member did on its own (nothing, if the latch holds).
		HoldFor:   durationMs(envInt("DST_HOLD", 3)),
		HoldEvery: time.Duration(envInt("DST_HOLD_EVERY_MS", 20)) * time.Millisecond,
		// The bucket is the storm's sampling grid; V3 (brief 01b) needs it finer than 250 ms to locate the
		// re-latch instant inside a bucket, so it is a knob rather than a constant.
		Bucket: time.Duration(envInt("DST_BUCKET_MS", 250)) * time.Millisecond,
		Seed:   s.cfg.seedForStorm(),
	}
	rep := storm.Run(context.Background(), s.cli, s.endpoint(), cfg)
	s.stormReport = &rep
	// One sample per phase, so the record carries WHEN the member was read-only, when it recovered, and when
	// the alarm came back -- the time claim this cell exists to make.
	s.samplePhase("after-fill", rep.Recovery.AllocBefore, rep.Recovery.InUseBefore, len(rep.Recovery.AlarmsBefore) > 0, rep.HoldAttempts)
	s.samplePhase("after-hold", rep.HoldAllocLast, rep.Recovery.InUseBefore, len(rep.HoldAlarmLast) > 0, rep.HoldAttempts)
	s.samplePhase("after-recovery", rep.Recovery.AllocAfter, rep.Recovery.InUseAfter, len(rep.Recovery.AlarmsAfter) > 0, 0)
	s.samplePhase("after-release", rep.Recovery.AllocAfter, rep.Recovery.InUseAfter, rep.AlarmReRaised, len(rep.Lats))
	// The member is read-only again if the release re-crossed the quota; read the alarm from the node itself so
	// the record has the system's own statement rather than the client's.
	s.alarms = nil
	s.alarmRead = false
	s.readAlarms(context.Background())
	s.ran = true
	s.obs = s.assemble()
	return nil
}

// RecoveryPlan is the stimulus plan: three non-blocking marks. Nothing here blocks, because a blocking step
// stalls the bubble (director.go's contract); the work lives in Drive.
func (s *System) RecoveryPlan() ([]runner.Step, error) {
	return []runner.Step{
		{At: 0, Do: func() { s.mark("fill") }},
		{At: time.Millisecond, Do: func() { s.mark("recover") }},
		{At: 2 * time.Millisecond, Do: func() { s.mark("release") }},
	}, nil
}

// RecoveryChecks are the invariants this cell can state: the release either left the member read-only again
// (the reversal) or it did not. A check that only recuses would be worse than none.
func (s *System) RecoveryChecks() []runner.Verdict {
	if s.stormReport == nil {
		return []runner.Verdict{{Name: "recovered_member_stays_readable", State: runner.Na,
			Detail: "the storm never ran, so nothing is known about the state it left"}}
	}
	if s.stormReport.AlarmReRaised {
		return []runner.Verdict{{Name: "recovered_member_stays_readable", State: runner.Fail,
			Detail: fmt.Sprintf("the released backlog re-raised NOSPACE %d ms after the recovery (alloc=%d in_use=%d)",
				s.stormReport.ReRaisedAtMs, s.stormReport.Recovery.AllocAfter, s.stormReport.Recovery.InUseAfter)}}
	}
	return []runner.Verdict{{Name: "recovered_member_stays_readable", State: runner.Pass,
		Detail: fmt.Sprintf("alarm stayed clear through %d attempt(s)", len(s.stormReport.Lats))}}
}

func (s *System) mark(phase string) { s.marks = append(s.marks, phase) }

func (s *System) stormPolicy() string {
	if v := runner.Getenv("DST_STORM_RETRY"); v != "" {
		return v
	}
	return "sync"
}
