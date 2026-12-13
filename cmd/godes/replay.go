package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

const replayUsage = `godes replay <record.json>

Rerun the exact world one record describes and verify it reproduced.

The record holds every input a rerun needs: the seed, the resolved fault
schedule, the pins' values, the scheduler policy, the node declarations, the
environment the bench declared, the test or bench and its package, plus the
build identity (toolchain, overlay digest, x/sys version, commit and dirty flag)
and the trace digest. Replay rebuilds the command from those inputs, restores
exactly the recorded environment and no ambient selector, runs it in a fresh
process, and compares the fingerprint and the SEAMTRACE hash.

A record from a different toolchain, overlay, x/sys version or commit is
refused instead of rerun. A record from a dirty worktree is refused too: a
commit alone does not name the code that ran.

On a mismatch replay names the first divergent trace event -- its index, kind,
goroutine and site -- from the record's trace.events beside record.json. A
spawn's or ready's site is the parent or waker goroutine; a park's site is the
caller PC.
`

// replayRecord is the part of record.json replay reads. It is deliberately a
// separate type: the writer's full Record carries evidence a replay does not
// need, and an older row without Inputs must be refused as "predates replay"
// rather than half-read.
type replayRecord struct {
	Schema       int            `json:"schema_version"`
	Bench        string         `json:"bench"`
	Seed         int64          `json:"seed"`
	Arm          string         `json:"arm"`
	Profile      string         `json:"profile"`
	Outcome      string         `json:"outcome"`
	Commit       string         `json:"commit"`
	Dirty        bool           `json:"dirty"`
	Toolchain    string         `json:"toolchain"`
	Tags         string         `json:"tags"`
	Overlay      string         `json:"overlay"`
	XSys         string         `json:"xsys"`
	Fingerprint  string         `json:"fingerprint"`
	FingerprintC string         `json:"fingerprint_control"`
	Inputs       *runner.Inputs `json:"inputs"`
}

// replayCommand implements `godes replay`.
func replayCommand(args []string) error { return runReplay(args, os.Stdout, os.Stderr) }

func runReplay(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, replayUsage)
		return nil
	}
	if len(args) != 1 {
		return &exitErr{code: 2, err: errors.New("replay: want exactly one record.json")}
	}
	path := args[0]
	rec, err := loadReplayRecord(path)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	if rec.Inputs == nil {
		return &exitErr{code: 1, err: fmt.Errorf("replay: %s predates replay inputs (no inputs block); a record must state the seed, the resolved schedule, the pins, the scheduler, the node declarations and the trace digest", path)}
	}
	in := rec.Inputs
	if err := checkReplaySched(path, in.Sched); err != nil {
		return &exitErr{code: 1, err: err}
	}
	if in.Kind != "bench" && in.Kind != "test" {
		return &exitErr{code: 1, err: fmt.Errorf("replay: %s states inputs.kind=%q; want bench or test", path, in.Kind)}
	}
	if in.Kind == "test" && (in.Test == "" || in.TestFn == "") {
		return &exitErr{code: 1, err: fmt.Errorf("replay: %s is a test row but states no test or -run selector", path)}
	}
	if in.Arm == "" {
		return &exitErr{code: 1, err: fmt.Errorf("replay: %s states no arm", path)}
	}
	if in.Trace.Hash == "" {
		return &exitErr{code: 1, err: fmt.Errorf("replay: %s states no trace digest; it cannot be verified", path)}
	}
	if in.Dir == "" {
		return &exitErr{code: 1, err: fmt.Errorf("replay: %s states no working directory", path)}
	}
	if fi, err := os.Stat(in.Dir); err != nil || !fi.IsDir() {
		return &exitErr{code: 1, err: fmt.Errorf("replay: the record's working directory %s does not exist", in.Dir)}
	}

	root, err := replayRoot(in.Dir)
	if err != nil {
		return &exitErr{code: 1, err: err}
	}
	if err := checkReplayIdentity(rec, root); err != nil {
		return &exitErr{code: 1, err: err}
	}

	end, endPath, runErr := replayRerun(rec, path, stdout, stderr, false)
	if runErr == nil {
		var buf bytes.Buffer
		if err := compareReplay(rec, path, end, endPath, &buf); err == nil {
			_, _ = io.Copy(stdout, &buf)
			return nil
		}
	}
	if in.Arm != "armed" || len(in.Faults) == 0 {
		if runErr != nil {
			return runErr
		}
		return compareReplay(rec, path, end, endPath, stdout)
	}
	// A normal bench declares the same faults the record states, and running
	// them through DSTFAULTS_RESOLVED would add a pre-bubble environment that
	// can move pointer-keyed state. Try the declaration first; a shrunk record
	// is the case that needs the recorded schedule forced.
	fmt.Fprintln(stdout, "replay: retrying with the record's resolved fault schedule")
	end, endPath, err = replayRerun(rec, path, stdout, stderr, true)
	if err != nil {
		return err
	}
	return compareReplay(rec, path, end, endPath, stdout)
}

// loadReplayRecord decodes one record and rejects trailing data, so a file
// with two rows is not silently replayed as its first.
func loadReplayRecord(path string) (replayRecord, error) {
	var rec replayRecord
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, fmt.Errorf("replay: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&rec); err != nil {
		return rec, fmt.Errorf("replay: %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return rec, fmt.Errorf("replay: %s has trailing data after its record", path)
	}
	return rec, nil
}

// replayRoot finds the GoDES checkout this invocation runs from. The record's
// own directory is not used: the refusal must compare the record with the
// checkout that will actually rerun it.
func replayRoot(recordDir string) (string, error) {
	if dir := os.Getenv("GODES_ROOT"); dir != "" {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("replay: GODES_ROOT=%s is not a directory", dir)
		}
		return dir, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	// The invocation's own checkout wins over the record's directory: the
	// refusal must compare the record with the code that will rerun it.
	if root, err := testRootFor(cwd); err == nil {
		return root, nil
	}
	if root, err := testRootFor(recordDir); err == nil {
		return root, nil
	}
	return "", fmt.Errorf("replay: cannot find the GoDES checkout for %s; run from inside it, use a local replace, or set GODES_ROOT", recordDir)
}

// checkReplayIdentity refuses a record the current checkout cannot reproduce,
// naming every value that differs. The order is the one a reader repairs:
// toolchain, overlay, x/sys, commit, dirty tree.
func checkReplayIdentity(rec replayRecord, root string) error {
	var diffs []string
	if rec.Toolchain == "" {
		diffs = append(diffs, "toolchain: the record states none")
	} else if cur := currentToolchain(); cur != rec.Toolchain {
		diffs = append(diffs, fmt.Sprintf("toolchain: record %s, current %s", rec.Toolchain, cur))
	}
	if rec.Tags == "" {
		diffs = append(diffs, "tags: the record states no build tags")
	}
	if rec.Inputs != nil && rec.Inputs.Binary.SHA256 == runner.BinaryUnreadable {
		diffs = append(diffs, "binary: the record could not hash its test binary; rerun it from a readable executable")
	}
	overlay, err := overlayFor(root, rec.Tags)
	if err != nil {
		diffs = append(diffs, fmt.Sprintf("overlay: %v", err))
	} else if rec.Overlay == "" || rec.Overlay == "none" {
		diffs = append(diffs, "overlay: the record states no overlay digest")
	} else if cur := runner.OverlayDigest(overlay); cur != rec.Overlay {
		diffs = append(diffs, fmt.Sprintf("overlay: record %s, current %s (%s)", rec.Overlay, cur, overlay))
	}
	if rec.XSys == "" {
		diffs = append(diffs, "x/sys: the record states no version")
	} else if cur := runner.XSysVersion(root); cur != rec.XSys {
		diffs = append(diffs, fmt.Sprintf("x/sys: record %s, current %s", rec.XSys, cur))
	}
	curCommit := runner.HeadCommit(root)
	if rec.Commit == "" {
		diffs = append(diffs, "commit: the record states none")
	} else if curCommit == "" {
		diffs = append(diffs, fmt.Sprintf("commit: cannot resolve %s's HEAD", root))
	} else if curCommit != rec.Commit {
		diffs = append(diffs, fmt.Sprintf("commit: record %s, current %s", rec.Commit, curCommit))
	}
	if rec.Dirty {
		diffs = append(diffs, "dirty: the record was written from a dirty worktree; a commit alone does not name the code that ran")
	} else if runner.DirtyWorktree(root) {
		diffs = append(diffs, fmt.Sprintf("dirty: the current checkout has tracked modifications; the record was taken from clean commit %s", rec.Commit))
	}
	if len(diffs) == 0 {
		return nil
	}
	return fmt.Errorf("replay: the record cannot be reproduced from this checkout:\n  - %s", strings.Join(diffs, "\n  - "))
}

// currentToolchain is the toolchain the rerun's go command will use, not
// necessarily the one this binary was built with.
func currentToolchain() string {
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local")})
	out, err := cmd.Output()
	if err != nil {
		return runtime.Version()
	}
	if v := strings.TrimSpace(string(out)); v != "" {
		return v
	}
	return runtime.Version()
}

// replayRerunRoot uses the record's own run root so the rerun sees the same
// DST_RECORD path string as the run that wrote it. The runner creates the run
// directory before the bubble, and a pointer-keyed world can be sensitive to
// that path; a temporary root would then fail to reproduce the row. A record
// outside the canonical <root>/<bench>/<exp>/<run>/record.json layout still
// gets a temporary root.
func replayRerunRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err == nil && filepath.Base(abs) == "record.json" {
		runDir := filepath.Dir(abs)
		// The canonical run directory is <root>/<bench>/<exp>/<run>. A
		// shrink output is one directory deep; treating it as canonical would
		// write into the checkout root.
		if runDirRE.MatchString(filepath.Base(runDir)) {
			root := filepath.Dir(filepath.Dir(filepath.Dir(runDir)))
			if fi, statErr := os.Stat(root); statErr == nil && fi.IsDir() {
				return root, nil
			}
		}
	}
	return os.MkdirTemp("", "godes-replay-run-")
}

// runDirRE is runner.newRunDir's name: a UTC second stamp and the seed.
var runDirRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-s[0-9]+$`)

// replayRerun builds and runs the recorded command, then finds the record the
// rerun wrote for the same arm.
func replayRerun(rec replayRecord, path string, stdout, stderr io.Writer, resolved bool) (replayRecord, string, error) {
	in := rec.Inputs
	dir, err := replayRerunRoot(path)
	if err != nil {
		return replayRecord{}, "", err
	}
	args := rerunArgs(rec, dir)
	budget := time.Duration(in.BudgetMs) * time.Millisecond
	if budget <= 0 {
		budget = 5 * time.Minute
	}
	timeout := budget + 10*time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = in.Dir
	cmd.Env = replayEnv(rec, resolved)
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(stdout, &out)
	cmd.Stderr = io.MultiWriter(stderr, &out)
	fmt.Fprintf(stdout, "replay: rerunning %s (arm=%s seed=%d profile=%s) from %s\n", in.Kind, in.Arm, in.Seed, in.Profile, in.Dir)
	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return replayRecord{}, "", &exitErr{code: 1, err: fmt.Errorf("replay: the rerun did not finish within %s", timeout)}
	}
	end, endPath, findErr := findRerunRecord(dir, rec, path)
	if findErr == nil {
		fmt.Fprintf(stdout, "replay: rerun record: %s\n", endPath)
	}
	if findErr != nil {
		if runErr != nil {
			return replayRecord{}, "", &exitErr{code: 1, err: fmt.Errorf("replay: the rerun produced no record for arm %s (exit: %v):\n%s", rec.Arm, runErr, tailLines(out.String(), 12))}
		}
		return replayRecord{}, "", &exitErr{code: 1, err: findErr}
	}
	if in.Kind == "test" {
		if in.TestFailed && runErr == nil {
			return replayRecord{}, "", &exitErr{code: 1, err: fmt.Errorf("replay: %s is a failed seed's record, but the rerun passed", path)}
		}
		if !in.TestFailed && runErr != nil {
			return replayRecord{}, "", &exitErr{code: 1, err: fmt.Errorf("replay: the rerun failed with %v, but the record is from a passing seed:\n%s", runErr, tailLines(out.String(), 12))}
		}
	}
	return end, endPath, nil
}

// rerunArgs rebuilds the command the record describes. The target and the
// working directory come from the record; the selectors are the recorded ones,
// not whatever the shell has set now.
func rerunArgs(rec replayRecord, recordDir string) []string {
	in := rec.Inputs
	args := []string{"tool", "godes", in.Kind}
	target := in.Target
	if target == "" {
		target = "."
	}
	args = append(args, target,
		"-seed", strconv.FormatInt(in.Seed, 10),
		"-faults", profileOr(in.Profile, "quiet"),
		"-sched", schedFlag(in.Sched),
		"-record", recordDir,
	)
	if in.Sched.Policy == "pct" {
		args = append(args, "-pct-steps", strconv.FormatUint(uint64(in.Sched.Steps), 10))
	}
	if in.BudgetMs > 0 {
		args = append(args, "-budget", durationFlag(in.BudgetMs))
	}
	if in.TestFn != "" {
		args = append(args, "-run", in.TestFn)
	}
	// A test's build tags are part of the code that ran. A bench's tags come
	// from its registered build, and `godes bench` has no -tags flag.
	if in.Kind == "test" && rec.Tags != "" && rec.Tags != "stock" {
		args = append(args, "-tags", rec.Tags)
	}
	timeout := in.TestTimeout
	if timeout == "" {
		// A record written before the timeout was an input keeps the old
		// derivation, so its rows still rerun.
		timeout = rerunTestTimeout(in.BudgetMs)
	}
	return append(args, "--", "-timeout", timeout)
}

// checkReplaySched refuses a scheduler input the new runtime cannot honour.
// The schema tells the two pct meanings apart: the old policy recorded a K
// and no depth, real PCT records a depth and a step budget. An old pct:K row
// is never silently rerun as pct:d.
func checkReplaySched(path string, s runner.SchedInput) error {
	switch s.Policy {
	case "", "fifo", "seeded", "lifo", "priority":
		return nil
	case "randprio":
		if s.K == 0 || s.Depth != 0 || s.Steps != 0 {
			return fmt.Errorf("replay: %s records policy randprio without a K, or with pct fields", path)
		}
		return nil
	case "pct":
		if s.K != 0 && s.Depth == 0 {
			return fmt.Errorf("replay: %s records the old pct:%d policy; that spelling is now randprio:%d, and this row cannot be replayed under the new pct:d meaning. Rerun the cell with -sched randprio:%d to produce a comparable record", path, s.K, s.K, s.K)
		}
		if s.Depth == 0 || s.Steps == 0 {
			return fmt.Errorf("replay: %s records policy pct without a depth and step budget", path)
		}
		return nil
	default:
		return fmt.Errorf("replay: %s records unknown scheduler policy %q", path, s.Policy)
	}
}

// schedFlag is the CLI spelling of the recorded scheduler. pct's step budget
// is a separate -pct-steps flag because the policy spelling does not carry it.
func schedFlag(s runner.SchedInput) string {
	switch s.Policy {
	case "", "fifo":
		return "fifo"
	case "randprio":
		return fmt.Sprintf("randprio:%d", s.K)
	case "pct":
		return fmt.Sprintf("pct:%d", s.Depth)
	}
	return s.Policy
}

// durationFlag is the recorded budget as a Go duration.
func durationFlag(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).String()
}

func rerunTestTimeout(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d <= 0 {
		d = 5 * time.Minute
	}
	return (d + 2*time.Minute).String()
}

// replayEnv is a clean environment plus the record's inputs. Selectors that
// would let the shell change the rerun are dropped, so the record is the only
// source of the world. The record's env map is restored exactly: every name it
// lists is removed from the inherited environment first, then a non-empty value
// is put back. An unset name stays unset rather than adopting the shell's.
// resolved forces DSTFAULTS_RESOLVED; the first attempt leaves it out so a
// normal bench declaration is the schedule, and a shrunk record falls back to it.
func replayEnv(rec replayRecord, resolved bool) []string {
	in := rec.Inputs
	drop := map[string]bool{}
	for _, name := range []string{
		"DSTSEED", "DSTFAULTS", "DSTSCHED", "DSTBUDGET", "DSTDOSE", "DSTANCHOR", "DSTRATE",
		"DSTWINDOW", "DSTPIN", "DSTPINFILE", "DSTSTRICT", "DSTFAULTS_RESOLVED", "DST_RECORD",
		"DST_RECORD_TAGS", "DST_RECORD_OVERLAY", "GODES_SEED_CHILD", "GODES_RUN_TARGET",
		"GODES_RUN_DIR", "GODES_RUN_TEST_FN", "GODES_RUN_GODES_ROOT", "GODES_RUN_DIRTY",
		"GODES_EXPERIMENT", "GODES_REPLAY_TAGS", "GODES_REPLAY_BINARY", "GODES_REPLAY_LAUNCH",
	} {
		drop[name] = true
	}
	// Every DST* name is the runner's, not the shell's: the record restates
	// the selectors it needs and captures the DST_* world knobs it ran with.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "DST") {
			drop[name] = true
		}
	}
	for name := range in.Env {
		drop[name] = true
	}
	out := make([]string, 0, len(os.Environ())+len(in.Env)+8)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if drop[name] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"GOTOOLCHAIN="+firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local"),
		"GOWORK=off",
		"GOMAXPROCS=1",
		"GODEBUG="+appendDebug(os.Getenv("GODEBUG"), "asyncpreemptoff=1"),
	)
	if in.Strict {
		out = append(out, "DSTSTRICT=1")
	}
	// The launch, binary and tag guards are compared from the rerun's own
	// record after it finishes. Injecting them into the child environment would
	// change its pre-bubble allocation layout, and a run with pointer-keyed
	// state can then produce a different trace from the record it verifies.
	// compareReplay already compares the rerun's launch, binary and tags.
	if len(in.Pins) > 0 {
		out = append(out, "DSTPIN="+strings.Join(in.Pins, ","))
	}
	if in.Arm == "armed" && resolved && len(in.Faults) > 0 {
		if raw, err := json.Marshal(in.Faults); err == nil {
			out = append(out, "DSTFAULTS_RESOLVED="+string(raw))
		}
	}
	names := make([]string, 0, len(in.Env))
	for name := range in.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if value := in.Env[name]; value != "" {
			out = append(out, name+"="+value)
		}
	}
	return out
}

// findRerunRecord returns the rerun's row for the same arm. A cell can write
// several rows (armed, control, again); the arm in the record selects one.
// With an own-root rerun, the source record is still there and is excluded;
// older replays may remain, so the newest match is the row this run wrote.
func findRerunRecord(root string, rec replayRecord, exclude string) (replayRecord, string, error) {
	var paths []string
	excludeAbs := ""
	if exclude != "" {
		if abs, err := filepath.Abs(exclude); err == nil {
			excludeAbs = abs
		}
	}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		if excludeAbs != "" {
			if abs, err := filepath.Abs(path); err == nil && abs == excludeAbs {
				return nil
			}
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return replayRecord{}, "", fmt.Errorf("replay: reading the rerun's records: %w", err)
	}
	var (
		matches      []replayRecord
		matchedPaths []string
		matchedTimes []int64
	)
	for _, path := range paths {
		var meta struct {
			Bench   string `json:"bench"`
			Seed    int64  `json:"seed"`
			Arm     string `json:"arm"`
			Profile string `json:"profile"`
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return replayRecord{}, "", err
		}
		if err := json.Unmarshal(b, &meta); err != nil {
			return replayRecord{}, "", fmt.Errorf("replay: %s: %w", path, err)
		}
		if meta.Bench != rec.Bench || meta.Seed != rec.Seed || meta.Arm != rec.Arm || meta.Profile != rec.Profile {
			continue
		}
		r, err := loadReplayRecord(path)
		if err != nil {
			return replayRecord{}, "", err
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			return replayRecord{}, "", statErr
		}
		matches = append(matches, r)
		matchedPaths = append(matchedPaths, path)
		matchedTimes = append(matchedTimes, info.ModTime().UnixNano())
	}
	switch len(matches) {
	case 0:
		return replayRecord{}, "", fmt.Errorf("replay: the rerun wrote no record for %s@%d/%s/%s (wrote %d record(s))", rec.Bench, rec.Seed, rec.Profile, rec.Arm, len(paths))
	case 1:
		return matches[0], matchedPaths[0], nil
	default:
		newest := 0
		for i := 1; i < len(matches); i++ {
			if matchedTimes[i] > matchedTimes[newest] {
				newest = i
			}
		}
		return matches[newest], matchedPaths[newest], nil
	}
}

// compareReplay checks what the record promises: the same inputs resolved, the
// same fingerprint, and the same trace digest.
func compareReplay(want replayRecord, path string, got replayRecord, gotPath string, stdout io.Writer) error {
	diffs := compareReplayInputs(want.Inputs, got.Inputs)
	if want.Tags != got.Tags {
		diffs = append(diffs, fmt.Sprintf("tags: record %s, rerun %s", want.Tags, got.Tags))
	}
	if len(diffs) > 0 {
		return &exitErr{code: 1, err: fmt.Errorf("replay: the rerun resolved different inputs than %s:\n  - %s", path, strings.Join(diffs, "\n  - "))}
	}
	fpOK := want.Fingerprint == got.Fingerprint
	traceOK := want.Inputs.Trace.Hash == got.Inputs.Trace.Hash && want.Inputs.Trace.Events == got.Inputs.Trace.Events
	if fpOK && traceOK {
		fmt.Fprintf(stdout, "replay: PASS %s fingerprint=%s trace_events=%d trace_hash=%s\n",
			path, want.Fingerprint, want.Inputs.Trace.Events, want.Inputs.Trace.Hash)
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "replay: %s", path)
	if fpOK {
		fmt.Fprintf(&b, "\n  fingerprint: %s (matches)", want.Fingerprint)
	} else {
		fmt.Fprintf(&b, "\n  fingerprint: record %s, rerun %s", want.Fingerprint, got.Fingerprint)
	}
	if traceOK {
		fmt.Fprintf(&b, "\n  trace: events=%d hash=%s (matches)", want.Inputs.Trace.Events, want.Inputs.Trace.Hash)
	} else {
		fmt.Fprintf(&b, "\n  trace: record events=%d hash=%s, rerun events=%d hash=%s",
			want.Inputs.Trace.Events, want.Inputs.Trace.Hash, got.Inputs.Trace.Events, got.Inputs.Trace.Hash)
		fmt.Fprintf(&b, "\n%s", firstTraceDivergence(filepath.Dir(path), filepath.Dir(gotPath), want.Inputs.Trace, got.Inputs.Trace))
	}
	return &exitErr{code: 1, err: errors.New(strings.TrimRight(b.String(), "\n"))}
}

// compareReplayInputs names every input the rerun resolved differently. An
// older rerun without inputs is already refused, so both sides are present.
func compareReplayInputs(want, got *runner.Inputs) []string {
	if want == nil || got == nil {
		return []string{"inputs: the rerun wrote no inputs block"}
	}
	var diffs []string
	add := func(name string, w, g any) {
		wb, _ := json.Marshal(w)
		gb, _ := json.Marshal(g)
		if !bytes.Equal(wb, gb) {
			diffs = append(diffs, fmt.Sprintf("%s: record %s, rerun %s", name, wb, gb))
		}
	}
	add("kind", want.Kind, got.Kind)
	add("target", want.Target, got.Target)
	add("seed", want.Seed, got.Seed)
	add("profile", want.Profile, got.Profile)
	add("arm", want.Arm, got.Arm)
	add("env", envOrEmpty(want.Env), envOrEmpty(got.Env))
	add("faults", want.Faults, got.Faults)
	add("windows", want.Windows, got.Windows)
	add("pins", want.Pins, got.Pins)
	add("sched", want.Sched, got.Sched)
	add("nodes", want.Nodes, got.Nodes)
	// These are typed launch inputs. A row written before one existed has no
	// expected value and keeps replaying; a new row compares it.
	if want.BudgetMs != 0 {
		add("budget_ms", want.BudgetMs, got.BudgetMs)
	}
	if want.TestFn != "" {
		add("test_fn", want.TestFn, got.TestFn)
	}
	if want.TestTimeout != "" {
		add("test_timeout", want.TestTimeout, got.TestTimeout)
	}
	// A record written before these fields existed has no expected launch or
	// binary. It still replays; a new record compares both.
	if want.Launch.Digest != "" {
		add("launch", want.Launch, got.Launch)
	}
	if want.Binary.SHA256 != "" {
		add("binary", want.Binary, got.Binary)
	}
	return diffs
}

// envOrEmpty makes an absent environment block compare equal to an empty one:
// a record written before the block existed states no settings, which is the
// same input as a run that declared none.
func envOrEmpty(env map[string]string) map[string]string {
	if env == nil {
		return map[string]string{}
	}
	return env
}

// traceEvent is one parsed trace.events line. Index is absolute: a trace.events
// file may hold the prefix, the rolling tail, or both.
type traceEvent struct {
	Index  uint64
	Kind   uint8
	Actor  uint64
	Goid   uint64
	Parent uint64
}

// traceCheck is one checkpoint hash line: the hash after End events.
type traceCheck struct {
	End  uint64
	Hash uint64
}

// traceFile is one trace.events file: its retained events, its checkpoint hash
// chain, and the ranges the header states.
type traceFile struct {
	events    []traceEvent
	checks    []traceCheck
	eventsN   uint64 // total events the run recorded
	prefix    uint64 // retained [0, prefix)
	tailFrom  uint64 // retained [tailFrom, eventsN)
	hasHeader bool
}

func (f traceFile) retains(i uint64) bool {
	if i < f.prefix {
		return true
	}
	return f.tailFrom < f.eventsN && i >= f.tailFrom && i < f.eventsN
}

var traceEventRE = regexp.MustCompile(`^EV (\d+) kind=(\d+) actor=(\d+) goid=(\d+) parent=(\d+)$`)
var traceCheckRE = regexp.MustCompile(`^CK (\d+) (\d+)$`)

// readTraceFile reads one trace.events file. A missing file is not an error:
// replay then reports the hash mismatch without naming an index.
func readTraceFile(path string) (traceFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return traceFile{}, err
	}
	defer f.Close()
	var out traceFile
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			parseTraceHeader(&out, strings.TrimPrefix(line, "#"))
			continue
		}
		if m := traceCheckRE.FindStringSubmatch(line); m != nil {
			end, _ := strconv.ParseUint(m[1], 10, 64)
			hash, _ := strconv.ParseUint(m[2], 10, 64)
			out.checks = append(out.checks, traceCheck{End: end, Hash: hash})
			continue
		}
		m := traceEventRE.FindStringSubmatch(line)
		if m == nil {
			return traceFile{}, fmt.Errorf("%s: malformed event %q", path, line)
		}
		var e traceEvent
		e.Index, _ = strconv.ParseUint(m[1], 10, 64)
		k, _ := strconv.ParseUint(m[2], 10, 64)
		e.Kind = uint8(k)
		e.Actor, _ = strconv.ParseUint(m[3], 10, 64)
		e.Goid, _ = strconv.ParseUint(m[4], 10, 64)
		e.Parent, _ = strconv.ParseUint(m[5], 10, 64)
		out.events = append(out.events, e)
	}
	if err := sc.Err(); err != nil {
		return traceFile{}, err
	}
	if !out.hasHeader {
		// A trace.events file from before the rolling window: the prefix is
		// everything it holds, and the trace ends there.
		out.prefix = uint64(len(out.events))
		out.tailFrom = out.prefix
		out.eventsN = out.prefix
	}
	return out, nil
}

// parseTraceHeader reads the "# key=value ..." line. Only the range fields
// matter here; the digest on the same line is the record's.
func parseTraceHeader(f *traceFile, line string) {
	f.hasHeader = true
	for _, field := range strings.Fields(line) {
		name, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			continue
		}
		switch name {
		case "events":
			f.eventsN = n
		case "prefix":
			f.prefix = n
		case "tail_from":
			f.tailFrom = n
		}
	}
}

// firstTraceDivergence names the first event the two streams disagree on. It
// compares the retained ranges by absolute index, then the checkpoint hashes
// for a divergence between the prefix and the rolling tail. A hash mismatch is
// not a location; this report is.
func firstTraceDivergence(wantDir, gotDir string, want, got runner.TraceRecord) string {
	wantFile, werr := readTraceFile(filepath.Join(wantDir, "trace.events"))
	gotFile, gerr := readTraceFile(filepath.Join(gotDir, "trace.events"))
	if werr != nil || gerr != nil {
		return "first divergent event: the event streams are unavailable (the record keeps trace.events beside record.json)"
	}

	wantBy := make(map[uint64]traceEvent, len(wantFile.events))
	for _, e := range wantFile.events {
		wantBy[e.Index] = e
	}
	gotBy := make(map[uint64]traceEvent, len(gotFile.events))
	for _, e := range gotFile.events {
		gotBy[e.Index] = e
	}
	indices := make([]uint64, 0, len(wantBy)+len(gotBy))
	seen := make(map[uint64]bool, len(wantBy)+len(gotBy))
	for i := range wantBy {
		indices = append(indices, i)
		seen[i] = true
	}
	for i := range gotBy {
		if !seen[i] {
			indices = append(indices, i)
		}
	}
	sort.Slice(indices, func(a, b int) bool { return indices[a] < indices[b] })
	for _, i := range indices {
		w, wok := wantBy[i]
		g, gok := gotBy[i]
		switch {
		case wok && gok:
			if sameTraceEvent(w, g) {
				continue
			}
			return fmt.Sprintf("first divergent event: index=%d kind=%s goroutine=%d site=%d actor=%d (record: kind=%s goroutine=%d site=%d actor=%d)",
				i, traceKindName(g.Kind), g.Goid, g.Parent, g.Actor,
				traceKindName(w.Kind), w.Goid, w.Parent, w.Actor)
		case wok && wantFile.retains(i):
			if gotFile.eventsN <= i {
				return fmt.Sprintf("first divergent event: index=%d kind=%s goroutine=%d site=%d actor=%d (the rerun has no event there)",
					i, traceKindName(w.Kind), w.Goid, w.Parent, w.Actor)
			}
			// The rerun's retained ranges do not cover this index; the
			// checkpoint comparison below bounds it.
		case gok && gotFile.retains(i):
			if wantFile.eventsN <= i {
				return fmt.Sprintf("first divergent event: index=%d kind=%s goroutine=%d site=%d actor=%d (the record has no event there)",
					i, traceKindName(g.Kind), g.Goid, g.Parent, g.Actor)
			}
		}
	}

	// The events both sides retained agree. The checkpoint chain says where a
	// divergence in the unretained middle starts.
	prev := uint64(0)
	for i := 0; i < len(wantFile.checks) && i < len(gotFile.checks); i++ {
		wc, gc := wantFile.checks[i], gotFile.checks[i]
		if wc.Hash == gc.Hash {
			prev = wc.End
			continue
		}
		return fmt.Sprintf("first divergent checkpoint: events in (%d, %d] hash differently (record %d, rerun %d); "+
			"neither side retained that range verbatim, so the exact event is not named",
			prev, wc.End, wc.Hash, gc.Hash)
	}
	if want.Hash != got.Hash || want.Events != got.Events {
		last := prev
		if n := len(wantFile.checks); n > 0 && wantFile.checks[n-1].End > last {
			last = wantFile.checks[n-1].End
		}
		return fmt.Sprintf("the retained events are identical; the trace diverges after event %d (record events=%d, rerun events=%d)",
			last, want.Events, got.Events)
	}
	return "the stored event streams are identical"
}

func sameTraceEvent(a, b traceEvent) bool {
	// Parent is a diagnostic label, not part of the trace hash: a park's
	// parent is the caller PC and a spawn's is the parent goroutine. A
	// build-layout change moves the PC without changing what ran, so it must
	// not become the first reported divergence.
	return a.Kind == b.Kind && a.Actor == b.Actor && a.Goid == b.Goid
}

func traceKindName(k uint8) string {
	switch k {
	case 1:
		return "spawn"
	case 2:
		return "ready"
	case 3:
		return "park"
	default:
		return fmt.Sprintf("kind%d", k)
	}
}
