package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReproIndexNamesMatchThesis(t *testing.T) {
	want := []string{
		"temporal-loop", "temporal-congestion", "temporal-interventions", "temporal-worlds",
		"temporal-exponent", "temporal-validation", "temporal-arrivals", "temporal-remedies",
		"etcd-first-refusal", "etcd-latch", "etcd-queue-capacity", "etcd-cycle",
		"etcd-interventions", "etcd-replication", "etcd-cluster", "etcd-c3-cluster",
		"etcd-arrivals", "etcd-remedies", "temporal-deletion",
		"temporal-bystander", "temporal-no-trigger",
		"godes-determinism", "godes-cost",
	}
	if len(reproExperiments) != len(want) {
		t.Fatalf("index has %d experiments, appendix has %d", len(reproExperiments), len(want))
	}
	for i, name := range want {
		if reproExperiments[i].Name != name {
			t.Errorf("index[%d] = %q, want %q", i, reproExperiments[i].Name, name)
		}
	}
}

func TestReproCellsAreRunnable(t *testing.T) {
	for _, e := range reproExperiments {
		if len(e.Cells) == 0 {
			t.Errorf("%s: no cells", e.Name)
		}
		for _, c := range e.Cells {
			switch {
			case c.Skip != "":
			case c.Command != "":
			case c.Bench == "" || c.Test == "":
				t.Errorf("%s/%s: a bench cell needs bench and test", e.Name, c.Label)
			}
			if c.Record != "" && filepath.IsAbs(c.Record) {
				t.Errorf("%s/%s: record must be repo-relative", e.Name, c.Label)
			}
		}
	}
}

func TestTHESISHasEveryAnchor(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "THESIS.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, e := range reproExperiments {
		if !strings.Contains(doc, "\n### "+e.Name+"\n") {
			t.Errorf("THESIS.md has no '## %s' section", e.Name)
		}
	}
}

func TestBenchArgsCarryCell(t *testing.T) {
	c := reproCell{
		Bench: "temporal", Test: "^TestBenchBystander$", Seeds: []int{1}, Timeout: "8m",
		Env: map[string]string{"TEMPORAL_PINS": "hb_blackout_ms=0,max_runs=8"},
	}
	got := strings.Join(benchArgs(c, 3, "out/repro/x"), " ")
	for _, want := range []string{
		"tool godes bench temporal -seed 3",
		"-record out/repro/x",
		"-- -run ^TestBenchBystander$ -timeout 8m",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("benchArgs = %q, missing %q", got, want)
		}
	}
}

func TestParseSeeds(t *testing.T) {
	got, err := parseSeeds("3,1,2")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(intStrings(got), ",") != "1,2,3" {
		t.Fatalf("parseSeeds = %v", got)
	}
	if _, err := parseSeeds("0"); err == nil {
		t.Fatal("parseSeeds accepted seed 0")
	}
}

func intStrings(ns []int) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = strconv.Itoa(n)
	}
	return out
}

func TestEveryExperimentHasCells(t *testing.T) {
	for _, e := range reproExperiments {
		if len(e.Cells) == 0 {
			t.Errorf("%s: no cells in repro_cells.json", e.Name)
		}
	}
}

func TestCellLabelsUniqueAndSourced(t *testing.T) {
	for _, e := range reproExperiments {
		seen := map[string]bool{}
		for _, c := range e.Cells {
			if c.Experiment != e.Name {
				t.Errorf("%s/%s: Experiment is %q", e.Name, c.Label, c.Experiment)
			}
			if seen[c.Label] {
				t.Errorf("%s: duplicate cell %q", e.Name, c.Label)
			}
			seen[c.Label] = true
			if c.Source == "" {
				t.Errorf("%s/%s: no thesis source", e.Name, c.Label)
			}
			if len(c.Seeds) == 0 && c.Skip == "" && c.Command == "" {
				t.Errorf("%s/%s: no seeds", e.Name, c.Label)
			}
		}
	}
}

func TestThesisCellListMatchesManifest(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "THESIS.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	// THESIS.md still lists cells whose bench was removed in Phase 0A. The docs
	// agent owns that file; ignore a documented label until it is pruned there.
	docOnly := map[string]bool{"godes-determinism/raft-10": true}
	for _, e := range reproExperiments {
		line := thesisCellsLine(doc, e.Name)
		if line == "" {
			t.Errorf("%s: no **Cells.** line", e.Name)
			continue
		}
		inDoc := map[string]bool{}
		for _, l := range backticked(line) {
			inDoc[l] = true
		}
		inCells := map[string]bool{}
		for _, c := range e.Cells {
			inCells[c.Label] = true
			if !inDoc[c.Label] {
				t.Errorf("%s/%s: missing from THESIS.md Cells line", e.Name, c.Label)
			}
		}
		for l := range inDoc {
			if !inCells[l] && !docOnly[e.Name+"/"+l] {
				t.Errorf("%s/%s: in THESIS.md but not in repro_cells.json", e.Name, l)
			}
		}
	}
}

func thesisCellsLine(doc, name string) string {
	marker := "\n### " + name + "\n"
	start := strings.Index(doc, marker)
	if start < 0 {
		return ""
	}
	section := doc[start+len(marker):]
	for _, m := range []string{"\n### ", "\n## "} {
		if i := strings.Index(section, m); i >= 0 {
			section = section[:i]
		}
	}
	i := strings.Index(section, "**Cells.**")
	if i < 0 {
		return ""
	}
	line := section[i:]
	if j := strings.Index(line, "\n\n"); j >= 0 {
		line = line[:j]
	}
	return line
}

func backticked(s string) []string {
	var out []string
	for {
		i := strings.Index(s, "`")
		if i < 0 {
			return out
		}
		s = s[i+1:]
		j := strings.Index(s, "`")
		if j < 0 {
			return out
		}
		out = append(out, s[:j])
		s = s[j+1:]
	}
}

func runReproDry(t *testing.T, name string, cells []string, seeds []int) (string, error) {
	t.Helper()
	exp, ok := findRepro(name)
	if !ok {
		t.Fatalf("no experiment %q", name)
	}
	var buf bytes.Buffer
	err := runReproTo(&buf, t.TempDir(), exp, reproOptions{Cells: cells, Seeds: seeds, DryRun: true})
	return buf.String(), err
}

func TestReproCellsExactLabel(t *testing.T) {
	out, err := runReproDry(t, "etcd-remedies", []string{"drop-c1-r9"}, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"drop-c1-r9 seed 1", "1 of 10 cell(s) selected"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "drop-c1-r12") {
		t.Errorf("unselected cell ran:\n%s", out)
	}
}

func TestReproCellsGlob(t *testing.T) {
	out, err := runReproDry(t, "etcd-remedies", []string{"drop-c1-*"}, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"drop-c1-r9 seed 1", "drop-c1-r12 seed 1", "2 of 10 cell(s) selected"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "give-up-5-c1-r9") {
		t.Errorf("unselected cell ran:\n%s", out)
	}
}

func TestReproCellsUnknownLabelFails(t *testing.T) {
	out, err := runReproDry(t, "etcd-remedies", []string{"nope"}, nil)
	if err == nil {
		t.Fatal("unknown -cells label did not fail")
	}
	for _, want := range []string{"nope", "bounded-queue-100", "drop-c1-r9"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if out != "" {
		t.Errorf("unknown label printed or ran before failing:\n%s", out)
	}
}

func TestReproBenchLogsToRecordDir(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	script := "#!/bin/sh\necho STDOUT-LINE\necho STDERR-LINE >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	cell := reproCell{Bench: "etcd", Test: "^TestMetastable$"}
	logPath, err := runReproBenchLogged(root, cell, []string{"tool", "godes", "bench", "etcd"},
		"out/repro/x/cell", 1, time.Now(), false)
	if err == nil {
		t.Fatal("runReproBenchLogged returned nil for a failing command")
	}
	if logPath == "" {
		t.Fatal("no log path returned")
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"STDOUT-LINE", "STDERR-LINE"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("run.log missing %q:\n%s", want, b)
		}
	}
	if !strings.Contains(logPath, filepath.Join("out", "repro", "x", "cell")) {
		t.Errorf("log path %q is not under the cell record root", logPath)
	}
}

func TestClusterStepLogsToRunLog(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := runClusterStep(&buf, dir, dir, 1, "echo OUT; echo ERR >&2", "run.log", nil, 5*time.Second, false); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("non-verbose cluster run streamed to terminal:\n%s", buf.String())
	}
	b, err := os.ReadFile(filepath.Join(dir, "run.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OUT", "ERR"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("run.log missing %q:\n%s", want, b)
		}
	}

	buf.Reset()
	if err := runClusterStep(&buf, dir, dir, 2, "echo STREAM", "run2.log", nil, 5*time.Second, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "STREAM") {
		t.Errorf("verbose cluster run did not stream:\n%s", buf.String())
	}
}

func TestReproDryRunPrintsCellEnv(t *testing.T) {
	out, err := runReproDry(t, "etcd-remedies", []string{"drop-c1-r9"}, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	want := "DST_AUTOCOMPACT=1s DST_QUEUE_CAP=0 DST_RETRY=drop GODES_EXPERIMENT=metastable-bench go tool godes bench etcd"
	if !strings.Contains(out, want) {
		t.Errorf("dry-run output missing sorted env prefix %q:\n%s", want, out)
	}
}

func TestReproCellsWithSeeds(t *testing.T) {
	out, err := runReproDry(t, "etcd-remedies", []string{"drop-c1-*", "give-up-5-c1-*"}, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"drop-c1-r9", "drop-c1-r12", "give-up-5-c1-r9", "give-up-5-c1-r12"} {
		if !strings.Contains(out, label+" seed 1") {
			t.Errorf("output missing %s seed 1:\n%s", label, out)
		}
	}
	if strings.Contains(out, "seed 2") {
		t.Errorf("-seeds 1 was not honoured:\n%s", out)
	}
	if !strings.Contains(out, "4 of 10 cell(s) selected") {
		t.Errorf("output missing selected count:\n%s", out)
	}
}

func TestClusterGate(t *testing.T) {
	tests := []struct {
		name    string
		script  string // empty means kubectl is not on PATH
		wantCtx string
		wantErr string
	}{
		{
			name:    "no kubectl",
			wantErr: "kubectl is not on PATH",
		},
		{
			name: "no marker",
			script: "#!/bin/sh\ncase \"$*\" in\n" +
				"  *current-context*) echo fake-context ;;\n" +
				"  *cluster-info*) exit 0 ;;\n" +
				"  *get*configmap*godes-setup*) exit 1 ;;\n" +
				"  *) exit 1 ;;\n" +
				"esac\n",
			wantErr: "godes-setup ConfigMap not found",
		},
		{
			name: "ready",
			script: "#!/bin/sh\ncase \"$*\" in\n" +
				"  *current-context*) echo fake-context ;;\n" +
				"  *cluster-info*) exit 0 ;;\n" +
				"  *get*configmap*godes-setup*) exit 0 ;;\n" +
				"  *) exit 1 ;;\n" +
				"esac\n",
			wantCtx: "fake-context",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.script != "" {
				if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(tt.script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir)
			ctx, err := checkCluster()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("checkCluster() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("checkCluster() error = %v", err)
			}
			if ctx != tt.wantCtx {
				t.Fatalf("checkCluster() context = %q, want %q", ctx, tt.wantCtx)
			}
		})
	}
}

func clusterTestExperiment(command string) reproExperiment {
	return reproExperiment{
		Name: "x", Claim: "claim", Thesis: "thesis",
		Cells: []reproCell{{
			Experiment: "x", Label: "cell", Cluster: true, Source: "source",
			Seeds: []int{1, 2}, Timeout: "1m",
			Setup: "echo setup", Command: command, Cleanup: "echo cleanup",
		}},
	}
}

func TestReproDryRunPrintsClusterCommands(t *testing.T) {
	var buf bytes.Buffer
	if err := runReproTo(&buf, t.TempDir(), clusterTestExperiment("echo run $REP"), reproOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"cluster: (dry run; gate not checked)",
		"echo setup", "echo run $REP", "echo cleanup",
		"OUT=", "REP=1", "REP=2", "-r1", "-r2", "thesis: thesis",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}
}

func TestReproClusterSkipsWithoutMarker(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"  *current-context*) echo fake-context ;;\n" +
		"  *cluster-info*) exit 0 ;;\n" +
		"  *get*configmap*godes-setup*) exit 1 ;;\n" +
		"  *) exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	var buf bytes.Buffer
	if err := runReproTo(&buf, t.TempDir(), clusterTestExperiment("echo SHOULD-NOT-RUN"), reproOptions{}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "SKIP") || !strings.Contains(out, "make setup-cluster") {
		t.Errorf("unprepared cluster did not skip with a hint:\n%s", out)
	}
	if strings.Contains(out, "SHOULD-NOT-RUN") {
		t.Errorf("cluster command ran without the marker:\n%s", out)
	}
}

func TestLatestRecordRejectsCompanionOnly(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "out", "x", "etcd-cluster", "c1", "20261202T174733Z-s42-2", "record.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := latestRecord(root, "out/x", 42, time.Time{}); err == nil || !strings.Contains(err.Error(), "no primary record") {
		t.Fatalf("want no-primary error, got %v", err)
	}
}

func TestPrintRecordSummaryExpect(t *testing.T) {
	write := func(t *testing.T, checks string) (string, time.Time) {
		t.Helper()
		base := t.TempDir()
		dir := filepath.Join(base, "rec", "a", "b", "run-s1")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"outcome":"ran","wall_ms":1,"checks":[` + checks + `]}`
		if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return base, time.Now().Add(-time.Minute)
	}
	cases := []struct {
		name   string
		checks string
		expect map[string]string
		want   string
	}{
		{"expected fail", `{"name":"x","state":"FAIL"},{"name":"y","state":"PASS"}`, map[string]string{"x": "FAIL"}, ""},
		{"wrong state", `{"name":"x","state":"PASS"}`, map[string]string{"x": "FAIL"}, "x: expected FAIL, got PASS"},
		{"unnamed fail", `{"name":"x","state":"FAIL"},{"name":"y","state":"FAIL"}`, map[string]string{"x": "FAIL"}, "y: unexpected FAIL"},
		{"any ignores", `{"name":"x","state":"FAIL"}`, map[string]string{"x": "ANY"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, since := write(t, tc.checks)
			err := printRecordSummary(io.Discard, base, "rec", 1, since, tc.expect, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("want reproduced, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestExpectCountCellVerdict(t *testing.T) {
	exp := map[string]string{"system_drained": "FAIL 1/2"}
	cases := []struct {
		states []string
		want   string
	}{
		{[]string{"FAIL"}, "partial"},
		{[]string{"FAIL", "PASS"}, "reproduced"},
		{[]string{"FAIL", "FAIL"}, "not reproduced"},
	}
	for _, tc := range cases {
		var b bytes.Buffer
		counts := map[string][]string{"system_drained": tc.states}
		err := printCellCounts(&b, exp, counts)
		if tc.want == "not reproduced" {
			if err == nil || !strings.Contains(b.String(), tc.want) {
				t.Fatalf("%v: want not reproduced, got %q %v", tc.states, b.String(), err)
			}
			continue
		}
		if err != nil || !strings.Contains(b.String(), tc.want) {
			t.Fatalf("%v: want %q, got %q %v", tc.states, tc.want, b.String(), err)
		}
	}
}

func TestReplayOutRepro(t *testing.T) {
	type rec struct {
		Seed   int    `json:"seed"`
		Arm    string `json:"arm"`
		Checks []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"checks"`
	}
	latest := map[string]map[string]string{}
	counted := 0
	base := filepath.Join("..", "..", "out", "repro")
	if _, err := os.Stat(base); err != nil {
		t.Skip("out/repro is not present")
	}
	err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(path) != "record.json" {
			return err
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		parts := strings.Split(rel, string(os.PathSeparator))
		if len(parts) < 3 {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var r rec
		if json.Unmarshal(b, &r) != nil || len(r.Checks) == 0 || r.Seed == 0 {
			return nil
		}
		key := parts[0] + "/" + parts[1]
		if latest[key] == nil {
			latest[key] = map[string]string{}
		}
		arm := r.Arm
		if arm == "" {
			arm = "run"
		}
		ok := fmt.Sprintf("%d/%s", r.Seed, arm)
		if old, exists := latest[key][ok]; !exists || fileOlder(old, path) {
			latest[key][ok] = path
		}
		counted++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The summary must never judge the -N companion record.
	companions, _ := filepath.Glob(filepath.Join(base, "etcd-cluster", "*", "*", "*", "*-s*-2", "record.json"))
	for _, p := range companions {
		dir := filepath.Base(filepath.Dir(p))
		mm := regexp.MustCompile(`-s(\d+)(?:-\d+)?$`).FindStringSubmatch(dir)
		if mm == nil {
			continue
		}
		seed, _ := strconv.Atoi(mm[1])
		cellDir := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(p))))
		got, err := latestRecord("", cellDir, seed, time.Time{})
		if err != nil || strings.Contains(filepath.Base(filepath.Dir(got)), fmt.Sprintf("-s%d-", seed)) {
			t.Errorf("companion selected for %s: %v %v", cellDir, got, err)
		}
	}

	var reproduced, partial, failed []string
	for key, seeds := range latest {
		parts := strings.Split(key, "/")
		expName, cellSlug := parts[0], parts[1]
		var cell reproCell
		found := false
		for _, e := range reproExperiments {
			if e.Name != expName {
				continue
			}
			for _, c := range e.Cells {
				if slug(c.Label) == cellSlug {
					cell = c
					found = true
				}
			}
		}
		if !found {
			continue
		}
		counts := map[string][]string{}
		var problems []string
		for _, path := range seeds {
			b, _ := os.ReadFile(path)
			var r rec
			if json.Unmarshal(b, &r) != nil || len(r.Checks) == 0 {
				continue
			}
			states := map[string]string{}
			for _, c := range r.Checks {
				states[c.Name] = c.State
			}
			ps, got := evaluateStates(states, expectationsForArm(cell.Expect, r.Arm))
			for name, st := range got {
				counts[name] = append(counts[name], st)
			}
			for _, p := range ps {
				problems = append(problems, fmt.Sprintf("%s seed %d: %s", cell.Label, r.Seed, p))
			}
		}
		if len(problems) > 0 {
			failed = append(failed, problems...)
			continue
		}
		cellOK := true
		cellPartial := false
		for name, states := range counts {
			sp := parseExpect(cell.Expect[name])
			fails := 0
			for _, st := range states {
				if st == "FAIL" {
					fails++
				}
			}
			if len(states) < sp.total {
				cellPartial = true
			} else if fails != sp.want {
				failed = append(failed, fmt.Sprintf("%s: %s %d/%d, thesis %d/%d", cell.Label, name, fails, sp.total, sp.want, sp.total))
				cellOK = false
			}
		}
		if cellOK {
			if cellPartial {
				partial = append(partial, fmt.Sprintf("%s (%d seeds)", cell.Label, len(seeds)))
			} else {
				reproduced = append(reproduced, cell.Label)
			}
		}
	}
	t.Logf("records=%d cells: reproduced=%d partial=%d failed=%d", counted, len(reproduced), len(partial), len(failed))
	for _, p := range partial {
		t.Logf("partial: %s", p)
	}
	if len(failed) > 0 {
		for _, f := range failed {
			t.Errorf("not reproduced: %s", f)
		}
	}
}

func fileOlder(a, b string) bool {
	ia, err1 := os.Stat(a)
	ib, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && ia.ModTime().Before(ib.ModTime())
}

func TestLatestRecordPrefersPrimary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "rec", "a", "b")
	primary := filepath.Join(root, "run-s1")
	companion := filepath.Join(root, "run-s1-2")
	for _, d := range []string{primary, companion} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "record.json"), []byte(`{"outcome":"ran"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(companion, "record.json"), now, now); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(primary, "record.json"), now.Add(-time.Minute), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := latestRecord(base, "rec", 1, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(primary, "record.json") {
		t.Fatalf("got %s, want primary %s", got, filepath.Join(primary, "record.json"))
	}
}
