package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

func viewTestRun(t *testing.T, dir string, rec runner.Record) string {
	t.Helper()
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

const viewTestTimeline = `{"type":"meta","schema":"godes.timeline.v1","bench":"demo","seed":1,"arm":"armed","profile":"degraded","grid_ms":100,"span_ms":300,"nodes":[{"name":"m0","index":1},{"name":"m1","index":2}],"signals":["cpu_busy","messages","drops","fsync","runnable","blocked","timers"]}
{"type":"sample","at_ms":0,"node":"m0","node_index":1,"cpu_busy_ms":1.5,"messages":2,"bytes":40,"fsyncs":1,"runnable":3,"blocked":{"chan":1,"net":2}}
{"type":"sample","at_ms":0,"node":"m1","node_index":2,"cpu_busy_ms":0.5,"messages":1,"bytes":20,"runnable":1}
{"type":"sample","at_ms":100,"node":"m0","node_index":1,"cpu_busy_ms":2.5,"messages":3,"bytes":60,"drops":1,"links":[{"link":"m0 -> m1","messages":3,"bytes":60,"drops":1}],"blocked":{"select":1,"mutex":1,"net":3,"timer":1,"other":1},"timers_fired":4}
{"type":"sample","at_ms":100,"node":"m1","node_index":2,"cpu_busy_ms":0.7,"messages":2,"bytes":30,"runnable":2,"timers_fired":1}
{"type":"event","at_ms":100,"kind":"fault.begin","name":"fault/transport.write/drop","site":"transport","fault":"drop","end_ms":200}
{"type":"event","at_ms":200,"kind":"fault.end","name":"fault/transport.write/drop","site":"transport","fault":"drop"}
`

func TestViewWritesOneSelfContainedPage(t *testing.T) {
	dir := t.TempDir()
	rec := runner.Record{
		Bench: "demo", Seed: 1, Arm: "armed", Profile: "degraded", Outcome: "ran",
		Fingerprint: "abc123", HorizonMs: 300,
		Nodes:  []runner.NodeRecord{{Name: "m0", Index: 1}, {Name: "m1", Index: 2}},
		Checks: []runner.CheckRecord{{Name: "alive", State: "PASS", Detail: "both nodes answered"}},
		Series: []runner.Series{
			{Name: "offered", Unit: "req/s", Points: []runner.Point{{AtMs: 0, V: 10}, {AtMs: 100, V: 20}, {AtMs: 200, V: 20}}},
			{Name: "goodput", Unit: "req/s", Points: []runner.Point{{AtMs: 0, V: 9}, {AtMs: 100, V: 5}, {AtMs: 200, V: 4}}},
		},
		Phases: []runner.Phase{{Name: "fault/transport.write/drop", StartMs: 100, EndMs: 200}},
	}
	viewTestRun(t, dir, rec)
	if err := os.WriteFile(filepath.Join(dir, runner.TimelineFileName), []byte(viewTestTimeline), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runView([]string{dir}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "view.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(page, []byte("GoDES · run view")) || !bytes.Contains(page, []byte("Phase portrait")) {
		t.Fatal("the page is missing its heading or phase section")
	}
	for _, external := range []string{"src=\"http", "<link", "@import", "url(http"} {
		if bytes.Contains(page, []byte(external)) {
			t.Errorf("the page is not self-contained: found %q", external)
		}
	}
	data := embeddedViewData(t, page)
	if len(data.Record.Series) != 2 || data.Record.Series[0].Name != "offered" || data.Record.Series[1].Unit != "req/s" {
		t.Fatalf("embedded series = %+v, want offered and goodput with units", data.Record.Series)
	}
	if data.Timeline == nil || !data.Timeline.Present || len(data.Timeline.Samples) != 4 || len(data.Timeline.Events) != 2 {
		t.Fatalf("embedded timeline = %+v, want 4 samples and 2 events", data.Timeline)
	}
	if data.Timeline.Samples[2].Links[0].Link != "m0 -> m1" {
		t.Fatalf("sample link = %+v, want m0 -> m1", data.Timeline.Samples[2].Links)
	}
	if s := data.Timeline.Samples[2]; s.Blocked == nil || s.Blocked.Mutex != 1 || s.Blocked.Net != 3 || s.TimersFired != 4 {
		t.Fatalf("blocked sample = %+v blocked=%+v, want mutex 1, net 3, 4 timers fired", s, s.Blocked)
	}
	if data.Record.Outcome != "ran" || len(data.Record.Checks) != 1 {
		t.Fatalf("record summary = %+v", data.Record)
	}
	if !strings.Contains(out.String(), "wrote") {
		t.Fatalf("view did not report its output: %s", out.String())
	}
}

func TestViewCarriesTheBenchsStoryLanes(t *testing.T) {
	dir := t.TempDir()
	viewTestRun(t, dir, runner.Record{
		Bench: "demo", Seed: 1, Arm: "armed", Outcome: "ran",
		Story: []runner.StoryLane{{Name: "attempts", Rate: true}, {Name: "downstream_inflight"}},
	})
	out := filepath.Join(dir, "story.html")
	if err := runView([]string{dir, "-o", out}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	data := embeddedViewData(t, page)
	if len(data.Record.Story) != 2 || data.Record.Story[0].Name != "attempts" || !data.Record.Story[0].Rate || data.Record.Story[1].Rate {
		t.Fatalf("embedded story = %+v, want attempts rate and downstream_inflight gauge", data.Record.Story)
	}
}

func TestViewControlIsEmbeddedUnderTheArmedRun(t *testing.T) {
	dir := t.TempDir()
	controlDir := t.TempDir()
	viewTestRun(t, dir, runner.Record{
		Bench: "demo", Seed: 1, Arm: "armed", Outcome: "ran",
		Series: []runner.Series{
			{Name: "offered", Unit: "req/s", Points: []runner.Point{{AtMs: 0, V: 10}, {AtMs: 100, V: 20}}},
			{Name: "goodput", Unit: "req/s", Points: []runner.Point{{AtMs: 0, V: 9}, {AtMs: 100, V: 5}}},
		},
	})
	control := viewTestRun(t, controlDir, runner.Record{
		Bench: "demo", Seed: 1, Arm: "control", Outcome: "ran",
		Series: []runner.Series{{Name: "goodput", Unit: "req/s", Points: []runner.Point{{AtMs: 0, V: 9}, {AtMs: 100, V: 9}}}},
	})
	out := filepath.Join(dir, "control.html")
	if err := runView([]string{dir, "-control", control, "-o", out}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	data := embeddedViewData(t, page)
	if data.Control == nil || data.Control.Record.Arm != "control" || data.Control.Record.Series[0].Name != "goodput" {
		t.Fatalf("control = %+v, want the control arm and its goodput series", data.Control)
	}
}

// rateSeries is a count series sampled every stepMs: each point holds the
// events in its own bucket, so ratePerSec * stepMs / 1000 of them.
func rateSeries(name string, ratePerSec float64, endMs, stepMs int64) runner.Series {
	s := runner.Series{Name: name, Unit: "count"}
	for at := int64(0); at <= endMs; at += stepMs {
		s.Points = append(s.Points, runner.Point{AtMs: at, V: ratePerSec * float64(stepMs) / 1000})
	}
	return s
}

func rateAt(points []viewRatePoint, atMs int64) (float64, bool) {
	for _, p := range points {
		if p.AtMs == atMs {
			return p.V, true
		}
	}
	return 0, false
}

// The view must read each series' bucket width from its own timestamps. A 1 s
// series holding 1.5 events per point is 1.5/s; reading it as a 100 ms bucket
// would render 15/s. The 100 ms case is the same series at the grid cadence and
// must keep the value it had before the series' cadence existed.
func TestViewRatesUseTheSeriesBucket(t *testing.T) {
	const (
		span    int64 = 60000
		trigger       = int64(45000)
	)
	for _, tc := range []struct {
		name       string
		stepMs     int64
		wantBucket int64
	}{
		{name: "1 s samples", stepMs: 1000, wantBucket: 1000},
		{name: "100 ms samples unchanged", stepMs: 100, wantBucket: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			viewTestRun(t, dir, runner.Record{
				Bench: "demo", Seed: 1, Arm: "armed", Outcome: "ran", HorizonMs: span,
				Phases: []runner.Phase{
					{Name: "offering", StartMs: 0, EndMs: span},
					{Name: "slowdown", StartMs: 30000, EndMs: trigger},
				},
				Series: []runner.Series{
					rateSeries("offered", 1.5, span, tc.stepMs),
					rateSeries("goodput", 1.2, span, tc.stepMs),
				},
			})
			if err := os.WriteFile(filepath.Join(dir, runner.TimelineFileName), []byte(viewTestTimeline), 0o644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "view.html")
			if err := runView([]string{dir, "-o", out}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			page, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			data := embeddedViewData(t, page)
			if got := data.RateBuckets["offered"]; got != tc.wantBucket {
				t.Fatalf("rate bucket for offered = %d ms, want %d from its timestamps", got, tc.wantBucket)
			}
			if data.PhaseWindowMs != 10000 {
				t.Fatalf("phase_window_ms = %d, want 10000 for 1.5/s (15 events per 10 s)", data.PhaseWindowMs)
			}
			v, ok := rateAt(data.StoryRates["offered"], 0)
			if !ok {
				t.Fatalf("story rate for offered has no first-window point: %+v", data.StoryRates["offered"][:min(3, len(data.StoryRates["offered"]))])
			}
			if math.Abs(v-1.5) > 1e-6 {
				t.Fatalf("story offered rate = %v/s, want 1.5/s", v)
			}
			if data.Portrait == nil || len(data.Portrait.Armed) == 0 {
				t.Fatal("portrait has no armed points")
			}
			p := data.Portrait.Armed[0]
			if math.Abs(p.X-1.5) > 1e-6 || math.Abs(p.Y-1.2) > 1e-6 {
				t.Fatalf("portrait first point = (%.6g offered, %.6g goodput), want (1.5, 1.2)", p.X, p.Y)
			}
		})
	}
}

func TestViewPortraitCarriesTheControl(t *testing.T) {
	dir := t.TempDir()
	controlDir := t.TempDir()
	rec := func(arm string) runner.Record {
		return runner.Record{
			Bench: "demo", Seed: 1, Arm: arm, Outcome: "ran", HorizonMs: 60000,
			Phases: []runner.Phase{{Name: "offering", StartMs: 0, EndMs: 60000}, {Name: "slowdown", StartMs: 30000, EndMs: 45000}},
			Series: []runner.Series{
				rateSeries("offered", 1.5, 60000, 1000),
				rateSeries("goodput", 1.2, 60000, 1000),
			},
		}
	}
	viewTestRun(t, dir, rec("armed"))
	control := viewTestRun(t, controlDir, rec("control"))
	out := filepath.Join(dir, "view.html")
	if err := runView([]string{dir, "-control", control, "-o", out}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	data := embeddedViewData(t, page)
	if data.Portrait == nil || len(data.Portrait.Armed) == 0 || len(data.Portrait.Control) == 0 {
		t.Fatalf("portrait = %+v, want both the armed and control paths", data.Portrait)
	}
	if data.Control == nil || len(data.Control.StoryRates["offered"]) == 0 {
		t.Fatalf("control story rates = %+v, want the control's own offered rates", data.Control)
	}
}

// denseCountSeries is what a "count" series looks like on the 100 ms grid:
// each point holds the events in one bucket, so ratePerSec / 10 of them.
func denseCountSeries(ratePerSec float64, endMs, gridMs int64) runner.Series {
	s := runner.Series{Name: "offered", Unit: "count"}
	for at := int64(0); at <= endMs; at += gridMs {
		s.Points = append(s.Points, runner.Point{AtMs: at, V: ratePerSec * float64(gridMs) / 1000})
	}
	return s
}

// The portrait's window is chosen from the armed run's pre-trigger offered
// load: the smallest rung of the ladder that holds ten events. The etcd pair
// (~6/s) keeps a short window; the Temporal storm (~0.8/s) needs 15 s.
func TestViewChoosesThePhaseWindowFromOfferedLoad(t *testing.T) {
	trigger := []runner.Phase{{Name: "storm", StartMs: 30000, EndMs: 45000}}
	for _, tc := range []struct {
		name  string
		rate  float64
		phase []runner.Phase
		want  int64
	}{
		{name: "temporal storm", rate: 0.8, phase: trigger, want: 15000},
		{name: "etcd writes", rate: 6, phase: trigger, want: 2000},
		{name: "ten events exactly", rate: 1, phase: trigger, want: 10000},
		{name: "sparse load caps at 30 s", rate: 0.2, phase: trigger, want: 30000},
		{name: "no trigger uses the run", rate: 0.8, want: 15000},
		{name: "no offered series", rate: 0, want: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rec := runner.Record{Bench: "demo", Seed: 1, Arm: "armed", Outcome: "ran", HorizonMs: 195000, Phases: tc.phase}
			if tc.rate > 0 {
				rec.Series = []runner.Series{denseCountSeries(tc.rate, 195000, 100)}
			}
			viewTestRun(t, dir, rec)
			out := filepath.Join(dir, "view.html")
			if err := runView([]string{dir, "-o", out}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			page, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			data := embeddedViewData(t, page)
			if data.PhaseWindowMs != tc.want {
				t.Fatalf("phase_window_ms = %d, want %d", data.PhaseWindowMs, tc.want)
			}
		})
	}
}

func TestViewWithoutTimelineStillDrawsTheRecord(t *testing.T) {
	dir := t.TempDir()
	viewTestRun(t, dir, runner.Record{Bench: "demo", Seed: 2, Outcome: "ran", Series: []runner.Series{{Name: "q", Unit: "count"}}})
	out := filepath.Join(dir, "view.html")
	if err := runView([]string{dir, "-o", out}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	data := embeddedViewData(t, page)
	if data.Timeline == nil || data.Timeline.Present {
		t.Fatalf("timeline = %+v, want a present=false placeholder", data.Timeline)
	}
	if len(data.Record.Series) != 1 || data.Record.Series[0].Name != "q" {
		t.Fatalf("record series = %+v, want q", data.Record.Series)
	}
}

func TestViewRejectsAMalformedTimeline(t *testing.T) {
	dir := t.TempDir()
	viewTestRun(t, dir, runner.Record{Bench: "demo", Seed: 1, Outcome: "ran"})
	if err := os.WriteFile(filepath.Join(dir, runner.TimelineFileName), []byte("{\"type\":\"sample\",\"at_ms\":0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runView([]string{dir}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "1:") {
		t.Fatalf("runView error = %v, want a line-numbered timeline parse error", err)
	}
}

func TestViewRejectsANonRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "record.json")
	if err := os.WriteFile(path, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runView([]string{path}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "not a record.json") {
		t.Fatalf("runView error = %v, want a record parse error", err)
	}
}

// embeddedViewData pulls the JSON block out of the page. It asserts the same
// thing a browser does at load: the data is one JSON object, not a broken
// script block.
func embeddedViewData(t *testing.T, page []byte) viewDoc {
	t.Helper()
	const open = `<script type="application/json" id="godes-data">`
	i := bytes.Index(page, []byte(open))
	if i < 0 {
		t.Fatal("page has no data block")
	}
	start := i + len(open)
	j := bytes.Index(page[start:], []byte("</script>"))
	if j < 0 {
		t.Fatal("data block is not closed")
	}
	var doc viewDoc
	if err := json.Unmarshal(page[start:start+j], &doc); err != nil {
		t.Fatalf("data block is not JSON: %v", err)
	}
	return doc
}
