package temporal

import (
	"context"
	"fmt"
	"time"

	"github.com/lawRathod/GoDES/seed"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// runEpoch is the RUN's start on the bubble's own clock, set by Drive before any arrival.
var runEpoch = time.Now()

// programSubstream is workflow i's own draw stream, so program i cannot move when the
// program of another workflow changes.
func programSubstream(runSeed int64, i int) seed.RNG {
	return seed.NewSubstreamRNG(uint64(runSeed), fmt.Sprintf("temporal.program.%d", i))
}

func ProgramWorkflow(ctx workflow.Context, prog []Op, s2sMs, s2cMs, stcMs int64) (int64, error) {
	opts := workflow.ActivityOptions{
		// Generous: this bench measures whether work finishes, not whether a timeout
		// fires. A world that wants a deadline sets one through Config.DynamicConfig.
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    10 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    50 * time.Millisecond,
			BackoffCoefficient: 1,
			MaximumAttempts:    3,
		},
	}
	if s2cMs > 0 {
		opts.ScheduleToCloseTimeout = time.Duration(s2cMs) * time.Millisecond
	}
	if s2sMs > 0 {
		opts.ScheduleToStartTimeout = time.Duration(s2sMs) * time.Millisecond
	}
	if stcMs > 0 {
		// The deadline that prices an activity lost with its worker: the server cannot see that the worker died,
		// so only this expiry reclaims the task.
		opts.StartToCloseTimeout = time.Duration(stcMs) * time.Millisecond
	}
	ctx = workflow.WithActivityOptions(ctx, opts)

	var worst int64
	for _, op := range prog {
		var measured int64
		switch op.Kind {
		case OpTimer:
			if err := workflow.Sleep(ctx, time.Duration(op.Ms)*time.Millisecond); err != nil {
				return worst, err
			}
		case OpFail:
			if err := workflow.ExecuteActivity(ctx, FailOnceActivity, op.Ms).Get(ctx, &measured); err != nil {
				return worst, err
			}
		default:
			if err := workflow.ExecuteActivity(ctx, SleepActivity, op.Ms).Get(ctx, &measured); err != nil {
				return worst, err
			}
		}
		if measured > worst {
			worst = measured
		}
	}
	return worst, nil
}

// SleepActivity occupies one activity slot for ms and reports how long it actually took.
func SleepActivity(ctx context.Context, ms int64) (int64, error) {
	start := time.Now()
	time.Sleep(time.Duration(ms) * time.Millisecond)
	return time.Since(start).Milliseconds(), nil
}

// FailOnceActivity fails on its first attempt and succeeds on the second, reading the
// attempt number the server gives it: a transient failure with no state to keep.
func FailOnceActivity(ctx context.Context, ms int64) (int64, error) {
	FailOnceCalls.Add(1)
	if activity.GetInfo(ctx).Attempt < 2 {
		FailOnceFails.Add(1)
		return 0, temporal.NewApplicationError("transient failure", "transient")
	}
	return SleepActivity(ctx, ms)
}

// registerProgram registers the generated-program behaviour.
func registerProgram(r worker.Registry) {
	r.RegisterWorkflow(ProgramWorkflow)
	r.RegisterActivity(SleepActivity)
	r.RegisterActivity(FailOnceActivity)
}

// HeartbeatWorkflow runs one long heartbeating activity.
func HeartbeatWorkflow(ctx workflow.Context, token string, activityMs, everyMs, hbTimeoutMs int64) (int64, error) {
	hb := time.Duration(3*everyMs) * time.Millisecond
	if hbTimeoutMs > 0 {
		hb = time.Duration(hbTimeoutMs) * time.Millisecond
	}
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    time.Duration(3*activityMs+5_000) * time.Millisecond,
		HeartbeatTimeout:       hb,
	})
	var out int64
	err := workflow.ExecuteActivity(ctx, HeartbeatActivity, token, activityMs, everyMs, 0, 0).Get(ctx, &out)
	return out, err
}

func HeartbeatActivity(ctx context.Context, token string, activityMs, everyMs, blackoutAtMs, blackoutMs int64) (int64, error) {
	info := activity.GetInfo(ctx)
	id := info.WorkflowExecution.ID
	ledger.execution(token, fmt.Sprintf("%s#%d", id, info.Attempt))
	ledger.charge(token, id)
	start := time.Now()
	defer func() {
		ledger.span(token, id, int(info.Attempt), start.Sub(runEpoch).Milliseconds(), time.Since(runEpoch).Milliseconds())
	}()
	for time.Since(start) < time.Duration(activityMs)*time.Millisecond {
		if blackoutMs <= 0 || !inBlackout(time.Since(runEpoch).Milliseconds(), blackoutAtMs, blackoutMs) {
			activity.RecordHeartbeat(ctx, activityMs)
		}
		time.Sleep(time.Duration(everyMs) * time.Millisecond)
	}
	return time.Since(start).Milliseconds(), nil
}

func BystanderWorkflow(ctx workflow.Context, token string, heartbeat bool, activityMs, everyMs,
	hbTimeoutMs, s2sMs, blackoutAtMs, blackoutMs int64) (int64, error) {
	startToClose := time.Duration(3*activityMs+5_000) * time.Millisecond
	if heartbeat {
		hb := time.Duration(3*everyMs) * time.Millisecond
		if hbTimeoutMs > 0 {
			hb = time.Duration(hbTimeoutMs) * time.Millisecond
		}
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			ScheduleToCloseTimeout: time.Minute,
			StartToCloseTimeout:    startToClose,
			HeartbeatTimeout:       hb,
		})
		var out int64
		err := workflow.ExecuteActivity(ctx, HeartbeatActivity, token, activityMs, everyMs,
			blackoutAtMs, blackoutMs).Get(ctx, &out)
		return out, err
	}
	// The simple branch: one activity, and the only deadline that matters is how long it may wait
	// for a slot. When the heartbeat branch fills the worker, this is the deadline that deletes it.
	opts := workflow.ActivityOptions{
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    startToClose,
	}
	if s2sMs > 0 {
		opts.ScheduleToStartTimeout = time.Duration(s2sMs) * time.Millisecond
	}
	ctx = workflow.WithActivityOptions(ctx, opts)
	var out int64
	err := workflow.ExecuteActivity(ctx, SleepActivity, activityMs).Get(ctx, &out)
	return out, err
}

// inBlackout reports whether a run-relative instant is inside [at, at+dur).
func inBlackout(nowMs, atMs, durMs int64) bool {
	return durMs > 0 && nowMs >= atMs && nowMs < atMs+durMs
}

func registerBystander(r worker.Registry) {
	r.RegisterWorkflow(BystanderWorkflow)
	r.RegisterActivity(HeartbeatActivity)
	r.RegisterActivity(SleepActivity)
}

// bystanderHeartbeatEvery is the cadence the bystander arm uses: its own pin when set, otherwise
// the ordinary heartbeat behaviour's activity/3.
func (c Config) bystanderHeartbeatEvery() int64 {
	if c.BystanderHeartbeatEveryMs > 0 {
		return c.BystanderHeartbeatEveryMs
	}
	return heartbeatEveryMs(c)
}

// heartbeatEveryMs is the cadence a heartbeat activity reports at: a third of its duration,
// floored, so a run sees several heartbeats and a lost one is visible before the timeout.
func heartbeatEveryMs(cfg Config) int64 {
	every := cfg.ActivityMs / 3
	if every < 10 {
		every = 10
	}
	return every
}

// registerHeartbeat registers the heartbeat behaviour.
func registerHeartbeat(r worker.Registry) {
	r.RegisterWorkflow(HeartbeatWorkflow)
	r.RegisterActivity(HeartbeatActivity)
}

// ChargeWorkflow runs one activity that applies a non-idempotent side effect.
func ChargeWorkflow(ctx workflow.Context, token string, activityMs, s2sMs, s2cMs int64, r2Attempts int, r2SleepMs int64) (int64, error) {
	opts := workflow.ActivityOptions{
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    time.Duration(3*activityMs+5_000) * time.Millisecond,
		RetryPolicy:            &temporal.RetryPolicy{MaximumAttempts: 1},
	}
	if s2cMs > 0 {
		// The enclosing deadline: it covers every attempt, so a value below the retry budget closes the
		// activity while a retry was still permitted.
		opts.ScheduleToCloseTimeout = time.Duration(s2cMs) * time.Millisecond
	}
	if s2sMs > 0 {
		opts.ScheduleToStartTimeout = time.Duration(s2sMs) * time.Millisecond
	}
	ctx = workflow.WithActivityOptions(ctx, opts)
	if r2Attempts < 1 {
		r2Attempts = 1
	}
	var out int64
	var err error
	for attempt := 1; attempt <= r2Attempts; attempt++ {
		if attempt > 1 && r2SleepMs > 0 {
			_ = workflow.Sleep(ctx, time.Duration(r2SleepMs)*time.Millisecond)
		}
		err = workflow.ExecuteActivity(ctx, ChargeActivity, token, activityMs).Get(ctx, &out)
		if err == nil {
			return out, nil
		}
	}
	return out, err
}

// ChargeActivity applies the side effect at the START of every execution, before it occupies the slot.
func ChargeActivity(ctx context.Context, token string, activityMs int64) (int64, error) {
	ledger.charge(token, activity.GetInfo(ctx).WorkflowExecution.ID)
	start := time.Now()
	time.Sleep(time.Duration(activityMs) * time.Millisecond)
	return time.Since(start).Milliseconds(), nil
}

// registerCharge registers the at-least-once behaviour.
func registerCharge(r worker.Registry) {
	r.RegisterWorkflow(ChargeWorkflow)
	r.RegisterActivity(ChargeActivity)
}

// PoisonWorkflow panics inside the workflow code on every attempt.
func PoisonWorkflow(ctx workflow.Context) (int64, error) {
	panic("poison pill: this workflow task fails on every attempt")
}

// registerPoison registers the poison-pill behaviour.
func registerPoison(r worker.Registry) {
	r.RegisterWorkflow(PoisonWorkflow)
}

// TimerWorkflow waits in the workflow and holds no worker slot, so a burst of timers
// raises in-flight work without raising service demand.
func TimerWorkflow(ctx workflow.Context, ms int64, ops int) (int64, error) {
	for i := 0; i < ops; i++ {
		if err := workflow.Sleep(ctx, time.Duration(ms)*time.Millisecond); err != nil {
			return 0, err
		}
	}
	return ms, nil
}

// registerTimer registers the timer behaviour.
func registerTimer(r worker.Registry) {
	r.RegisterWorkflow(TimerWorkflow)
}
