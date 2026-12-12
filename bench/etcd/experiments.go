package etcd

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lawRathod/GoDES/runner"
)

// envInt reads an integer knob from the environment, with a default.
func envInt(name string, def int) int {
	if v := runner.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// ---------------------------------------------------------------------------------------------------------
// churn

type churnWorld struct {
	Keys         int
	ValueBytes   int
	Over         int
	QuotaBytes   int
	SampleEvery  int
	EveryMs      int
	Period       string
	DefragEveryS int

	Arrival string

	// refused is a pin this world rejected; config() carries it into Build, so a typo'd pin fails the run
	// loudly instead of silently measuring the default world.
	refused string
}

// churnWorldFromEnv reads the cell as the transcript driver declared it, then lets `-pin` replace any field.
func churnWorldFromEnv() churnWorld {
	w := churnWorld{
		Keys:         envInt("DST_KEYS", 200),
		ValueBytes:   envInt("DST_VALUE", 256),
		Over:         envInt("DST_OVER", 20),
		QuotaBytes:   envInt("DST_QUOTA", 0),
		SampleEvery:  envInt("DST_SAMPLE", 200),
		EveryMs:      envInt("DST_EVERY", 0),
		Period:       runner.Getenv("DST_PERIOD"),
		DefragEveryS: envInt("DST_DEFRAG", 0),
		Arrival:      runner.Getenv("DST_ARRIVAL"),
	}
	switch w.Arrival {
	case "", "const":
		w.Arrival = ""
	case "exp":
		if w.EveryMs <= 0 {
			// The mean gap IS the pace: an exponential process with no mean is not a cell the runner can offer.
			w.refused = "DST_ARRIVAL=exp requires DST_EVERY>0 (the gaps' mean)"
		}
	default:
		w.refused = fmt.Sprintf("DST_ARRIVAL=%q unknown (known: const, exp)", w.Arrival)
	}
	if w.Keys < 1 {
		w.Keys = 1
	}
	if w.Over < 1 {
		w.Over = 1
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	// A pin replaces any exported field AFTER the env check above (quotaWorldFromEnv validates Order on
	// both sides for the same reason), so the arrival kind is re-validated against the pinned value.
	switch w.Arrival {
	case "", "const", "exp":
	default:
		w.refused = fmt.Sprintf("pinned arrival=%q unknown (known: const, exp)", w.Arrival)
	}
	if w.Arrival == "exp" && w.EveryMs <= 0 && w.refused == "" {
		w.refused = "pinned arrival=exp requires every_ms>0 (the gaps' mean)"
	}
	return w
}

func (w churnWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: w.ValueBytes, EveryMs: 0, TickMs: 100, ElectionMs: 4000,
		SnapshotCount: 1000, QuotaBytes: w.QuotaBytes}
	if w.Period != "" {
		cfg.AutoCompactMode = "periodic"
		cfg.AutoCompactRetention = w.Period
	}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

func (w churnWorld) arm() string {
	out := "-compaction-off"
	if w.Period != "" {
		out = "-compaction-on"
	}
	if w.DefragEveryS > 0 {
		out += fmt.Sprintf("-defrag%ds", w.DefragEveryS)
	}
	if w.QuotaBytes > 0 {
		out += fmt.Sprintf("-q%d", w.QuotaBytes)
	}
	if w.Arrival != "" {
		out += "-" + w.Arrival
	}
	return out
}

func (w churnWorld) String() string {
	out := fmt.Sprintf("keys=%d value_bytes=%d over=%d quota_bytes=%d sample_every=%d every_ms=%d period=%q",
		w.Keys, w.ValueBytes, w.Over, w.QuotaBytes, w.SampleEvery, w.EveryMs, w.Period)
	if w.DefragEveryS > 0 {
		out += fmt.Sprintf(" defrag_every_s=%d", w.DefragEveryS)
	}
	// Only when set, so every envelope recorded before this knob existed stays byte-identical.
	if w.Arrival != "" {
		out += fmt.Sprintf(" arrival=%s", w.Arrival)
	}
	return out
}

func (w churnWorld) logicalBytes() int64 { return int64(w.Keys * (w.ValueBytes + len("k0000"))) }

type quotaWorld struct {
	QuotaBytes int
	ValueBytes int
	Order      string
	refused    string
}

func quotaWorldFromEnv() quotaWorld {
	w := quotaWorld{
		QuotaBytes: envInt("DST_QUOTA", 512<<10),
		ValueBytes: envInt("DST_VALUE", 4096),
		Order:      runner.Getenv("DST_ORDER"),
	}
	if w.Order == "" {
		w.Order = "disarm-first"
	}
	if w.Order != "disarm-first" && w.Order != "defrag-first" {
		w.refused = fmt.Sprintf("order must be disarm-first or defrag-first, got %q", w.Order)
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	if w.Order != "disarm-first" && w.Order != "defrag-first" {
		w.refused = fmt.Sprintf("order must be disarm-first or defrag-first, got %q", w.Order)
	}
	return w
}

func (w quotaWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: w.ValueBytes, EveryMs: 0, TickMs: 100, ElectionMs: 4000,
		SnapshotCount: 1000, QuotaBytes: w.QuotaBytes}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

func (w quotaWorld) String() string {
	return fmt.Sprintf("quota_bytes=%d value_bytes=%d order=%s", w.QuotaBytes, w.ValueBytes, w.Order)
}

// quotaStep is one probe of the episode: what a write did, and what the node said its own state was.
type quotaStep struct {
	Step    string `json:"step"`
	Note    string `json:"note"`
	OK      bool   `json:"ok"`
	Err     string `json:"err"`
	DBSize  int64  `json:"db_size"`
	DBInUse int64  `json:"db_in_use"`
	Raft    uint64 `json:"raft_index"`
	Alarms  string `json:"alarms"`
	// Layer is this bench's reading of WHY the write was refused: over quota (the RPC check may refuse) or
	// below it (only the alarm's capped applier can).
	Layer string `json:"layer"`
}

// ---------------------------------------------------------------------------------------------------------
// lease

type leaseWorld struct {
	TTLSeconds int
	LeasedKeys int
	Load       int
	RunMs      int
	refused    string
}

func leaseWorldFromEnv() leaseWorld {
	w := leaseWorld{
		TTLSeconds: envInt("DST_TTL", 2),
		LeasedKeys: envInt("DST_LEASED", 1),
		Load:       envInt("DST_LOAD", 8),
		RunMs:      envInt("DST_RUN_MS", 8000),
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	if w.LeasedKeys < 1 {
		w.LeasedKeys = 1
	}
	return w
}

func (w leaseWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: 64, EveryMs: 10, TickMs: 100, ElectionMs: 4000, SnapshotCount: 1000}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

func (w leaseWorld) String() string {
	return fmt.Sprintf("ttl_s=%d leased_keys=%d load=%d run_ms=%d", w.TTLSeconds, w.LeasedKeys, w.Load, w.RunMs)
}

// leaseSample is one point of the lease's own testimony.
type leaseSample struct {
	AtMs    int64 `json:"at_ms"`
	TTL     int64 `json:"ttl_s"`
	Present int   `json:"keys_present"`
}

// ---------------------------------------------------------------------------------------------------------
// disk

type diskWorld struct {
	Puts       int
	EveryMs    int
	Writers    int
	ValueBytes int
	TimeoutMs  int
	refused    string
}

func diskWorldFromEnv() diskWorld {
	w := diskWorld{
		Puts:       envInt("DST_PUTS", 150),
		EveryMs:    envInt("DST_EVERY", 20),
		Writers:    envInt("DST_WRITERS", 1),
		ValueBytes: envInt("DST_VALUE", 256),
		TimeoutMs:  envInt("DST_TIMEOUT", 0),
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	if w.Writers < 1 {
		w.Writers = 1
	}
	if w.Puts < 1 {
		w.Puts = 1
	}
	return w
}

func (w diskWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: w.ValueBytes, EveryMs: w.EveryMs, TickMs: 100,
		ElectionMs: 4000, SnapshotCount: 1000}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

// arm names the CELL for the run's path: the profile it was faulted with, its writer count, and any window override.
func (w diskWorld) arm() string {
	profile := runner.Getenv("DSTFAULTS")
	if profile == "" || profile == "0" || profile == "off" {
		profile = "quiet"
	}
	out := fmt.Sprintf("%s-w%d", profile, w.Writers)
	if win := runner.Getenv("DSTWINDOW"); win != "" {
		out += "-win" + strings.ReplaceAll(win, ",", "-")
	}
	if w.TimeoutMs > 0 {
		out += fmt.Sprintf("-dl%d", w.TimeoutMs)
	}
	return out
}

func (w diskWorld) String() string {
	return fmt.Sprintf("puts=%d every_ms=%d writers=%d value_bytes=%d timeout_ms=%d",
		w.Puts, w.EveryMs, w.Writers, w.ValueBytes, w.TimeoutMs)
}

// phaseAgg is one window of the disk cell: how many writes landed there, and their latency percentiles.
type phaseAgg struct {
	Writes int     `json:"writes"`
	Errors int     `json:"errors"`
	P50    int64   `json:"p50_ms"`
	P90    int64   `json:"p90_ms"`
	P99    int64   `json:"p99_ms"`
	Max    int64   `json:"max_ms"`
	Lats   []int64 `json:"-"`
}

func (p *phaseAgg) add(lat int64, err error) {
	p.Writes++
	if err != nil {
		p.Errors++
	}
	p.Lats = append(p.Lats, lat)
}

func (p *phaseAgg) finish() {
	if p.Writes == 0 {
		return
	}
	p.P50, p.P90, p.P99, p.Max = percentile(p.Lats, 50), percentile(p.Lats, 90), percentile(p.Lats, 99), percentile(p.Lats, 100)
}

// ---------------------------------------------------------------------------------------------------------
// metrics

type metricsWorld struct {
	QuotaBytes int
	Keys       int
	ValueBytes int
	Over       int
	Metrics    string
	refused    string
}

func metricsWorldFromEnv() metricsWorld {
	w := metricsWorld{
		QuotaBytes: envInt("DST_QUOTA", 512<<10),
		Keys:       envInt("DST_KEYS", 200),
		ValueBytes: envInt("DST_VALUE", 256),
		Over:       envInt("DST_OVER", 10),
		Metrics:    runner.Getenv("DST_METRICS"),
	}
	if w.Metrics == "" {
		w.Metrics = "127.0.0.1:40020"
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	return w
}

func (w metricsWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: w.ValueBytes, EveryMs: 0, TickMs: 100, ElectionMs: 4000,
		SnapshotCount: 1000, QuotaBytes: w.QuotaBytes, MetricsAddr: w.Metrics}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

func (w metricsWorld) String() string {
	return fmt.Sprintf("keys=%d value_bytes=%d over=%d quota_bytes=%d metrics=%s",
		w.Keys, w.ValueBytes, w.Over, w.QuotaBytes, w.Metrics)
}

func (w metricsWorld) logicalBytes() int64 { return int64(w.Keys * (w.ValueBytes + len("k0000"))) }

// metricSample is one scrape of both gauges, with the node's own status beside them so the scrape can be
// cross-checked rather than trusted.
type metricSample struct {
	Label       string `json:"label"`
	Alloc       int64  `json:"alloc"`
	InUse       int64  `json:"in_use"`
	StatusSize  int64  `json:"status_size"`
	StatusInUse int64  `json:"status_in_use"`
	AllocPct    string `json:"alloc_pct_of_quota"`
	InUsePct    string `json:"in_use_pct_of_quota"`
}

var _ = strings.Join // keep the import honest if a String() ever stops using it

// ---------------------------------------------------------------------------------------------------------
// lifecycle (brief 01, B1: one continuous run through the whole episode)

type lifecycleWorld struct {
	DiskPinned                    bool
	DiskWalMs                     int
	DiskDbMs                      int
	DiskPerClass                  bool
	DiskReadMs                    int
	DiskWriteMs                   int
	DiskFsyncMs                   int
	DiskJitterPct                 int
	DiskFsyncBandwidthBytesPerSec int
	QuotaBytes                    int
	ValueBytes                    int
	Queue                         int
	HoldMs                        int
	ReleaseMs                     int
	refused                       string
}

func lifecycleWorldFromEnv() lifecycleWorld {
	w := lifecycleWorld{
		QuotaBytes: envInt("DST_QUOTA", 2<<20),
		ValueBytes: envInt("DST_VALUE", 4096),
		Queue:      envInt("DST_QUEUE", 1500),
		HoldMs:     envInt("DST_HOLD", 3) * 1000,
		ReleaseMs:  envInt("DST_STORM", 10) * 1000,
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	return w
}

func (w lifecycleWorld) config() Config {
	cfg := Config{Puts: 0, ValueBytes: w.ValueBytes, EveryMs: 0, TickMs: 100, ElectionMs: 4000,
		SnapshotCount: 1000, QuotaBytes: w.QuotaBytes,
		DiskPinned: w.DiskPinned || diskPinsSet(), DiskWalMs: w.DiskWalMs, DiskDbMs: w.DiskDbMs, DiskPerClass: w.DiskPerClass,
		DiskReadMs: w.DiskReadMs, DiskWriteMs: w.DiskWriteMs, DiskFsyncMs: w.DiskFsyncMs,
		DiskJitterPct: w.DiskJitterPct, DiskFsyncBandwidthBytesPerSec: w.DiskFsyncBandwidthBytesPerSec}
	if w.refused != "" {
		cfg.pinErr = w.refused
	}
	return cfg
}

func (w lifecycleWorld) String() string {
	return fmt.Sprintf("quota_bytes=%d value_bytes=%d queue=%d hold_ms=%d release_ms=%d",
		w.QuotaBytes, w.ValueBytes, w.Queue, w.HoldMs, w.ReleaseMs)
}

type lifecycleState struct {
	runDir    string
	quota     int
	holdMs    int
	releaseMs int
	queue     int
	workers   int

	accepted atomic.Int64
	refused  atomic.Int64

	writeLatMu sync.Mutex
	writeLat   []int64

	samples     []lifeSample
	steps       []lifeStep
	relatchAtMs int64
	csvPath     string
	// probeAfterDefrag / probeAfterDisarm are the two-wheel probes: a write attempted once the file is small and
	// the alarm is still up (must be refused), and once more after the disarm (must be accepted).
	probeAfterDefrag, probeAfterDisarm lifeStep
}

type lifeSample struct {
	AtMs      int64  `json:"at_ms"`
	Phase     string `json:"phase"`
	DBSize    int64  `json:"db_size"`
	DBInUse   int64  `json:"db_in_use"`
	Alarm     bool   `json:"alarm"`
	RaftIndex uint64 `json:"raft_index"`
	Accepted  int64  `json:"accepted"`
	Refused   int64  `json:"refused"`
}

type lifeStep struct {
	Name   string `json:"name"`
	AtMs   int64  `json:"at_ms"`
	OK     bool   `json:"ok"`
	Err    string `json:"err"`
	DBSize int64  `json:"db_size"`
	InUse  int64  `json:"db_in_use"`
	Alarms string `json:"alarms"`
}

// metastableState is the cell's book: per-second counts, the latch ledger, and the operator's ledger.
type metastableState struct {
	world metastableWorld

	accepted atomic.Int64
	refused  atomic.Int64

	writeLatMu sync.Mutex
	writeLat   []int64

	mu           sync.Mutex
	secs         []metaSecond
	latchRaises  []int64 // virtual ms of each rising edge
	latchDrops   []int64 // virtual ms of each falling edge
	remediations []metaRemediation
	remediating  atomic.Bool

	runDir      string
	csvPath     string
	stoppedAtMs int64
	// cap is the queue's current capacity, shed the arrivals dropped for want of room, killAtMs when the kill
	// switch fired (0 = never). This split is what makes D4's "bound the queue" a knob rather than a rewrite.
	cap      atomic.Int64
	admitted atomic.Int64
	shed     atomic.Int64
	killAtMs atomic.Int64
	// rule8Probe is the write attempted after the arrivals were withdrawn (Phase D's rule-8 test): an accepted
	// write is the client's evidence that the state did not outlast its trigger.
	rule8Probe bool
	rule8Err   string
	// jobs is the queue channel in brief 02's queue arms, so the sampler can read its length (0 = open loop).
	jobs chan string
	// burstDoneMs is when the transient trigger finished (brief 02's T1), 0 = no burst.
	burstDoneMs int64
	// inflight is the number of queued jobs a worker holds and has not committed yet; backlog = len(jobs) +
	// inflight, i.e. the writes the client has taken and not committed (the 1 s gauge the brief asks for).
	inflight atomic.Int64
	// discardAtMs / discarded are P5's intervention: when the backlog was dropped and how many writes it held.
	discardAtMs int64
	discarded   int64
	// dropped counts writes the client LOST: the `drop` arm's refusals and `budget5`'s spent budgets. A
	// persistent cell with dropped > 0 is not the same object as one that kept every write.
	dropped atomic.Int64
	// seed is the run seed, so the exponential arms' jitter is reproducible.
	seed int64
}

type metaSecond struct {
	AtMs       int64 `json:"at_ms"`
	Accepted   int64 `json:"accepted"`
	Refused    int64 `json:"refused"`
	DBSize     int64 `json:"db_size"`
	DBInUse    int64 `json:"db_in_use"`
	Alarm      bool  `json:"alarm"`
	Remediated int64 `json:"remediations"`
	QueueLen   int   `json:"queue_len"`
	Backlog    int64 `json:"backlog"`
}

type metaRemediation struct {
	StartMs       int64  `json:"start_ms"`
	DelayMs       int64  `json:"delay_ms"`
	TookMs        int64  `json:"took_ms"`
	Compact       string `json:"compact_err"`
	Defrag        string `json:"defrag_err"`
	Disarm        string `json:"disarm_err"`
	AllocBef      int64  `json:"alloc_before"`
	AllocAft      int64  `json:"alloc_after"`
	CompactMs     int64  `json:"compact_ms"`
	DefragMs      int64  `json:"defrag_ms"`
	DisarmMs      int64  `json:"disarm_ms"`
	BacklogBefore int64  `json:"backlog_before"`
	BacklogAfter  int64  `json:"backlog_after"`
}

// metastableWorld is Phase D's world: the arrivals, the operator's reaction delay, and the run length.
type metastableWorld struct {
	// The disk cost this cell ran with, in simulated milliseconds per call (0 = not declared). They are
	// ordinary knobs, so `-pin disk_fsync_ms=4` names them and the record carries them in its world.
	DiskPinned                    bool
	DiskWalMs                     int
	DiskDbMs                      int
	DiskPerClass                  bool
	DiskReadMs                    int
	DiskWriteMs                   int
	DiskFsyncMs                   int
	DiskJitterPct                 int
	DiskFsyncBandwidthBytesPerSec int
	QuotaBytes                    int
	ValueBytes                    int
	Rate                          int    // arrivals per second, aggregate
	Workers                       int    // concurrent writers
	OperatorDelayMs               int    // the operator's reaction delay: on NOSPACE, wait this long, then remediate
	HorizonMs                     int    // run length (virtual ms)
	Arm                           string // "sync" | "backoff" — the client's retry discipline after a refusal
	Arrival                       string
	Keys                          int
	StopLoadMs                    int
	Queue                         int
	KillSwitchMs                  int
	// AutoCompact is etcd's --auto-compaction-retention ("2s", "10", "" = off), for brief 02's world where the
	// quota sits ABOVE the plateau so the control never refuses.
	AutoCompact string
	BurstAtMs   int
	BurstWrites int
	// KillAtMid bounds the queue at the horizon's midpoint (brief 02's kill switch), in addition to
	// KillSwitchMs (which bounds it KillSwitchMs after the first alarm). Whichever fires first wins.
	KillAtMid bool
	QueueCap  int
	PollMs    int
	RetryMs   int
	// BurstWindowMs spreads the trigger's BurstWrites over a window instead of firing them at one instant.
	// 0 = instant. The brief's T1 is "X extra writes inside a window W" with W >= 5 s.
	BurstWindowMs int
	// DiscardAtMs is P5's intervention: at this instant the client discards its whole backlog (nothing else
	// changes), so the run itself shows whether recovery follows. 0 = off.
	DiscardAtMs int
	refused     string
}

func metastableWorldFromEnv() metastableWorld {
	w := metastableWorld{
		QuotaBytes:      envInt("DST_QUOTA", 2<<20),
		ValueBytes:      envInt("DST_VALUE", 4096),
		Rate:            envInt("DST_RATE", 350),
		Workers:         envInt("DST_WORKERS", 8),
		OperatorDelayMs: envInt("DST_OPERATOR_DELAY_MS", 1000),
		HorizonMs:       envInt("DST_HORIZON_MS", 120000),
		Arm:             runner.Getenv("DST_RETRY"),
		Arrival:         runner.Getenv("DST_ARRIVAL"),
		Keys:            envInt("DST_KEYS", 200),
		StopLoadMs:      envInt("DST_STOP_LOAD_MS", 0),
		Queue:           envInt("DST_QUEUE", 0),
		KillSwitchMs:    envInt("DST_KILL_SWITCH_MS", 0),
		AutoCompact:     runner.Getenv("DST_AUTOCOMPACT"),
		BurstAtMs:       envInt("DST_BURST_AT_MS", 0),
		BurstWrites:     envInt("DST_BURST_WRITES", 0),
		KillAtMid:       runner.Getenv("DST_KILL_AT_MID") == "1",
		QueueCap:        envInt("DST_QUEUE_CAP", -1),
	}
	if w.Arm == "" {
		w.Arm = "sync"
	}
	if _, err := runner.ApplyPins(&w); err != nil {
		w.refused = err.Error()
	}
	if w.Workers < 1 {
		w.Workers = 1
	}
	if w.Rate < 1 {
		w.Rate = 1
	}
	return w
}
