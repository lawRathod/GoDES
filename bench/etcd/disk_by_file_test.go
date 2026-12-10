//go:build dstseam

package etcd

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// diskByFileRow is the part of a record this test reads: the arm name and the per-file disk
// attribution the bench's Summary reported inside that arm.
type diskByFileRow struct {
	Arm     string `json:"arm"`
	Details struct {
		ByFile map[string]json.RawMessage `json:"by_file"`
	} `json:"details"`
}

// TestDiskByFileReportIsPerArm runs two arms in one process, each writing a different file on its
// own simulated disk. Each arm's disk_by_file must name only the file that arm wrote; without the
// per-arm reset it would name both.
func TestDiskByFileReportIsPerArm(t *testing.T) {
	t.Setenv("DSTFAULTS", "quiet")
	t.Setenv("DSTSEED", "1")
	root := t.TempDir()
	t.Setenv("DST_RECORD", root)

	var (
		mu    sync.Mutex
		paths []string
	)
	runner.Run(t, runner.Bench[string]{
		Name:        "disk-by-file",
		Seeds:       []int64{1},
		Budget:      10 * time.Second,
		RequiresNet: true,
		Determinism: true,
		// The model is the etcd path-keyed one: its attribution is the report under test.
		FileCost: pathCost{PerClass: true},
		Build: func(rt *testing.T, e runner.Env) (string, error) {
			dir, err := e.Mount("n1")
			if err != nil {
				return "", err
			}
			mu.Lock()
			name := fmt.Sprintf("arm-%d", len(paths))
			paths = append(paths, name)
			mu.Unlock()
			p := filepath.Join(dir, name)
			var writeErr error
			e.Node("n1", func() {
				writeErr = os.WriteFile(p, []byte(name), 0o600)
			})
			if writeErr != nil {
				return "", writeErr
			}
			return name, nil
		},
		Drive:   func(*testing.T, string) error { return nil },
		Details: func(string) any { return DiskByFileReport() },
	})

	mu.Lock()
	expected := make(map[string]string, len(paths))
	for i, name := range paths {
		arm := "quiet"
		if i == 1 {
			arm = "quiet-again"
		}
		expected[arm] = "vfs:n1/" + name
	}
	mu.Unlock()
	if len(expected) != 2 {
		t.Fatalf("built %d arm(s), want 2 (quiet and quiet-again): %v", len(expected), expected)
	}

	var rows []diskByFileRow
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Base(p) != "record.json" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var row diskByFileRow
		if err := json.Unmarshal(b, &row); err != nil {
			return fmt.Errorf("decode %s: %w", p, err)
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatalf("reading records under %s: %v", root, err)
	}
	if len(rows) != 2 {
		t.Fatalf("found %d record(s), want 2: %+v", len(rows), rows)
	}
	for _, row := range rows {
		want, ok := expected[row.Arm]
		if !ok {
			t.Fatalf("unexpected arm %q in records", row.Arm)
		}
		if _, ok := row.Details.ByFile[want]; !ok {
			t.Fatalf("arm %s report %v does not name the file it wrote (%s)", row.Arm, keys(row.Details.ByFile), want)
		}
		for p := range row.Details.ByFile {
			if strings.Contains(p, "/arm-") && p != want {
				t.Fatalf("arm %s report inherited another arm's file %q: %v", row.Arm, p, keys(row.Details.ByFile))
			}
		}
	}
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
