package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

func TestParseTestArgs(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		want  testOptions
		bad   string
		after []string
	}{
		{
			name: "seed and test flags",
			args: []string{".", "-seed", "3", "-run", "^TestX$", "-v"},
			want: testOptions{seed: "3", args: []string{".", "-run", "^TestX$", "-v"}},
		},
		{
			name: "equals forms",
			args: []string{"-seed=4", "-tags=netgo,dstseam", "-faults=degraded", "-count=2", "."},
			want: testOptions{seed: "4", faults: "degraded", tags: []string{"netgo", "dstseam"}, args: []string{"-count=2", "."}},
		},
		{
			name: "record sink",
			args: []string{".", "-record", "out/run", "-seed", "1"},
			want: testOptions{seed: "1", record: "out/run", args: []string{"."}},
		},
		{
			name: "help",
			args: []string{"-h"},
			want: testOptions{help: true},
		},
		{
			name: "double dash stops parsing",
			args: []string{"--", "-seed", "3"},
			want: testOptions{args: []string{"-seed", "3"}},
		},
		{
			name: "overlay is ours",
			args: []string{"-overlay", "x.json", "."},
			bad:  "supplies -overlay",
		},
		{
			name: "modfile is ours",
			args: []string{"-modfile", "x.mod", "."},
			bad:  "supplies -modfile",
		},
		{
			name: "coverage is refused",
			args: []string{"-coverprofile", "c.out", "."},
			bad:  "not supported across the per-seed processes",
		},
		{
			name: "value is required",
			args: []string{"-seed"},
			bad:  "needs a value",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTestArgs(tt.args)
			if tt.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tt.bad) {
					t.Fatalf("parseTestArgs(%q) = %v, %v; want error containing %q", tt.args, got, err, tt.bad)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseTestArgs(%q): %v", tt.args, err)
			}
			if got.seed != tt.want.seed || got.faults != tt.want.faults || got.sched != tt.want.sched ||
				got.budget != tt.want.budget || got.record != tt.want.record || got.help != tt.want.help {
				t.Errorf("options = %+v, want %+v", got, tt.want)
			}
			if strings.Join(got.tags, ",") != strings.Join(tt.want.tags, ",") {
				t.Errorf("tags = %v, want %v", got.tags, tt.want.tags)
			}
			if strings.Join(got.args, " ") != strings.Join(tt.want.args, " ") {
				t.Errorf("args = %v, want %v", got.args, tt.want.args)
			}
		})
	}
}

func TestMergeTags(t *testing.T) {
	got := mergeTags([]string{"netgo", "dstseam"})
	want := "netgo,dstseam,dstfault"
	if got != want {
		t.Fatalf("mergeTags = %q, want %q", got, want)
	}
}

// TestGodesTestSampleModule is the product promise, end to end: an ordinary
// module outside the repository, with its own go.mod and no x/sys replace,
// runs three seeds through `go tool godes test` without its go.mod or go.sum
// changing; each seed's trace is identical across three processes; a plain
// `go test` fails closed; and a failing seed's printed rerun command reproduces
// its failure and trace hash.
func TestGodesTestSampleModule(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeSampleModule(t, root)
	before := fileHashes(t, dir, "go.mod", "go.sum")

	runGodes := func(args ...string) (string, int) {
		t.Helper()
		return runCmd(t, dir, "go", append([]string{"tool", "godes", "test"}, args...)...)
	}

	t.Log("three seeds in one invocation")
	out, code := runGodes(".", "-run", "^TestTwoNodeTCP$", "-v")
	if code != 0 {
		t.Fatalf("godes test ./...: exit %d\n%s", code, out)
	}
	if !strings.Contains(out, "--- PASS: TestTwoNodeTCP/seed=3") {
		t.Fatalf("three-seed run did not pass seed 3:\n%s", out)
	}
	if after := fileHashes(t, dir, "go.mod", "go.sum"); after != before {
		t.Fatalf("godes test wrote the module: before=%v after=%v", before, after)
	}
	if leftover, _ := filepath.Glob(filepath.Join(dir, ".godes-*")); len(leftover) > 0 {
		t.Fatalf("generated modfile left behind: %v", leftover)
	}

	for seed := 1; seed <= 3; seed++ {
		var first traceLine
		for process := 0; process < 3; process++ {
			out, code := runGodes(".", "-run", fmt.Sprintf("^TestTwoNodeTCP$/^seed=%d$", seed), "-seed", fmt.Sprint(seed), "-v")
			if code != 0 {
				t.Fatalf("seed %d process %d: exit %d\n%s", seed, process, code, out)
			}
			got := oneTrace(t, out, fmt.Sprintf("seed %d process %d", seed, process))
			if process == 0 {
				first = got
			} else if got != first {
				t.Fatalf("seed %d: process %d trace %v, process 0 trace %v", seed, process, got, first)
			}
		}
		if first.events == "0" {
			t.Fatalf("seed %d: no trace events", seed)
		}
	}

	t.Log("mount, crash and restart")
	out, code = runGodes(".", "-run", "^TestMountCrashRestart$", "-seed", "1", "-v")
	if code != 0 {
		t.Fatalf("mount/crash/restart test: exit %d\n%s", code, out)
	}

	t.Log("plain go test fails closed")
	out, code = runCmd(t, dir, "go", "test", ".", "-run", "^TestTwoNodeTCP$")
	if code == 0 {
		t.Fatalf("plain go test passed; want the stock-build refusal:\n%s", out)
	}
	if !strings.Contains(out, "godes: this build carries no runtime seam") {
		t.Fatalf("plain go test failed without the seam message:\n%s", out)
	}

	t.Log("two noisy parent shells give one launch digest and trace")
	long := "/usr/local/bin:/usr/bin:/bin:/a/very/long/path/one:/another/very/long/path/two"
	shells := [][]string{
		{"TERM=xterm-junk", "SSH_AUTH_SOCK=/tmp/ssh-a", "LANG=junk", "PATH=" + long},
		{"TERM=dumb", "SSH_AUTH_SOCK=/tmp/ssh-b", "LANG=C.UTF-8", "NO_COLOR=1", "PATH=" + long + ":/one/more"},
	}
	var shellTrace, shellLaunch string
	for i, extra := range shells {
		recordRoot := t.TempDir()
		out, code := runCmdEnvOverride(t, dir, extra, "go", "tool", "godes", "test", ".",
			"-seed", "1", "-run", "^TestTwoNodeTCP$", "-record", recordRoot)
		if code != 0 {
			t.Fatalf("shell %d: godes test exit %d\\n%s", i, code, out)
		}
		record := findRecord(t, recordRoot)
		b, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			Inputs struct {
				Launch struct{ Digest string } `json:"launch"`
				Trace  struct{ Hash string }   `json:"trace"`
			} `json:"inputs"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("shell %d: decode %s: %v", i, record, err)
		}
		if r.Inputs.Launch.Digest == "" || r.Inputs.Trace.Hash == "" {
			t.Fatalf("shell %d: record lacks launch/trace: %+v", i, r.Inputs)
		}
		if i == 0 {
			shellLaunch, shellTrace = r.Inputs.Launch.Digest, r.Inputs.Trace.Hash
			continue
		}
		if r.Inputs.Launch.Digest != shellLaunch {
			t.Fatalf("shell launch digests differ: %s vs %s", shellLaunch, r.Inputs.Launch.Digest)
		}
		if r.Inputs.Trace.Hash != shellTrace {
			t.Fatalf("shell traces differ: %s vs %s", shellTrace, r.Inputs.Trace.Hash)
		}
	}

	t.Log("a failing seed replays from its record")
	out, code = runGodes(".", "-run", "^TestPlantedFailure$", "-v")
	if code == 0 {
		t.Fatalf("TestPlantedFailure passed:\n%s", out)
	}
	if !strings.Contains(out, "planted failure for seed 2") {
		t.Fatalf("failure did not name seed 2:\n%s", out)
	}
	all := allTraces(out)
	if len(all) != 2 {
		t.Fatalf("start run printed %d traces, want seed 1 and seed 2:\n%s", len(all), out)
	}
	seed2 := all[1]
	replay := replayCommandIn(t, out)
	for attempt := 0; attempt < 2; attempt++ {
		again, code := runCmd(t, dir, "sh", "-c", replay)
		if code != 0 {
			t.Fatalf("replay attempt %d failed; want the verified reproduction (exit 0):\n%s", attempt, again)
		}
		if !strings.Contains(again, "replay: PASS") {
			t.Fatalf("replay attempt %d printed no PASS:\n%s", attempt, again)
		}
		if !strings.Contains(again, "planted failure for seed 2") {
			t.Fatalf("replay attempt %d did not show the failure:\n%s", attempt, again)
		}
		if got := oneTrace(t, again, "replay"); got != seed2 {
			t.Fatalf("replay attempt %d trace %v, start run %v; command %q", attempt, got, seed2, replay)
		}
	}

	t.Log("Antithesis SDK lines are judged per seed and across seeds")
	out, code = runGodes(".", "-run", "^TestSDKSometimes$", "-v")
	if code == 0 {
		t.Fatalf("TestSDKSometimes passed; want the never-true Sometimes to fail the parent:\n%s", out)
	}
	for _, want := range []string{
		"--- PASS: TestSDKSometimes/seed=1", "--- PASS: TestSDKSometimes/seed=2", "--- PASS: TestSDKSometimes/seed=3",
		`PROPERTY sometimes "sdk never": never true in 3 seeds (reached in 3)`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("TestSDKSometimes output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `PROPERTY sometimes "sdk once"`) || strings.Contains(out, `"sdk always holds":`) {
		t.Fatalf("a property that held failed across seeds:\n%s", out)
	}
	sdkRecord := t.TempDir()
	out, code = runGodes(".", "-run", "^TestSDKSometimes$/^seed=2$", "-seed", "2", "-record", sdkRecord, "-v")
	if code != 0 {
		t.Fatalf("TestSDKSometimes seed 2 alone: exit %d\n%s", code, out)
	}
	recs, _ := filepath.Glob(filepath.Join(sdkRecord, "*", "*", "*", "record.json"))
	if len(recs) != 1 {
		t.Fatalf("seed 2 wrote %d records, want 1", len(recs))
	}
	recBytes, err := os.ReadFile(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	tl, err := os.ReadFile(filepath.Join(filepath.Dir(recs[0]), "timeline.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"antithesis":`, `"name": "setup"`, `"id": "sdk once"`} {
		if !strings.Contains(string(recBytes), want) {
			t.Fatalf("seed 2 record lacks %s:\n%s", want, recBytes)
		}
	}
	if !strings.Contains(string(tl), `"kind":"sdk.event","name":"sdk finished","node":"client"`) {
		t.Fatalf("seed 2 timeline lacks the sdk.event line:\n%s", tl)
	}
	out, code = runGodes(".", "-run", "^TestSDKAlwaysFails$", "-v")
	if code == 0 {
		t.Fatalf("TestSDKAlwaysFails passed:\n%s", out)
	}
	if !strings.Contains(out, `property: sdk total covers sent FAIL false at 0ms on client: {"left":3,"right":7}`) {
		t.Fatalf("false Always did not fail its seed with its details:\n%s", out)
	}
	sdkReplay, code := runCmd(t, dir, "sh", "-c", replayCommandIn(t, out))
	if code != 0 || !strings.Contains(sdkReplay, "replay: PASS") {
		t.Fatalf("the failing SDK seed did not replay (exit %d):\n%s", code, sdkReplay)
	}

	t.Log("a branch keeps its record's prefix and replays")
	parent := recordPathFromReplayCommand(t, replay)
	pb, err := os.ReadFile(parent)
	if err != nil {
		t.Fatal(err)
	}
	var pr struct {
		Inputs struct {
			Trace struct{ Events uint64 } `json:"trace"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal(pb, &pr); err != nil || pr.Inputs.Trace.Events < 2 {
		t.Fatalf("decode %s: %v (events=%d)", parent, err, pr.Inputs.Trace.Events)
	}
	at := pr.Inputs.Trace.Events / 2
	branchDir := filepath.Join(t.TempDir(), "branch")
	branched, code := runCmd(t, dir, "go", "tool", "godes", "branch", parent, "-at", fmt.Sprint(at), "-salt", "b1", "-o", branchDir)
	if code != 0 || !strings.Contains(branched, "branch: prefix verified") {
		t.Fatalf("godes branch -at %d: exit %d, want a verified prefix:\n%s", at, code, branched)
	}
	if i := firstDifferingEvent(t, filepath.Dir(parent), branchDir); i >= 0 && uint64(i) < at {
		t.Fatalf("the branch's trace leaves its record at event %d, before its moment at %d", i, at)
	}
	branchReplay, code := runCmd(t, dir, "go", "tool", "godes", "replay", filepath.Join(branchDir, "record.json"))
	if code != 0 || !strings.Contains(branchReplay, "replay: PASS") {
		t.Fatalf("the branch's record did not replay:\n%s", branchReplay)
	}

	t.Log("a perturbed rerun names the first divergent event")
	out, code = runGodes(".", "-run", "^TestPerturbedGoroutine$", "-v")
	if code == 0 {
		t.Fatalf("TestPerturbedGoroutine passed:\n%s", out)
	}
	replay = replayCommandIn(t, out)
	baseline := recordPathFromReplayCommand(t, replay)

	// The shell cannot substitute a world: replay restores the recorded
	// environment, so setting the knob only on the command line changes
	// nothing and the baseline still passes.
	again, code := runCmdEnv(t, dir, []string{"GODES_SAMPLE_EXTRA_GOROUTINE=1"}, "sh", "-c", replay)
	if code != 0 || !strings.Contains(again, "replay: PASS") {
		t.Fatalf("a shell-only perturbation changed the replay; the record must be the only source of the world:\n%s", again)
	}

	// A record that does carry the knob replays it, and that is a different
	// world: the extra goroutine must be the first divergent event.
	perturbedRecord := recordWithEnv(t, baseline, "GODES_SAMPLE_EXTRA_GOROUTINE", "1")
	perturbed, code := runCmd(t, dir, "go", "tool", "godes", "replay", perturbedRecord)
	if code == 0 {
		t.Fatalf("the perturbed replay passed; want the first divergent event:\n%s", perturbed)
	}
	if !strings.Contains(perturbed, "first divergent event:") {
		t.Fatalf("the perturbed replay did not name a divergent event:\n%s", perturbed)
	}
	rerunRecord := rerunRecordPath(t, perturbed)
	got := divergenceIndex(t, perturbed)
	want := firstDifferingEvent(t, filepath.Dir(baseline), filepath.Dir(rerunRecord))
	if got != want {
		t.Fatalf("replay reported first divergence at index %d, the trace files first differ at %d:\n%s", got, want, perturbed)
	}
	if !strings.Contains(perturbed, "kind=spawn") {
		t.Fatalf("the planted extra goroutine's first divergence is not a spawn:\n%s", perturbed)
	}
}

// TestRunFailureRowCapturesIdentityAndReplays is the in-bubble record contract
// end to end. The sample test fails before its checks run, so the runner writes
// the row from inside the bubble: the row must still name the checkout's
// commit, dirty flag, tags, overlay and x/sys copy, and replay must rerun it to
// the same failure and trace.
func TestRunFailureRowCapturesIdentityAndReplays(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeSampleModule(t, root)
	recordRoot := t.TempDir()
	out, code := runCmd(t, dir, "go", "tool", "godes", "test", ".",
		"-run", "^TestPlantedRunFailure$", "-seed", "1", "-record", recordRoot)
	if code == 0 {
		t.Fatalf("TestPlantedRunFailure passed; want the run failure its row describes:\n%s", out)
	}
	paths, err := filepath.Glob(filepath.Join(recordRoot, "*", "*", "*", "record.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("run-failure records under %s = %v (err %v), want exactly 1:\n%s", recordRoot, paths, err, out)
	}
	b, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decoding %s: %v", paths[0], err)
	}
	if rec["outcome"] != "run-failed" {
		t.Errorf("outcome = %v, want run-failed: the row is written before the checks, from inside the bubble", rec["outcome"])
	}
	wantTags := mergeTags(nil)
	if rec["tags"] != wantTags {
		t.Errorf("tags = %v, want %q", rec["tags"], wantTags)
	}
	overlay, err := overlayFor(root, wantTags)
	if err != nil {
		t.Fatal(err)
	}
	if want := runner.OverlayDigest(overlay); rec["overlay"] != want {
		t.Errorf("overlay = %v, want %q", rec["overlay"], want)
	}
	if want := runner.DirtyWorktree(root); rec["dirty"] != want {
		t.Errorf("dirty = %v, want %v: the row is stamped from the host snapshot, not the node's empty environment", rec["dirty"], want)
	}
	if want := runner.XSysVersion(root); rec["xsys"] != want || want == "" {
		t.Errorf("xsys = %v, want %q: GODES_RUN_GODES_ROOT names the checkout the node environment hides", rec["xsys"], want)
	}
	if want := runner.HeadCommit(root); rec["commit"] != want || want == "" {
		t.Errorf("commit = %v, want %q: the row must not fall back to the test module's working tree", rec["commit"], want)
	}
	inputs, _ := rec["inputs"].(map[string]any)
	if inputs == nil {
		t.Fatal("inputs is absent: a run-failure row must be replayable")
	}
	if inputs["test_failed"] != true {
		t.Errorf("inputs.test_failed = %v, want true", inputs["test_failed"])
	}

	replayOut, code := runCmd(t, dir, "go", "tool", "godes", "replay", paths[0])
	if runner.DirtyWorktree(root) {
		// Replay refuses a row from a dirty tree by design: a commit alone
		// does not name uncommitted code. CI runs this from a clean checkout,
		// where the row replays.
		if code == 0 || !strings.Contains(replayOut, "dirty:") {
			t.Fatalf("a dirty checkout's row must be refused by identity (exit %d):\n%s", code, replayOut)
		}
		return
	}
	if code != 0 {
		t.Fatalf("replay of the run-failure row failed (exit %d):\n%s", code, replayOut)
	}
	if !strings.Contains(replayOut, "replay: PASS") {
		t.Fatalf("replay did not verify the run-failure row:\n%s", replayOut)
	}
	if !strings.Contains(replayOut, "planted node panic before the checks") {
		t.Fatalf("replay did not reproduce the failure:\n%s", replayOut)
	}
}

// TestReplayLocatesDivergenceBeyondStoredPrefix is the long-trace contract:
// the runtime keeps the first 262,144 events and a rolling tail, so replay can
// still name the index, kind, goroutine and site of a divergence that lands
// after the old fixed prefix.
func TestReplayLocatesDivergenceBeyondStoredPrefix(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeSampleModule(t, root)
	baselineRoot := t.TempDir()
	out, code := runCmdEnv(t, dir, []string{"GODES_SAMPLE_TRACE_PAD=88000"},
		"go", "tool", "godes", "test", ".", "-run", "^TestLongTraceDivergence$", "-seed", "1", "-record", baselineRoot)
	if code == 0 {
		t.Fatalf("TestLongTraceDivergence passed; want its planted failure:\n%s", out)
	}
	paths, err := filepath.Glob(filepath.Join(baselineRoot, "*", "*", "*", "record.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("records under %s = %v (err %v), want exactly 1:\n%s", baselineRoot, paths, err, out)
	}
	b, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decoding %s: %v", paths[0], err)
	}
	inputs, _ := rec["inputs"].(map[string]any)
	trace, _ := inputs["trace"].(map[string]any)
	events, _ := trace["events"].(float64)
	if int64(events) <= 262144 {
		t.Fatalf("the baseline trace has %v events, want more than the 262,144-event prefix: the test did not exercise the rolling tail", events)
	}

	perturbed := recordWithEnv(t, paths[0], "GODES_SAMPLE_EXTRA_GOROUTINE", "1")
	perturbedOut, code := runCmd(t, dir, "go", "tool", "godes", "replay", perturbed)
	if code == 0 {
		t.Fatalf("the perturbed replay passed; want the first divergent event:\n%s", perturbedOut)
	}
	if !strings.Contains(perturbedOut, "first divergent event:") {
		t.Fatalf("the replay did not locate the divergence:\n%s", perturbedOut)
	}
	index := divergenceIndex(t, perturbedOut)
	if index <= 262144 {
		t.Fatalf("divergence index = %d, want it after the 262,144-event prefix:\n%s", index, perturbedOut)
	}
	for _, want := range []string{"kind=spawn", "goroutine=", "site="} {
		if !strings.Contains(perturbedOut, want) {
			t.Errorf("divergence report %q does not name %q", perturbedOut, want)
		}
	}
	// The report's index is checked against the two trace files, not against
	// the reporter's own parser.
	rerun := rerunRecordPath(t, perturbedOut)
	if got := firstDifferingEvent(t, filepath.Dir(paths[0]), filepath.Dir(rerun)); got != index {
		t.Fatalf("replay reported first divergence at index %d, the trace files first differ at %d:\n%s", index, got, perturbedOut)
	}
}

type traceLine struct {
	events string
	hash   string
}

var traceRE = regexp.MustCompile(`(?m)^\s*SEAMTRACE events=(\d+) hash=(\d+)\s*$`)
var rerunRE = regexp.MustCompile(`(?m)^\s*(go tool godes replay .*)$`)
var rerunRecordRE = regexp.MustCompile(`(?m)^replay: rerun record: (.+)$`)
var divergenceRE = regexp.MustCompile(`first divergent event: index=(\d+)`)
var traceEventLineRE = regexp.MustCompile(`^EV (\d+) kind=(\d+) actor=(\d+) goid=(\d+) parent=(\d+)$`)

func allTraces(out string) []traceLine {
	var got []traceLine
	for _, m := range traceRE.FindAllStringSubmatch(out, -1) {
		got = append(got, traceLine{events: m[1], hash: m[2]})
	}
	return got
}

func oneTrace(t *testing.T, out, what string) traceLine {
	t.Helper()
	got := allTraces(out)
	if len(got) != 1 {
		t.Fatalf("%s printed %d SEAMTRACE lines, want 1:\n%s", what, len(got), out)
	}
	return got[0]
}

func replayCommandIn(t *testing.T, out string) string {
	t.Helper()
	all := rerunRE.FindAllStringSubmatch(out, -1)
	if len(all) == 0 {
		t.Fatalf("no replay command in:\n%s", out)
	}
	return strings.TrimSpace(all[len(all)-1][1])
}

// recordPathFromReplayCommand is the record a replay command names.
func recordPathFromReplayCommand(t *testing.T, command string) string {
	t.Helper()
	path := strings.TrimSpace(strings.TrimPrefix(command, "go tool godes replay"))
	return strings.Trim(strings.TrimSpace(path), "'")
}

// recordWithEnv writes a copy of the record with one more environment entry,
// so a test can ask what replay does when the record really carries a
// different world. The original record is left untouched.
func recordWithEnv(t *testing.T, path, name, value string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	inputs, _ := rec["inputs"].(map[string]any)
	if inputs == nil {
		t.Fatalf("%s has no inputs block", path)
	}
	env, _ := inputs["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
		inputs["env"] = env
	}
	env[name] = value
	out, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatalf("encoding %s: %v", path, err)
	}
	// The modified record must sit beside the original trace.events: replay
	// reads that file to name the first divergent event.
	f, err := os.CreateTemp(filepath.Dir(path), "record-perturbed-*.json")
	if err != nil {
		t.Fatalf("creating a modified record beside %s: %v", path, err)
	}
	dst := f.Name()
	if _, err := f.Write(out); err != nil {
		f.Close()
		t.Fatalf("writing %s: %v", dst, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("closing %s: %v", dst, err)
	}
	return dst
}

// rerunRecordPath is the record the rerun wrote, printed by replay so the
// divergence check can read the same trace.events file the reporter read.
func rerunRecordPath(t *testing.T, out string) string {
	t.Helper()
	m := rerunRecordRE.FindAllStringSubmatch(out, -1)
	if len(m) == 0 {
		t.Fatalf("replay printed no rerun record path:\n%s", out)
	}
	return strings.TrimSpace(m[len(m)-1][1])
}

// divergenceIndex is the event index the replay report named.
func divergenceIndex(t *testing.T, out string) int {
	t.Helper()
	m := divergenceRE.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no divergent event index in:\n%s", out)
	}
	n := 0
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil {
		t.Fatalf("bad divergence index %q: %v", m[1], err)
	}
	return n
}

// firstDifferingEvent is the test's own comparison of the two trace files:
// the first absolute event index both files retain and whose tuple differs.
// trace.events holds the prefix and a rolling tail, so file position is not
// the event index.
func firstDifferingEvent(t *testing.T, wantDir, gotDir string) int {
	t.Helper()
	want := readEventTuples(t, filepath.Join(wantDir, "trace.events"))
	got := readEventTuples(t, filepath.Join(gotDir, "trace.events"))
	var indices []uint64
	for i := range want {
		indices = append(indices, i)
	}
	for i := range got {
		if _, ok := want[i]; !ok {
			indices = append(indices, i)
		}
	}
	sort.Slice(indices, func(a, b int) bool { return indices[a] < indices[b] })
	for _, i := range indices {
		w, wok := want[i]
		g, gok := got[i]
		if wok && gok && w != g {
			return int(i)
		}
	}
	return -1
}

// readEventTuples parses trace.events without the replay reporter's code, so
// the index it reports is checked independently. The map is keyed by the
// absolute event index the line carries.
func readEventTuples(t *testing.T, path string) map[uint64]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	out := map[uint64]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if m := traceEventLineRE.FindStringSubmatch(line); m != nil {
			idx, err := strconv.ParseUint(m[1], 10, 64)
			if err != nil {
				t.Fatalf("%s: event index %q: %v", path, m[1], err)
			}
			out[idx] = strings.Join(m[2:], "/")
		}
	}
	return out
}

// writeSampleModule builds the external module: its own go.mod, a local
// replace for GoDES, the tool directive that makes `go tool godes` available,
// and no x/sys replace.
func writeSampleModule(t *testing.T, root string) string {
	t.Helper()
	dir := t.TempDir()
	writeSampleModuleAt(t, dir, root)
	return dir
}

// writeSampleModuleAt writes the sample at dir. The two-root launch test puts
// it under each checkout so the launch's cwd is <ROOT>/.godes-sample in both.
func writeSampleModuleAt(t *testing.T, dir, root string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mod := fmt.Sprintf(`module example.com/godes-sample

go 1.27.3

require github.com/lawRathod/GoDES v0.0.0

replace github.com/lawRathod/GoDES => %s

tool github.com/lawRathod/GoDES/cmd/godes
`, root)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sample_test.go", "antithesis_test.go", "third_party/antithesisstub/stub.go"} {
		src, err := os.ReadFile(filepath.Join("testdata", "godestest", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), src, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func fileHashes(t *testing.T, dir string, names ...string) string {
	t.Helper()
	var out strings.Builder
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			fmt.Fprintf(&out, "%s=absent;", name)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(&out, "%s=%s;", name, hex.EncodeToString(sum[:]))
	}
	return out.String()
}

// runCmd runs one command in dir with the per-run selectors cleared, so the
// outer test process's environment cannot choose the sample's seed.
func runCmd(t *testing.T, dir, name string, args ...string) (string, int) {
	t.Helper()
	return runCmdEnv(t, dir, nil, name, args...)
}

// runCmdEnv is runCmd with the named extra environment entries. It is how the
// perturbed replay gets its test-only knob without the baseline run seeing it.
func runCmdEnv(t *testing.T, dir string, extra []string, name string, args ...string) (string, int) {
	t.Helper()
	return runCmdEnvOverride(t, dir, extra, name, args...)
}

// runCmdEnvOverride is runCmdEnv with the named extra entries replacing any
// inherited name, so a test can give the parent shell a different PATH.
func runCmdEnvOverride(t *testing.T, dir string, extra []string, name string, args ...string) (string, int) {
	t.Helper()
	base := sanitizedEnv()
	for _, kv := range extra {
		key, _, _ := strings.Cut(kv, "=")
		kept := base[:0]
		for _, have := range base {
			haveKey, _, _ := strings.Cut(have, "=")
			if haveKey != key {
				kept = append(kept, have)
			}
		}
		base = kept
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(base, extra...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), ee.ExitCode()
	}
	t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	return "", -1
}

func sanitizedEnv() []string {
	drop := map[string]bool{
		"DSTSEED": true, "DSTFAULTS": true, "DSTSCHED": true, "DSTPCTSTEPS": true, "DSTBUDGET": true,
		"DSTDOSE": true, "DSTANCHOR": true, "DSTRATE": true, "DSTWINDOW": true,
		"GOMAXPROCS": true, "GODEBUG": true, "GOFLAGS": true, "GOWORK": true,
		"GODES_SEED_CHILD": true,
		// The sample module's perturbed-rerun knob is set explicitly by the
		// one command that wants it.
		"GODES_SAMPLE_EXTRA_GOROUTINE": true,
	}
	out := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if drop[name] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOTOOLCHAIN=local", "GOWORK=off")
}

// TestGodesTestTwoRootsSameLaunchAndTrace is the launch-guard contract: the
// same cell in two checkouts at different path lengths must record one launch
// digest and one trace, and replay must accept the record. A path leak into
// argv, cwd or env would change the digest; a layout-sensitive trace would
// change the hash.
func TestGodesTestTwoRootsSameLaunchAndTrace(t *testing.T) {
	requireOverlay(t)
	base, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	type sample struct {
		root, mod, record, launch, binary, trace string
	}
	var runs []sample
	for _, name := range []string{"short", "a-much-longer-checkout-directory-name"} {
		dst := filepath.Join(t.TempDir(), name)
		if out, code := runCmd(t, base, "git", "clone", "--quiet", "--shared", base, dst); code != 0 {
			t.Fatalf("clone %s: exit %d\n%s", name, code, out)
		}
		if out, code := runCmd(t, dst, "go", "tool", "godes", "overlay", "gen"); code != 0 {
			t.Fatalf("%s: overlay gen exit %d\n%s", name, code, out)
		}
		mod := filepath.Join(dst, ".godes-sample")
		writeSampleModuleAt(t, mod, dst)
		recRoot := filepath.Join(dst, "records")
		out, code := runCmdEnv(t, mod, []string{"GODES_ROOT="}, "go", "tool", "godes", "test", ".",
			"-seed", "1", "-run", "^TestTwoNodeTCP$", "-record", recRoot)
		if code != 0 {
			t.Fatalf("%s: godes test exit %d\n%s", name, code, out)
		}
		record := findRecord(t, recRoot)
		var r struct {
			Inputs struct {
				Launch struct{ Digest string } `json:"launch"`
				Binary struct{ SHA256 string } `json:"binary"`
				Trace  struct{ Hash string }   `json:"trace"`
			} `json:"inputs"`
		}
		b, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("%s: decode %s: %v", name, record, err)
		}
		if len(r.Inputs.Launch.Digest) != 64 || len(r.Inputs.Binary.SHA256) != 64 || r.Inputs.Trace.Hash == "" {
			t.Fatalf("%s: record is missing the launch guard: launch=%q binary=%q trace=%q",
				name, r.Inputs.Launch.Digest, r.Inputs.Binary.SHA256, r.Inputs.Trace.Hash)
		}
		runs = append(runs, sample{dst, mod, record, r.Inputs.Launch.Digest, r.Inputs.Binary.SHA256, r.Inputs.Trace.Hash})
	}
	if runs[0].launch != runs[1].launch {
		t.Fatalf("launch digest moved with the checkout path: %s vs %s", runs[0].launch, runs[1].launch)
	}
	if runs[0].trace != runs[1].trace {
		t.Fatalf("trace moved with the checkout path: %s vs %s", runs[0].trace, runs[1].trace)
	}

	// The same sample cell under two record roots of different lengths must
	// still produce one trace, and each record must replay on its first attempt.
	var recordRuns []sample
	for _, name := range []string{"r", "a-much-longer-record-root-name"} {
		recRoot := filepath.Join(t.TempDir(), name)
		out, code := runCmdEnv(t, runs[0].mod, []string{"GODES_ROOT="}, "go", "tool", "godes", "test", ".",
			"-seed", "1", "-run", "^TestTwoNodeTCP$", "-record", recRoot)
		if code != 0 {
			t.Fatalf("%s: godes test exit %d\n%s", name, code, out)
		}
		record := findRecord(t, recRoot)
		var r struct {
			Inputs struct {
				Trace struct{ Hash string } `json:"trace"`
			} `json:"inputs"`
		}
		b, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("%s: decode %s: %v", name, record, err)
		}
		if r.Inputs.Trace.Hash == "" {
			t.Fatalf("%s: record has no trace hash", name)
		}
		replay, code := runCmdEnv(t, runs[0].root, []string{"GODES_ROOT="}, "go", "tool", "godes", "replay", record)
		if code != 0 || !strings.Contains(replay, "replay: PASS") {
			t.Fatalf("%s: replay did not pass in one attempt: exit %d\n%s", name, code, replay)
		}
		recordRuns = append(recordRuns, sample{root: name, record: record, trace: r.Inputs.Trace.Hash})
	}
	if recordRuns[0].trace != recordRuns[1].trace {
		t.Fatalf("trace moved with the record root: %s vs %s", recordRuns[0].trace, recordRuns[1].trace)
	}
	out, code := runCmdEnv(t, runs[0].root, []string{"GODES_ROOT="}, "go", "tool", "godes", "replay", runs[0].record)
	if code != 0 || !strings.Contains(out, "replay: PASS") {
		t.Fatalf("replay of the first root: exit %d\n%s", code, out)
	}
}

func findRecord(t *testing.T, root string) string {
	t.Helper()
	var found string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && d.Name() == "record.json" && found == "" {
			found = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == "" {
		t.Fatalf("no record.json under %s", root)
	}
	return found
}

// TestSweepReusedRootReplays is the reused-root contract: a sweep writes
// several runs into one <bench>/<exp>, and every record must replay on its
// first attempt even after the earlier runs created that directory.
func TestSweepReusedRootReplays(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	recordRoot := t.TempDir()
	spec := map[string]any{
		"note":         "root-reuse regression",
		"record":       recordRoot,
		"benches":      []string{filepath.Join(root, "examples/kvstore")},
		"profiles":     []string{"quiet"},
		"seeds":        "1-3",
		"run":          "^TestBenchClean$",
		"budget":       "2m",
		"cell_timeout": "5m",
	}
	specPath := filepath.Join(t.TempDir(), "sweep.json")
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runCmd(t, root, "go", "tool", "godes", "sweep", "-spec", specPath)
	if code != 0 {
		t.Fatalf("sweep exit %d\n%s", code, out)
	}
	records := 0
	if err := filepath.WalkDir(recordRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		records++
		replay, code := runCmd(t, root, "go", "tool", "godes", "replay", path)
		if code != 0 || !strings.Contains(replay, "replay: PASS") {
			t.Fatalf("%s: replay did not pass in one attempt: exit %d\n%s", path, code, replay)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if records == 0 {
		t.Fatal("sweep wrote no records")
	}
}

// TestDstfaultUnarmedTraceContract is the tag-set contract: the same no-fault
// cell built with dstseam and with dstseam,dstfault must have one trace. The
// control adds one goroutine and must move the trace, so the equality check
// cannot pass by ignoring scheduling.
func TestDstfaultUnarmedTraceContract(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeSampleModule(t, root)
	overlay, err := overlayFor(root, "dstseam")
	if err != nil {
		t.Fatal(err)
	}
	env := []string{
		"DSTSEED=1", "GODES_ROOT=" + root, "GODES_RUN_GODES_ROOT=" + root,
		"GODES_RUN_DIRTY=0", "GOMAXPROCS=1", "GODEBUG=asyncpreemptoff=1",
		"GOTOOLCHAIN=local", "GOWORK=off",
	}
	run := func(tags, test string) traceLine {
		t.Helper()
		out, code := runCmdEnv(t, dir, env, "go", "test",
			"-tags", tags, "-overlay", overlay, "-mod=mod", "-count=1", ".",
			"-run", "^"+test+"$", "-v")
		if code != 0 {
			t.Fatalf("%s/%s: exit %d\n%s", tags, test, code, out)
		}
		return oneTrace(t, out, tags+"/"+test)
	}
	quiet := run("dstseam", "TestDstfaultUnarmed")
	faults := run("dstseam,dstfault", "TestDstfaultUnarmed")
	if quiet != faults {
		t.Fatalf("dstfault changed an unarmed trace: %v vs %v", quiet, faults)
	}
	control := run("dstseam,dstfault", "TestDstfaultControl")
	if control == quiet {
		t.Fatalf("the extra-goroutine control did not move the trace: %v", control)
	}
}
