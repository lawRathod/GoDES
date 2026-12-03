package export

import (
	seam "github.com/lawRathod/GoDES/export/seam"
	"os"
	"runtime"
	"time"

	"github.com/lawRathod/GoDES/observe"
	"github.com/lawRathod/GoDES/seed"
)

// SeedMode values for Metadata.SeedMode.
const (
	// SeedModeEnv means DSTSEED supplied a global run seed in this process.
	SeedModeEnv = "env"
	// SeedModeConfig means no global run seed was set and the config's own
	// seed was used.
	SeedModeConfig = "config"
)

// SeamMode values for Metadata.SeamMode.
const (
	// SeamModeAbsent means the binary was built without -tags=dstseam and so
	// carries no probe onto the runtime seam. This is what -stock records.
	SeamModeAbsent = "absent"
	// SeamModeOff means the probe is present but the seam is off, because
	// DSTSEED was unset or 0.
	SeamModeOff = "off"
	// SeamModeOn means the probe is present and the seam is active.
	SeamModeOn = "on"
)

// Metadata captures run-level provenance: seed, sim-time range, version, host, caller-supplied wall-clock timestamps, and the process toolchain scope (env stamp).
type Metadata struct {
	ExperimentName string            `json:"experiment_name"`
	RunID          string            `json:"run_id"`
	Seed           int64             `json:"seed"`
	SimTimeStart   int64             `json:"sim_time_start_ms"`
	SimTimeEnd     int64             `json:"sim_time_end_ms"`
	GoDESVersion   string            `json:"godes_version"`
	GitCommit      string            `json:"git_commit"`
	Host           string            `json:"host"`
	RunStartedAt   time.Time         `json:"run_started_at"`
	RunEndedAt     time.Time         `json:"run_ended_at"`
	Notes          map[string]string `json:"notes,omitempty"`
	// Env stamp (report-only, populated by StampEnv at the write boundary).
	GoVersion     string `json:"go_version,omitempty"`
	GOMAXPROCS    int    `json:"gomaxprocs,omitempty"`
	GOOS          string `json:"goos,omitempty"`
	GOARCH        string `json:"goarch,omitempty"`
	GOEXPERIMENT  string `json:"goexperiment,omitempty"`
	SeedMode      string `json:"seed_mode,omitempty"`
	EffectiveSeed int64  `json:"effective_seed,omitempty"`
	SeamMode      string `json:"seam_mode"`
}

func StampEnv(m *Metadata) {
	m.GoVersion = runtime.Version()
	m.GOMAXPROCS = runtime.GOMAXPROCS(0)
	m.GOOS = runtime.GOOS
	m.GOARCH = runtime.GOARCH
	m.GOEXPERIMENT = os.Getenv("GOEXPERIMENT")
	m.EffectiveSeed = seed.Resolve(m.Seed)
	m.SeedMode = SeedModeConfig
	if _, ok := seed.Global(); ok {
		m.SeedMode = SeedModeEnv
	}
	m.SeamMode = seamMode()
}

// seamMode maps the build-time probe and the runtime seam switch to the
// recorded string.
func seamMode() string {
	present, active := seam.SeamState()
	return seamModeFor(present, active)
}

// seamModeFor is seamMode without the probe, so the three-state mapping is
// testable in any build.
func seamModeFor(present, active bool) string {
	switch {
	case !present:
		return SeamModeAbsent
	case active:
		return SeamModeOn
	default:
		return SeamModeOff
	}
}

// ScenarioSnapshot is a single per-poll observation.
type ScenarioSnapshot struct {
	SimNowMs          int64   `json:"sim_now_ms"`
	Snapshot          any     `json:"snapshot"`
	PoolStats         any     `json:"pool_stats"`
	ScheduleToStartMs float64 `json:"schedule_to_start_ms"`
}

type Run struct {
	Config any
	// Metadata is the run provenance (marshalled as metadata.json).
	Metadata Metadata
	// MonitorSummaries are the closed monitor windows (marshalled as metrics.parquet).
	MonitorSummaries []observe.MonitorWindowSummary
	// ScenarioSnapshots are the per-poll observations (marshalled as scenario_snapshots.parquet).
	ScenarioSnapshots []ScenarioSnapshot
	Results           any
	// Log is the run log text (marshalled as run.log).
	Log string
}

// metadataSet reports whether m has any non-zero field.
func metadataSet(m Metadata) bool {
	return m.ExperimentName != "" || m.RunID != "" || m.Seed != 0 ||
		m.SimTimeStart != 0 || m.SimTimeEnd != 0 || m.GoDESVersion != "" ||
		m.GitCommit != "" || m.Host != "" || !m.RunStartedAt.IsZero() ||
		!m.RunEndedAt.IsZero() || len(m.Notes) > 0
}
