package export

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/observe"
	"github.com/lawRathod/GoDES/seed"
	"github.com/parquet-go/parquet-go"
)

// syntheticRun returns a deterministic Run for testing.
func syntheticRun() Run {
	return Run{
		Config: map[string]any{
			"burst_count": 500,
			"threshold":   50,
			"seed":        int64(42),
		},
		Metadata: Metadata{
			ExperimentName: "test_experiment",
			RunID:          "run-001",
			Seed:           42,
			SimTimeStart:   0,
			SimTimeEnd:     60000,
			GoDESVersion:   "0.1.0",
			GitCommit:      "abc123",
			Host:           "testhost",
			RunStartedAt:   time.Date(2026, 7, 28, 10, 0, 0, 0, time.UTC),
			RunEndedAt:     time.Date(2026, 7, 28, 10, 1, 0, 0, time.UTC),
			Notes:          map[string]string{"env": "test"},
		},
		MonitorSummaries: []observe.MonitorWindowSummary{
			{StartMs: 0, EndMs: 1000, QueueMean: 1.5, QueueMax: 5, CompletedIn: 10, CompletedLt: 2, Dropped: 0, Timeouts: 0, Retries: 3},
			{StartMs: 1000, EndMs: 2000, QueueMean: 2.0, QueueMax: 8, CompletedIn: 8, CompletedLt: 4, Dropped: 1, Timeouts: 0, Retries: 5},
			{StartMs: 2000, EndMs: 3000, QueueMean: 3.5, QueueMax: 12, CompletedIn: 5, CompletedLt: 6, Dropped: 2, Timeouts: 1, Retries: 8},
		},
		ScenarioSnapshots: []ScenarioSnapshot{
			{
				SimNowMs:          1000,
				Snapshot:          map[string]any{"queue_mean": 1.5, "retry_amp": 1.2},
				PoolStats:         map[string]any{"busy": 2, "waiters": 0, "total": 10},
				ScheduleToStartMs: 50.0,
			},
			{
				SimNowMs:          2000,
				Snapshot:          map[string]any{"queue_mean": 3.5, "retry_amp": 2.5},
				PoolStats:         map[string]any{"busy": 5, "waiters": 1, "total": 25},
				ScheduleToStartMs: 150.0,
			},
		},
		Results: map[string]any{
			"retry_amplification": 1.8,
			"verdict":             "metastable",
		},
		Log: "2026-07-28T10:00:00Z starting experiment\n2026-07-28T10:01:00Z experiment complete\n",
	}
}

func TestRunExporter_Determinism(t *testing.T) {
	// Same input produces byte-identical output across two runs.
	run1 := syntheticRun()
	run2 := syntheticRun()

	dir1 := t.TempDir()
	dir2 := t.TempDir()

	if err := ExportRun(dir1, run1); err != nil {
		t.Fatalf("ExportRun dir1: %v", err)
	}
	if err := ExportRun(dir2, run2); err != nil {
		t.Fatalf("ExportRun dir2: %v", err)
	}

	// Compare every file.
	files := []string{"config.json", "metadata.json", "metrics.parquet", "scenario_snapshots.parquet", "results.json", "run.log"}
	for _, name := range files {
		b1, err := os.ReadFile(filepath.Join(dir1, name))
		if err != nil {
			t.Fatalf("read %s from dir1: %v", name, err)
		}
		b2, err := os.ReadFile(filepath.Join(dir2, name))
		if err != nil {
			t.Fatalf("read %s from dir2: %v", name, err)
		}
		if string(b1) != string(b2) {
			t.Errorf("file %s differs between runs:\ndir1: %q\ndir2: %q", name, b1, b2)
		}
	}
}

func TestRunExporter_MetricsRowCount(t *testing.T) {
	// Parquet row count matches window count.
	run := syntheticRun()
	dir := t.TempDir()

	if err := ExportRun(dir, run); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}

	// Read metrics.parquet and verify row count.
	f, err := os.Open(filepath.Join(dir, "metrics.parquet"))
	if err != nil {
		t.Fatalf("open metrics.parquet: %v", err)
	}
	defer f.Close()

	pqr := parquet.NewReader(f)
	rowCount := 0
	for {
		var row observe.MonitorWindowSummary
		if err := pqr.Read(&row); err != nil {
			break
		}
		rowCount++
	}
	pqr.Close()

	if rowCount != len(run.MonitorSummaries) {
		t.Errorf("metrics.parquet: got %d rows, want %d", rowCount, len(run.MonitorSummaries))
	}
}

func TestRunExporter_BadPath(t *testing.T) {
	// New returns error on invalid path.
	_, err := New("/nonexistent/parent/child")
	if err == nil {
		t.Error("New: expected error for invalid path, got nil")
	}
}

func TestRunExporter_AllFilesPresent(t *testing.T) {
	// All expected files are created.
	run := syntheticRun()
	dir := t.TempDir()

	if err := ExportRun(dir, run); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}

	expected := []string{"config.json", "metadata.json", "metrics.parquet", "scenario_snapshots.parquet", "results.json", "run.log"}
	for _, name := range expected {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected file %s not found: %v", name, err)
		}
	}
}

func TestRunExporter_RoundTrip(t *testing.T) {
	// Write then parse back.
	run := syntheticRun()
	dir := t.TempDir()

	if err := ExportRun(dir, run); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}

	// Parse metadata.json back.
	metaBytes, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatalf("read metadata.json: %v", err)
	}
	var meta Metadata
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatalf("unmarshal metadata.json: %v", err)
	}
	if meta.ExperimentName != run.Metadata.ExperimentName {
		t.Errorf("metadata.ExperimentName: got %q, want %q", meta.ExperimentName, run.Metadata.ExperimentName)
	}
	if meta.Seed != run.Metadata.Seed {
		t.Errorf("metadata.Seed: got %d, want %d", meta.Seed, run.Metadata.Seed)
	}

	// Parse metrics.parquet back.
	f, err := os.Open(filepath.Join(dir, "metrics.parquet"))
	if err != nil {
		t.Fatalf("open metrics.parquet: %v", err)
	}
	defer f.Close()

	pqr := parquet.NewReader(f)
	var summaries []observe.MonitorWindowSummary
	for {
		var s observe.MonitorWindowSummary
		if err := pqr.Read(&s); err != nil {
			break
		}
		summaries = append(summaries, s)
	}
	pqr.Close()

	if len(summaries) != len(run.MonitorSummaries) {
		t.Errorf("metrics.parquet: got %d summaries, want %d", len(summaries), len(run.MonitorSummaries))
	}
	for i, s := range summaries {
		want := run.MonitorSummaries[i]
		if s.StartMs != want.StartMs || s.EndMs != want.EndMs || s.QueueMean != want.QueueMean {
			t.Errorf("metrics[%d]: got %+v, want %+v", i, s, want)
		}
	}

	// Parse scenario_snapshots.parquet back.
	snapF, err := os.Open(filepath.Join(dir, "scenario_snapshots.parquet"))
	if err != nil {
		t.Fatalf("open scenario_snapshots.parquet: %v", err)
	}
	defer snapF.Close()

	snapPqr := parquet.NewReader(snapF)
	var gotSnapshots []ScenarioSnapshot
	for {
		var row sPSRow
		if err := snapPqr.Read(&row); err != nil {
			break
		}
		var snapshot any
		if len(row.SnapshotJSON) > 0 {
			if err := json.Unmarshal(row.SnapshotJSON, &snapshot); err != nil {
				t.Fatalf("unmarshal snapshot: %v", err)
			}
		}
		var poolStats any
		if len(row.PoolStatsJSON) > 0 {
			if err := json.Unmarshal(row.PoolStatsJSON, &poolStats); err != nil {
				t.Fatalf("unmarshal pool_stats: %v", err)
			}
		}
		gotSnapshots = append(gotSnapshots, ScenarioSnapshot{
			SimNowMs:          row.SimNowMs,
			Snapshot:          snapshot,
			PoolStats:         poolStats,
			ScheduleToStartMs: row.ScheduleToStartMs,
		})
	}
	snapPqr.Close()

	if len(gotSnapshots) != len(run.ScenarioSnapshots) {
		t.Errorf("scenario_snapshots.parquet: got %d snapshots, want %d", len(gotSnapshots), len(run.ScenarioSnapshots))
	}
	for i, got := range gotSnapshots {
		want := run.ScenarioSnapshots[i]
		if got.SimNowMs != want.SimNowMs || got.ScheduleToStartMs != want.ScheduleToStartMs {
			t.Errorf("snapshot[%d]: SimNowMs=%d want %d, S2S=%f want %f", i, got.SimNowMs, want.SimNowMs, got.ScheduleToStartMs, want.ScheduleToStartMs)
		}
		// Snapshot and PoolStats are JSON round-tripped from 'any', verify non-nil.
		if got.Snapshot == nil && want.Snapshot != nil {
			t.Errorf("snapshot[%d]: Snapshot is nil but expected non-nil", i)
		}
		if got.PoolStats == nil && want.PoolStats != nil {
			t.Errorf("snapshot[%d]: PoolStats is nil but expected non-nil", i)
		}
	}
}

func TestRunExporter_SnapshotNewFieldsRoundTrip(t *testing.T) {
	run := syntheticRun()
	snap := map[string]any{
		"simTime":                      int64(100),
		"queueMean":                    float64(7),
		"HistoryReschedulerDepth":      uint64(3),
		"HistoryPendingTasks":          uint64(20),
		"MatchingBacklogCount":         uint64(7),
		"PhysicalMatchingBacklogCount": uint64(2),
		"ReschedulerDepth":             uint64(3),
		"ScheduleToStartLatency":       float64(2.25),
		"S2SCount":                     uint64(2),
		"S2SHistogram":                 [32]uint64{0, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	}
	run.ScenarioSnapshots[0].Snapshot = snap

	dir := t.TempDir()
	if err := ExportRun(dir, run); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}

	f, err := os.Open(filepath.Join(dir, "scenario_snapshots.parquet"))
	if err != nil {
		t.Fatalf("open scenario_snapshots.parquet: %v", err)
	}
	defer f.Close()

	var row sPSRow
	if err := parquet.NewReader(f).Read(&row); err != nil {
		t.Fatalf("read first row: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(row.SnapshotJSON, &got); err != nil {
		t.Fatalf("unmarshal snapshot JSON: %v", err)
	}

	checks := []struct {
		key  string
		want float64
	}{
		{"MatchingBacklogCount", 7},
		{"PhysicalMatchingBacklogCount", 2},
		{"HistoryPendingTasks", 20},
		{"HistoryReschedulerDepth", 3},
		{"ReschedulerDepth", 3},
		{"S2SCount", 2},
		{"ScheduleToStartLatency", 2.25},
	}
	for _, c := range checks {
		gotV, ok := got[c.key]
		if !ok {
			t.Errorf("snapshot JSON missing field %q — new fields must round-trip", c.key)
			continue
		}
		gotF, ok := gotV.(float64)
		if !ok {
			t.Errorf("snapshot field %q: got %T, want float64", c.key, gotV)
			continue
		}
		if gotF != c.want {
			t.Errorf("snapshot field %q: got %v, want %v", c.key, gotF, c.want)
		}
	}

	// The S2S histogram (array) round-trips as a JSON array of 32 numbers.
	hist, ok := got["S2SHistogram"].([]any)
	if !ok {
		t.Fatalf("S2SHistogram: got %T, want []any", got["S2SHistogram"])
	}
	if len(hist) != 32 {
		t.Errorf("S2SHistogram: got %d elements, want 32", len(hist))
	}
	if hist[1].(float64) != 1 || hist[2].(float64) != 1 {
		t.Errorf("S2SHistogram: buckets 1,2 = %v,%v want 1,1", hist[1], hist[2])
	}
}

func TestWriteMetadata_EnvStamp(t *testing.T) {
	run := syntheticRun()
	dir := t.TempDir()
	if err := ExportRun(dir, run); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatalf("read metadata.json: %v", err)
	}
	var meta Metadata
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatalf("unmarshal metadata.json: %v", err)
	}
	if meta.GoVersion != runtime.Version() {
		t.Errorf("metadata.go_version = %q, want %q", meta.GoVersion, runtime.Version())
	}
	if meta.GOMAXPROCS != runtime.GOMAXPROCS(0) {
		t.Errorf("metadata.gomaxprocs = %d, want %d", meta.GOMAXPROCS, runtime.GOMAXPROCS(0))
	}
	if meta.GOOS != runtime.GOOS {
		t.Errorf("metadata.goos = %q, want %q", meta.GOOS, runtime.GOOS)
	}
	if meta.GOARCH != runtime.GOARCH {
		t.Errorf("metadata.goarch = %q, want %q", meta.GOARCH, runtime.GOARCH)
	}
	if meta.GOEXPERIMENT != os.Getenv("GOEXPERIMENT") {
		t.Errorf("metadata.goexperiment = %q, want %q", meta.GOEXPERIMENT, os.Getenv("GOEXPERIMENT"))
	}
	// Seed provenance: the mode names whether a global run seed was
	// present, and the effective seed is what Seed resolves to.
	wantMode := SeedModeConfig
	if _, ok := seed.Global(); ok {
		wantMode = SeedModeEnv
	}
	if meta.SeedMode != wantMode {
		t.Errorf("metadata.seed_mode = %q, want %q", meta.SeedMode, wantMode)
	}
	if meta.EffectiveSeed != seed.Resolve(meta.Seed) {
		t.Errorf("metadata.effective_seed = %d, want seed.Resolve(%d) = %d",
			meta.EffectiveSeed, meta.Seed, seed.Resolve(meta.Seed))
	}
}

func TestRunExporter_PartialRun(t *testing.T) { // ExportRun handles zero-value fields gracefully.
	run := Run{
		Config: map[string]any{"seed": 1},
		Log:    "partial run\n",
	}
	dir := t.TempDir()

	if err := ExportRun(dir, run); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}

	// Only config.json and run.log should exist.
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Error("config.json not found")
	}
	if _, err := os.Stat(filepath.Join(dir, "run.log")); err != nil {
		t.Error("run.log not found")
	}

	// metadata.json should NOT exist (zero-value Metadata).
	if _, err := os.Stat(filepath.Join(dir, "metadata.json")); err == nil {
		t.Error("metadata.json exists but should not (zero-value Metadata)")
	}
}

// TestSeedStampCannotMoveAGateFile is the contract: the seed provenance stamp (SeedMode + EffectiveSeed) lands in metadata.json only.
func TestSeedStampCannotMoveAGateFile(t *testing.T) {
	// The stamp reads the process-wide global seed, so the pair only differs
	// when the seeds resolve differently; assert exactly that condition.
	stampedA, stampedB := syntheticRun(), syntheticRun()
	stampedA.Metadata.Seed = 42
	stampedB.Metadata.Seed = 7
	dirA, dirB := t.TempDir(), t.TempDir()
	if err := ExportRun(dirA, stampedA); err != nil {
		t.Fatalf("ExportRun A: %v", err)
	}
	if err := ExportRun(dirB, stampedB); err != nil {
		t.Fatalf("ExportRun B: %v", err)
	}

	gate := []string{"config.json", "results.json", "metrics.parquet", "scenario_snapshots.parquet"}
	for _, name := range gate {
		a, errA := os.ReadFile(filepath.Join(dirA, name))
		b, errB := os.ReadFile(filepath.Join(dirB, name))
		if (errA == nil) != (errB == nil) {
			t.Fatalf("%s: written in one run only (errA=%v errB=%v)", name, errA, errB)
		}
		if errA != nil {
			t.Errorf("%s: not written at all — the gate file set is incomplete", name)
			continue
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s moved when only Metadata.Seed changed — the seed stamp is not report-only", name)
		}
	}

	metaA, metaB := readMetadata(t, dirA), readMetadata(t, dirB)
	if metaA.Seed != 42 || metaB.Seed != 7 {
		t.Errorf("metadata.seed = %d/%d, want 42/7", metaA.Seed, metaB.Seed)
	}
	sameResolved := seed.Resolve(42) == seed.Resolve(7)
	rawA, _ := os.ReadFile(filepath.Join(dirA, "metadata.json"))
	rawB, _ := os.ReadFile(filepath.Join(dirB, "metadata.json"))
	if bytes.Equal(rawA, rawB) {
		t.Error("metadata.json is byte-identical although Metadata.Seed differs — the stamp is not written")
	}
	if got := metaA.EffectiveSeed == metaB.EffectiveSeed; got != sameResolved {
		t.Errorf("effective seeds %d/%d: equal=%v, want %v", metaA.EffectiveSeed, metaB.EffectiveSeed, got, sameResolved)
	}
}

// readMetadata loads metadata.json from dir.
func readMetadata(t *testing.T, dir string) Metadata {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatalf("read metadata.json: %v", err)
	}
	var m Metadata
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal metadata.json: %v", err)
	}
	return m
}

// TestSeamModeFor pins the three-state mapping: no probe is absent, a present probe with the runtime switch off is off, and a present, active probe is on.
func TestSeamModeFor(t *testing.T) {
	cases := []struct {
		present, active bool
		want            string
	}{
		{false, false, SeamModeAbsent},
		{false, true, SeamModeAbsent},
		{true, false, SeamModeOff},
		{true, true, SeamModeOn},
	}
	for _, c := range cases {
		if got := seamModeFor(c.present, c.active); got != c.want {
			t.Errorf("seamModeFor(%v,%v) = %q, want %q", c.present, c.active, got, c.want)
		}
	}
}

// TestSeamStampCannotMoveAGateFile is the report-only contract for SeamMode: the observed state lands in metadata.json and never in the determinism gate file set.
func TestSeamStampCannotMoveAGateFile(t *testing.T) {
	dir := t.TempDir()
	if err := ExportRun(dir, syntheticRun()); err != nil {
		t.Fatalf("ExportRun: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatalf("read metadata.json: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"seam_mode"`)) {
		t.Error("metadata.json does not carry seam_mode — the field vanished")
	}
	if got, want := readMetadata(t, dir).SeamMode, seamMode(); got != want {
		t.Errorf("metadata.seam_mode = %q, want the observed %q", got, want)
	}

	// The gate file set is the one TestSeedStampCannotMoveAGateFile compares.
	for _, name := range []string{"config.json", "results.json", "metrics.parquet", "scenario_snapshots.parquet"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if bytes.Contains(b, []byte("seam_mode")) {
			t.Errorf("%s carries seam_mode — the stamp is not report-only", name)
		}
	}
}
