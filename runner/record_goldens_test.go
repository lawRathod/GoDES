//go:build recordgolden

package runner

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// recordGoldenSet is the committed record-goldens table. Cells are what to
// run; records are the digest of every record.json those cells produced, keyed
// by bench, seed, profile and arm.
type recordGoldenSet struct {
	Schema int    `json:"schema"`
	Note   string `json:"note,omitempty"`
	// Regen is the command a failure tells the developer to run.
	Regen string             `json:"regen"`
	Cells []recordGoldenCell `json:"cells"`
	// Exclude names extra top-level record paths this table's digest leaves
	// out. The table's note must say why; the global volatile list is shared.
	Exclude []string          `json:"exclude,omitempty"`
	Records map[string]string `json:"records"`
}

type recordGoldenCell struct {
	// Bench is a name or directory accepted by `go tool godes bench`.
	Bench  string `json:"bench"`
	Seed   int64  `json:"seed"`
	Faults string `json:"faults"`
	Budget string `json:"budget,omitempty"`
}

// TestRecordGoldens runs every committed cell and compares the canonical
// digest of each record.json with the table. DSTGOLDEN_UPDATE=1 rewrites the
// table instead; DST_GOLDEN_FILE selects another table (the temporal reference
// is one).
func TestRecordGoldens(t *testing.T) {
	root := goldenRepoRoot(t)
	path := goldenSetPath(t, root)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var set recordGoldenSet
	if err := json.Unmarshal(b, &set); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	if len(set.Cells) == 0 {
		t.Fatalf("%s declares no cells", path)
	}
	if set.Regen == "" {
		set.Regen = "make goldens"
	}
	if err := checkGoldenCells(set.Cells); err != nil {
		t.Fatalf("%s: %v", path, err)
	}

	overlay := filepath.Join(root, "runtime_overlay", "patch", "overlay.json")
	if _, err := os.Stat(overlay); err != nil {
		t.Fatalf("no generated overlay at %s: run `make overlay` first", overlay)
	}

	dir := t.TempDir()
	for _, cell := range set.Cells {
		args := []string{
			"tool", "godes", "bench", cell.Bench,
			"-seed", strconv.FormatInt(cell.Seed, 10),
			"-faults", cell.Faults,
			"-record", dir,
		}
		if cell.Budget != "" {
			args = append(args, "-budget", cell.Budget)
		}
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		cmd.Env = os.Environ()
		t.Logf("running cell %s seed=%d faults=%s: go %s", cell.Bench, cell.Seed, cell.Faults, strings.Join(args, " "))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cell %s seed=%d faults=%s: %v\n%s", cell.Bench, cell.Seed, cell.Faults, err, tail(out, 8000))
		}
	}

	got, err := recordDigests(dir, set.Exclude)
	if err != nil {
		t.Fatalf("reading records under %s: %v", dir, err)
	}
	if os.Getenv("DSTGOLDEN_UPDATE") == "1" {
		set.Records = got
		b, err := json.MarshalIndent(set, "", "  ")
		if err != nil {
			t.Fatalf("encoding %s: %v", path, err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
		t.Logf("wrote %d record digests to %s", len(got), path)
		return
	}

	for _, msg := range compareRecordGoldens(set.Records, got, set.Regen) {
		t.Error(msg)
	}
	if t.Failed() {
		return
	}
	replayGoldenCells(t, root, dir, set.Cells)
}

// replayGoldenCells reruns each cell's nominal record and verifies its
// fingerprint and trace digest. It is the replay promise applied to the table:
// a golden digest can agree while the record is no longer replayable, and this
// is what catches that. A dirty worktree cannot be replayed by design, so a
// local run skips with the reason; CI runs from a clean checkout.
func replayGoldenCells(t *testing.T, root, recordDir string, cells []recordGoldenCell) {
	if os.Getenv("GODES_GOLDEN_REPLAY") == "0" {
		t.Log("record golden replay disabled by GODES_GOLDEN_REPLAY=0")
		return
	}
	if DirtyWorktree(root) {
		t.Log("skipping record golden replay: the checkout has tracked modifications, and replay refuses a dirty tree")
		return
	}
	paths, err := primaryGoldenRecords(recordDir, cells)
	if err != nil {
		t.Fatalf("finding the golden cells' nominal records: %v", err)
	}
	for _, cell := range cells {
		path := paths[fmt.Sprintf("%s/%d/%s", cell.Bench, cell.Seed, cell.Faults)]
		if path == "" {
			path = paths[fmt.Sprintf("%s/%d/%s", filepath.Base(cell.Bench), cell.Seed, cell.Faults)]
		}
		if path == "" {
			t.Errorf("cell %s seed=%d faults=%s wrote no quiet/armed record to replay", cell.Bench, cell.Seed, cell.Faults)
			continue
		}
		cmd := exec.Command("go", "tool", "godes", "replay", path)
		cmd.Dir = root
		cmd.Env = os.Environ()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("replaying %s (cell %s seed=%d faults=%s): %v\n%s", path, cell.Bench, cell.Seed, cell.Faults, err, tail(out, 8000))
			continue
		}
		if !strings.Contains(string(out), "replay: PASS") {
			t.Errorf("replaying %s printed no PASS:\n%s", path, tail(out, 8000))
		}
	}
}

// primaryGoldenRecords maps a cell key to its nominal record path: the quiet
// arm for a quiet cell, the armed arm otherwise. The -again and control rows
// are the same world by another name.
func primaryGoldenRecords(root string, cells []recordGoldenCell) (map[string]string, error) {
	want := map[string]bool{}
	for _, c := range cells {
		want[fmt.Sprintf("%s/%d/%s", c.Bench, c.Seed, c.Faults)] = true
		want[fmt.Sprintf("%s/%d/%s", filepath.Base(c.Bench), c.Seed, c.Faults)] = true
	}
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var meta struct {
			Bench   string `json:"bench"`
			Seed    int64  `json:"seed"`
			Profile string `json:"profile"`
			Arm     string `json:"arm"`
		}
		if err := json.Unmarshal(b, &meta); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		nominal := meta.Arm == "quiet" || meta.Arm == "armed"
		if !nominal {
			return nil
		}
		for _, bench := range []string{meta.Bench, filepath.Base(meta.Bench)} {
			key := fmt.Sprintf("%s/%d/%s", bench, meta.Seed, meta.Profile)
			if want[key] && out[key] == "" {
				out[key] = path
			}
		}
		return nil
	})
	return out, err
}

// goldenRepoRoot is the checkout root, from this test file's path, so the test
// works from any working directory.
func goldenRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller cannot name this test file")
	}
	return filepath.Dir(filepath.Dir(file))
}

// goldenSetPath resolves DST_GOLDEN_FILE against the checkout root.
func goldenSetPath(t *testing.T, root string) string {
	t.Helper()
	rel := filepath.Join("runner", "testdata", "record_goldens.json")
	if v := os.Getenv("DST_GOLDEN_FILE"); v != "" {
		rel = v
	}
	if filepath.IsAbs(rel) {
		return rel
	}
	return filepath.Join(root, rel)
}

// checkGoldenCells refuses a table that would silently run a cell twice or
// name nothing to run.
func checkGoldenCells(cells []recordGoldenCell) error {
	seen := map[string]bool{}
	for i, c := range cells {
		if c.Bench == "" {
			return fmt.Errorf("cell %d has no bench", i)
		}
		if c.Faults == "" {
			return fmt.Errorf("cell %d (%s) has no fault profile", i, c.Bench)
		}
		if c.Budget != "" {
			if d, err := time.ParseDuration(c.Budget); err != nil || d <= 0 {
				return fmt.Errorf("cell %d (%s): budget %q is not a positive duration", i, c.Bench, c.Budget)
			}
		}
		key := fmt.Sprintf("%s/%d/%s", c.Bench, c.Seed, c.Faults)
		if seen[key] {
			return fmt.Errorf("cell %s is declared twice", key)
		}
		seen[key] = true
	}
	return nil
}

// recordDigests is every record.json under root, keyed by the run's identity.
// exclude is the table's own extra exclusion list.
func recordDigests(root string, exclude []string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var meta struct {
			Bench   string `json:"bench"`
			Seed    int64  `json:"seed"`
			Profile string `json:"profile"`
			Arm     string `json:"arm"`
		}
		if err := json.Unmarshal(b, &meta); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		key := fmt.Sprintf("%s/%d/%s/%s", meta.Bench, meta.Seed, meta.Profile, meta.Arm)
		digest, err := CanonicalRecordDigestExcluding(b, exclude)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if prev, ok := out[key]; ok {
			return fmt.Errorf("%s: two records have identity %s (digests %s and %s)", path, key, prev, digest)
		}
		out[key] = digest
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// tail keeps a subprocess failure readable in a test log.
func tail(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return "...\n" + string(b[len(b)-n:])
}
