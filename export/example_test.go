package export_test

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/lawRathod/GoDES/export"
	"github.com/lawRathod/GoDES/observe"
)

// ExampleExportRun writes a synthetic run and verifies all files exist.
func ExampleExportRun() {
	dir, err := os.MkdirTemp("", "export-example-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	run := export.Run{
		Config: map[string]any{
			"scenario": "example",
			"seed":     int64(42),
		},
		Metadata: export.Metadata{
			ExperimentName: "example_experiment",
			RunID:          "example-001",
			Seed:           42,
			SimTimeStart:   0,
			SimTimeEnd:     10000,
			GoDESVersion:   "0.1.0",
		},
		MonitorSummaries: []observe.MonitorWindowSummary{
			{StartMs: 0, EndMs: 1000, QueueMean: 1.0, QueueMax: 3},
			{StartMs: 1000, EndMs: 2000, QueueMean: 2.0, QueueMax: 5},
		},
		ScenarioSnapshots: []export.ScenarioSnapshot{
			{
				SimNowMs:  1000,
				Snapshot:  map[string]any{"queue_mean": 1.0},
				PoolStats: map[string]any{"busy": 1, "total": 5},
			},
		},
		Results: map[string]any{"verdict": "stable"},
		Log:     "example run complete\n",
	}

	if err := export.ExportRun(dir, run); err != nil {
		panic(err)
	}

	// Verify files exist.
	files := []string{"config.json", "metadata.json", "metrics.parquet", "scenario_snapshots.parquet", "results.json", "run.log"}
	for _, name := range files {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err != nil {
			fmt.Printf("missing: %s\n", name)
		}
	}
	fmt.Println("all files written")

	// Output:
	// all files written
}
