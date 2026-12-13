package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRecordOneRunPerDirectory pins the sink's shape: DST_RECORD is a ROOT, and each run gets its own <root>/<bench>/<exp>/<run>/record.json.
func TestRecordOneRunPerDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DST_RECORD", root)
	for i := 0; i < 2; i++ {
		if err := emitRow(Record{Bench: "bench", Exp: "exp", Seed: 3, Arm: "quiet", Profile: "quiet", Outcome: "ran"}); err != nil {
			t.Fatalf("emitRow: %v", err)
		}
	}
	paths, err := filepath.Glob(filepath.Join(root, "bench", "*", "*", "record.json"))
	if err != nil {
		t.Fatalf("globbing: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("two runs left %d record.json file(s), want 2: a second run must never overwrite the first", len(paths))
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		if !strings.HasPrefix(string(b), "{\n  ") {
			t.Errorf("%s is not a pretty-printed object: %q", path, string(b))
		}
		var r Record
		if err := json.Unmarshal(b, &r); err != nil {
			t.Errorf("decoding %s: %v", path, err)
		}
		if r.RunDir != "" {
			t.Errorf("run_dir = %q, want it absent from the row: the sink's path is not evidence", r.RunDir)
		}
	}
}

func TestNewRunDirMakesTheSameCalls(t *testing.T) {
	root := t.TempDir()
	old := mkdirRecordDir
	defer func() { mkdirRecordDir = old }()
	var calls []string
	seen := map[string]bool{}
	mkdirRecordDir = func(path string, mode uint32) error {
		calls = append(calls, path)
		if seen[path] {
			return syscall.EEXIST
		}
		seen[path] = true
		return nil
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := newRunDir(root, "bench", "exp", 1, at); err != nil {
		t.Fatal(err)
	}
	first := append([]string(nil), calls...)
	calls = nil
	if _, err := newRunDir(root, "bench", "exp", 2, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	second := append([]string(nil), calls...)
	if len(first) != 3 || len(second) != 3 {
		t.Fatalf("mkdir calls per run = %d and %d, want bench, exp, run each time", len(first), len(second))
	}
	for i := 0; i < 2; i++ {
		if first[i] != second[i] {
			t.Fatalf("parent mkdir %d changed with existence: %q vs %q", i, first[i], second[i])
		}
	}
	if first[2] == second[2] {
		t.Fatalf("run directory did not get a fresh name: %q", first[2])
	}
}

func TestRunDirIsCreatedBeforeBuild(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DST_RECORD", root)
	t.Setenv("DSTFAULTS", "")
	const artifact = "server.log"
	Run(t, Bench[struct{}]{
		Name:   "rundir",
		Seeds:  []int64{1},
		Budget: time.Minute,
		Build: func(bt *testing.T, e Env) (struct{}, error) {
			if e.RunDir == "" {
				bt.Error("Env.RunDir is empty: the bench has nowhere to leave its own evidence")
				return struct{}{}, nil
			}
			if st, err := os.Stat(e.RunDir); err != nil || !st.IsDir() {
				bt.Errorf("Env.RunDir %s does not exist before Build: %v", e.RunDir, err)
			}
			if err := os.WriteFile(filepath.Join(e.RunDir, artifact), []byte("evidence\n"), 0o644); err != nil {
				bt.Errorf("writing the bench's own artifact: %v", err)
			}
			return struct{}{}, nil
		},
		Drive: func(*testing.T, struct{}) error { return nil },
	})
	records, err := filepath.Glob(filepath.Join(root, "rundir", "*", "*", "record.json"))
	if err != nil {
		t.Fatalf("globbing: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("want exactly one record.json, got %d", len(records))
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(records[0]), artifact)); err != nil {
		t.Errorf("the bench's artifact did not land beside the row: %v", err)
	}
}
