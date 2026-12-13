package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

// replayJSON builds a record that would replay from this checkout. The rerun
// fields are the ones identity checking reads; the body is deliberately tiny.
func replayJSON(t *testing.T, root string) map[string]any {
	t.Helper()
	overlay, err := overlayFor(root, "dstseam,dstfault")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"bench":       "workerpool",
		"seed":        1,
		"arm":         "quiet",
		"profile":     "quiet",
		"outcome":     "ran",
		"commit":      runner.HeadCommit(root),
		"dirty":       false,
		"toolchain":   currentToolchain(),
		"tags":        "dstseam,dstfault",
		"overlay":     runner.OverlayDigest(overlay),
		"xsys":        runner.XSysVersion(root),
		"fingerprint": "b7ce3709ecb926df",
		"inputs": map[string]any{
			"kind":    "bench",
			"target":  "./examples/workerpool",
			"dir":     root,
			"arm":     "quiet",
			"seed":    1,
			"profile": "quiet",
			"sched":   map[string]any{"policy": "fifo"},
			"trace":   map[string]any{"events": 0, "hash": "0"},
		},
	}
}

func writeReplayJSON(t *testing.T, rec map[string]any) string {
	t.Helper()
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestReplayRefusesChangedIdentity is the refusal promise: a record from a
// different toolchain, overlay, x/sys version, commit or dirty tree is not
// rerun, and the message names the field that differs.
func TestReplayRefusesChangedIdentity(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if runner.DirtyWorktree(root) {
		t.Skip("the checkout has tracked modifications; replay refuses a dirty tree by design")
	}
	tests := []struct {
		field string
		value any
		want  string
	}{
		{"toolchain", "go1.0.0", "toolchain:"},
		{"overlay", "000000000000", "overlay:"},
		{"xsys", "v0.0.0", "x/sys:"},
		{"commit", "deadbee", "commit:"},
		{"dirty", true, "dirty:"},
	}
	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			rec := replayJSON(t, root)
			rec[tt.field] = tt.value
			path := writeReplayJSON(t, rec)
			var out, errOut bytes.Buffer
			err := runReplay([]string{path}, &out, &errOut)
			if err == nil {
				t.Fatalf("replay accepted a record with %s=%v:\n%s", tt.field, tt.value, out.String())
			}
			if msg := err.Error() + out.String() + errOut.String(); !strings.Contains(msg, tt.want) {
				t.Fatalf("refusal did not name %q:\n%s", tt.want, msg)
			}
		})
	}
}

func TestReplayRefusesRecordWithoutInputs(t *testing.T) {
	path := writeReplayJSON(t, map[string]any{
		"bench": "workerpool", "seed": 1, "arm": "quiet", "profile": "quiet",
	})
	var out, errOut bytes.Buffer
	err := runReplay([]string{path}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "predates replay inputs") {
		t.Fatalf("replay of a row without inputs = %v, want the predates-inputs refusal", err)
	}
}

// TestFirstTraceDivergenceNamesIndexKindGoroutineSite is the divergence
// report's contract: the first event where the two streams differ, named by
// the four fields a reader needs. It parses the same EV format the runner
// writes.
func TestFirstTraceDivergenceNamesIndexKindGoroutineSite(t *testing.T) {
	dir := t.TempDir()
	wantDir := filepath.Join(dir, "want")
	gotDir := filepath.Join(dir, "got")
	for _, d := range []string{wantDir, gotDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Event 1 differs only in its parent: a park's parent is a caller PC and
	// is not part of the trace hash, so it must not be reported as the first
	// divergence. Event 2 differs in a hashed field.
	wantBody := "EV 0 kind=1 actor=7 goid=11 parent=9\nEV 1 kind=2 actor=7 goid=12 parent=11\nEV 2 kind=3 actor=8 goid=13 parent=42\n"
	gotBody := "EV 0 kind=1 actor=7 goid=11 parent=9\nEV 1 kind=2 actor=7 goid=12 parent=99\nEV 2 kind=2 actor=8 goid=14 parent=43\n"
	if err := os.WriteFile(filepath.Join(wantDir, "trace.events"), []byte("# events=3 hash=1 stored=3\n"+wantBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gotDir, "trace.events"), []byte("# events=3 hash=2 stored=3\n"+gotBody), 0o644); err != nil {
		t.Fatal(err)
	}
	msg := firstTraceDivergence(wantDir, gotDir, runner.TraceRecord{Events: 3, Hash: "1"}, runner.TraceRecord{Events: 3, Hash: "2"})
	for _, want := range []string{"index=2", "kind=ready", "goroutine=14", "site=43", "record: kind=park", "goroutine=13"} {
		if !strings.Contains(msg, want) {
			t.Errorf("divergence message %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "index=0") || strings.Contains(msg, "index=1") {
		t.Errorf("divergence message named an event before the first difference: %q", msg)
	}
}

func TestFirstTraceDivergenceFallsBackToTheHash(t *testing.T) {
	dir := t.TempDir()
	msg := firstTraceDivergence(dir, dir, runner.TraceRecord{Events: 4, Hash: "1"}, runner.TraceRecord{Events: 4, Hash: "2"})
	if !strings.Contains(msg, "event streams are unavailable") {
		t.Fatalf("missing trace files = %q, want the stated reason", msg)
	}
}

// TestReplaySchedMeanings: the record schema tells the old pct:K apart from
// real pct:d. An old row is refused and named as randprio, never rerun under
// the new meaning; a randprio row and a pct:d row are accepted.
func TestReplaySchedMeanings(t *testing.T) {
	err := checkReplaySched("old.json", runner.SchedInput{Policy: "pct", K: 4})
	if err == nil || !strings.Contains(err.Error(), "randprio:4") {
		t.Fatalf("old pct:K = %v, want a refusal naming randprio:4", err)
	}
	for _, s := range []runner.SchedInput{
		{Policy: "fifo"},
		{Policy: "randprio", K: 4},
		{Policy: "pct", Depth: 2, Steps: 100},
	} {
		if err := checkReplaySched("ok.json", s); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	for _, s := range []runner.SchedInput{
		{Policy: "pct", Depth: 2},
		{Policy: "pct"},
		{Policy: "randprio"},
		{Policy: "randprio", K: 2, Depth: 2, Steps: 1},
		{Policy: "bogus"},
	} {
		if err := checkReplaySched("bad.json", s); err == nil {
			t.Errorf("%+v was accepted", s)
		}
	}
}

// TestReplayRefusesOldPCTRecord drives the refusal through the command: an old
// pct:K record is never rerun as pct:d.
func TestReplayRefusesOldPCTRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record.json")
	body := `{"schema_version":1,"inputs":{"kind":"bench","sched":{"policy":"pct","k":4}}}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runReplay([]string{path}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "randprio:4") {
		t.Fatalf("replay old pct record = %v, want a refusal naming randprio:4", err)
	}
}

// TestReplayRerunArgsCarryTheRecordedWorld pins the command and environment a
// record produces: the selectors come from the record, not the shell.
func TestReplayRerunRootUsesRecordRoot(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "bench", "exp", "20260101T000000Z-s1")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run, "record.json")
	got, err := replayRerunRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != root {
		t.Fatalf("replayRerunRoot(%s) = %s, want %s", path, got, root)
	}
	// A shrink output is one directory deep and must not be mistaken for the
	// canonical root: that would write the rerun into the checkout root.
	shrink := filepath.Join(t.TempDir(), "shrunk", "record.json")
	if err := os.MkdirAll(filepath.Dir(shrink), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := replayRerunRoot(shrink); err != nil || got == filepath.Dir(filepath.Dir(shrink)) {
		t.Fatalf("replayRerunRoot(%s) = %s, %v; want a temporary root", shrink, got, err)
	}
}

func TestReplayRerunArgsCarryTheRecordedWorld(t *testing.T) {
	rec := replayRecord{
		Bench: "workerpool", Seed: 3, Arm: "armed", Profile: "degraded",
		Tags: "custom,dstseam,dstfault",
		Inputs: &runner.Inputs{
			Kind: "bench", Target: "./examples/workerpool", Dir: t.TempDir(),
			Arm: "armed", Seed: 3, Profile: "degraded", BudgetMs: 120000,
			Sched:       runner.SchedInput{Policy: "pct", Depth: 4, Steps: 500},
			Pins:        []string{"workers=1", "cpu.dispatch_ps=1000"},
			Faults:      []runner.FaultInput{{Site: "machine.io", Kind: "delay", Rate: 1000, Scale: 2000}},
			Trace:       runner.TraceRecord{Events: 7, Hash: "9"},
			TestFn:      "^TestBench$",
			TestTimeout: "00000000720000ms",
		},
	}
	args := strings.Join(rerunArgs(rec, "/tmp/records"), " ")
	for _, want := range []string{
		"tool godes bench ./examples/workerpool", "-seed 3", "-faults degraded",
		"-sched pct:4", "-pct-steps 500", "-budget 2m0s", "-record /tmp/records", "-run ^TestBench$",
		"-timeout 00000000720000ms",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("rerun args %q do not contain %q", args, want)
		}
	}
	rec.Inputs.TestTimeout = ""
	if got := strings.Join(rerunArgs(rec, "/tmp/records"), " "); !strings.Contains(got, "-timeout 4m0s") {
		t.Errorf("a record without test_timeout did not keep the budget+2m fallback: %q", got)
	}
	if strings.Contains(args, " -tags ") {
		t.Errorf("a bench rerun passed -tags, which godes bench does not accept: %q", args)
	}
	rec.Inputs.Kind = "test"
	args = strings.Join(rerunArgs(rec, "/tmp/records"), " ")
	if !strings.Contains(args, "-tags custom,dstseam,dstfault") {
		t.Errorf("a test rerun did not carry its recorded build tags: %q", args)
	}
	env := strings.Join(replayEnv(rec, true), "\n")
	if !strings.Contains(env, "DSTPIN=workers=1,cpu.dispatch_ps=1000") {
		t.Errorf("replay env does not carry the recorded pins:\n%s", env)
	}
	// Guards are checked from the rerun's record after it finishes. Putting
	// them in this environment would make the rerun's pre-bubble allocation
	// layout differ from the record's run.
	if strings.Contains(env, "GODES_REPLAY_") {
		t.Errorf("replay env carries a guard variable that perturbs the run:\n%s", env)
	}
	if !strings.Contains(env, "DSTFAULTS_RESOLVED=") {
		t.Errorf("an armed record's env does not carry the resolved schedule:\n%s", env)
	}
	if env := strings.Join(replayEnv(rec, false), "\n"); strings.Contains(env, "DSTFAULTS_RESOLVED=") {
		t.Errorf("the first replay attempt forced a resolved schedule:\n%s", env)
	}
	rec.Inputs.Arm = "control"
	if env := strings.Join(replayEnv(rec, true), "\n"); strings.Contains(env, "DSTFAULTS_RESOLVED=") {
		t.Errorf("a control record's env forced a resolved schedule:\n%s", env)
	}

	// The record's environment is the whole environment that selects the
	// world: an ambient value is dropped, a recorded one is restored, and a
	// name recorded empty stays unset.
	t.Setenv("TEMPORAL_PINS", "pins=shell")
	t.Setenv("TEMPORAL_RUN_MS", "195000")
	t.Setenv("GODES_EXPERIMENT", "shell")
	t.Setenv("DST_QUOTA", "1")
	rec.Inputs.Env = map[string]string{
		"TEMPORAL_PINS":    "pins=recorded",
		"TEMPORAL_RUN_MS":  "",
		"GODES_EXPERIMENT": "metastable-cluster",
		"DST_QUOTA":        "7",
	}
	env = strings.Join(replayEnv(rec, true), "\n")
	for _, want := range []string{
		"TEMPORAL_PINS=pins=recorded",
		"GODES_EXPERIMENT=metastable-cluster",
		"DST_QUOTA=7",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("replay env does not carry %q:\n%s", want, env)
		}
	}
	for _, unwanted := range []string{"TEMPORAL_PINS=pins=shell", "TEMPORAL_RUN_MS=", "GODES_EXPERIMENT=shell", "DST_QUOTA=1"} {
		if strings.Contains(env, unwanted) {
			t.Errorf("replay env kept %q from the shell:\n%s", unwanted, env)
		}
	}
}

// TestCompareReplayInputsNamesEnvDifference proves a differing environment is
// part of the replay comparison, not silently ignored.
func TestCompareReplayInputsNamesEnvDifference(t *testing.T) {
	want := &runner.Inputs{Env: map[string]string{"TEMPORAL_PINS": "a", "TEMPORAL_RUN_MS": ""}}
	got := &runner.Inputs{Env: map[string]string{"TEMPORAL_PINS": "b", "TEMPORAL_RUN_MS": ""}}
	diffs := compareReplayInputs(want, got)
	if len(diffs) != 1 || !strings.Contains(diffs[0], "env:") {
		t.Fatalf("compareReplayInputs = %v, want one env difference", diffs)
	}
	if diffs := compareReplayInputs(&runner.Inputs{}, &runner.Inputs{Env: map[string]string{}}); len(diffs) != 0 {
		t.Fatalf("an absent env block compared unequal to an empty one: %v", diffs)
	}
}

func TestCompareReplayInputsNamesLaunchAndBinary(t *testing.T) {
	want := &runner.Inputs{
		Launch: runner.LaunchInput{Digest: "a"},
		Binary: runner.BinaryInput{SHA256: "b"},
	}
	got := &runner.Inputs{
		Launch: runner.LaunchInput{Digest: "c"},
		Binary: runner.BinaryInput{SHA256: "d"},
	}
	diffs := compareReplayInputs(want, got)
	joined := strings.Join(diffs, "\n")
	if !strings.Contains(joined, "launch:") || !strings.Contains(joined, "binary:") {
		t.Fatalf("compareReplayInputs = %v, want launch and binary", diffs)
	}
	// A row written before the guard existed has no expected values; it still
	// replays and does not acquire a spurious difference.
	if diffs := compareReplayInputs(&runner.Inputs{}, got); len(diffs) != 0 {
		t.Fatalf("old record gained differences: %v", diffs)
	}
}

func TestReplayRefusesUnreadableBinary(t *testing.T) {
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	rec := replayRecord{
		Toolchain: currentToolchain(),
		Tags:      "integration,dstseam",
		XSys:      runner.XSysVersion(root),
		Commit:    runner.HeadCommit(root),
		Inputs: &runner.Inputs{
			Binary: runner.BinaryInput{SHA256: runner.BinaryUnreadable},
		},
	}
	if overlay, err := overlayFor(root, rec.Tags); err == nil {
		rec.Overlay = runner.OverlayDigest(overlay)
	}
	err = checkReplayIdentity(rec, root)
	if err == nil || !strings.Contains(err.Error(), "could not hash its test binary") {
		t.Fatalf("unreadable binary = %v, want the replay refusal", err)
	}
}
