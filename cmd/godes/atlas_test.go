package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

// atlasTestRecord writes one synthetic sweep record under root. The grid test
// covers the four outcomes the atlas colours, plus a missing cell.
func atlasTestRecord(t *testing.T, root, bench string, seed int64, burst int, checks []runner.CheckRecord, regime *runner.Regime) string {
	t.Helper()
	dir := filepath.Join(root, bench, "quiet", "run-s"+itoa(seed)+"-b"+itoa64(int64(burst)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := runner.Record{
		Bench: bench, Seed: seed, Arm: "armed", Profile: "quiet", Outcome: "ran",
		Fingerprint: "abc", World: map[string]any{"burst_writes": burst, "rate": 6},
		Checks: checks,
		Regime: regime,
		Inputs: &runner.Inputs{
			Kind: "bench", Arm: "armed", Seed: seed, Profile: "quiet", Dir: root,
			Pins: []string{"burst_writes=" + itoa64(int64(burst)), "rate=6"},
		},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "record.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func itoa(n int64) string { return itoa64(int64(n)) }

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func TestViewSweepRootRendersAtlas(t *testing.T) {
	root := t.TempDir()
	pass := []runner.CheckRecord{{Name: "state_outlasts_the_trigger", State: "PASS", Detail: "recovered"}}
	late := []runner.CheckRecord{{Name: "state_outlasts_the_trigger", State: "PASS", Detail: "recovered late"}}
	stuck := []runner.CheckRecord{{Name: "state_outlasts_the_trigger", State: "FAIL", Detail: "not recovered at the horizon: backlog 900"}}
	failed := []runner.CheckRecord{
		{Name: "state_outlasts_the_trigger", State: "PASS", Detail: "recovered"},
		{Name: "all_acked_keys_survived", State: "FAIL", Detail: "lost 2 acknowledged keys"},
	}
	// The threshold: 0 and 250 recover, 500 returns late, 1000 is stuck, 1500
	// fails a durability check. Seed 2 has no 1500 run, so that cell is empty.
	atlasTestRecord(t, root, "etcd", 1, 0, pass, nil)
	atlasTestRecord(t, root, "etcd", 1, 250, pass, nil)
	atlasTestRecord(t, root, "etcd", 1, 500, late, &runner.Regime{Late: []string{"backlog"}, HasRecoveryMs: true, RecoveryMs: 42000})
	atlasTestRecord(t, root, "etcd", 1, 1000, stuck, &runner.Regime{NotReturned: []string{"backlog"}})
	atlasTestRecord(t, root, "etcd", 1, 1500, failed, nil)
	atlasTestRecord(t, root, "etcd", 2, 0, pass, nil)
	atlasTestRecord(t, root, "etcd", 2, 250, pass, nil)
	atlasTestRecord(t, root, "etcd", 2, 500, pass, nil)
	atlasTestRecord(t, root, "etcd", 2, 1000, stuck, &runner.Regime{NotReturned: []string{"backlog"}})

	var out, errOut bytes.Buffer
	if err := runView([]string{root}, &out, &errOut); err != nil {
		t.Fatalf("atlas: %v\n%s", err, errOut.String())
	}
	page, err := os.ReadFile(filepath.Join(root, "atlas.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"GoDES · sweep atlas", "<strong>burst_writes</strong>",
		"out-recovered", "out-late", "out-stuck", "out-check", "out-none",
		"state outlasted the trigger", "all_acked_keys_survived", "returned late",
		`href="etcd/quiet/`,
	} {
		if !bytes.Contains(page, []byte(want)) {
			t.Errorf("atlas page does not contain %q", want)
		}
	}
	// The numeric axis order is 0, 250, 500, 1000, 1500, not lexicographic.
	for _, pair := range [][2]string{{">0<", ">250<"}, {">250<", ">500<"}, {">500<", ">1000<"}, {">1000<", ">1500<"}} {
		if i, j := bytes.Index(page, []byte(pair[0])), bytes.Index(page, []byte(pair[1])); i < 0 || j < 0 || i > j {
			t.Errorf("axis values are not ordered %s before %s", pair[0], pair[1])
		}
	}
	var doc atlasJSON
	b, err := os.ReadFile(filepath.Join(root, "atlas.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Benches) != 1 || doc.Benches[0].Axis != "burst_writes" || len(doc.Benches[0].Values) != 5 || len(doc.Benches[0].Rows) != 2 {
		t.Fatalf("atlas.json grid = %+v, want one bench, burst_writes, 5 values x 2 seeds", doc)
	}
	if got := doc.Benches[0].Rows[0].Cells[4].Outcome; got != "failed check" {
		t.Errorf("seed 1 burst 0 cell outcome = %q, want failed check", got)
	}
	if got := doc.Benches[0].Rows[1].Cells[4].Outcome; got != "no record" {
		t.Errorf("the missing cell outcome = %q, want no record", got)
	}
	// Every named record has its own page beside it, and the cell links there.
	for _, row := range doc.Benches[0].Rows {
		for _, cell := range row.Cells {
			if cell.Record == "" {
				continue
			}
			view := filepath.Join(filepath.Dir(cell.Record), "view.html")
			if _, err := os.Stat(view); err != nil {
				t.Errorf("cell record %s has no page: %v", cell.Record, err)
			}
			if cell.Href == "" || !strings.HasSuffix(cell.Href, "view.html") {
				t.Errorf("cell for %s has href %q, want a relative view.html", cell.Record, cell.Href)
			}
		}
	}
	// The page carries no external dependency, like the single-run page.
	for _, external := range []string{"src=\"http", "<link", "@import", "url(http"} {
		if bytes.Contains(page, []byte(external)) {
			t.Errorf("the atlas is not self-contained: found %q", external)
		}
	}
	if !strings.Contains(out.String(), "view: wrote") || !strings.Contains(out.String(), "axis burst_writes") {
		t.Fatalf("atlas did not report its grid: %s", out.String())
	}
}

// TestViewSweepRootHonoursExplicitAxis proves -axis can name a pin or the
// profile even when the heuristic would pick a more trigger-like world key.
func TestViewSweepRootHonoursExplicitAxis(t *testing.T) {
	root := t.TempDir()
	for i, profile := range []string{"slowdisk", "stalleddisk"} {
		atlasTestRecord(t, root, "etcd", 1, i*100, []runner.CheckRecord{{Name: "alive", State: "PASS"}}, nil)
		// Rewrite the profile the axis will read.
		path := filepath.Join(root, "etcd", "quiet", "run-s1-b"+itoa64(int64(i*100)), "record.json")
		b, _ := os.ReadFile(path)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		m["profile"] = profile
		nb, _ := json.Marshal(m)
		if err := os.WriteFile(path, nb, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	if err := runView([]string{root, "-axis", "profile"}, &out, &errOut); err != nil {
		t.Fatalf("atlas -axis profile: %v\n%s", err, errOut.String())
	}
	b, err := os.ReadFile(filepath.Join(root, "atlas.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc atlasJSON
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Benches) != 1 || doc.Benches[0].Axis != "profile" || len(doc.Benches[0].Values) != 2 {
		t.Fatalf("explicit axis = %+v, want profile with two values", doc.Benches)
	}
}

// TestAtlasClassifiesGoodputRecovery pins the tutorial's recovery rule: a
// failed goodput check with an empty queue at the horizon is late, while a
// queue still full at the horizon is stuck.
func TestAtlasClassifiesGoodputRecovery(t *testing.T) {
	fail := []runner.CheckRecord{{Name: "goodput_recovers", State: "FAIL", Detail: "goodput did not recover"}}
	late := atlasRecord{
		Checks: fail,
		Regime: &runner.Regime{Metrics: []runner.RegimeMetric{{Name: "queue_depth", Baseline: 0, End: 0}}},
	}
	if got, _, check := classifyAtlasOutcome(late); got != "late" || check != "goodput_recovers" {
		t.Fatalf("empty-queue recovery = (%q, %q), want late", got, check)
	}
	stuck := atlasRecord{
		Checks: fail,
		Regime: &runner.Regime{Metrics: []runner.RegimeMetric{{Name: "queue_depth", Baseline: 0, End: 16}}},
	}
	if got, _, check := classifyAtlasOutcome(stuck); got != "stuck" || check != "goodput_recovers" {
		t.Fatalf("full-queue recovery = (%q, %q), want stuck", got, check)
	}
}
