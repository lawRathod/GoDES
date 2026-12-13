package temporal

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
)

// The process topologies a run can choose (Config.Layout). The empty value is
// LayoutSingle: every world recorded before the axis existed has no layout
// field, and its envelope must stay byte-identical.
const (
	LayoutSingle = "single"
	LayoutMulti  = "multi"
)

// The run's shape. These are the instrument's bounds, not the world's: a seed draws
// the load, never how long the observation lasts.
const (
	// RunMs is how long arrivals are offered before the bench stops.
	RunMs   = 10_000
	DrainMs = 5_000
	// SampleEveryMs is the state sampling cadence during the drain. During the run the
	// cadence is the arrival cadence, because a sample is taken at every arrival.
	SampleEveryMs  = 100
	startTimeoutMs = 2_000
)

// runWindowMs and drainWindowMs are the instrument's two bounds for THIS process.
func runWindowMs() int64 { return windowMs("TEMPORAL_RUN_MS", RunMs) }

func drainWindowMs() int64 { return windowMs("TEMPORAL_DRAIN_MS", DrainMs) }

// sampleEveryMs is the state sampling cadence this process actually uses.
func sampleEveryMs() int64 { return windowMs("TEMPORAL_SAMPLE_MS", SampleEveryMs) }

// storeSettleMs is how long the bench waits before re-reading the durable store, so a residual row can be told apart from one the ack manager has not deleted yet.
func storeSettleMs() int64 { return windowMs("TEMPORAL_STORE_SETTLE_MS", 0) }

// windowMs parses one duration override, refusing a value that cannot be a window.
func windowMs(env string, def int64) int64 {
	v := runner.Getenv(env)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// windowEnv captures the instrument's four windows once. It must be called before the run enters
// its synctest bubble: inside the bubble runner.Getenv sees only the node's environment, which is empty
// for the harness, so a window read there would silently fall back to its default.
func windowEnv() (runMs, drainMs, sampleMs, settleMs int64) {
	return runWindowMs(), drainWindowMs(), sampleEveryMs(), storeSettleMs()
}

// Restart is one worker restart inside a run: the worker's process dies at AtMs and a new one starts PauseMs later, while the CALLER stays connected.
type Restart struct {
	AtMs int64
	// PauseMs is how long the queue has no worker at all.
	PauseMs int64
}

// String renders the episode, so it can travel in the world's identity.
func (r Restart) String() string {
	return fmt.Sprintf("worker_down_at_%dms_for_%dms", r.AtMs, r.PauseMs)
}

// WorkflowRetry is the SERVER-side retry policy this world gives every top-level workflow (arm R1).
type WorkflowRetry struct {
	MaximumAttempts   int32
	InitialIntervalMs int64
	Backoff           float64
	MaximumIntervalMs int64
}

// String renders the policy, so it can travel in the world's identity.
func (r WorkflowRetry) String() string {
	return fmt.Sprintf("wf_retry=%d/initial_%dms/backoff_%.1f", r.MaximumAttempts, r.InitialIntervalMs, r.Backoff)
}

type CapacityWindow struct {
	AtMs int64
	// DurMs is how long it lasts; the base capacity is restored at AtMs+DurMs.
	DurMs int64
	Pct   int
}

type DynamicWindow struct {
	AtMs int64
	Key  string
	// Value is the new value (int, bool, or a duration for a duration setting).
	Value any
}

// String renders the window, so it can travel in the world's identity.
func (w DynamicWindow) String() string {
	return fmt.Sprintf("dc_%s_at_%dms_to_%v", w.Key, w.AtMs, w.Value)
}

// DynamicWindows renders a whole schedule of live changes, in the order they run.
func DynamicWindows(ws []DynamicWindow) string {
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, w.String())
	}
	return strings.Join(parts, ";")
}

// PollerWindow is one episode in which the worker's TASK POLLER count is changed, without touching its execution slots.
type PollerWindow struct {
	AtMs int64
	// DurMs is how long it lasts; the base count is restored at AtMs+DurMs.
	DurMs int64
	// Pollers is the count in effect during the window (>= 1).
	Pollers int
}

// String renders the window, so it can travel in the world's identity.
func (w PollerWindow) String() string {
	return fmt.Sprintf("pollers_at_%dms_for_%dms_to_%d", w.AtMs, w.DurMs, w.Pollers)
}

// PollerWindows renders a whole schedule of ramps, in the order they run.
func PollerWindows(ws []PollerWindow) string {
	if len(ws) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, w.String())
	}
	return strings.Join(parts, ";")
}

// String renders the window, so it can travel in the world's identity.
func (w CapacityWindow) String() string {
	return fmt.Sprintf("capacity_at_%dms_for_%dms_at_%d_pct", w.AtMs, w.DurMs, w.Pct)
}

// scaledSlots is the activity-slot count a capacity window asks for: base × pct/100, floored.
func scaledSlots(base, pct int) int {
	if base <= 0 {
		return 0
	}
	if pct <= 0 {
		pct = 100
	}
	n := base * pct / 100
	if n < 1 {
		n = 1
	}
	return n
}

// CapacityWindows renders a whole schedule of windows, in the order they run.
func CapacityWindows(ws []CapacityWindow) string {
	if len(ws) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, w.String())
	}
	return strings.Join(parts, ";")
}

// Restarts renders a whole schedule of episodes, in the order they run.
func Restarts(rs []Restart) string {
	if len(rs) == 0 {
		return "worker_up"
	}
	parts := make([]string, 0, len(rs))
	for _, r := range rs {
		parts = append(parts, r.String())
	}
	return strings.Join(parts, "+")
}

// Pins fixes an axis the seed would otherwise draw. A pin is part of the world's
// identity, so a pinned run never shares a row with a drawn one.
type Pins struct {
	// Workload fixes which behaviour each workflow runs.
	Workload *string
	// Arrivals fixes the inter-arrival process (`const|poisson`); see Config.Arrivals.
	Arrivals *string
	// EveryMs fixes the inter-arrival cadence.
	EveryMs *int64
	// MaxRuns caps the number of workflows a run starts. Zero means the bench's own ceiling.
	MaxRuns *int
	// ActivityMs fixes how long one activity occupies a slot.
	ActivityMs *int64
	// OpsPerWorkflow fixes how many operations each generated program contains.
	OpsPerWorkflow *int
	Restarts       []Restart
	// NoRestarts says the world has NO worker episode, which also needs a pin: a third of the seeds draw one,
	// and an arm whose premise is "the worker stays up" would otherwise measure a restart on those seeds.
	NoRestarts bool
	// CapacityWindows scales the worker's activity slots for a window; see Config.CapacityWindows.
	CapacityWindows []CapacityWindow
	// PollerWindows stages the poller count for a window; see Config.PollerWindows.
	PollerWindows []PollerWindow
	// DynamicWindows changes dynamic-config keys mid-run; see Config.DynamicWindows.
	DynamicWindows []DynamicWindow
	// WorkflowRetry gives every top-level workflow a server-side retry policy (arm R1).
	WorkflowRetry *WorkflowRetry
	// RetryBackoffMs and RetryJitterPct space out the caller's generations (arm R3-backoff). Zero keeps the
	// caller's retries immediate.
	RetryBackoffMs int64
	// RetryPatienceMs is how long the caller waits at offering end for its failures to land (see Config).
	RetryPatienceMs   int64
	TransportSim      bool
	TransportReal     bool
	ScheduleEveryMs   int64
	ScheduleCatchupMs int64
	R2Attempts        int
	R2SleepMs         int64
	RetryJitterPct    int
	// WorkflowTaskTimeoutMs fixes the server's workflow-task timeout.
	WorkflowTaskTimeoutMs *int64
	// StoreOnDisk turns the durable store on for this world.
	StoreOnDisk bool
	// ServerRestart fixes the server restart episode.
	ServerRestart *ServerRestart
	// StartToCloseMs fixes the activities' start-to-close deadline; see Config.StartToCloseMs.
	StartToCloseMs *int64
	// StickyScheduleToStartMs fixes the worker's sticky schedule-to-start window; see
	// Config.StickyScheduleToStartMs.
	StickyScheduleToStartMs *int64
	HistoryShards           *int
	Dynamic                 map[string]any
	// ScheduleToCloseMs fixes the activity ScheduleToCloseTimeout; see Config.ScheduleToCloseMs.
	ScheduleToCloseMs *int64
	// HeartbeatTimeoutMs fixes the activity HeartbeatTimeout; see Config.HeartbeatTimeoutMs.
	HeartbeatTimeoutMs *int64
	// BystanderHeartbeats is how many of the first arrivals run the heartbeating branch of the
	// `bystander` workload; the rest run the simple branch with ScheduleToStartMs. See Config.
	BystanderHeartbeats       *int
	HeartbeatBlackoutAtMs     *int64
	HeartbeatBlackoutMs       *int64
	BystanderHeartbeatEveryMs *int64
	// The downstream arm's service and its trigger: see DownstreamWorld. Each is a separate pin so a cell
	// is one key=value rather than a nested grammar inside one.
	DownstreamConcurrency *int
	DownstreamLatencyMs   *int64
	DownstreamGrowth      *float64
	DownstreamSlowAtMs    *int64
	DownstreamSlowMs      *int64
	DownstreamSlowFactor  *float64
	DownstreamVariant     *string
	// DownstreamService fixes the service-time model: fixed (default) or exp (mean = latency).
	DownstreamService  *string
	DownstreamKillAtMs *int64
	// ActivityMaxAttempts is the activity RetryPolicy's MaximumAttempts; zero leaves the server's default.
	ActivityMaxAttempts *int32
	Pollers             *int
	// RetryGenerations fixes how many generations of failed workflows are re-offered; see
	// Config.RetryGenerations.
	RetryGenerations int
	// CallerTimeoutMs is arm R5: how long the caller waits for one result before starting the
	// same logical work again. Zero keeps the ordinary collect, i.e. no impatient caller.
	CallerTimeoutMs int64
	// CallerMaxGenerations caps the total executions per arrival, the first included. Zero means
	// the arm's default of four.
	CallerMaxGenerations int
	// CallerUncapped removes the generation bound. It is the brief-05 test: an impatient caller
	// that can keep resubmitting until the run context ends.
	CallerUncapped bool
	// CallerIDReuse starts the resubmission under the ORIGINAL workflow ID instead of a fresh one,
	// so the server refuses it as already started and the refusal is the arm's evidence.
	CallerIDReuse bool
	// KillSwitchAtMs is the run-relative instant after which the caller stops resubmitting. Zero
	// means never.
	KillSwitchAtMs int64
	// Vocabulary narrows the operation kinds a generated program may draw; nil means every kind.
	Vocabulary []OpKind
	// WorkflowTaskConcurrency fixes the worker's workflow-task concurrency; see
	// Config.WorkflowTaskConcurrency.
	WorkflowTaskConcurrency *int
	// ActivityConcurrency fixes the worker's activity concurrency; see Config.ActivityConcurrency.
	ActivityConcurrency *int
	ScheduleToStartMs   *int64
	// MaxTaskQueueIdleMs fixes `matching.maxTaskQueueIdleTime`, the deployment's idle-unload
	// window for a task-queue partition.
	MaxTaskQueueIdleMs int64
	// Gap fixes the pause in offering.
	Gap *Gap
	// BacklogEmitMs fixes `matching.backlogMetricsEmitInterval`.
	BacklogEmitMs int64
	// NamespaceRPS fixes `frontend.namespaceRPS`.
	NamespaceRPS int
	// NoWait makes the workload stop awaiting completion.
	NoWait bool
	// Layout fixes the process topology: `single` keeps the four Temporal
	// services in one server on one node, `multi` gives each service, the SDK
	// worker and the downstream service their own simulated node.
	Layout *string `json:"Layout,omitempty"`
}

type ServerRestart struct {
	AtMs int64
	// PauseMs is how long no server is listening.
	PauseMs int64
}

// String renders the episode, so it can travel in the world's identity.
func (r ServerRestart) String() string {
	return fmt.Sprintf("server_down_at_%dms_for_%dms", r.AtMs, r.PauseMs)
}

// Gap is one pause in offering: arrivals stop at AtMs and resume PauseMs later, while the run keeps sampling the server's state.
type Gap struct {
	AtMs int64
	// PauseMs is how long no work is offered.
	PauseMs int64
}

// String renders the pause, so it can travel in the world's identity.
func (g Gap) String() string {
	return fmt.Sprintf("gap_at_%dms_for_%dms", g.AtMs, g.PauseMs)
}

// Config is the world a seed draws: which behaviours run, the load offered to the
// server, and the vocabulary the generator may draw from.
type Config struct {
	// Workload names the behaviour each arrival runs (see the workload registry).
	Workload string
	// Layout names the process topology. The empty string and `single` are the
	// historical layout: all four Temporal services in one server, labelled one
	// node. `multi` starts one server per service, the SDK worker, and the
	// downstream service, each labelled its own simulated node.
	Layout string `json:"Layout,omitempty"`
	// EveryMs is the nominal inter-arrival gap. The pacer jitters it by up to half again,
	// so the load is a process rather than a metronome.
	EveryMs  int64
	MaxRuns  int
	Arrivals string
	// ActivityMs is the declared duration of one activity operation.
	ActivityMs int64
	// OpsPerWorkflow is how many operations a generated program contains.
	OpsPerWorkflow int
	Vocabulary     []OpKind
	// Pins is the axes this world fixes instead of drawing.
	Pins Pins
	// DynamicConfig sets server keys by their dynamicconfig name. Empty is the default.
	DynamicConfig map[string]any
	Restarts      []Restart
	// CapacityWindows scales the worker's activity capacity for one or more windows. It is how a
	// degradation that keeps the worker alive (and therefore keeps arrivals being scheduled) is expressed.
	CapacityWindows []CapacityWindow
	// PollerWindows stages the worker's poller count: the "bring the pollers back gradually" remedy, which is
	// only expressible as a ramp and not as a static pin.
	PollerWindows []PollerWindow
	// DynamicWindows changes dynamic-config keys at a virtual instant (see DynamicWindow): the "lift the limit"
	// test, which asks whether a starved path recovers instead of only whether it survives.
	DynamicWindows []DynamicWindow
	// WorkflowRetry, when set, is the server-side retry policy for every top-level workflow (arm R1). Nil is
	// "no workflow retries", which is Temporal's own default for an unset policy.
	WorkflowRetry *WorkflowRetry
	// RetryBackoffMs spaces the caller's retry generations by a doubling interval (arm R3-backoff), with
	// RetryJitterPct of seeded jitter on top. Zero keeps them immediate (arm R3-immediate).
	RetryBackoffMs int64
	// RetryPatienceMs is how long the caller waits at offering end for the failures it retries to land.
	RetryPatienceMs int64
	// R2Attempts is the workflow code's own re-schedule budget (arm R2): catch the activity error and try again,
	// R2SleepMs apart. 1 = no re-schedule, i.e. the frozen behaviour.
	R2Attempts            int
	R2SleepMs             int64
	TransportSim          bool
	ScheduleEveryMs       int64
	ScheduleCatchupMs     int64
	RetryJitterPct        int
	WorkflowTaskTimeoutMs int64
	StoreOnDisk           bool
	// ServerRestart is the server restart this world is subjected to, if any.
	ServerRestart           *ServerRestart
	ScheduleToStartMs       int64
	ActivityConcurrency     int
	WorkflowTaskConcurrency int
	RetryGenerations        int
	CallerTimeoutMs         int64
	CallerMaxGenerations    int
	// CallerUncapped removes that bound. The caller resubmits until the run context or the kill
	// switch ends the chain.
	CallerUncapped bool
	CallerIDReuse  bool
	// KillSwitchAtMs is the run-relative instant after which the caller resubmits nothing. Zero means
	// never. It is the instrument that asks whether stopping the impatience stops the duplication.
	KillSwitchAtMs            int64
	ScheduleToCloseMs         int64
	HeartbeatTimeoutMs        int64
	BystanderHeartbeats       int
	HeartbeatBlackoutAtMs     int64
	HeartbeatBlackoutMs       int64
	BystanderHeartbeatEveryMs int64
	// Downstream is the `downstream` behaviour's service and trigger; see DownstreamWorld. Zero fields take
	// the arm's declared defaults (downstream.go), so a cell pins only what it varies.
	Downstream              DownstreamWorld
	StartToCloseMs          int64
	StickyScheduleToStartMs int64
	HistoryShards           int
	// Pollers is the worker's poll concurrency for both task types; zero keeps the bench's own 2.
	Pollers int
	// Gap is the pause in offering this world has, if any.
	Gap    *Gap
	NoWait bool
	// RunMs, DrainMs, SampleMs and StoreSettleMs are the instrument's windows, captured from the
	// environment BEFORE the run enters its synctest bubble. Inside the bubble runner.Getenv sees only
	// the node's own environment (empty for the harness), so reading a window there would silently
	// fall back to the default and a 195s cell would really run 10s.
	RunMs         int64
	DrainMs       int64
	SampleMs      int64
	StoreSettleMs int64
}

// runWindowMs is the offering window this world runs, with the package default as the fallback.
func (c Config) runWindowMs() int64 {
	if c.RunMs > 0 {
		return c.RunMs
	}
	return runWindowMs()
}

// drainWindowMs is the drain window this world runs.
func (c Config) drainWindowMs() int64 {
	if c.DrainMs > 0 {
		return c.DrainMs
	}
	return drainWindowMs()
}

// sampleEveryMs is this world's state sampling cadence.
func (c Config) sampleEveryMs() int64 {
	if c.SampleMs > 0 {
		return c.SampleMs
	}
	return sampleEveryMs()
}

// storeSettleMs is how long this world waits before re-reading the durable store.
func (c Config) storeSettleMs() int64 {
	if c.StoreSettleMs > 0 {
		return c.StoreSettleMs
	}
	return storeSettleMs()
}

// WithPins applies the world's pins to the drawn values.
func (c Config) WithPins() Config {
	if c.Pins.NoRestarts {
		c.Restarts = nil
	}
	if c.Pins.Layout != nil {
		c.Layout = *c.Pins.Layout
	}
	if c.Pins.Workload != nil {
		c.Workload = *c.Pins.Workload
	}
	if c.Pins.EveryMs != nil {
		c.EveryMs = *c.Pins.EveryMs
	}
	if c.Pins.MaxRuns != nil {
		c.MaxRuns = *c.Pins.MaxRuns
	}
	if c.Pins.ActivityMs != nil {
		c.ActivityMs = *c.Pins.ActivityMs
	}
	if c.Pins.OpsPerWorkflow != nil {
		c.OpsPerWorkflow = *c.Pins.OpsPerWorkflow
	}
	if len(c.Pins.Restarts) > 0 {
		rs := make([]Restart, len(c.Pins.Restarts))
		for i, r := range c.Pins.Restarts {
			if r.AtMs == 0 {
				// A pin of a bare pause means "a restart this world can actually run": the
				// drawn default is no episode, so a pinned episode needs an instant.
				r.AtMs = defaultRestartAtMs
			}
			rs[i] = r
		}
		c.Restarts = rs
	}
	if len(c.Pins.CapacityWindows) > 0 {
		c.CapacityWindows = append([]CapacityWindow(nil), c.Pins.CapacityWindows...)
	}
	if len(c.Pins.PollerWindows) > 0 {
		c.PollerWindows = append([]PollerWindow(nil), c.Pins.PollerWindows...)
	}
	if len(c.Pins.DynamicWindows) > 0 {
		c.DynamicWindows = append([]DynamicWindow(nil), c.Pins.DynamicWindows...)
	}
	if c.Pins.WorkflowRetry != nil {
		r := *c.Pins.WorkflowRetry
		c.WorkflowRetry = &r
	}
	c.RetryBackoffMs = c.Pins.RetryBackoffMs
	if c.Pins.Arrivals != nil {
		c.Arrivals = *c.Pins.Arrivals
	}
	c.RetryJitterPct = c.Pins.RetryJitterPct
	c.RetryPatienceMs = c.Pins.RetryPatienceMs
	c.R2Attempts = c.Pins.R2Attempts
	c.R2SleepMs = c.Pins.R2SleepMs
	c.TransportSim = !c.Pins.TransportReal
	c.ScheduleEveryMs = c.Pins.ScheduleEveryMs
	c.ScheduleCatchupMs = c.Pins.ScheduleCatchupMs
	if c.Pins.WorkflowTaskTimeoutMs != nil {
		c.WorkflowTaskTimeoutMs = *c.Pins.WorkflowTaskTimeoutMs
	}
	if c.Pins.StoreOnDisk {
		c.StoreOnDisk = true
	}
	if c.Pins.NoWait {
		c.NoWait = true
	}
	if c.Pins.NamespaceRPS > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		c.DynamicConfig["frontend.namespaceRPS"] = c.Pins.NamespaceRPS
	}
	if c.Pins.BacklogEmitMs > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		c.DynamicConfig["matching.backlogMetricsEmitInterval"] =
			time.Duration(c.Pins.BacklogEmitMs) * time.Millisecond
	}
	if g := c.Pins.Gap; g != nil {
		gg := *g
		c.Gap = &gg
	}
	if c.Pins.MaxTaskQueueIdleMs > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		c.DynamicConfig["matching.maxTaskQueueIdleTime"] =
			time.Duration(c.Pins.MaxTaskQueueIdleMs) * time.Millisecond
	}
	if r := c.Pins.ServerRestart; r != nil {
		rr := *r
		if rr.AtMs == 0 {
			rr.AtMs = defaultRestartAtMs
		}
		c.ServerRestart = &rr
	}
	if v := c.Pins.ScheduleToStartMs; v != nil {
		c.ScheduleToStartMs = *v
	}
	if v := c.Pins.ActivityConcurrency; v != nil {
		c.ActivityConcurrency = *v
	}
	if c.Pins.RetryGenerations > 0 {
		c.RetryGenerations = c.Pins.RetryGenerations
		if c.RetryPatienceMs == 0 {
			c.RetryPatienceMs = 10_000
		}
	}
	if c.Pins.CallerTimeoutMs > 0 {
		c.CallerTimeoutMs = c.Pins.CallerTimeoutMs
	}
	if c.Pins.CallerMaxGenerations > 0 {
		c.CallerMaxGenerations = c.Pins.CallerMaxGenerations
	}
	if c.Pins.CallerUncapped {
		c.CallerUncapped = true
	}
	if c.Pins.CallerIDReuse {
		c.CallerIDReuse = true
	}
	if c.Pins.KillSwitchAtMs > 0 {
		c.KillSwitchAtMs = c.Pins.KillSwitchAtMs
	}
	if len(c.Pins.Dynamic) > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		for k, v := range c.Pins.Dynamic {
			c.DynamicConfig[k] = v
		}
	}
	if c.Pins.Pollers != nil {
		c.Pollers = *c.Pins.Pollers
	}
	if c.Pins.HistoryShards != nil {
		c.HistoryShards = *c.Pins.HistoryShards
	}
	if c.Pins.StickyScheduleToStartMs != nil {
		c.StickyScheduleToStartMs = *c.Pins.StickyScheduleToStartMs
	}
	if c.Pins.StartToCloseMs != nil {
		c.StartToCloseMs = *c.Pins.StartToCloseMs
	}
	if v := c.Pins.ScheduleToCloseMs; v != nil {
		c.ScheduleToCloseMs = *v
	}
	if v := c.Pins.HeartbeatTimeoutMs; v != nil {
		c.HeartbeatTimeoutMs = *v
	}
	if v := c.Pins.BystanderHeartbeats; v != nil {
		c.BystanderHeartbeats = *v
	}
	if v := c.Pins.HeartbeatBlackoutAtMs; v != nil {
		c.HeartbeatBlackoutAtMs = *v
	}
	if v := c.Pins.HeartbeatBlackoutMs; v != nil {
		c.HeartbeatBlackoutMs = *v
	}
	if v := c.Pins.BystanderHeartbeatEveryMs; v != nil {
		c.BystanderHeartbeatEveryMs = *v
	}
	if v := c.Pins.DownstreamConcurrency; v != nil {
		c.Downstream.Concurrency = *v
	}
	if v := c.Pins.DownstreamLatencyMs; v != nil {
		c.Downstream.LatencyMs = *v
	}
	if v := c.Pins.DownstreamGrowth; v != nil {
		c.Downstream.Growth = *v
	}
	if v := c.Pins.DownstreamSlowAtMs; v != nil {
		c.Downstream.SlowAtMs = *v
	}
	if v := c.Pins.DownstreamSlowMs; v != nil {
		c.Downstream.SlowMs = *v
	}
	if v := c.Pins.DownstreamSlowFactor; v != nil {
		c.Downstream.SlowFactor = *v
	}
	if v := c.Pins.DownstreamVariant; v != nil {
		c.Downstream.Variant = *v
	}
	if v := c.Pins.DownstreamService; v != nil {
		c.Downstream.Service = *v
	}
	if v := c.Pins.ActivityMaxAttempts; v != nil {
		c.Downstream.MaxAttempts = *v
	}
	if v := c.Pins.DownstreamKillAtMs; v != nil {
		c.Downstream.KillAtMs = *v
	}
	if len(c.Pins.Vocabulary) > 0 {
		c.Vocabulary = c.Pins.Vocabulary
	}
	if v := c.Pins.WorkflowTaskConcurrency; v != nil {
		c.WorkflowTaskConcurrency = *v
	}
	return c
}

// String renders the world, and is the run's identity (Envelope).
func (c Config) String() string {
	out := fmt.Sprintf("workload=%s every_ms=%d activity_ms=%d ops=%d vocabulary=%s",
		c.Workload, c.EveryMs, c.ActivityMs, c.OpsPerWorkflow, vocabularyOf(c.Vocabulary))
	if c.MaxRuns > 0 {
		out += fmt.Sprintf(" max_runs=%d", c.MaxRuns)
	}
	if c.Arrivals == ArrivalPoisson {
		// Only when non-default, so every envelope recorded before this axis existed stays byte-identical
		// -- which is what makes "one existing cell, same fingerprint" a check rather than a rewrite.
		out += " arrivals=poisson"
	}
	if c.Workload == workloadDownstream {
		out += " " + c.Downstream.withDefaults().String()
	}
	if c.Layout == LayoutMulti {
		// Only when non-default, so every envelope recorded before this axis
		// existed stays byte-identical -- which is what keeps the single-node
		// goldens and showcase fingerprints from moving.
		out += " layout=multi"
	}
	if c.BystanderHeartbeats > 0 {
		out += fmt.Sprintf(" bystander_hb=%d", c.BystanderHeartbeats)
	}
	if c.HeartbeatBlackoutMs > 0 {
		out += fmt.Sprintf(" hb_blackout_at=%dms_for=%dms", c.HeartbeatBlackoutAtMs, c.HeartbeatBlackoutMs)
	}
	if c.BystanderHeartbeatEveryMs > 0 {
		out += fmt.Sprintf(" bystander_every_ms=%d", c.BystanderHeartbeatEveryMs)
	}

	pinned := make([]string, 0, 4)
	if c.Pins.Layout != nil {
		pinned = append(pinned, "layout")
	}
	if c.Pins.Workload != nil {
		pinned = append(pinned, "workload")
	}
	if c.Pins.EveryMs != nil {
		pinned = append(pinned, "every_ms")
	}
	if c.Pins.MaxRuns != nil {
		pinned = append(pinned, "max_runs")
	}
	if c.Pins.ActivityMs != nil {
		pinned = append(pinned, "activity_ms")
	}
	if c.Pins.OpsPerWorkflow != nil {
		pinned = append(pinned, "ops")
	}
	if len(c.Pins.Restarts) > 0 {
		pinned = append(pinned, "restart")
	}
	if c.Pins.NoRestarts {
		pinned = append(pinned, "no_restart")
	}
	if len(c.Pins.CapacityWindows) > 0 {
		pinned = append(pinned, "conc_window")
	}
	if c.Pins.R2Attempts > 0 {
		pinned = append(pinned, "r2_retry")
	}
	if c.Pins.TransportSim || c.Pins.TransportReal {
		pinned = append(pinned, "transport")
	}
	if c.Pins.ScheduleEveryMs > 0 {
		pinned = append(pinned, "schedule_every")
	}
	if len(c.Pins.PollerWindows) > 0 {
		pinned = append(pinned, "pollers_window")
	}
	if c.Pins.WorkflowRetry != nil {
		pinned = append(pinned, "wf_retry")
	}
	if c.Pins.RetryBackoffMs > 0 {
		pinned = append(pinned, "retry_backoff")
	}
	if c.Pins.WorkflowTaskTimeoutMs != nil {
		pinned = append(pinned, "wft_timeout")
	}
	if c.Pins.StoreOnDisk {
		pinned = append(pinned, "store")
	}
	if c.Pins.ServerRestart != nil {
		pinned = append(pinned, "server_restart")
	}
	if c.Pins.ScheduleToStartMs != nil {
		pinned = append(pinned, "s2s_ms")
	}
	if c.Pins.ActivityConcurrency != nil {
		pinned = append(pinned, "act_conc")
	}
	if c.Pins.WorkflowTaskConcurrency != nil {
		pinned = append(pinned, "wft_conc")
	}
	if len(c.Pins.Vocabulary) > 0 {
		pinned = append(pinned, "vocabulary")
	}
	if c.Pins.RetryGenerations > 0 {
		pinned = append(pinned, "retry_failed")
	}
	if c.Pins.CallerTimeoutMs > 0 {
		pinned = append(pinned, "caller_timeout_ms")
	}
	if c.Pins.CallerMaxGenerations > 0 {
		pinned = append(pinned, "caller_max")
	}
	if c.Pins.CallerUncapped {
		pinned = append(pinned, "caller_uncapped")
	}
	if c.Pins.CallerIDReuse {
		pinned = append(pinned, "caller_id_reuse")
	}
	if c.Pins.KillSwitchAtMs > 0 {
		pinned = append(pinned, "kill_switch_ms")
	}
	if c.Pins.Pollers != nil {
		pinned = append(pinned, "pollers")
	}
	if c.Pins.HistoryShards != nil {
		pinned = append(pinned, "shards")
	}
	if c.Pins.StickyScheduleToStartMs != nil {
		pinned = append(pinned, "sticky_s2s_ms")
	}
	if c.Pins.StartToCloseMs != nil {
		pinned = append(pinned, "stc_ms")
	}
	if c.Pins.ScheduleToCloseMs != nil {
		pinned = append(pinned, "s2c_ms")
	}
	if c.Pins.HeartbeatTimeoutMs != nil {
		pinned = append(pinned, "hb_timeout_ms")
	}
	if c.Pins.BystanderHeartbeats != nil {
		pinned = append(pinned, "bystander_hb")
	}
	if c.Pins.HeartbeatBlackoutAtMs != nil {
		pinned = append(pinned, "hb_blackout_at")
	}
	if c.Pins.HeartbeatBlackoutMs != nil {
		pinned = append(pinned, "hb_blackout_ms")
	}
	if c.Pins.BystanderHeartbeatEveryMs != nil {
		pinned = append(pinned, "bystander_every_ms")
	}
	if len(c.Pins.Dynamic) > 0 {
		pinned = append(pinned, "dc")
	}
	if len(c.Pins.DynamicWindows) > 0 {
		pinned = append(pinned, "dc_window")
		out += " dc_window=" + DynamicWindows(c.Pins.DynamicWindows)
	}
	if c.Pins.NoWait {
		c.NoWait = true
	}
	if c.Pins.NamespaceRPS > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		c.DynamicConfig["frontend.namespaceRPS"] = c.Pins.NamespaceRPS
	}
	if c.Pins.BacklogEmitMs > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		c.DynamicConfig["matching.backlogMetricsEmitInterval"] =
			time.Duration(c.Pins.BacklogEmitMs) * time.Millisecond
	}
	if g := c.Pins.Gap; g != nil {
		gg := *g
		c.Gap = &gg
	}
	if c.Pins.MaxTaskQueueIdleMs > 0 {
		pinned = append(pinned, "max_idle")
	}
	if c.Pins.Gap != nil {
		pinned = append(pinned, "gap")
	}
	if c.Pins.NoWait {
		c.NoWait = true
	}
	if c.Pins.NamespaceRPS > 0 {
		if c.DynamicConfig == nil {
			c.DynamicConfig = map[string]any{}
		}
		c.DynamicConfig["frontend.namespaceRPS"] = c.Pins.NamespaceRPS
	}
	if c.Pins.BacklogEmitMs > 0 {
		pinned = append(pinned, "backlog_emit")
	}
	if c.Pins.NoWait {
		c.NoWait = true
	}
	if c.Pins.NamespaceRPS > 0 {
		pinned = append(pinned, "ns_rps")
	}
	if c.Pins.NoWait {
		pinned = append(pinned, "no_wait")
	}
	if len(pinned) > 0 {
		out += " pinned=" + strings.Join(pinned, ",")
	}
	out += fmt.Sprintf(" wft_timeout_ms=%d s2s_ms=%d s2c_ms=%d hb_timeout_ms=%d act_conc=%d wft_conc=%d pollers=%d",
		c.workflowTaskTimeoutMs(), c.ScheduleToStartMs, c.ScheduleToCloseMs, c.HeartbeatTimeoutMs,
		c.ActivityConcurrency, c.WorkflowTaskConcurrency, c.Pollers)
	out += fmt.Sprintf(" history_shards=%d sticky_s2s_ms=%d stc_ms=%d",
		c.historyShards(), c.StickyScheduleToStartMs, c.StartToCloseMs)

	if len(c.DynamicConfig) > 0 {
		keys := make([]string, 0, len(c.DynamicConfig))
		for k := range c.DynamicConfig {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%v", k, c.DynamicConfig[k]))
		}
		out += " dynamic=" + strings.Join(parts, ",")
	}
	out += " " + Restarts(c.Restarts)
	if len(c.CapacityWindows) > 0 {
		out += " " + CapacityWindows(c.CapacityWindows)
	}
	if len(c.PollerWindows) > 0 {
		out += " " + PollerWindows(c.PollerWindows)
	}
	if c.WorkflowRetry != nil {
		out += " " + c.WorkflowRetry.String()
	}
	if c.TransportSim {
		out += " transport=sim"
	}
	if c.ScheduleEveryMs > 0 {
		out += fmt.Sprintf(" schedule_every_%dms_catchup_%dms", c.ScheduleEveryMs, c.ScheduleCatchupMs)
	}
	if c.R2Attempts > 0 {
		out += fmt.Sprintf(" r2_retry=%d/initial_%dms", c.R2Attempts, c.R2SleepMs)
	}
	if c.RetryBackoffMs > 0 || c.RetryJitterPct > 0 {
		out += fmt.Sprintf(" caller_retry=backoff_%dms/jitter_%d_pct", c.RetryBackoffMs, c.RetryJitterPct)
	}
	if c.StoreOnDisk {
		out += " store=disk"
	}
	if c.ServerRestart != nil {
		out += " " + c.ServerRestart.String()
	}
	if c.Gap != nil {
		out += " " + c.Gap.String()
	}
	if c.NoWait {
		out += " no_wait"
	}
	// The R5 arm renders its effective values only when it is armed, so a world that never asked
	// for an impatient caller keeps the exact identity it had before this arm existed.
	if c.CallerTimeoutMs > 0 {
		out += fmt.Sprintf(" caller_timeout_ms=%d caller_max=%d caller_id_reuse=%t kill_switch_ms=%d",
			c.CallerTimeoutMs, c.callerGenerations(), c.CallerIDReuse, c.KillSwitchAtMs)
		if c.CallerUncapped {
			out += " caller_uncapped=true"
		}
	}
	return out
}

// vocabularyOf renders the vocabulary in a stable order; nil means every kind.
func vocabularyOf(kinds []OpKind) string {
	if len(kinds) == 0 {
		return "all"
	}
	names := make([]string, 0, len(kinds))
	for _, k := range kinds {
		names = append(names, string(k))
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	c := Config{
		Workload:              pickString(seed.NewSubstreamRNG(root, "temporal.workload"), workloadNames()),
		Arrivals:              arrivalMode(),
		EveryMs:               pickI64(seed.NewSubstreamRNG(root, "temporal.every_ms"), 20, 50, 100),
		ActivityMs:            pickI64(seed.NewSubstreamRNG(root, "temporal.activity_ms"), 10, 25, 50),
		OpsPerWorkflow:        pick(seed.NewSubstreamRNG(root, "temporal.ops"), 1, 2, 3),
		WorkflowTaskTimeoutMs: pickI64(seed.NewSubstreamRNG(root, "temporal.wft_timeout_ms"), 0, 0, 1000),
		Restarts:              drawRestarts(seed.NewSubstreamRNG(root, "temporal.restart")),
	}
	// Pins force one knob's value while the rest of the world stays the seed's draw (runner/pins.go).
	// A refused pin surfaces at the runner's VerifyPins gate, which reads the world this returns.
	_, _ = runner.ApplyPins(&c)
	return c
}

const defaultRestartAtMs = 4_000

// drawRestart draws the world's restart episode.
func drawRestarts(r seed.RNG) []Restart {
	if r.Int64N(3) != 0 {
		return nil
	}
	first := Restart{AtMs: pickI64(r, 2_500, 4_000, 6_000), PauseMs: pickI64(r, 0, 1_000, 3_000)}
	// A third of the episodes flap: a second kill after the worker came back.
	if r.Int64N(3) != 0 {
		return []Restart{first}
	}
	second := Restart{AtMs: first.AtMs + first.PauseMs + 1_500, PauseMs: pickI64(r, 500, 1_500)}
	if second.AtMs >= runWindowMs() {
		return []Restart{first}
	}
	return []Restart{first, second}
}

func (c Config) historyShards() int {
	if c.HistoryShards > 0 {
		return c.HistoryShards
	}
	return defaultHistoryShards
}

const defaultHistoryShards = 4

// workflowTaskTimeoutMs is the effective workflow-task timeout this world runs under: the
// deployment's own setting, else Temporal's default.
func (c Config) workflowTaskTimeoutMs() int64 {
	if c.WorkflowTaskTimeoutMs > 0 {
		return c.WorkflowTaskTimeoutMs
	}
	return defaultWorkflowTaskTimeoutMs
}

const defaultWorkflowTaskTimeoutMs = 10_000

// Validate reports whether the world can run at all.
func (c Config) Validate() error {
	if c.Layout != "" && c.Layout != LayoutSingle && c.Layout != LayoutMulti {
		return fmt.Errorf("temporal: layout=%q must be %s or %s", c.Layout, LayoutSingle, LayoutMulti)
	}
	if _, ok := lookupWorkload(c.Workload); !ok {
		return fmt.Errorf("temporal: unknown workload %q (have %s)", c.Workload, strings.Join(workloadNames(), ", "))
	}
	if c.MaxRuns < 0 {
		return fmt.Errorf("temporal: max_runs=%d is negative", c.MaxRuns)
	}
	if c.ScheduleToStartMs < 0 {
		return fmt.Errorf("temporal: s2s_ms=%d is negative", c.ScheduleToStartMs)
	}
	if c.ActivityConcurrency < 0 {
		return fmt.Errorf("temporal: act_conc=%d is negative", c.ActivityConcurrency)
	}
	if c.HeartbeatTimeoutMs < 0 {
		return fmt.Errorf("temporal: hb_timeout_ms=%d is negative", c.HeartbeatTimeoutMs)
	}
	if c.BystanderHeartbeats < 0 {
		return fmt.Errorf("temporal: bystander_hb=%d is negative", c.BystanderHeartbeats)
	}
	if c.HeartbeatBlackoutAtMs < 0 || c.HeartbeatBlackoutMs < 0 {
		return fmt.Errorf("temporal: hb_blackout_at=%d and hb_blackout_ms=%d must be non-negative",
			c.HeartbeatBlackoutAtMs, c.HeartbeatBlackoutMs)
	}
	if c.BystanderHeartbeatEveryMs < 0 {
		return fmt.Errorf("temporal: bystander_every_ms=%d is negative", c.BystanderHeartbeatEveryMs)
	}
	if c.ScheduleToCloseMs < 0 {
		return fmt.Errorf("temporal: s2c_ms=%d is negative", c.ScheduleToCloseMs)
	}
	if c.StartToCloseMs < 0 {
		return fmt.Errorf("temporal: stc_ms=%d is negative", c.StartToCloseMs)
	}
	if c.StickyScheduleToStartMs < 0 {
		return fmt.Errorf("temporal: sticky_s2s_ms=%d is negative", c.StickyScheduleToStartMs)
	}
	if c.HistoryShards < 0 {
		return fmt.Errorf("temporal: shards=%d is negative", c.HistoryShards)
	}
	if c.Pollers < 0 {
		return fmt.Errorf("temporal: pollers=%d is negative", c.Pollers)
	}
	if c.RetryGenerations < 0 {
		return fmt.Errorf("temporal: retry_failed=%d is negative", c.RetryGenerations)
	}
	if c.CallerTimeoutMs < 0 {
		return fmt.Errorf("temporal: caller_timeout_ms=%d is negative", c.CallerTimeoutMs)
	}
	if c.CallerMaxGenerations < 0 {
		return fmt.Errorf("temporal: caller_max=%d is negative", c.CallerMaxGenerations)
	}
	if c.KillSwitchAtMs < 0 {
		return fmt.Errorf("temporal: kill_switch_ms=%d is negative", c.KillSwitchAtMs)
	}
	if c.CallerTimeoutMs > 0 && !c.CallerUncapped && c.callerGenerations() > maxRuns {
		// The run's hard cap on executions is also the outcome channel's bound: more generations
		// per arrival than that could leave a background collector blocked at the end of the run.
		return fmt.Errorf("temporal: caller_max=%d exceeds the run's %d-execution cap", c.CallerMaxGenerations, maxRuns)
	}
	if c.WorkflowTaskConcurrency < 0 {
		return fmt.Errorf("temporal: wft_conc=%d is negative", c.WorkflowTaskConcurrency)
	}
	if c.Gap != nil {
		if c.Gap.AtMs <= 0 || c.Gap.AtMs >= c.runWindowMs() {
			return fmt.Errorf("temporal: gap at %dms is outside the %dms offering window", c.Gap.AtMs, c.runWindowMs())
		}
		if c.Gap.PauseMs <= 0 || c.Gap.AtMs+c.Gap.PauseMs > c.runWindowMs() {
			return fmt.Errorf("temporal: gap of %dms from %dms ends outside the %dms offering window",
				c.Gap.PauseMs, c.Gap.AtMs, c.runWindowMs())
		}
	}
	if c.ServerRestart != nil {
		if !c.StoreOnDisk {
			return fmt.Errorf("temporal: a server restart needs store=disk (an in-memory store dies with the server it restarts)")
		}
		if c.ServerRestart.AtMs <= 0 || c.ServerRestart.AtMs >= c.runWindowMs() {
			return fmt.Errorf("temporal: server restart at %dms is outside the %dms offering window", c.ServerRestart.AtMs, c.runWindowMs())
		}
		if c.ServerRestart.PauseMs < 0 {
			return fmt.Errorf("temporal: server restart pause %dms is negative", c.ServerRestart.PauseMs)
		}
	}
	if len(c.CapacityWindows) > 0 {
		if len(c.Restarts) > 0 {
			for i, r := range c.Restarts {
				for j, w := range c.CapacityWindows {
					if w.AtMs < r.AtMs+r.PauseMs && w.AtMs+w.DurMs > r.AtMs {
						return fmt.Errorf("temporal: conc_window %d ([%d,%d)ms) overlaps restart %d ([%d,%d)ms): there is no worker to scale during an outage",
							j, w.AtMs, w.AtMs+w.DurMs, i, r.AtMs, r.AtMs+r.PauseMs)
					}
				}
			}
		}
		if c.ActivityConcurrency <= 0 {
			return fmt.Errorf("temporal: conc_window needs act_conc to be set (there is no bound to scale)")
		}
		var prevWindow int64
		for i, w := range c.CapacityWindows {
			// A window may start after the offering ends: the drain is when a recovery remedy has to act, and it
			// runs on the same clock. The bound is the offering + drain window.
			if w.AtMs < 0 || w.AtMs > c.runWindowMs()+c.drainWindowMs() {
				return fmt.Errorf("temporal: conc_window %d at %dms is outside the %dms run (offering + drain)", i, w.AtMs, c.runWindowMs()+c.drainWindowMs())
			}
			if w.DurMs <= 0 {
				return fmt.Errorf("temporal: conc_window %d lasts %dms, which is not positive", i, w.DurMs)
			}
			if w.Pct <= 0 || w.Pct > 1000 {
				return fmt.Errorf("temporal: conc_window %d is %d pct, outside 1..1000", i, w.Pct)
			}
			if w.AtMs < prevWindow {
				return fmt.Errorf("temporal: conc_window %d starts at %dms, inside the previous window (ends %dms)", i, w.AtMs, prevWindow)
			}
			prevWindow = w.AtMs + w.DurMs
		}
	}
	var prevPoller int64
	for i, w := range c.PollerWindows {
		if w.AtMs < 0 || w.AtMs > c.runWindowMs()+c.drainWindowMs() {
			return fmt.Errorf("temporal: pollers_window %d at %dms is outside the %dms run (offering + drain)", i, w.AtMs, c.runWindowMs()+c.drainWindowMs())
		}
		if w.DurMs <= 0 {
			return fmt.Errorf("temporal: pollers_window %d lasts %dms, which is not positive", i, w.DurMs)
		}
		if w.Pollers < 1 || w.Pollers > 64 {
			return fmt.Errorf("temporal: pollers_window %d is %d pollers, outside 1..64", i, w.Pollers)
		}
		if w.AtMs < prevPoller {
			return fmt.Errorf("temporal: pollers_window %d starts at %dms, inside the previous window (ends %dms)", i, w.AtMs, prevPoller)
		}
		prevPoller = w.AtMs + w.DurMs
	}
	var prevEnd int64
	for i, r := range c.Restarts {
		if r.AtMs <= 0 || r.AtMs >= c.runWindowMs() {
			return fmt.Errorf("temporal: restart %d at %dms is outside the %dms offering window", i, r.AtMs, c.runWindowMs())
		}
		if r.PauseMs < 0 {
			return fmt.Errorf("temporal: restart %d pauses for %dms, which is negative", i, r.PauseMs)
		}
		if r.AtMs <= prevEnd {
			return fmt.Errorf("temporal: restart %d starts at %dms while restart %d is still down (until %dms)",
				i, r.AtMs, i-1, prevEnd)
		}
		prevEnd = r.AtMs + r.PauseMs
	}
	return nil
}

// PinsEnv is where the bench reads its pins from.
const PinsEnv = "TEMPORAL_PINS"

// PinsFromEnv parses the pins a caller asked for, e.g.
func PinsFromEnv(getenv func(string) string) (Pins, error) {
	var p Pins
	v := getenv(PinsEnv)
	if v == "" {
		return p, nil
	}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, ok := strings.Cut(part, "=")
		if !ok {
			return p, fmt.Errorf("temporal: %s: %q is not key=value", PinsEnv, part)
		}
		switch key {
		case "layout":
			if val != LayoutSingle && val != LayoutMulti {
				return p, fmt.Errorf("temporal: %s: layout=%q must be %s or %s", PinsEnv, val, LayoutSingle, LayoutMulti)
			}
			p.Layout = &val
		case "workload":
			if _, ok := lookupWorkload(val); !ok {
				return p, fmt.Errorf("temporal: %s: unknown workload %q (have %s)", PinsEnv, val, strings.Join(workloadNames(), ", "))
			}
			p.Workload = &val
		case "max_runs":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: max_runs=%q is not a non-negative integer", PinsEnv, val)
			}
			p.MaxRuns = &n
		case "every_ms", "activity_ms", "ops", "wft_timeout_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: %s=%q is not a non-negative integer", PinsEnv, key, val)
			}
			extra := n
			switch key {
			case "every_ms":
				p.EveryMs = &extra
			case "activity_ms":
				p.ActivityMs = &extra
			case "ops":
				n := int(extra)
				p.OpsPerWorkflow = &n
			case "wft_timeout_ms":
				p.WorkflowTaskTimeoutMs = &extra
			}
		case "arrivals":
			switch strings.TrimSpace(val) {
			case ArrivalConst, ArrivalPoisson:
				v := strings.TrimSpace(val)
				p.Arrivals = &v
			default:
				return p, fmt.Errorf("temporal: %s: arrivals=%q must be const or poisson", PinsEnv, val)
			}
		case "store":
			// store=disk turns the durable store on for this world.
			if val != "disk" {
				return p, fmt.Errorf("temporal: %s: store=%q is not \"disk\"", PinsEnv, val)
			}
			p.StoreOnDisk = true
		case "gap":
			at, pause, ok := strings.Cut(val, "/")
			if !ok {
				return p, fmt.Errorf("temporal: %s: gap=%q must be at_ms/pause_ms", PinsEnv, val)
			}
			a, errA := strconv.ParseInt(at, 10, 64)
			b, errB := strconv.ParseInt(pause, 10, 64)
			if errA != nil || errB != nil || a <= 0 || b <= 0 {
				return p, fmt.Errorf("temporal: %s: gap=%q must be two positive integers", PinsEnv, val)
			}
			p.Gap = &Gap{AtMs: a, PauseMs: b}
		case "no_wait":
			p.NoWait = val == "1" || val == "true"
			if !p.NoWait {
				return p, fmt.Errorf("temporal: %s: no_wait=%q must be 1/true", PinsEnv, val)
			}
		case "ns_rps":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: ns_rps=%q is not a positive integer", PinsEnv, val)
			}
			p.NamespaceRPS = int(n)
		case "backlog_emit_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: backlog_emit_ms=%q is not a positive integer", PinsEnv, val)
			}
			p.BacklogEmitMs = n
		case "max_idle_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: max_idle_ms=%q is not a positive integer", PinsEnv, val)
			}
			p.MaxTaskQueueIdleMs = n
		case "hb_timeout_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: hb_timeout_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.HeartbeatTimeoutMs = &n
		case "bystander_hb":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: bystander_hb=%q is not a non-negative integer", PinsEnv, val)
			}
			p.BystanderHeartbeats = &n
		case "hb_blackout_at":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: hb_blackout_at=%q is not a non-negative integer", PinsEnv, val)
			}
			p.HeartbeatBlackoutAtMs = &n
		case "hb_blackout_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: hb_blackout_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.HeartbeatBlackoutMs = &n
		case "bystander_every_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: bystander_every_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.BystanderHeartbeatEveryMs = &n
		case "ds_c", "ds_l0_ms", "ds_slow_at_ms", "ds_slow_ms", "ds_growth", "ds_slow_factor", "ds_kill_at_ms":
			// The downstream arm's service: its concurrency limit c, its base latency L0, its growth exponent,
			// and the trigger window (at, length, factor). See DownstreamWorld.
			n, err := strconv.ParseFloat(val, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: %s=%q is not a non-negative number", PinsEnv, key, val)
			}
			switch key {
			case "ds_c":
				k := int(n)
				if k < 1 {
					return p, fmt.Errorf("temporal: %s: ds_c=%q must be >= 1", PinsEnv, val)
				}
				p.DownstreamConcurrency = &k
			case "ds_l0_ms":
				v := int64(n)
				p.DownstreamLatencyMs = &v
			case "ds_slow_at_ms":
				v := int64(n)
				p.DownstreamSlowAtMs = &v
			case "ds_slow_ms":
				v := int64(n)
				p.DownstreamSlowMs = &v
			case "ds_growth":
				p.DownstreamGrowth = &n
			case "ds_slow_factor":
				p.DownstreamSlowFactor = &n
			case "ds_kill_at_ms":
				v := int64(n)
				p.DownstreamKillAtMs = &v
			}
		case "ds_variant":
			if val != variantZombie && val != variantAware {
				return p, fmt.Errorf("temporal: %s: ds_variant=%q is not %q or %q", PinsEnv, val, variantZombie, variantAware)
			}
			p.DownstreamVariant = &val
		case "ds_service":
			if val != serviceFixed && val != serviceExp {
				return p, fmt.Errorf("temporal: %s: ds_service=%q is not %q or %q", PinsEnv, val, serviceFixed, serviceExp)
			}
			p.DownstreamService = &val
		case "act_max_attempts":
			// The activity RetryPolicy's MaximumAttempts: 1 is the P6 remedy "no retry at all"; 0 is the
			// server's default (unlimited), written out explicitly so the world says which it means.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: act_max_attempts=%q is not a non-negative integer", PinsEnv, val)
			}
			v := int32(n)
			p.ActivityMaxAttempts = &v
		case "sts_s2c_ms", "s2c_ms":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: s2c_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.ScheduleToCloseMs = &n
		case "stc_ms":
			// The activities' start-to-close deadline: the one that prices an activity lost with its worker.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: stc_ms=%q is not a positive integer", PinsEnv, val)
			}
			p.StartToCloseMs = &n
		case "sticky_s2s_ms":
			// The worker's sticky schedule-to-start window: what a dead worker's dispatched tasks wait for before
			// they go back to the shared queue.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: sticky_s2s_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.StickyScheduleToStartMs = &n
		case "shards":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: shards=%q is not a positive integer", PinsEnv, val)
			}
			k := int(n)
			p.HistoryShards = &k
		case "pollers":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 2 {
				return p, fmt.Errorf("temporal: %s: pollers=%q must be an integer >= 2 (the SDK panics on 1: one "+
					"workflow-task poller cannot both hold a long-poll and serve its task)", PinsEnv, val)
			}
			k := int(n)
			p.Pollers = &k
		case "retry_failed":
			// How many generations of "resubmit the workflows that failed" run once offering stops.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: retry_failed=%q is not a non-negative integer", PinsEnv, val)
			}
			p.RetryGenerations = int(n)
		case "caller_timeout_ms":
			// Arm R5: the caller's patience. Zero is off; a positive value arms the arm.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: caller_timeout_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.CallerTimeoutMs = n
		case "caller_max":
			// The total executions per arrival, the first included.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 1 {
				return p, fmt.Errorf("temporal: %s: caller_max=%q is not an integer >= 1", PinsEnv, val)
			}
			p.CallerMaxGenerations = int(n)
		case "caller_uncapped":
			switch strings.TrimSpace(val) {
			case "1", "true":
				p.CallerUncapped = true
			case "0", "false":
				p.CallerUncapped = false
			default:
				return p, fmt.Errorf("temporal: %s: caller_uncapped=%q must be 1/true or 0/false", PinsEnv, val)
			}
		case "caller_id_reuse":
			// Reuse the original workflow ID on timeout, so the server's refusal is the evidence.
			switch strings.TrimSpace(val) {
			case "1", "true":
				p.CallerIDReuse = true
			case "0", "false":
				p.CallerIDReuse = false
			default:
				return p, fmt.Errorf("temporal: %s: caller_id_reuse=%q must be 1/true or 0/false", PinsEnv, val)
			}
		case "kill_switch_ms":
			// The run-relative instant after which the caller stops resubmitting. Zero is never.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: kill_switch_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.KillSwitchAtMs = n
		case "vocabulary":
			kinds, err := parseVocabulary(val)
			if err != nil {
				return p, fmt.Errorf("temporal: %s: %w", PinsEnv, err)
			}
			p.Vocabulary = kinds
		case "wft_conc":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: wft_conc=%q is not a positive integer", PinsEnv, val)
			}
			k := int(n)
			p.WorkflowTaskConcurrency = &k
		case "act_conc":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n <= 0 {
				return p, fmt.Errorf("temporal: %s: act_conc=%q is not a positive integer", PinsEnv, val)
			}
			k := int(n)
			p.ActivityConcurrency = &k
		case "sts_ms", "s2s_ms":
			// The activity ScheduleToStartTimeout. A task that waits this long in the queue is closed
			// before any worker touches it, and Temporal does not retry that timeout.
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: s2s_ms=%q is not a non-negative integer", PinsEnv, val)
			}
			p.ScheduleToStartMs = &n
		case "server_restart":
			r, err := parseRestart(val)
			if err != nil {
				return p, fmt.Errorf("temporal: %s: %w", PinsEnv, err)
			}
			p.ServerRestart = &ServerRestart{AtMs: r.AtMs, PauseMs: r.PauseMs}
		case "restart":
			// One or more episodes, semicolon-separated: restart=2000/1500;6000/500. `restart=none` is the
			// pin that says the opposite: this world has no worker episode at all.
			if strings.TrimSpace(val) == "none" {
				p.NoRestarts = true
				break
			}
			for _, ep := range strings.Split(val, ";") {
				r, err := parseRestart(strings.TrimSpace(ep))
				if err != nil {
					return p, fmt.Errorf("temporal: %s: %w", PinsEnv, err)
				}
				p.Restarts = append(p.Restarts, r)
			}
		case "wf_retry":
			// wf_retry=max_attempts/initial_ms/backoff  (0 attempts = unlimited, Temporal's own default)
			parts := strings.Split(val, "/")
			if len(parts) != 3 {
				return p, fmt.Errorf("temporal: %s: wf_retry=%q must be max_attempts/initial_ms/backoff", PinsEnv, val)
			}
			var nums [3]float64
			for i, part := range parts {
				f, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
				if err != nil {
					return p, fmt.Errorf("temporal: %s: wf_retry=%q: %q is not a number", PinsEnv, val, part)
				}
				nums[i] = f
			}
			if nums[0] < 0 || nums[1] < 0 || nums[2] < 1 {
				return p, fmt.Errorf("temporal: %s: wf_retry=%q needs attempts >= 0, initial_ms >= 0, backoff >= 1", PinsEnv, val)
			}
			p.WorkflowRetry = &WorkflowRetry{MaximumAttempts: int32(nums[0]), InitialIntervalMs: int64(nums[1]),
				Backoff: nums[2], MaximumIntervalMs: 60_000}
		case "retry_backoff":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: retry_backoff=%q is not a non-negative integer (ms)", PinsEnv, val)
			}
			p.RetryBackoffMs = n
		case "transport":
			switch strings.TrimSpace(val) {
			case "sim":
				p.TransportSim = true
			case "real":
				p.TransportReal = true
			default:
				return p, fmt.Errorf("temporal: %s: transport=%q must be sim or real", PinsEnv, val)
			}
		case "schedule_every":
			// schedule_every=every_ms[/catchup_ms] -- arm R4: a server-side Schedule as a second arrival source.
			parts := strings.Split(val, "/")
			every, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
			if err != nil || every <= 0 {
				return p, fmt.Errorf("temporal: %s: schedule_every=%q needs every_ms > 0", PinsEnv, val)
			}
			p.ScheduleEveryMs = every
			p.ScheduleCatchupMs = 60_000
			if len(parts) == 2 {
				catch, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
				if err != nil || catch < 0 {
					return p, fmt.Errorf("temporal: %s: schedule_every catchup %q must be a non-negative integer (ms)", PinsEnv, parts[1])
				}
				p.ScheduleCatchupMs = catch
			}
		case "r2_retry":
			// r2_retry=attempts/sleep_ms -- the workflow code's own re-schedule budget (arm R2).
			parts := strings.Split(val, "/")
			if len(parts) != 2 {
				return p, fmt.Errorf("temporal: %s: r2_retry=%q must be attempts/sleep_ms", PinsEnv, val)
			}
			n, err := strconv.Atoi(strings.TrimSpace(parts[0]))
			if err != nil || n < 1 {
				return p, fmt.Errorf("temporal: %s: r2_retry attempts %q must be an integer >= 1", PinsEnv, parts[0])
			}
			ms, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			if err != nil || ms < 0 {
				return p, fmt.Errorf("temporal: %s: r2_retry sleep %q must be a non-negative integer (ms)", PinsEnv, parts[1])
			}
			p.R2Attempts = n
			p.R2SleepMs = ms
		case "retry_patience":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 {
				return p, fmt.Errorf("temporal: %s: retry_patience=%q is not a non-negative integer (ms)", PinsEnv, val)
			}
			p.RetryPatienceMs = n
		case "retry_jitter":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 || n > 100 {
				return p, fmt.Errorf("temporal: %s: retry_jitter=%q must be 0..100 (percent)", PinsEnv, val)
			}
			p.RetryJitterPct = n
		case "pollers_window":
			// One or more ramps, semicolon-separated: pollers_window=20000/5000/2;25000/10000/8.
			for _, ep := range strings.Split(val, ";") {
				parts := strings.Split(strings.TrimSpace(ep), "/")
				if len(parts) != 3 {
					return p, fmt.Errorf("temporal: %s: pollers_window=%q must be at_ms/dur_ms/pollers", PinsEnv, ep)
				}
				nums := make([]int, 3)
				for i, part := range parts {
					n, err := strconv.Atoi(strings.TrimSpace(part))
					if err != nil {
						return p, fmt.Errorf("temporal: %s: pollers_window=%q: %q is not an integer", PinsEnv, ep, part)
					}
					nums[i] = n
				}
				if nums[0] < 0 || nums[1] <= 0 || nums[2] < 1 {
					return p, fmt.Errorf("temporal: %s: pollers_window=%q needs at_ms >= 0, dur_ms > 0, pollers >= 1", PinsEnv, ep)
				}
				p.PollerWindows = append(p.PollerWindows, PollerWindow{AtMs: int64(nums[0]), DurMs: int64(nums[1]), Pollers: nums[2]})
			}
		case "conc_window":
			// One or more windows, semicolon-separated: conc_window=5000/15000/40;25000/5000/250.
			for _, ep := range strings.Split(val, ";") {
				parts := strings.Split(strings.TrimSpace(ep), "/")
				if len(parts) != 3 {
					return p, fmt.Errorf("temporal: %s: conc_window=%q must be at_ms/dur_ms/pct", PinsEnv, ep)
				}
				nums := make([]int, 3)
				for i, part := range parts {
					n, err := strconv.Atoi(strings.TrimSpace(part))
					if err != nil {
						return p, fmt.Errorf("temporal: %s: conc_window=%q: %q is not an integer", PinsEnv, ep, part)
					}
					nums[i] = n
				}
				if nums[0] < 0 || nums[1] <= 0 {
					return p, fmt.Errorf("temporal: %s: conc_window=%q needs at_ms >= 0 and dur_ms > 0", PinsEnv, ep)
				}
				if nums[2] <= 0 {
					return p, fmt.Errorf("temporal: %s: conc_window=%q: pct must be > 0 (0 slots reads as UNLIMITED; use restart= for no capacity)", PinsEnv, ep)
				}
				p.CapacityWindows = append(p.CapacityWindows, CapacityWindow{AtMs: int64(nums[0]), DurMs: int64(nums[1]), Pct: nums[2]})
			}
		case "dc_window":
			// dc_window=<key>/<at_ms>/<value> -- change one dynamic-config key at a virtual instant.
			parts := strings.SplitN(val, "/", 3)
			if len(parts) != 3 {
				return p, fmt.Errorf("temporal: %s: dc_window=%q must be key/at_ms/value", PinsEnv, val)
			}
			if strings.TrimSpace(parts[0]) == "" {
				return p, fmt.Errorf("temporal: %s: dc_window=%q needs a key name", PinsEnv, val)
			}
			at, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			if err != nil || at < 0 {
				return p, fmt.Errorf("temporal: %s: dc_window=%q: at_ms must be an integer >= 0", PinsEnv, val)
			}
			v, err := parseDCValue(parts[2])
			if err != nil {
				return p, fmt.Errorf("temporal: %s: dc_window=%q: %w", PinsEnv, val, err)
			}
			p.DynamicWindows = append(p.DynamicWindows, DynamicWindow{
				AtMs: at, Key: strings.TrimSpace(parts[0]), Value: v})
		default:
			// dc_<key>=<int|bool>: any server dynamic-config setting, by name.
			if name, ok := strings.CutPrefix(key, "dc_"); ok {
				if p.Dynamic == nil {
					p.Dynamic = map[string]any{}
				}
				v, err := parseDCValue(val)
				if err != nil {
					return p, fmt.Errorf("temporal: %s: dc_%s=%q is neither an integer nor a bool", PinsEnv, name, val)
				}
				p.Dynamic[name] = v
				continue
			}
			return p, fmt.Errorf("temporal: %s: unknown pin %q", PinsEnv, key)
		}
	}
	return p, nil
}

// parseDCValue reads one dynamic-config value: an integer, a bool, or a duration.
func parseDCValue(val string) (any, error) {
	if d, err := time.ParseDuration(val); err == nil && strings.ContainsAny(val, "numsµh") &&
		strings.ContainsAny(val, "µnumsh") && len(val) > 1 {
		if _, err := strconv.Atoi(val); err != nil {
			return d, nil
		}
	}
	if v, err := strconv.Atoi(val); err == nil {
		return v, nil
	}
	if b, err := strconv.ParseBool(val); err == nil {
		return b, nil
	}
	return nil, fmt.Errorf("%q is neither an integer, a bool, nor a duration", val)
}

func parseVocabulary(v string) ([]OpKind, error) {
	var kinds []OpKind
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		switch OpKind(part) {
		case OpActivity, OpTimer, OpFail:
			kinds = append(kinds, OpKind(part))
		default:
			return nil, fmt.Errorf("vocabulary=%q: %q is not an operation kind (have %s)",
				v, part, "activity, timer, fail")
		}
	}
	if len(kinds) == 0 {
		return nil, fmt.Errorf("vocabulary=%q names no kind", v)
	}
	return kinds, nil
}

// parseRestart reads one episode, at_ms/pause_ms.
func parseRestart(v string) (Restart, error) {
	at, pause, ok := strings.Cut(v, "/")
	if !ok {
		return Restart{}, fmt.Errorf("restart=%q must be at_ms/pause_ms", v)
	}
	a, errA := strconv.ParseInt(at, 10, 64)
	b, errB := strconv.ParseInt(pause, 10, 64)
	if errA != nil || errB != nil || a < 0 || b < 0 {
		return Restart{}, fmt.Errorf("restart=%q must be two non-negative integers", v)
	}
	return Restart{AtMs: a, PauseMs: b}, nil
}

// pick draws one of xs.
func pick(r seed.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }

// pickI64 draws one of xs.
func pickI64(r seed.RNG, xs ...int64) int64 { return xs[r.Int64N(int64(len(xs)))] }

// pickString draws one of xs.
func pickString(r seed.RNG, xs []string) string { return xs[r.Int64N(int64(len(xs)))] }
