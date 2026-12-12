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
	"strings"
	"testing"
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
// the first index whose event tuple differs, or whose stream ends.
func firstDifferingEvent(t *testing.T, wantDir, gotDir string) int {
	t.Helper()
	want := readEventTuples(t, filepath.Join(wantDir, "trace.events"))
	got := readEventTuples(t, filepath.Join(gotDir, "trace.events"))
	for i := 0; i < len(want) || i < len(got); i++ {
		if i >= len(want) || i >= len(got) || want[i] != got[i] {
			return i
		}
	}
	return -1
}

// readEventTuples parses trace.events without the replay reporter's code, so
// the index it reports is checked independently.
func readEventTuples(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if m := traceEventLineRE.FindStringSubmatch(line); m != nil {
			out = append(out, strings.Join(m[1:], "/"))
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
	mod := fmt.Sprintf(`module example.com/godes-sample

go 1.27.3

require github.com/lawRathod/GoDES v0.0.0

replace github.com/lawRathod/GoDES => %s

tool github.com/lawRathod/GoDES/cmd/godes
`, root)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join("testdata", "godestest", "sample_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample_test.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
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
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(sanitizedEnv(), extra...)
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
		"DSTSEED": true, "DSTFAULTS": true, "DSTSCHED": true, "DSTBUDGET": true,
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
