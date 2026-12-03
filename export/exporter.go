package export

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lawRathod/GoDES/observe"
	"github.com/parquet-go/parquet-go"
)

// parquetOpt are options applied to all Parquet writes for deterministic
// output: Snappy compression and a fixed CreatedBy string.
var parquetOpt = []parquet.WriterOption{
	parquet.Compression(&parquet.Snappy),
	parquet.CreatedBy("GoDES", "0.1.0", "github.com/lawRathod/GoDES"),
}

// RunExporter writes structured run data to a directory.
type RunExporter struct {
	dir string
}

// New creates a RunExporter that writes to dir. The directory is created
// if it does not exist. Returns an error if the directory cannot be created.
func New(dir string) (*RunExporter, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("export: create directory %q: %w", dir, err)
	}
	return &RunExporter{dir: dir}, nil
}

// Dir returns the output directory path.
func (e *RunExporter) Dir() string {
	return e.dir
}

// WriteConfig writes v as pretty-printed JSON to config.json.
func (e *RunExporter) WriteConfig(v any) error {
	return writePrettyJSON(filepath.Join(e.dir, "config.json"), v)
}

func (e *RunExporter) WriteMetadata(m Metadata) error {
	StampEnv(&m)
	return writePrettyJSON(filepath.Join(e.dir, "metadata.json"), m)
}

// WriteMetrics writes summaries as a Parquet file to metrics.parquet.
// The output is deterministic: summaries are written in the order provided.
func (e *RunExporter) WriteMetrics(summaries []observe.MonitorWindowSummary) error {
	if len(summaries) == 0 {
		return nil
	}
	return parquet.WriteFile(filepath.Join(e.dir, "metrics.parquet"), summaries, parquetOpt...)
}

// sPSRow is the Parquet row type for scenario snapshots; 'any' fields are
// serialized as JSON bytes.
type sPSRow struct {
	SimNowMs          int64   `parquet:"sim_now_ms"`
	SnapshotJSON      []byte  `parquet:"snapshot"`
	PoolStatsJSON     []byte  `parquet:"pool_stats"`
	ScheduleToStartMs float64 `parquet:"schedule_to_start_ms"`
}

// WriteScenarioSnapshots writes s as a Parquet file to scenario_snapshots.parquet.
func (e *RunExporter) WriteScenarioSnapshots(s []ScenarioSnapshot) error {
	if len(s) == 0 {
		return nil
	}
	rows := make([]sPSRow, len(s))
	for i, ss := range s {
		snapJSON, err := json.Marshal(ss.Snapshot)
		if err != nil {
			return fmt.Errorf("export: marshal snapshot: %w", err)
		}
		poolJSON, err := json.Marshal(ss.PoolStats)
		if err != nil {
			return fmt.Errorf("export: marshal pool_stats: %w", err)
		}
		rows[i] = sPSRow{
			SimNowMs:          ss.SimNowMs,
			SnapshotJSON:      snapJSON,
			PoolStatsJSON:     poolJSON,
			ScheduleToStartMs: ss.ScheduleToStartMs,
		}
	}
	return parquet.WriteFile(filepath.Join(e.dir, "scenario_snapshots.parquet"), rows, parquetOpt...)
}

// WriteResults writes v as pretty-printed JSON to results.json.
func (e *RunExporter) WriteResults(v any) error {
	return writePrettyJSON(filepath.Join(e.dir, "results.json"), v)
}

// WriteLog writes s as plain text to run.log.
func (e *RunExporter) WriteLog(s string) error {
	return os.WriteFile(filepath.Join(e.dir, "run.log"), []byte(s), 0644)
}

// Close is a no-op placeholder for future resource cleanup.
func (e *RunExporter) Close() error {
	return nil
}

// writePrettyJSON marshals v as indented JSON and writes it to path.
func writePrettyJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("export: marshal %s: %w", filepath.Base(path), err)
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0644)
}
