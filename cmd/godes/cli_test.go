package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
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

// TestBenchBuildWorkerpool exercises the module/arm build path on the
// smallest bench: both tags arms must vet cleanly.
func TestBenchBuildWorkerpool(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	if err := runBenchBuild([]string{repoPath(t, "examples/workerpool")}, &out, &out); err != nil {
		t.Fatalf("bench build: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "BENCHBUILD PASS") {
		t.Fatalf("bench build did not report PASS:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "workerpool quiet") || !strings.Contains(out.String(), "workerpool fault") {
		t.Fatalf("bench build did not build both arms:\n%s", out.String())
	}
}

// TestBenchCheckWorkerpool exercises the AST check, both vet arms and one real
// cell on the smallest bench.
func TestBenchCheckWorkerpool(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	if err := runBenchCheck([]string{repoPath(t, "examples/workerpool"), "--run"}, &out, &out); err != nil {
		t.Fatalf("bench check: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		"runner       set: Budget Build Drive",
		"vet quiet",
		"vet fault",
		"determinism  Determinism with dstseam",
		"ok    run",
		"BENCHCHECK PASS",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("bench check output does not contain %q:\n%s", want, out.String())
		}
	}
}

// TestBenchDeterminismWorkerpool proves the positive direction: the same cell
// in two processes produces the committed canonical digests.
func TestBenchDeterminismWorkerpool(t *testing.T) {
	requireOverlay(t)
	var out bytes.Buffer
	if err := runBenchDeterminism([]string{repoPath(t, "examples/workerpool"), "-n", "2", "-budget", "60s", "-record", t.TempDir()},
		&out, &out); err != nil {
		t.Fatalf("bench determinism: %v\n%s", err, out.String())
	}
	for _, want := range []string{"RECORD quiet", "RECORD quiet-again", "EVENT", "determinism: bench=workerpool", "PASS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("determinism output does not contain %q:\n%s", want, out.String())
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

// TestSweepWorkerpoolResumes exercises the whole sweep path: one cell, one
// record per arm, then a second invocation that must skip the completed cell.
// The records it leaves are then validated through the record command.
func TestSweepWorkerpoolResumes(t *testing.T) {
	requireOverlay(t)
	root := t.TempDir()
	args := []string{"-bench", repoPath(t, "examples/workerpool"), "-seeds", "1", "-profiles", "quiet",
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

// TestSweepOrder pins the deterministic order: bench, pin set, profile, seed.
func TestSweepOrder(t *testing.T) {
	benches := []sweepBench{{Arg: "etcd", Name: "etcd"}, {Arg: "/x/w", Name: "w"}}
	shapes := []sweepShape{{Name: "a"}, {Name: "b"}}
	profiles := []string{"quiet", "slowlink"}
	seeds := []int64{1, 2}
	cells := sweepOrder(benches, shapes, profiles, seeds)
	var got []string
	for _, c := range cells {
		got = append(got, c.Bench.Name+"/"+shapeLabel(c)+"/"+c.Profile+"/"+strconv.FormatInt(c.Seed, 10))
	}
	want := []string{
		"etcd/a/quiet/1", "etcd/a/quiet/2", "etcd/a/slowlink/1", "etcd/a/slowlink/2",
		"etcd/b/quiet/1", "etcd/b/quiet/2", "etcd/b/slowlink/1", "etcd/b/slowlink/2",
		"w/a/quiet/1", "w/a/quiet/2", "w/a/slowlink/1", "w/a/slowlink/2",
		"w/b/quiet/1", "w/b/quiet/2", "w/b/slowlink/1", "w/b/slowlink/2",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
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
