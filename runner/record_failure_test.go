package runner

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// readRows decodes every run's record.json under a DST_RECORD root, in path order. The run ids sort by
// their stamp, so path order is run order.
func readRows(t *testing.T, root string) []Record {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, "*", "*", "*", "record.json"))
	if err != nil {
		t.Fatalf("walking the record root: %v", err)
	}
	sort.Strings(paths)
	rows := make([]Record, 0, len(paths))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		var r Record
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("decoding %s: %v", path, err)
		}
		rows = append(rows, r)
	}
	return rows
}

// failureRowHelperEnv gates the child halves of the tests below, and selects which outcome the child
// produces: a run that fails, or a run the runner refuses before it starts.
const failureRowHelperEnv = "RUNNER_FAILURE_ROW_HELPER"

// TestFailureRowHelperProcess is not a test: it is the child half of TestRunFailureLeavesARow.
func TestFailureRowHelperProcess(t *testing.T) {
	mode := os.Getenv(failureRowHelperEnv)
	if mode == "" {
		t.Skip("helper for the failure/refusal row tests; the parent runs it with -test.run")
	}
	opts := Options{
		Name: "failing", BenchName: "bench", BenchSeed: 7, BenchArm: "armed",
		BenchProfile: "adversarial", BenchArmed: []string{"transport.write/drop"},
		Budget: time.Minute, Unfaulted: true,
	}
	if mode == "refuse" {
		// A legacy single-fault carrier: the runner owns the faults now, so it refuses this loudly rather
		// than arming nothing. See CarriersSetFromEnv.
		Drive(t, opts, func(*testing.T) error { return nil })
		return
	}
	Drive(t, opts, func(*testing.T) error { return errors.New("drive: leadership lost while committing log") })
}

// goDESRoot is this checkout's root, used to prove an in-bubble row names the
// code that ran even when the process runs from another directory.
func goDESRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolving the checkout root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skipf("the runner is not running from the checkout: %v", err)
	}
	return root
}

// childRow runs the helper process in the given mode and returns the single row it left.
// It runs from a directory outside the checkout and names the checkout only
// through GODES_RUN_GODES_ROOT, so a row that reads its identity inside the
// bubble cannot fall back to the working tree.
func childRow(t *testing.T, mode string, extraEnv ...string) Record {
	t.Helper()
	root := t.TempDir()
	godes := goDESRoot(t)
	cmd := exec.Command(os.Args[0], "-test.run=TestFailureRowHelperProcess")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), failureRowHelperEnv+"="+mode, "DST_RECORD="+root,
		"GODES_RUN_GODES_ROOT="+godes, "GODES_RUN_DIRTY=1")
	cmd.Env = append(cmd.Env, extraEnv...)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("the child was expected to report a FAILING test; its row is what is under test. Output:\n%s", out)
	}
	matches, err := filepath.Glob(filepath.Join(root, "*", "*", "*", "record.json"))
	if err != nil {
		t.Fatalf("globbing the record root: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("the child left %d record.json file(s) under %s, want exactly 1: that row is the only "+
			"evidence it existed", len(matches), root)
	}
	rel, relErr := filepath.Rel(root, matches[0])
	if relErr != nil {
		t.Fatalf("relativising %s: %v", matches[0], relErr)
	}
	if parts := strings.Split(filepath.ToSlash(rel), "/"); len(parts) != 4 ||
		parts[0] != "bench" || parts[1] != "adversarial" || parts[3] != "record.json" {
		t.Errorf("row path = %q, want bench/adversarial/<run>/record.json", rel)
	}
	rows := readRows(t, root)
	if len(rows) != 1 {
		t.Fatalf("the child left %d row(s), want exactly 1: that row is the only evidence it existed", len(rows))
	}
	return rows[0]
}

func TestRunFailureLeavesARow(t *testing.T) {
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, []byte("{\"Replace\":{}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := childRow(t, "fail", "DST_RECORD_TAGS=stock", "DST_RECORD_OVERLAY="+overlay)
	if r.Outcome != "run-failed" {
		t.Errorf("outcome = %q, want run-failed (a run that failed is not a run that ran)", r.Outcome)
	}
	root := goDESRoot(t)
	if want := HeadCommit(root); r.Commit != want {
		t.Errorf("commit = %q, want %q: a failure row must keep the build identity the tools captured, not the empty value a node environment gives", r.Commit, want)
	}
	if r.Tags != "stock" {
		t.Errorf("tags = %q, want stock: the row was written after the build identity was primed", r.Tags)
	}
	if r.Overlay == "" || r.Overlay == "none" {
		t.Errorf("overlay = %q, want the hash of the declared overlay file", r.Overlay)
	}
	if !r.Dirty {
		t.Error("dirty = false, want true: GODES_RUN_DIRTY was captured before the bubble, so an in-bubble row must not read the node's empty environment")
	}
	if want := XSysVersion(root); r.XSys != want || want == "" {
		t.Errorf("xsys = %q, want %q: the row names the checkout through GODES_RUN_GODES_ROOT, not its working directory", r.XSys, want)
	}
	if !strings.Contains(r.Failure, "leadership lost") {
		t.Errorf("failure = %q, want the error the run returned", r.Failure)
	}
	if r.Arm != "armed" {
		t.Errorf("arm = %q, want armed: an abort row that cannot say which arm it describes is a row a reader must guess about", r.Arm)
	}
	if len(r.Faults.Armed) != 1 || r.Faults.Armed[0] != "transport.write/drop" {
		t.Errorf("armed = %v, want the dose: a row that cannot name its dose cannot be attributed", r.Faults.Armed)
	}
	if r.Faults.Unread == "" {
		t.Error("the counters were never read, so the row must say so rather than report zero firings")
	}
	if r.WallMs != 0 || r.WallMsUnread == "" {
		t.Errorf("wall_ms = %d (unread = %q): it is measured inside the bubble, where the clock is virtual, "+
			"so it must be marked unread rather than reported as a number (the first attempt printed "+
			"-844974809489)", r.WallMs, r.WallMsUnread)
	}
	if !strings.HasPrefix(r.At, "20") || strings.HasPrefix(r.At, "2000-") {
		t.Errorf("at = %q, want a real timestamp taken outside the bubble (the bubble's epoch is 2000-01-01)", r.At)
	}
}

func TestRefusalLeavesARow(t *testing.T) {
	r := childRow(t, "refuse", "DSTCLOCK=900")
	if r.Outcome != "refused" {
		t.Errorf("outcome = %q, want refused", r.Outcome)
	}
	if !strings.Contains(r.Failure, "DSTCLOCK") {
		t.Errorf("failure = %q, want the carrier's name: a refusal that cannot name the knob is a dead end", r.Failure)
	}
	if r.Arm != "armed" {
		t.Errorf("arm = %q, want armed", r.Arm)
	}
}
