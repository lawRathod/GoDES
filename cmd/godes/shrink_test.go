package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// fakeShrinkEval is a pure failure model for the search itself. A candidate
// fails only when both required faults are present, each window contains the
// critical instant at 4500ms, each rate is at least 100 permille and each
// offset is at least 10ms. Noise faults never matter.
type fakeShrinkEval struct{ calls int }

func (f *fakeShrinkEval) Eval(fs []runner.FaultInput) (shrinkEvidence, error) {
	f.calls++
	needed := []string{"plant.a", "plant.b"}
	ok := 0
	for _, want := range needed {
		for _, in := range fs {
			if in.Site != want {
				continue
			}
			start, _ := time.ParseDuration(in.Start)
			end, _ := time.ParseDuration(in.End)
			off, _ := time.ParseDuration(in.Offset)
			if start <= 4500*time.Millisecond && end > 4500*time.Millisecond && in.Rate >= 100 && off >= 10*time.Millisecond {
				ok++
			}
			break
		}
	}
	state := runner.Pass
	if ok == len(needed) {
		state = runner.Fail
	}
	return shrinkEvidence{Outcome: "ran", Checks: []runner.CheckRecord{{Name: "planted", State: state.String()}}}, nil
}

func sixFaultSchedule() []runner.FaultInput {
	return []runner.FaultInput{
		{Site: "machine.write", Kind: "drop", Rate: 100, Start: "100ms", End: "9000ms"},
		{Site: "plant.a", Kind: "delay", Rate: 500, Offset: "50ms", Start: "4000ms", End: "5000ms"},
		{Site: "machine.io", Kind: "drop", Rate: 100, Start: "100ms", End: "9000ms"},
		{Site: "machine.timer", Kind: "delay", Rate: 1000, Scale: 2000, Start: "1ms", End: "8000ms"},
		{Site: "plant.b", Kind: "delay", Rate: 300, Offset: "30ms", Start: "4200ms", End: "5200ms"},
		{Site: "machine.write", Kind: "duplicate", Rate: 100, Repeat: 3, Start: "100ms", End: "9000ms"},
	}
}

// TestShrinkReachesTheTwoRequiredFaults is the algorithm's contract: ddmin
// removes the four noise faults, the rate and offset searches settle on their
// thresholds, and the window search narrows both windows onto the instant the
// failure needs. Two independent runs produce the same schedule.
func TestShrinkReachesTheTwoRequiredFaults(t *testing.T) {
	sig := failureSignature{Outcome: "ran", Checks: []string{"planted"}}
	run := func() []runner.FaultInput {
		t.Helper()
		eval := &fakeShrinkEval{}
		red := newReducer(eval, &runner.Inputs{Seed: 7, Faults: sixFaultSchedule()}, sig, 500, false, io.Discard)
		red.shrink()
		if red.budgetHit {
			t.Fatal("the search exhausted its budget on a six-fault synthetic schedule")
		}
		return red.best
	}
	first := run()
	if len(first) != 2 {
		t.Fatalf("shrunk schedule has %d faults, want 2: %+v", len(first), first)
	}
	if first[0].Site != "plant.a" || first[1].Site != "plant.b" {
		t.Fatalf("shrunk sites = %q, %q; want plant.a, plant.b", first[0].Site, first[1].Site)
	}
	for _, f := range first {
		start, _ := time.ParseDuration(f.Start)
		end, _ := time.ParseDuration(f.End)
		off, _ := time.ParseDuration(f.Offset)
		if start > 4500*time.Millisecond || end <= 4500*time.Millisecond {
			t.Errorf("%s window [%v,%v) does not contain the critical instant", f.Site, start, end)
		}
		if end-start > time.Millisecond {
			t.Errorf("%s window is %v wide, want 1ms", f.Site, end-start)
		}
		if f.Rate != 100 {
			t.Errorf("%s rate = %d, want the failure threshold 100", f.Site, f.Rate)
		}
		if off != 10*time.Millisecond {
			t.Errorf("%s offset = %v, want the failure threshold 10ms", f.Site, off)
		}
	}
	second := run()
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if !bytes.Equal(a, b) {
		t.Fatalf("two shrink runs disagree:\n%s\n%s", a, b)
	}
}

// TestShrinkBudgetKeepsTheBestFound proves the bound: with a budget too small
// to finish, the search stops and keeps a schedule that still fails.
func TestShrinkBudgetKeepsTheBestFound(t *testing.T) {
	sig := failureSignature{Outcome: "ran", Checks: []string{"planted"}}
	eval := &fakeShrinkEval{}
	red := newReducer(eval, &runner.Inputs{Seed: 7, Faults: sixFaultSchedule()}, sig, 1, false, io.Discard)
	red.shrink()
	if !red.budgetHit {
		t.Fatal("a one-run budget did not stop the search")
	}
	if red.runs != 1 {
		t.Fatalf("runs = %d, want 1", red.runs)
	}
	if len(red.best) == 0 {
		t.Fatal("the search kept an empty schedule")
	}
}

// TestCandidateTimeoutBoundsAWedge proves a wedged candidate cannot spend the
// record's whole wall budget: the bound is a few multiples of the source run,
// and never exceeds replay's budget-plus-grace rule.
func TestCandidateTimeoutBoundsAWedge(t *testing.T) {
	if got := candidateTimeout(3000, 600000); got != 2*3*time.Second+2*time.Minute {
		t.Fatalf("a 3s source got %v, want 2m6s", got)
	}
	if got := candidateTimeout(20*60*1000, 600000); got != 20*time.Minute {
		t.Fatalf("a 20m source got %v, want the 20m replay cap", got)
	}
}

// TestShrinkRefusesAPassingRecord is the front door: a row that does not fail
// has no failure signature to preserve and is not a shrink input.
func TestShrinkRefusesAPassingRecord(t *testing.T) {
	dir := t.TempDir()
	rec := shrinkRecord{
		replayRecord: replayRecord{Bench: "demo", Seed: 1, Arm: "armed", Profile: "quiet", Outcome: "ran",
			Inputs: &runner.Inputs{
				Kind: "bench", Arm: "armed", Seed: 1, Profile: "quiet", Dir: t.TempDir(),
				Faults: []runner.FaultInput{{Site: "machine.write", Kind: "drop", Rate: 100}},
				Trace:  runner.TraceRecord{Events: 1, Hash: "1"},
			}},
		Checks: []runner.CheckRecord{{Name: "alive", State: "PASS"}},
	}
	b, _ := json.Marshal(rec)
	path := filepath.Join(dir, "record.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	err := runShrink([]string{path}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "does not fail") {
		t.Fatalf("shrink of a passing row = %v, want the does-not-fail refusal", err)
	}
}

// TestShrinkPlantedBenchAndReplay is the end-to-end contract: a real bench
// with a planted failure in one of four faults shrinks to that fault, and the
// shrunk record replays when the checkout is clean enough for replay's build
// identity check.
func TestShrinkPlantedBenchAndReplay(t *testing.T) {
	if os.Getenv("GODES_SHRINK_TEST") == "" {
		t.Skip("slow end-to-end shrink test: run `make check-shrink`")
	}
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	recordRoot := t.TempDir()
	cmd := execGo(t, root, "tool", "godes", "bench", "./cmd/godes/testdata/shrinkplant",
		"-seed", "1", "-record", recordRoot)
	var benchOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &benchOut, &benchOut
	// A bench's check failure is evidence in the record, not a non-zero exit:
	// `godes bench` leaves the finding for the row. The record must exist and
	// its armed row must carry the planted failure.
	if err := cmd.Run(); err != nil {
		t.Fatalf("the planted bench did not run: %v\n%s", err, benchOut.String())
	}
	armed := findArmedRecord(t, recordRoot)
	var out, errOut bytes.Buffer
	if err := runShrink([]string{armed, "-max-runs", "16"}, &out, &errOut); err != nil {
		t.Fatalf("shrink: %v\n%s\n%s", err, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "minimal schedule (1 fault(s)") {
		t.Fatalf("shrink did not reach one fault:\n%s", out.String())
	}
	t.Logf("shrink output:\n%s", out.String())
	result := filepath.Join(filepath.Dir(armed), "shrunk", "record.json")
	rec, err := loadShrinkRecord(result)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Inputs == nil || len(rec.Inputs.Faults) != 1 {
		t.Fatalf("shrunk record faults = %+v, want one", rec.Inputs)
	}
	f := rec.Inputs.Faults[0]
	if f.Site != "plant.toxic" {
		t.Fatalf("shrunk fault site = %q, want plant.toxic", f.Site)
	}
	start, _ := time.ParseDuration(f.Start)
	end, _ := time.ParseDuration(f.End)
	if start > 150*time.Millisecond || end <= 150*time.Millisecond {
		t.Fatalf("shrunk window [%v,%v) does not contain the request at 150ms", start, end)
	}
	if end-start >= 100*time.Millisecond {
		t.Fatalf("shrunk window is %v wide; the search did not narrow it at all", end-start)
	}
	if runner.DirtyWorktree(root) {
		t.Log("the checkout has tracked modifications; replay refuses a dirty tree, so the nested replay is skipped (CI runs it on a clean checkout)")
		return
	}
	var replayOut, replayErr bytes.Buffer
	if err := runReplay([]string{result}, &replayOut, &replayErr); err != nil {
		t.Fatalf("the shrunk record did not replay: %v\n%s\n%s", err, replayOut.String(), replayErr.String())
	}
	if !strings.Contains(replayOut.String(), "replay: PASS") {
		t.Fatalf("replay did not report PASS:\n%s", replayOut.String())
	}
}

// TestMarkShrunkRecord pins the recorded fact replay uses to select its one
// schedule. Only the shrink result says so; a normal record keeps the field
// absent and runs the bench's own declaration.
func TestMarkShrunkRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record.json")
	raw := []byte(`{"bench":"x","inputs":{"arm":"armed","trace":{"events":1,"hash":"2"}},"checks":[]}` + "\n")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := markShrunkRecord(path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Bench  string `json:"bench"`
		Inputs struct {
			Arm    string `json:"arm"`
			Shrunk bool   `json:"shrunk"`
			Trace  struct {
				Events int    `json:"events"`
				Hash   string `json:"hash"`
			} `json:"trace"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Bench != "x" || doc.Inputs.Arm != "armed" || doc.Inputs.Trace.Events != 1 || doc.Inputs.Trace.Hash != "2" {
		t.Fatalf("marker changed another field: %s", b)
	}
	if !doc.Inputs.Shrunk {
		t.Fatalf("marker did not set inputs.shrunk: %s", b)
	}
}

// execGo builds a go command in root with the toolchain already on PATH.
func execGo(t *testing.T, root string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	return cmd
}

// findArmedRecord returns the armed row a bench run wrote under root.
func findArmedRecord(t *testing.T, root string) string {
	t.Helper()
	var found []string
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		rec, err := loadShrinkRecord(path)
		if err != nil {
			return err
		}
		if rec.Arm == "armed" {
			found = append(found, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 {
		t.Fatalf("found %d armed records under %s, want 1", len(found), root)
	}
	return found[0]
}

// acceptAllEval reports the target failure for every candidate, so the dose
// search walks each value down to the floor the schedule's own validation
// allows.
type acceptAllEval struct{}

func (acceptAllEval) Eval([]runner.FaultInput) (shrinkEvidence, error) {
	return shrinkEvidence{Outcome: "ran", Checks: []runner.CheckRecord{{Name: "planted", State: runner.Fail.String()}}}, nil
}

// TestShrinkLowersExpJitterWithoutChangingDist pins the interaction between the
// dose search and the draw shape: Jitter may fall, but Dist survives, and the
// floor is 1ms because an exp draw with no mean is not a schedule.
func TestShrinkLowersExpJitterWithoutChangingDist(t *testing.T) {
	in := &runner.Inputs{Seed: 7, Faults: []runner.FaultInput{{
		Site: "machine.write", Kind: "delay", Rate: 1000, Jitter: "40ms", Dist: "exp",
	}}}
	red := newReducer(acceptAllEval{}, in, failureSignature{Outcome: "ran", Checks: []string{"planted"}}, 100, false, io.Discard)
	red.shrink()
	if len(red.best) != 1 {
		t.Fatalf("shrunk schedule has %d faults, want 1: %+v", len(red.best), red.best)
	}
	f := red.best[0]
	if f.Dist != "exp" {
		t.Fatalf("shrunk dist = %q, want exp: the search changed the draw shape", f.Dist)
	}
	if f.Jitter != "1ms" {
		t.Fatalf("shrunk jitter = %q, want the 1ms floor exp needs", f.Jitter)
	}
}
