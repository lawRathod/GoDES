package temporal

import (
	"go.temporal.io/sdk/worker"
)

const workloadBystander = "bystander"

// Workload is one behaviour the bench can run, and the whole extension point: a workflow function, the arguments the world gives it, and how to register it.
type Workload struct {
	// Name is the registry key the seed draws and a pin names.
	Name string
	// Workflow is the function started once per arrival.
	Workflow any
	Args     func(cfg Config, run RunInfo, i int) []any
	// Register registers the workflow and its activities on the worker.
	Register    func(worker.Registry)
	ReportsOpMs bool
}

// RunInfo is what a workload needs to know about the run it belongs to.
type RunInfo struct {
	// Seed is the run's seed: the program and the pacing are functions of it.
	Seed int64
	// Token identifies this run's evidence, so a late write from a previous run's
	// activity cannot land in this run's ledger.
	Token string
}

// workloadRegistry is the drawable set. Order is the draw's order, so it is part of the
// world's contract: appending is safe, reordering renumbers every seed's draw.
var workloadRegistry = []Workload{
	{
		Name:        "program",
		ReportsOpMs: true,
		Workflow:    ProgramWorkflow,
		Args: func(cfg Config, run RunInfo, i int) []any {
			return []any{generateProgram(
				programSubstream(run.Seed, i), cfg.Vocabulary, cfg.OpsPerWorkflow, cfg.ActivityMs),
				cfg.ScheduleToStartMs, cfg.ScheduleToCloseMs, cfg.StartToCloseMs}
		},
		Register: registerProgram,
	},
	{
		Name:        "heartbeat",
		ReportsOpMs: true,
		Workflow:    HeartbeatWorkflow,
		Args: func(cfg Config, run RunInfo, _ int) []any {
			return []any{run.Token, cfg.ActivityMs, heartbeatEveryMs(cfg), cfg.HeartbeatTimeoutMs}
		},
		Register: registerHeartbeat,
	},
	{
		Name:        "bystander",
		ReportsOpMs: true,
		Workflow:    BystanderWorkflow,
		Args: func(cfg Config, run RunInfo, i int) []any {
			return []any{run.Token, i < cfg.BystanderHeartbeats, cfg.ActivityMs, cfg.bystanderHeartbeatEvery(),
				cfg.HeartbeatTimeoutMs, cfg.ScheduleToStartMs, cfg.HeartbeatBlackoutAtMs, cfg.HeartbeatBlackoutMs}
		},
		Register: registerBystander,
	},
	{
		Name:        "charge",
		ReportsOpMs: true,
		Workflow:    ChargeWorkflow,
		Args: func(cfg Config, run RunInfo, _ int) []any {
			return []any{run.Token, cfg.ActivityMs, cfg.ScheduleToStartMs, cfg.ScheduleToCloseMs, cfg.R2Attempts, cfg.R2SleepMs}
		},
		Register: registerCharge,
	},
	{
		Name:        "fanout",
		ReportsOpMs: false,
		Workflow:    FanoutWorkflow,
		Args: func(cfg Config, run RunInfo, i int) []any {
			// 2-4 children, and each child's activity is the world's declared duration.
			return []any{pickI64(fanoutSubstream(run.Seed, i), 2, 3, 4), cfg.ActivityMs, cfg.ScheduleToStartMs}
		},
		Register: registerFanout,
	},
	{
		Name:     "poison",
		Workflow: PoisonWorkflow,
		Args:     func(cfg Config, run RunInfo, i int) []any { return nil },
		Register: registerPoison,
	},
	{
		Name:        "nested",
		ReportsOpMs: false,
		Workflow:    NestedWorkflow,
		Args: func(cfg Config, run RunInfo, i int) []any {
			return []any{int64(2), int64(2), cfg.ActivityMs, cfg.ScheduleToStartMs}
		},
		Register: registerNested,
	},
	{
		Name:        "timer",
		ReportsOpMs: true,
		Workflow:    TimerWorkflow,
		Args: func(cfg Config, _ RunInfo, _ int) []any {
			return []any{cfg.ActivityMs, cfg.OpsPerWorkflow}
		},
		Register: registerTimer,
	},
	{
		// One activity per workflow, and that activity is one call to the downstream service. The variant
		// decides whether that call honours the activity's cancellation -- the entire difference under test.
		Name:        workloadDownstream,
		ReportsOpMs: true,
		Workflow:    DownstreamWorkflow,
		Args: func(cfg Config, run RunInfo, _ int) []any {
			w := cfg.Downstream.withDefaults()
			return []any{run.Token, w.Variant, cfg.downstreamStcMs(), w.MaxAttempts}
		},
		Register: registerDownstream,
	},
}

// workloadNames is the registry's names, in registry order.
func workloadNames() []string {
	out := make([]string, 0, len(workloadRegistry))
	for _, w := range workloadRegistry {
		out = append(out, w.Name)
	}
	return out
}

// lookupWorkload finds a registry entry by name.
func lookupWorkload(name string) (Workload, bool) {
	for _, w := range workloadRegistry {
		if w.Name == name {
			return w, true
		}
	}
	return Workload{}, false
}
