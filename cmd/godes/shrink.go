package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

const shrinkUsage = `godes shrink <record.json> [-o DIR] [-max-runs N] [-v]

Shrink a failing run's fault schedule. The record must come from a failing
armed cell: it holds the seed, the resolved schedule, the pins, the scheduler
and the environment, and godes replay can rerun it. Shrink keeps every one of
those inputs fixed and changes only the fault schedule -- drop faults, clear
targets, lower rates and magnitudes, move windows and narrow them -- accepting
a candidate only when a full rerun fails the same checks (same outcome, same
FAIL names). The workload, the seed and the schedule's fault list are never
touched in any other way.

Every candidate is a fresh process running the record's own command with
DSTFAULTS_RESOLVED set to the candidate schedule. The search order is fixed, so
two shrinks of one record produce the same schedule. -max-runs bounds the number
of candidate reruns; when it runs out the smallest schedule found so far is
kept. A schedule cannot shrink to zero faults: an empty schedule runs the
quiet arm, which is a different cell and has no record to replay.

The result is the accepted candidate's own record, copied beside a shrink.json
report, and can be rerun with:

  go tool godes replay <output>/record.json

  -o DIR         output directory (default <record dir>/shrunk)
  -max-runs N    candidate rerun budget (default 100)
  -v             report every rejected candidate, not only accepted steps
`

// failureSignature is what "the same failure" means for a shrink: the record's
// outcome and its sorted FAIL check names. A candidate with a different outcome
// or a different failing set is rejected, so the search cannot drift onto a
// different bug.
type failureSignature struct {
	Outcome string   `json:"outcome"`
	Checks  []string `json:"checks,omitempty"`
}

func (s failureSignature) String() string {
	if len(s.Checks) == 0 {
		return s.Outcome
	}
	return fmt.Sprintf("%s (checks: %s)", s.Outcome, strings.Join(s.Checks, ", "))
}

// signatureOf reads a row's failure. A row with FAIL checks is a failure of
// those checks; a row without one is a failure only if its outcome says the run
// itself failed.
func signatureOf(outcome string, checks []runner.CheckRecord, testFailed bool) (failureSignature, error) {
	var fails []string
	for _, c := range checks {
		if c.State == "FAIL" {
			fails = append(fails, c.Name)
		}
	}
	sort.Strings(fails)
	if len(fails) > 0 {
		return failureSignature{Outcome: outcome, Checks: fails}, nil
	}
	switch outcome {
	case "wedged", "budget-aborted", "test-failed", "run-failed", "setup-failed":
		return failureSignature{Outcome: outcome}, nil
	}
	if testFailed {
		return failureSignature{Outcome: "test-failed"}, nil
	}
	return failureSignature{}, fmt.Errorf("outcome=%q with no FAIL check", outcome)
}

// shrinkRecord is the part of a record the shrink reads: replay's fields plus
// the verdict the search compares.
type shrinkRecord struct {
	replayRecord
	WallMs  int64                `json:"wall_ms,omitempty"`
	Checks  []runner.CheckRecord `json:"checks,omitempty"`
	Regime  *runner.Regime       `json:"regime,omitempty"`
	Failure string               `json:"failure,omitempty"`
}

func loadShrinkRecord(path string) (shrinkRecord, error) {
	var rec shrinkRecord
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, fmt.Errorf("shrink: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&rec); err != nil {
		return rec, fmt.Errorf("shrink: %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return rec, fmt.Errorf("shrink: %s has trailing data after its record", path)
	}
	return rec, nil
}

// shrinkEvidence is one candidate's result. Err is set when the rerun produced
// no usable record; the reducer counts it as a run and rejects it, because a
// candidate that cannot be read is not evidence that the bug remains.
type shrinkEvidence struct {
	// Root is the candidate's whole temp record root; Dir is the one run
	// directory the search judged. The root is removed when the candidate is
	// rejected (or after the accepted one is copied), so a search of a hundred
	// runs cannot leave a hundred control arms in /tmp.
	Root       string
	Dir        string
	Outcome    string
	Checks     []runner.CheckRecord
	TestFailed bool
	Note       string
}

func (e shrinkEvidence) signature() (failureSignature, error) {
	return signatureOf(e.Outcome, e.Checks, e.TestFailed)
}

// shrinkEvaluator runs one candidate schedule. The process implementation
// reruns the record's command; tests can supply a pure function.
type shrinkEvaluator interface {
	Eval(fs []runner.FaultInput) (shrinkEvidence, error)
}

// shrinkReport is the machine-readable account written beside the minimal
// record, so a reader can audit the search without the transcript.
type shrinkReport struct {
	Source        string           `json:"source"`
	Result        string           `json:"result"`
	Failure       failureSignature `json:"failure"`
	Runs          int              `json:"runs"`
	MaxRuns       int              `json:"max_runs"`
	BudgetReached bool             `json:"budget_reached,omitempty"`
	FaultsBefore  []string         `json:"faults_before"`
	FaultsAfter   []string         `json:"faults_after"`
	WindowBefore  []string         `json:"windows_before,omitempty"`
	WindowAfter   []string         `json:"windows_after,omitempty"`
}

func shrinkCommand(args []string) error { return runShrink(args, os.Stdout, os.Stderr) }

func runShrink(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, shrinkUsage)
		return nil
	}
	target, rest := takePositional(args)
	fs := flag.NewFlagSet("shrink", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outDir := fs.String("o", "", "output directory (default <record dir>/shrunk)")
	maxRuns := fs.Int("max-runs", 100, "candidate rerun budget")
	verbose := fs.Bool("v", false, "report every rejected candidate")
	fs.Usage = func() { fmt.Fprint(stderr, shrinkUsage) }
	if err := fs.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	if target == "" {
		return &exitErr{code: 2, err: errors.New("shrink: want exactly one record.json")}
	}
	if fs.NArg() > 0 {
		return &exitErr{code: 2, err: errors.New("shrink: want exactly one record.json")}
	}
	if *maxRuns < 0 {
		return &exitErr{code: 2, err: errors.New("shrink: -max-runs must not be negative")}
	}
	rec, err := loadShrinkRecord(target)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	if rec.Inputs == nil {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s predates replay inputs; a record must state the seed, the resolved schedule and the command", target)}
	}
	in := rec.Inputs
	if in.Kind != "bench" && in.Kind != "test" {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s states inputs.kind=%q; want bench or test", target, in.Kind)}
	}
	if in.Arm != "armed" {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s is arm %q; only an armed cell has a fault schedule to shrink", target, in.Arm)}
	}
	if len(in.Faults) == 0 {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s arms no faults; there is no schedule to shrink", target)}
	}
	if in.Trace.Hash == "" {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s states no trace digest; a candidate's record would not be replayable", target)}
	}
	if fi, err := os.Stat(in.Dir); err != nil || !fi.IsDir() {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: the record's working directory %s does not exist", in.Dir)}
	}
	sig, err := signatureOf(rec.Outcome, rec.Checks, in.TestFailed)
	if err != nil {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s does not fail: %w", target, err)}
	}
	before, err := describeFaults(in.Faults)
	if err != nil {
		return &exitErr{code: 1, err: fmt.Errorf("shrink: %s: %w", target, err)}
	}

	eval := &processEvaluator{rec: rec, stderr: stderr, timeout: candidateTimeout(rec.WallMs, in.BudgetMs)}
	red := newReducer(eval, in, sig, *maxRuns, *verbose, stdout)
	fmt.Fprintf(stdout, "shrink: %s\n", target)
	fmt.Fprintf(stdout, "shrink: fails %s; %d fault(s); budget %d run(s)\n", sig, len(in.Faults), *maxRuns)
	red.shrink()

	best := red.best
	bestEv := red.bestEv
	if len(best) == 0 {
		// try refuses an empty schedule, so this means nothing was accepted and
		// the source record itself is the result.
		best = in.Faults
	}
	after, err := describeFaults(best)
	if err != nil {
		return &exitErr{code: 1, err: err}
	}
	out := *outDir
	if out == "" {
		out = filepath.Join(filepath.Dir(target), "shrunk")
	}
	out, err = uniqueDir(out)
	if err != nil {
		return &exitErr{code: 1, err: err}
	}
	resultDir, err := writeShrinkResult(out, target, bestEv)
	if err != nil {
		return &exitErr{code: 1, err: err}
	}
	resultRec, err := loadShrinkRecord(filepath.Join(resultDir, "record.json"))
	if err != nil {
		return &exitErr{code: 1, err: err}
	}
	if err := writeJSONFile(filepath.Join(out, "shrink.json"), shrinkReport{
		Source:        target,
		Result:        filepath.Join(resultDir, "record.json"),
		Failure:       sig,
		Runs:          red.runs,
		MaxRuns:       *maxRuns,
		BudgetReached: red.budgetHit,
		FaultsBefore:  before,
		FaultsAfter:   after,
		WindowBefore:  shrinkWindows(in),
		WindowAfter:   shrinkWindows(resultRec.Inputs),
	}); err != nil {
		return &exitErr{code: 1, err: err}
	}

	fmt.Fprintf(stdout, "shrink: minimal schedule (%d fault(s), %d run(s)):\n", len(best), red.runs)
	for _, line := range after {
		fmt.Fprintf(stdout, "shrink:   %s\n", line)
	}
	if red.budgetHit {
		fmt.Fprintf(stdout, "shrink: the %d-run budget ran out; this is the smallest schedule found, not a proven minimum\n", *maxRuns)
	}
	fmt.Fprintf(stdout, "shrink: record: %s\n", filepath.Join(resultDir, "record.json"))
	fmt.Fprintf(stdout, "shrink: report: %s\n", filepath.Join(out, "shrink.json"))
	fmt.Fprintf(stdout, "shrink: replay: go tool godes replay %s\n", filepath.Join(resultDir, "record.json"))
	return nil
}

// shrinkWindows renders a record's resolved windows for the report, so a
// reader can see where the trigger sat before and after the search.
func shrinkWindows(in *runner.Inputs) []string {
	if in == nil || len(in.Windows) == 0 {
		return nil
	}
	out := make([]string, 0, len(in.Windows))
	for _, w := range in.Windows {
		where := "whole run"
		if w.Node != "" || w.Peer != "" {
			where = "node=" + w.Node + " peer=" + w.Peer
		}
		if w.EndMs == 0 {
			out = append(out, fmt.Sprintf("%s/%s %s [%d,open)", w.Site, w.Kind, where, w.StartMs))
			continue
		}
		out = append(out, fmt.Sprintf("%s/%s %s [%d,%d)", w.Site, w.Kind, where, w.StartMs, w.EndMs))
	}
	return out
}

// candidateTimeout bounds one candidate rerun. A candidate is the same world
// with a different schedule, so a run that takes many times the source's wall
// time is not the same failure; killing it there stops a wedged candidate from
// spending the record's whole wall budget. The bound never exceeds replay's
// own rule (the record's budget plus ten minutes).
func candidateTimeout(sourceWallMs, budgetMs int64) time.Duration {
	source := time.Duration(sourceWallMs) * time.Millisecond
	if source <= 0 {
		source = 5 * time.Minute
	}
	limit := 2*source + 2*time.Minute
	if limit < 2*time.Minute {
		limit = 2 * time.Minute
	}
	if budgetMs > 0 {
		if cap := time.Duration(budgetMs)*time.Millisecond + 10*time.Minute; limit > cap {
			limit = cap
		}
	}
	return limit
}

// processEvaluator reruns one candidate in a fresh process, with the record's
// command and environment and only the resolved schedule replaced.
type processEvaluator struct {
	rec     shrinkRecord
	stderr  io.Writer
	timeout time.Duration
}

func (p *processEvaluator) Eval(fs []runner.FaultInput) (shrinkEvidence, error) {
	in := p.rec.Inputs
	dir, err := os.MkdirTemp("", "godes-shrink-candidate-")
	if err != nil {
		return shrinkEvidence{}, err
	}
	raw, err := json.Marshal(fs)
	if err != nil {
		os.RemoveAll(dir)
		return shrinkEvidence{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", rerunArgs(p.rec.replayRecord, dir)...)
	cmd.Dir = in.Dir
	cmd.Env = withEnv(shrinkEnv(p.rec.replayRecord), map[string]string{
		"DSTFAULTS_RESOLVED": string(raw),
	})
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		os.RemoveAll(dir)
		return shrinkEvidence{}, fmt.Errorf("the candidate did not finish within %s", p.timeout)
	}
	end, endPath, findErr := findRerunRecord(dir, p.rec.replayRecord)
	if findErr != nil {
		os.RemoveAll(dir)
		if runErr != nil {
			return shrinkEvidence{}, fmt.Errorf("%v (exit: %v; tail: %s)", findErr, runErr, tailLines(out.String(), 3))
		}
		return shrinkEvidence{}, findErr
	}
	sr, err := loadShrinkRecord(endPath)
	if err != nil {
		os.RemoveAll(dir)
		return shrinkEvidence{}, err
	}
	ev := shrinkEvidence{
		Root:    dir,
		Dir:     filepath.Dir(endPath),
		Outcome: end.Outcome,
		Checks:  sr.Checks,
	}
	if end.Inputs != nil {
		ev.TestFailed = end.Inputs.TestFailed
	}
	return ev, nil
}

// shrinkEnv is replay's clean environment with the recorded schedule removed,
// so the candidate's DSTFAULTS_RESOLVED is the only one. replayEnv already
// restores the record's environment exactly; withEnv replaces the one name the
// search owns.
func shrinkEnv(rec replayRecord) []string {
	env := replayEnv(rec, true)
	out := env[:0]
	for _, kv := range env {
		// A candidate deliberately changes the resolved schedule, so it cannot
		// carry the source record's launch or binary guard: that guard exists to
		// refuse a *replay* of the same world, not to pin a shrink candidate.
		if strings.HasPrefix(kv, "DSTFAULTS_RESOLVED=") ||
			strings.HasPrefix(kv, "GODES_REPLAY_BINARY=") ||
			strings.HasPrefix(kv, "GODES_REPLAY_LAUNCH=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// describeFaults renders a schedule for the report: one line per fault, in
// declaration order. The exact window is kept as the record spells it.
func describeFaults(fs []runner.FaultInput) ([]string, error) {
	out := make([]string, 0, len(fs))
	for i, in := range fs {
		f, err := in.Fault()
		if err != nil {
			return nil, fmt.Errorf("fault %d: %w", i, err)
		}
		out = append(out, faults.Describe([]faults.Fault{f})[0])
	}
	return out, nil
}

// uniqueDir returns path when it does not exist, else the first free path with
// a numeric suffix. It never removes a previous result.
func uniqueDir(path string) (string, error) {
	for n := 0; ; n++ {
		candidate := path
		if n > 0 {
			candidate = fmt.Sprintf("%s-%d", path, n)
		}
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
}

// writeShrinkResult copies the accepted candidate's record and its sibling
// evidence into out, or copies the source record when nothing was accepted.
func writeShrinkResult(out, source string, ev shrinkEvidence) (string, error) {
	srcDir := ev.Dir
	if srcDir == "" {
		srcDir = filepath.Dir(source)
	}
	if err := copyRunFiles("shrink", srcDir, out); err != nil {
		return "", err
	}
	if err := markShrunkRecord(filepath.Join(out, "record.json")); err != nil {
		return "", err
	}
	if ev.Root != "" {
		_ = os.RemoveAll(ev.Root)
	}
	return out, nil
}

// copyRunFiles copies one run's record.json and its sibling evidence from
// srcDir into out, creating out. what names the command in errors.
func copyRunFiles(what, srcDir, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fmt.Errorf("%s: create %s: %w", what, out, err)
	}
	files := []string{"record.json", "trace.events", runner.TimelineFileName}
	copied := 0
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(srcDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: read %s: %w", what, filepath.Join(srcDir, name), err)
		}
		if err := os.WriteFile(filepath.Join(out, name), b, 0o644); err != nil {
			return fmt.Errorf("%s: write %s: %w", what, filepath.Join(out, name), err)
		}
		copied++
	}
	if copied == 0 {
		return fmt.Errorf("%s: the run %s has no record.json", what, srcDir)
	}
	return nil
}

// markShrunkRecord is the recorded fact replay uses to decide whether to force
// the schedule. It touches only inputs.shrunk, so every other record field is
// copied byte-for-byte in meaning.
func markShrunkRecord(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("shrink: read %s: %w", path, err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("shrink: %s: %w", path, err)
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(doc["inputs"], &in); err != nil {
		return fmt.Errorf("shrink: %s: inputs: %w", path, err)
	}
	in["shrunk"] = json.RawMessage("true")
	doc["inputs"], err = json.Marshal(in)
	if err != nil {
		return fmt.Errorf("shrink: %s: inputs: %w", path, err)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("shrink: %s: %w", path, err)
	}
	out = append(out, '\n')
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return fmt.Errorf("shrink: write %s: %w", path, err)
	}
	return nil
}
