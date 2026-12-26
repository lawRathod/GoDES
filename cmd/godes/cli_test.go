package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

func requireOverlay(t *testing.T) {
	t.Helper()
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(root + "/runtime_overlay/patch/overlay.json") {
		t.Skip("no generated overlay: run `go tool godes overlay gen` first")
	}
}

// repoPath makes a test's bench target independent of the test binary's
// working directory (cmd/godes), while still exercising the path-target form.
func repoPath(t *testing.T, rel string) string {
	t.Helper()
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	return root + "/" + rel
}

// TestBenchBuildKvstore exercises the module/arm build path on the
// smallest bench: both tags arms must vet cleanly.
func TestBenchBuildKvstore(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	if err := runBenchBuild([]string{repoPath(t, "examples/kvstore")}, &out, &out); err != nil {
		t.Fatalf("bench build: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "BENCHBUILD PASS") {
		t.Fatalf("bench build did not report PASS:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "kvstore quiet") || !strings.Contains(out.String(), "kvstore fault") {
		t.Fatalf("bench build did not build both arms:\n%s", out.String())
	}
}

// TestBenchCheckKvstore exercises the AST check, both vet arms and one real
// cell on the smallest bench.
func TestBenchCheckKvstore(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	if err := runBenchCheck([]string{repoPath(t, "examples/kvstore"), "--run"}, &out, &out); err != nil {
		t.Fatalf("bench check: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		"runner       set: Budget Build Drive",
		"vet quiet",
		"vet fault",
		"determinism  not claimed",
		"ok    run",
		"BENCHCHECK PASS",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("bench check output does not contain %q:\n%s", want, out.String())
		}
	}
}

// TestBenchDeterminismKvstore proves the positive direction: the same cell
// in two processes produces the committed canonical digests.
func TestBenchDeterminismKvstore(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	if err := runBenchDeterminism([]string{repoPath(t, "examples/kvstore"), "-n", "2", "-budget", "60s", "-record", t.TempDir()},
		&out, &out); err != nil {
		t.Fatalf("bench determinism: %v\n%s", err, out.String())
	}
	for _, want := range []string{"RECORD quiet", "EVENT", "determinism: bench=kvstore", "PASS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("determinism output does not contain %q:\n%s", want, out.String())
		}
	}

	// A fault profile reaches every process: the armed record still agrees
	// across processes, because the profile's draws are a function of the seed.
	var profOut bytes.Buffer
	if err := runBenchDeterminism([]string{repoPath(t, "examples/kvstore"), "-n", "2", "-faults", faults.ProfileExpLatency,
		"-budget", "60s", "-record", t.TempDir()}, &profOut, &profOut); err != nil {
		t.Fatalf("bench determinism under %s: %v\n%s", faults.ProfileExpLatency, err, profOut.String())
	}
	for _, want := range []string{"RECORD armed", "determinism: bench=kvstore", "PASS"} {
		if !strings.Contains(profOut.String(), want) {
			t.Errorf("determinism under %s does not contain %q:\n%s", faults.ProfileExpLatency, want, profOut.String())
		}
	}
}

// TestBenchDeterminismRejectsNondeterminism is the failing control: the cell's
// Details carry the process id, so two processes cannot agree.
func TestBenchDeterminismRejectsNondeterminism(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	err := runBenchDeterminism([]string{repoPath(t, "cmd/godes/testdata/nondetbench"), "-n", "2", "-budget", "60s", "-record", t.TempDir()},
		&out, &out)
	if err == nil {
		t.Fatalf("determinism accepted a bench whose Details carry the process id:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "records moved") {
		t.Fatalf("determinism error = %v, want a digest disagreement", err)
	}
}

// TestSweepKvstoreResumes exercises the whole sweep path: one cell, one
// record per arm, then a second invocation that must skip the completed cell.
// The records it leaves are then validated through the record command.
func TestSweepKvstoreResumes(t *testing.T) {
	requireOverlay(t)
	root := t.TempDir()
	args := []string{"-bench", repoPath(t, "examples/kvstore"), "-seeds", "1", "-profiles", "quiet",
		"-record", root, "-budget", "60s", "-cell-timeout", "2m"}

	var first bytes.Buffer
	if err := runSweep(args, &first, &first); err != nil {
		t.Fatalf("sweep: %v\n%s", err, first.String())
	}
	if !strings.Contains(first.String(), "ok=1 failed=0") {
		t.Fatalf("first sweep did not run the cell:\n%s", first.String())
	}

	var second bytes.Buffer
	if err := runSweep(args, &second, &second); err != nil {
		t.Fatalf("resumed sweep: %v\n%s", err, second.String())
	}
	if !strings.Contains(second.String(), "ok=0 failed=0 skipped=1") {
		t.Fatalf("resumed sweep did not skip the completed cell:\n%s", second.String())
	}

	var records bytes.Buffer
	if err := runRecordCheck([]string{root, "--strict"}, &records, &records); err != nil {
		t.Fatalf("record check: %v\n%s", err, records.String())
	}
	if !strings.Contains(records.String(), "fail=0") {
		t.Fatalf("record check did not accept the sweep's records:\n%s", records.String())
	}

	var spec struct {
		Cells int `json:"cells"`
	}
	b, err := os.ReadFile(root + ".descriptor.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Cells != 1 {
		t.Fatalf("descriptor cells = %d, want 1", spec.Cells)
	}
}

// TestSweepPinfileCellReplays is the launch-canonicalisation test: a cell
// whose world came from -pinfile must leave a record that `godes replay`
// reproduces. The sweep launches the child with the resolved pins, the same
// DSTPIN replay reconstructs, so the launch digest is a function of the world.
func TestSweepPinfileCellReplays(t *testing.T) {
	requireOverlay(t)
	root := t.TempDir()
	pinfile := filepath.Join(t.TempDir(), "cell.pins")
	if err := os.WriteFile(pinfile, []byte("# a pinfile-launched cell\nrate_per_sec=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-bench", repoPath(t, "examples/kvstore"), "-seeds", "1", "-profiles", "quiet",
		"-pinfile", pinfile, "-record", root, "-budget", "60s", "-cell-timeout", "2m"}
	var first bytes.Buffer
	if err := runSweep(args, &first, &first); err != nil {
		t.Fatalf("sweep: %v\n%s", err, first.String())
	}
	if !strings.Contains(first.String(), "ok=1 failed=0") {
		t.Fatalf("the pinfile cell did not run:\n%s", first.String())
	}
	var record string
	if err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == "record.json" {
			record = path
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if record == "" {
		t.Fatalf("the sweep wrote no record under %s", root)
	}
	var replay bytes.Buffer
	if err := runReplay([]string{record}, &replay, &replay); err != nil {
		t.Fatalf("replay of a pinfile-launched cell: %v\n%s", err, replay.String())
	}
	if !strings.Contains(replay.String(), "replay: PASS") {
		t.Fatalf("replay did not report PASS:\n%s", replay.String())
	}
}

// TestSweepResumeRequiresFullArmSet is the failing control for resume: a cell
// with only its control arm must not count as done. The sweep must rerun it
// and leave the full quiet + quiet-again set.
func TestSweepResumeRequiresFullArmSet(t *testing.T) {
	requireOverlay(t)
	root := t.TempDir()
	writeSweepTestRecord(t, root, "kvstore/quiet/20260101T000000Z-s1/record.json",
		`{"bench":"kvstore","seed":1,"profile":"quiet","arm":"control","outcome":"ran",`+
			`"checks":[{"name":"synthetic","state":"PASS"}],"fingerprint":"synthetic","samples":"n/a: test row"}`)

	args := []string{"-bench", repoPath(t, "examples/kvstore"), "-seeds", "1", "-profiles", "quiet",
		"-record", root, "-budget", "60s", "-cell-timeout", "2m"}
	var first bytes.Buffer
	if err := runSweep(args, &first, &first); err != nil {
		t.Fatalf("sweep: %v\n%s", err, first.String())
	}
	if !strings.Contains(first.String(), "RERUN kvstore") || !strings.Contains(first.String(), "missing or unusable arms: quiet") {
		t.Fatalf("sweep did not report the missing arms:\n%s", first.String())
	}
	if !strings.Contains(first.String(), "ok=1 failed=0 skipped=0") {
		t.Fatalf("sweep did not rerun the incomplete cell:\n%s", first.String())
	}

	rows, err := scanSweepRows(root)
	if err != nil {
		t.Fatal(err)
	}
	arms := map[string]bool{}
	for _, row := range rows {
		if row.Bench == "kvstore" && row.Seed == 1 && row.Profile == "quiet" {
			arms[row.Arm] = true
		}
	}
	for _, want := range []string{"quiet"} {
		if !arms[want] {
			t.Errorf("after the rerun the cell has no %q arm; rows=%v", want, arms)
		}
	}

	var second bytes.Buffer
	if err := runSweep(args, &second, &second); err != nil {
		t.Fatalf("resumed sweep: %v\n%s", err, second.String())
	}
	if !strings.Contains(second.String(), "skipped=1") {
		t.Fatalf("the completed cell was not skipped:\n%s", second.String())
	}
}

// TestProbeArmsKvstore pins the listing the sweep trusts: quiet declares
// the determinism pair, a faulted profile declares armed/control/control-again.
func TestProbeArmsKvstore(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	bench := repoPath(t, "examples/kvstore")
	quiet, err := probeArms(root, bench, "quiet", "^TestBench$", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(quiet, ","); got != "quiet" {
		t.Errorf("quiet arms = %s, want quiet", got)
	}
	faulted, err := probeArms(root, bench, "adversarial", "^TestBench$", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(faulted, ","); got != "armed,control" {
		t.Errorf("adversarial arms = %s, want armed,control", got)
	}
}

// TestCellCompleteRequiresUsableRecords pins the second half of the resume
// rule: an arm exists only when its row ran and passes record check.
func TestCellCompleteRequiresUsableRecords(t *testing.T) {
	root := t.TempDir()
	quiet := writeSweepTestRecord(t, root, "a/quiet/record.json",
		`{"bench":"kvstore","seed":1,"profile":"quiet","arm":"quiet","outcome":"ran",`+
			`"checks":[{"name":"x","state":"PASS"}],"fingerprint":"x","samples":"n/a: test row"}`)
	again := writeSweepTestRecord(t, root, "a/quiet-again/record.json",
		`{"bench":"kvstore","seed":1,"profile":"quiet","arm":"quiet-again","outcome":"ran"}`)
	rows := []sweepRow{
		{Path: quiet, Arm: "quiet", Outcome: "ran"},
		{Path: again, Arm: "quiet-again", Outcome: "ran"},
	}
	complete, used, missing := cellComplete(rows, []string{"quiet", "quiet-again"})
	if complete || len(used) != 1 || strings.Join(missing, ",") != "quiet-again" {
		t.Fatalf("cellComplete = (%v, %v, %v), want the unreadable quiet-again row rejected", complete, used, missing)
	}

	writeSweepTestRecord(t, root, "a/quiet-again/record.json",
		`{"bench":"kvstore","seed":1,"profile":"quiet","arm":"quiet-again","outcome":"ran",`+
			`"checks":[{"name":"x","state":"PASS"}],"fingerprint":"x","samples":"n/a: test row"}`)
	complete, used, missing = cellComplete(rows, []string{"quiet", "quiet-again"})
	if !complete || len(used) != 2 || len(missing) != 0 {
		t.Fatalf("cellComplete = (%v, %v, %v), want a complete cell", complete, used, missing)
	}

	// A run-failed row is not a completed arm even when its record is readable.
	rows[1].Outcome = "run-failed"
	if complete, _, _ := cellComplete(rows, []string{"quiet", "quiet-again"}); complete {
		t.Fatal("a run-failed row completed the cell")
	}
}

func writeSweepTestRecord(t *testing.T, root, rel, body string) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSweepDeadCellWritesADriverRow is the failing control for resumability:
// a cell that produces no record is reported, written as a driver row, and
// classified as debt by the record audit rather than hidden.
func TestSweepDeadCellWritesADriverRow(t *testing.T) {
	requireOverlay(t)
	root := t.TempDir()
	args := []string{"-bench", repoPath(t, "cmd/godes/testdata/skipbench"), "-seeds", "1", "-profiles", "quiet",
		"-record", root, "-budget", "30s", "-cell-timeout", "1m"}

	var out bytes.Buffer
	err := runSweep(args, &out, &out)
	if err == nil {
		t.Fatalf("sweep accepted a bench that produced no record:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "failed=1") {
		t.Fatalf("sweep did not count the dead cell:\n%s", out.String())
	}

	var auditOut bytes.Buffer
	if err := runRecordCheck([]string{root}, &auditOut, &auditOut); err != nil {
		t.Fatalf("record check treated a driver row as a malformed row: %v\n%s", err, auditOut.String())
	}
	if !strings.Contains(auditOut.String(), "driver_debt=1") {
		t.Fatalf("record check did not classify the driver row:\n%s", auditOut.String())
	}
	var strictOut bytes.Buffer
	if err := runRecordCheck([]string{root, "--strict"}, &strictOut, &strictOut); err == nil {
		t.Fatalf("--strict accepted driver debt:\n%s", strictOut.String())
	}
}

// TestSweepOrder pins the deterministic order: bench, pin set, profile, policy, seed.
func TestSweepOrder(t *testing.T) {
	benches := []sweepBench{{Arg: "etcd", Name: "etcd"}, {Arg: "/x/w", Name: "w"}}
	shapes := []sweepShape{{Name: "a"}, {Name: "b"}}
	profiles := []string{"quiet", "slowlink"}
	policies := []string{"fifo", "seeded"}
	seeds := []int64{1, 2}
	cells := sweepOrder(benches, shapes, profiles, policies, 0, seeds)
	var got []string
	for _, c := range cells {
		got = append(got, c.Bench.Name+"/"+shapeLabel(c)+"/"+c.Profile+"/"+c.Policy+"/"+strconv.FormatInt(c.Seed, 10))
	}
	want := []string{
		"etcd/a/quiet/fifo/1", "etcd/a/quiet/fifo/2", "etcd/a/quiet/seeded/1", "etcd/a/quiet/seeded/2",
		"etcd/a/slowlink/fifo/1", "etcd/a/slowlink/fifo/2", "etcd/a/slowlink/seeded/1", "etcd/a/slowlink/seeded/2",
		"etcd/b/quiet/fifo/1", "etcd/b/quiet/fifo/2", "etcd/b/quiet/seeded/1", "etcd/b/quiet/seeded/2",
		"etcd/b/slowlink/fifo/1", "etcd/b/slowlink/fifo/2", "etcd/b/slowlink/seeded/1", "etcd/b/slowlink/seeded/2",
		"w/a/quiet/fifo/1", "w/a/quiet/fifo/2", "w/a/quiet/seeded/1", "w/a/quiet/seeded/2",
		"w/a/slowlink/fifo/1", "w/a/slowlink/fifo/2", "w/a/slowlink/seeded/1", "w/a/slowlink/seeded/2",
		"w/b/quiet/fifo/1", "w/b/quiet/fifo/2", "w/b/quiet/seeded/1", "w/b/quiet/seeded/2",
		"w/b/slowlink/fifo/1", "w/b/slowlink/fifo/2", "w/b/slowlink/seeded/1", "w/b/slowlink/seeded/2",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// TestSweepPolicies pins the default and the refusal: no policies means fifo
// alone, so an old spec's cell set does not grow.
func TestSweepPolicies(t *testing.T) {
	got, err := sweepPolicies(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "fifo" {
		t.Fatalf("default policies = %v, want [fifo]", got)
	}
	got, err = sweepPolicies([]string{"lifo", "fifo", "lifo", "seeded"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "fifo,lifo,seeded" {
		t.Fatalf("policies = %v, want fifo first and duplicates removed", got)
	}
	if _, err := sweepPolicies([]string{"bogus"}, 0); err == nil {
		t.Fatal("sweepPolicies accepted an unknown policy")
	}
	got, err = sweepPolicies([]string{"pct:5", "priority", "pct:2", "pct:5", "randprio:3"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "pct:5,priority,pct:2,randprio:3" {
		t.Fatalf("policies = %v, want pct:5,priority,pct:2,randprio:3", got)
	}
	// A spec naming pct without a step budget is the old randprio meaning and
	// must be refused, not silently given the new one.
	if _, err := sweepPolicies([]string{"pct:5"}, 0); err == nil || !strings.Contains(err.Error(), "randprio") {
		t.Fatalf("sweepPolicies(pct:5, no steps) = %v, want a randprio migration error", err)
	}
	for _, bad := range []string{"pct", "pct:0", "pct:x", "randprio", "randprio:0"} {
		if _, err := sweepPolicies([]string{bad}, 100); err == nil {
			t.Fatalf("sweepPolicies accepted %q", bad)
		}
	}
}

// TestSweepPropertiesGroupsSeeds pins how a sweep judges SDK assertions: one
// table per bench, shape, profile, policy and arm across its seeds, a seed with
// no antithesis block still counted, and one PROPERTY line per failure.
func TestSweepPropertiesGroupsSeeds(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cell := func(profile string, seed int64) sweepCell {
		return sweepCell{Bench: sweepBench{Arg: "b", Name: "b"}, Profile: profile, Seed: seed}
	}
	rows := func(path string) []sweepRow { return []sweepRow{{Path: path, Arm: "quiet"}} }
	done := []sweepCellRows{
		{cell("quiet", 1), rows(write("q1.json", `{"arm":"quiet","antithesis":{"properties":[
			{"id":"s-once","kind":"sometimes","reached":true,"false":true,"reports":1},
			{"id":"s-never","kind":"sometimes","reached":true,"false":true,"reports":1}]}}`))},
		{cell("quiet", 2), rows(write("q2.json", `{"arm":"quiet","antithesis":{"properties":[
			{"id":"s-once","kind":"sometimes","reached":true,"true":true,"reports":1},
			{"id":"s-never","kind":"sometimes","reached":true,"false":true,"reports":1}]}}`))},
		{cell("quiet", 3), rows(write("q3.json", `{"arm":"quiet"}`))},
		{cell("degraded", 1), rows(write("d1.json", `{"arm":"quiet","antithesis":{"properties":[
			{"id":"a-deg","kind":"always","must_hit":true,"reached":true,"true":true,"reports":1}]}}`))},
		{cell("degraded", 2), rows(write("d2.json", `{"arm":"quiet","antithesis":{"properties":[
			{"id":"a-deg","kind":"always","must_hit":true,"reached":true,"true":true,"false":true,"reports":2}]}}`))},
	}
	var out bytes.Buffer
	if n := sweepProperties(&out, done); n != 2 {
		t.Fatalf("sweepProperties = %d failures, want 2\n%s", n, out.String())
	}
	got := out.String()
	const quiet = "b shape=shape-1 profile=quiet policy=fifo arm=quiet"
	const degraded = "b shape=shape-1 profile=degraded policy=fifo arm=quiet"
	qi := strings.Index(got, "PROPERTIES "+quiet+"\n")
	di := strings.Index(got, "PROPERTIES "+degraded+"\n")
	if qi < 0 || di < 0 || di < qi {
		t.Fatalf("want the quiet table then the degraded table:\n%s", got)
	}
	quietPart, degradedPart := got[qi:di], got[di:]
	for _, want := range []string{
		"(3 seeds)",
		"  sometimes                        2          1  s-once\n",
		"  sometimes                        2          0  s-never  FAIL: never true in 3 seeds (reached in 2)\n",
		`PROPERTY ` + quiet + ` sometimes "s-never": never true in 3 seeds (reached in 2)` + "\n",
	} {
		if !strings.Contains(quietPart, want) {
			t.Fatalf("quiet group lacks %q:\n%s", want, quietPart)
		}
	}
	if strings.Contains(quietPart, "a-deg") || strings.Contains(quietPart, `"s-once"`) {
		t.Fatalf("quiet group has another group's property or a passing failure line:\n%s", quietPart)
	}
	for _, want := range []string{
		"(2 seeds)",
		"  always                           2          2  a-deg  FAIL: false in 1 of 2 seeds\n",
		`PROPERTY ` + degraded + ` always "a-deg": false in 1 of 2 seeds` + "\n",
	} {
		if !strings.Contains(degradedPart, want) {
			t.Fatalf("degraded group lacks %q:\n%s", want, degradedPart)
		}
	}
	if strings.Contains(degradedPart, "s-once") || strings.Contains(degradedPart, "s-never") {
		t.Fatalf("degraded group has the quiet group's properties:\n%s", degradedPart)
	}
	if n := strings.Count(got, "PROPERTY "); n != 2 {
		t.Fatalf("%d PROPERTY lines, want 2:\n%s", n, got)
	}

	// Records without an antithesis block print nothing and fail nothing.
	out.Reset()
	bare := []sweepCellRows{
		{cell("quiet", 1), rows(write("n1.json", `{"arm":"quiet"}`))},
		{cell("quiet", 2), rows(write("n2.json", `{"arm":"quiet"}`))},
	}
	if n := sweepProperties(&out, bare); n != 0 || out.Len() != 0 {
		t.Fatalf("sweepProperties(no antithesis) = %d, output %q; want 0 and nothing", n, out.String())
	}
}

// TestSweepPolicyAxisRunsAndResumes drives one cell through the policy axis:
// the record must say lifo with one P, and the resumed sweep must treat that
// row as the completed lifo cell.
func TestSweepPolicyAxisRunsAndResumes(t *testing.T) {
	requireOverlay(t)
	root := t.TempDir()
	args := []string{"-bench", repoPath(t, "examples/kvstore"), "-seeds", "1", "-profiles", "quiet",
		"-policies", "lifo", "-record", root, "-budget", "60s", "-cell-timeout", "2m"}

	var first bytes.Buffer
	if err := runSweep(args, &first, &first); err != nil {
		t.Fatalf("sweep: %v\n%s", err, first.String())
	}
	if !strings.Contains(first.String(), "ok=1 failed=0") {
		t.Fatalf("policy sweep did not run the cell:\n%s", first.String())
	}

	paths, err := filepath.Glob(filepath.Join(root, "*", "*", "*", "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("the policy sweep left no record")
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var r runner.Record
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if r.Sched == nil {
			t.Fatalf("%s has no sched block", path)
		}
		if r.Sched.Policy != "lifo" || r.Sched.Procs != 1 || r.Sched.AsyncPreempt {
			t.Fatalf("%s sched = %+v, want lifo, procs 1, async_preempt false", path, *r.Sched)
		}
	}

	var second bytes.Buffer
	if err := runSweep(args, &second, &second); err != nil {
		t.Fatalf("resumed sweep: %v\n%s", err, second.String())
	}
	if !strings.Contains(second.String(), "ok=0 failed=0 skipped=1") {
		t.Fatalf("resumed policy sweep did not skip the completed cell:\n%s", second.String())
	}
}

// TestMatchingSweepRowsUsesPolicy pins the resume match: rows from another
// policy are not this cell's evidence, and a pre-policy row counts as fifo.
func TestMatchingSweepRowsUsesPolicy(t *testing.T) {
	cell := sweepCell{Bench: sweepBench{Name: "b"}, Seed: 1, Profile: "quiet", Policy: "seeded"}
	rows := []sweepRow{{Bench: "b", Seed: 1, Profile: "quiet", Policy: "fifo", Arm: "quiet", Outcome: "ran"}}
	if got := matchingSweepRows(rows, cell, nil); len(got) != 0 {
		t.Fatalf("a fifo row completed a seeded cell: %v", got)
	}
	rows[0].Policy = "seeded"
	if got := matchingSweepRows(rows, cell, nil); len(got) != 1 {
		t.Fatalf("the seeded row did not match its cell: %v", got)
	}
	rows[0].Policy = ""
	cell.Policy = "fifo"
	if got := matchingSweepRows(rows, cell, nil); len(got) != 1 {
		t.Fatalf("a row written before policy was recorded is not treated as fifo: %v", got)
	}
}

// TestSweepSpecsParse keeps the committed etcd experiment declarations valid
// without running their (long) cells: the benches, pin files and pin syntax
// are all resolved here.
func TestSweepSpecsParse(t *testing.T) {
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"bench/etcd/experiments/metastable/t1-2mib.json",
		"bench/etcd/experiments/metastable/t1-16mib.json",
		"bench/etcd/experiments/recovery/storm.json",
	} {
		b, err := os.ReadFile(root + "/" + rel)
		if err != nil {
			t.Fatal(err)
		}
		var spec sweepSpec
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if len(spec.Benches) == 0 || spec.Seeds == "" || spec.Record == "" {
			t.Errorf("%s: declaration is missing benches, seeds or record", rel)
		}
		if _, err := resolveSweepBenches(spec.Benches); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		if _, err := resolvePinFiles(root, spec.PinFiles); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		if _, err := sweepPolicies(spec.Policies, uint32(spec.PCTSteps)); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		shapes, err := sweepShapes(spec, nil, false)
		if err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		if len(shapes) == 0 {
			t.Errorf("%s: no shapes", rel)
		}
	}
}

// TestParseSeedSpec pins the range/list grammar and its refusals.
func TestParseSeedSpec(t *testing.T) {
	got, err := parseSeedSpec("3,1-2,2")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("parseSeedSpec = %v, want [1 2 3]", got)
	}
	for _, bad := range []string{"", "x", "2-1"} {
		if _, err := parseSeedSpec(bad); err == nil {
			t.Errorf("parseSeedSpec(%q) was accepted", bad)
		}
	}
}

// TestWorldMatchesPins pins the resume key: a pin matches the world's field,
// including snake_case names and exact JSON numbers.
func TestWorldMatchesPins(t *testing.T) {
	world := map[string]any{"QuotaBytes": json.Number("2097152"), "Arm": "sync", "QueueCap": json.Number("0")}
	for _, pins := range []map[string]string{
		{},
		{"quota_bytes": "2097152"},
		{"arm": "sync", "queue_cap": "0"},
	} {
		if !worldMatchesPins(world, pins) {
			t.Errorf("worldMatchesPins(%v) = false, want true", pins)
		}
	}
	for _, pins := range []map[string]string{
		{"quota_bytes": "1"},
		{"absent": "1"},
	} {
		if worldMatchesPins(world, pins) {
			t.Errorf("worldMatchesPins(%v) = true, want false", pins)
		}
	}
}

// TestRowMatchesCPUPins pins the resume key for the runner's own rate pins:
// a cpu.* pin is matched against the row's cpu.model, never its world, so a
// rate-pinned cell resumes and a cell at other rates does not.
func TestRowMatchesCPUPins(t *testing.T) {
	row := sweepRow{
		World:    map[string]any{"Puts": json.Number("5")},
		CPUModel: map[string]any{"dispatch_ps": json.Number("1000"), "source": "pinned"},
	}
	if !rowMatchesPins(row, map[string]string{"puts": "5", "cpu.dispatch_ps": "1000"}) {
		t.Error("a row at the pinned rate and world did not match")
	}
	if rowMatchesPins(row, map[string]string{"cpu.dispatch_ps": "2000"}) {
		t.Error("a row at another rate matched")
	}
	if rowMatchesPins(sweepRow{World: row.World}, map[string]string{"cpu.dispatch_ps": "1000"}) {
		t.Error("a row with no cpu block matched a rate pin")
	}
	// cpu.clock is matched against the row's charged_to_clock.
	if rowMatchesPins(row, map[string]string{"cpu.clock": "1"}) || !rowMatchesPins(row, map[string]string{"cpu.clock": "0"}) {
		t.Error("a ledger-only row matched cpu.clock=1 or missed cpu.clock=0")
	}
	row.CPUClock = true
	if !rowMatchesPins(row, map[string]string{"cpu.clock": "1"}) || rowMatchesPins(row, map[string]string{"cpu.clock": "0"}) {
		t.Error("a clock-mode row missed cpu.clock=1 or matched cpu.clock=0")
	}
}
