package main

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/runner"
)

// viewTemplate is the whole page: CSS, SVG renderer and player in one file,
// with no external script, font or image. The run data is substituted into the
// JSON block at the bottom.
//
//go:embed view_template.gohtml
var viewTemplate string

const viewUsage = `godes view <record.json|run dir|sweep root> [-control <record.json>] [-o out.html] [-axis NAME]

Write one self-contained HTML page for a run. The page reads record.json beside
the run and timeline.ndjson, which every run writes on the same 100ms virtual
grid: CPU busy, transport messages/bytes/drops per link, dials, resets and
fsyncs per node, plus runnable goroutines, blocked-by-wait-reason counts and
timers fired, and fault windows, crashes, restarts, pauses and phases.

  -control PATH   draw another run faintly under it (the quiet control)
  -o PATH         output file (default view.html beside the record)

The page has no network dependency. A phase portrait appears when the record
has series named "offered" and "goodput".

With a sweep root (a directory of <bench>/<exp>/<run>/record.json, or the
sweep's .descriptor.json), view writes atlas.html: a grid of one sweep axis --
a trigger size, a pin value or the fault profile -- against seed, with each
cell coloured by outcome. Each cell links to that run's own page. -axis names
the axis; otherwise the strongest varying trigger-like world key or pin is
chosen. atlas.json beside the page carries the same grid as data.
`

// viewRecord is the subset of record.json the page draws. Details, World and
// the other bench payloads stay out: a view is evidence, not a copy of the row.
type viewRecord struct {
	Bench       string               `json:"bench"`
	Seed        int64                `json:"seed"`
	Exp         string               `json:"exp,omitempty"`
	Arm         string               `json:"arm"`
	Profile     string               `json:"profile"`
	Outcome     string               `json:"outcome"`
	Failure     string               `json:"failure,omitempty"`
	Describe    string               `json:"describe,omitempty"`
	Fingerprint string               `json:"fingerprint,omitempty"`
	Envelope    string               `json:"envelope,omitempty"`
	At          string               `json:"at,omitempty"`
	HorizonMs   int64                `json:"horizon_ms,omitempty"`
	WallMs      int64                `json:"wall_ms"`
	Nodes       []runner.NodeRecord  `json:"nodes,omitempty"`
	Checks      []runner.CheckRecord `json:"checks,omitempty"`
	Series      []runner.Series      `json:"series,omitempty"`
	Phases      []runner.Phase       `json:"phases,omitempty"`
	Story       []runner.StoryLane   `json:"story,omitempty"`
	Faults      runner.Faults        `json:"faults"`
	VFS         *runner.VFSRecord    `json:"vfs,omitempty"`
	Sched       *runner.Sched        `json:"sched,omitempty"`
}

// viewSample is one timeline line for one node.
type viewSample struct {
	Type        string       `json:"type"`
	AtMs        int64        `json:"at_ms"`
	Node        string       `json:"node"`
	NodeIndex   uint32       `json:"node_index"`
	CPUBusyMs   float64      `json:"cpu_busy_ms"`
	Messages    int64        `json:"messages,omitempty"`
	Bytes       int64        `json:"bytes,omitempty"`
	Drops       int64        `json:"drops,omitempty"`
	Dials       int64        `json:"dials,omitempty"`
	Resets      int64        `json:"resets,omitempty"`
	Fsyncs      int64        `json:"fsyncs,omitempty"`
	Links       []viewLink   `json:"links,omitempty"`
	Runnable    uint32       `json:"runnable,omitempty"`
	Blocked     *viewBlocked `json:"blocked,omitempty"`
	TimersFired uint32       `json:"timers_fired,omitempty"`
}

// viewBlocked is the node's blocked goroutines by wait reason.
type viewBlocked struct {
	Chan   uint32 `json:"chan,omitempty"`
	Select uint32 `json:"select,omitempty"`
	Mutex  uint32 `json:"mutex,omitempty"`
	Net    uint32 `json:"net,omitempty"`
	Timer  uint32 `json:"timer,omitempty"`
	Other  uint32 `json:"other,omitempty"`
}

type viewLink struct {
	Link     string `json:"link"`
	Messages int64  `json:"messages,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	Drops    int64  `json:"drops,omitempty"`
	MaxQueue int64  `json:"max_queue,omitempty"`
	Resets   int64  `json:"resets,omitempty"`
}

type viewEvent struct {
	Type  string `json:"type"`
	AtMs  int64  `json:"at_ms"`
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
	Site  string `json:"site,omitempty"`
	Fault string `json:"fault,omitempty"`
	Node  string `json:"node,omitempty"`
	EndMs int64  `json:"end_ms,omitempty"`
}

type viewTimeline struct {
	Present bool         `json:"present"`
	Meta    *viewMeta    `json:"meta,omitempty"`
	Samples []viewSample `json:"samples,omitempty"`
	Events  []viewEvent  `json:"events,omitempty"`
}

type viewMeta struct {
	Schema    string `json:"schema"`
	Bench     string `json:"bench"`
	Seed      int64  `json:"seed"`
	Arm       string `json:"arm"`
	Profile   string `json:"profile"`
	GridMs    int64  `json:"grid_ms"`
	SpanMs    int64  `json:"span_ms"`
	CPUSpanMs int64  `json:"cpu_span_ms,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Nodes     []struct {
		Name  string `json:"name"`
		Index uint32 `json:"index"`
	} `json:"nodes"`
	Signals []string `json:"signals"`
}

// viewDoc is what the page's JSON block carries.
type viewDoc struct {
	Record viewRecord `json:"record"`
	// PhaseWindowMs is the averaging window for the phase portrait. It is
	// chosen here, once, so the armed and control paths always share it.
	PhaseWindowMs int64         `json:"phase_window_ms"`
	Timeline      *viewTimeline `json:"timeline"`
	Control       *viewControl  `json:"control,omitempty"`
	// RateBuckets is each series' own bucket width, read from its timestamps.
	// The story and portrait use it instead of assuming the timeline grid.
	RateBuckets map[string]int64 `json:"rate_buckets,omitempty"`
	// StoryRates is each series' story-panel points: one per five seconds, in
	// per-second units for count series.
	StoryRates map[string][]viewRatePoint `json:"story_rates,omitempty"`
	// Portrait is the phase portrait's data, if the run has offered and
	// goodput series.
	Portrait *viewPortrait `json:"portrait,omitempty"`
}

type viewControl struct {
	Record      viewRecord                 `json:"record"`
	Timeline    *viewTimeline              `json:"timeline"`
	RateBuckets map[string]int64           `json:"rate_buckets,omitempty"`
	StoryRates  map[string][]viewRatePoint `json:"story_rates,omitempty"`
}

func viewCommand(args []string) error { return runView(args, os.Stdout, os.Stderr) }

func runView(args []string, stdout, stderr io.Writer) error {
	target, args := takePositional(args)
	fs := flag.NewFlagSet("view", flag.ContinueOnError)
	fs.SetOutput(stderr)
	controlPath := fs.String("control", "", "control record.json or run directory")
	out := fs.String("o", "", "output HTML file (default view.html beside the record)")
	axis := fs.String("axis", "", "atlas only: the sweep axis to lay out (a world key, pin name, profile or faults)")
	fs.Usage = func() { fmt.Fprint(stderr, viewUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	if target == "" {
		return &exitErr{code: 2, err: errors.New("view: want <record.json|run dir>")}
	}
	if fs.NArg() > 0 {
		return &exitErr{code: 2, err: errors.New("view: want exactly one record or run directory")}
	}

	if isAtlasTarget(target) {
		if *controlPath != "" {
			return &exitErr{code: 2, err: errors.New("view: -control is for one run; a sweep atlas already contains every arm")}
		}
		return runAtlas(target, *out, *axis, stdout, stderr)
	}
	if *axis != "" {
		return &exitErr{code: 2, err: errors.New("view: -axis is for a sweep root; a single run has no sweep axis")}
	}
	rec, tl, recordPath, err := loadViewRecord(target)
	if err != nil {
		return err
	}
	doc := viewDoc{Record: rec, Timeline: tl, PhaseWindowMs: choosePhaseWindow(rec)}
	doc.RateBuckets, doc.StoryRates = viewSeriesRates(rec, tl)
	var crec *viewRecord
	if *controlPath != "" {
		c, ctl, _, err := loadViewRecord(*controlPath)
		if err != nil {
			return fmt.Errorf("view: control: %w", err)
		}
		crec = &c
		doc.Control = &viewControl{Record: c, Timeline: ctl}
		doc.Control.RateBuckets, doc.Control.StoryRates = viewSeriesRates(c, ctl)
	}
	doc.Portrait = viewPortraitFor(rec, crec, doc.PhaseWindowMs, viewPortraitEnd(rec, viewSpan(rec, tl)))
	data, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("view: encoding the run: %w", err)
	}
	if bytes.Contains(data, []byte("</script")) {
		// encoding/json escapes <, so this is a tape-and-braces check on the
		// one character that could close the block early.
		return errors.New("view: run data contains a closing script tag")
	}
	page := strings.Replace(viewTemplate, "__GODES_VIEW_DATA__", string(data), 1)

	dst := *out
	if dst == "" {
		dst = filepath.Join(filepath.Dir(recordPath), "view.html")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("view: create %s: %w", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, []byte(page), 0o644); err != nil {
		return fmt.Errorf("view: write %s: %w", dst, err)
	}
	samples, events := 0, 0
	if tl != nil {
		samples, events = len(tl.Samples), len(tl.Events)
	}
	fmt.Fprintf(stdout, "view: wrote %s (%d samples, %d events, %d series)\n", dst, samples, events, len(rec.Series))
	return nil
}

// phaseWindowLadderMs is the fixed set of averaging windows the portrait may
// use. A finer window than the data can support turns a few discrete events
// into a lattice of crossings, so the chooser takes the smallest rung whose
// pre-trigger windows hold enough offered events to mean something.
var phaseWindowLadderMs = []int64{1000, 2000, 5000, 10000, 15000, 30000}

// phaseWindowEventTarget is the pre-trigger mean offered events a window must
// hold. Below it, one workflow start or one write is a whole step of the path.
const phaseWindowEventTarget = 10

var (
	phaseNamedWindow = regexp.MustCompile(`(?i)(^|/)(burst|trigger|slowdown)(/|$)`)
	phaseSkippedName = regexp.MustCompile(`(?i)^(offering|drain|fault/)`)
)

// phaseWindowPhase is the declared trigger window, matching the page's own
// search: a phase named burst, trigger or slowdown, else the first phase that
// is not the offering, drain or fault bookkeeping.
func phaseWindowPhase(rec viewRecord) *runner.Phase {
	var fallback *runner.Phase
	for i := range rec.Phases {
		p := &rec.Phases[i]
		if p.EndMs <= p.StartMs {
			continue
		}
		if phaseNamedWindow.MatchString(p.Name) {
			return p
		}
		if fallback == nil && !phaseSkippedName.MatchString(p.Name) {
			fallback = p
		}
	}
	return fallback
}

// choosePhaseWindow picks the portrait's averaging window from the offered
// series. It uses the armed run only; the page applies the same window to the
// control so the two paths stay comparable. With no offered data, one second
// keeps the old behaviour.
func choosePhaseWindow(rec viewRecord) int64 {
	var offered *runner.Series
	for i := range rec.Series {
		if rec.Series[i].Name == "offered" {
			offered = &rec.Series[i]
			break
		}
	}
	if offered == nil || len(offered.Points) == 0 {
		return phaseWindowLadderMs[0]
	}
	preEnd := int64(math.MaxInt64)
	if p := phaseWindowPhase(rec); p != nil && p.StartMs > 0 {
		preEnd = p.StartMs
	}
	count := isCountSeries(*offered)
	bucket := seriesBucketMs(*offered)
	pts := append([]runner.Point(nil), offered.Points...)
	sort.Slice(pts, func(i, j int) bool { return pts[i].AtMs < pts[j].AtMs })
	measure := func(upto int64) (sumV, sumDt float64, n int) {
		prev := int64(-1)
		for _, p := range pts {
			if p.AtMs >= upto {
				break
			}
			dt := bucket
			if prev >= 0 {
				if d := p.AtMs - prev; d > 0 {
					dt = d
				}
			}
			prev = p.AtMs
			sumV += p.V
			sumDt += float64(dt)
			n++
		}
		return sumV, sumDt, n
	}
	sumV, sumDt, n := measure(preEnd)
	if n == 0 {
		// The trigger starts at zero, so there is no pre-trigger stretch to
		// measure. The whole run is the next best estimate.
		sumV, sumDt, n = measure(math.MaxInt64)
	}
	if n == 0 || sumV <= 0 {
		return phaseWindowLadderMs[0]
	}
	meanPerSec := 0.0
	if count {
		if sumDt <= 0 {
			return phaseWindowLadderMs[0]
		}
		meanPerSec = sumV / (sumDt / 1000)
	} else {
		meanPerSec = sumV / float64(n)
	}
	for _, win := range phaseWindowLadderMs {
		if meanPerSec*float64(win)/1000 >= phaseWindowEventTarget {
			return win
		}
	}
	return phaseWindowLadderMs[len(phaseWindowLadderMs)-1]
}

// isAtlasTarget reports a sweep root: a directory that has run records beneath
// it but no record.json of its own, or a sweep's .descriptor.json path. A run
// directory always has record.json and stays the single-run page.
func isAtlasTarget(target string) bool {
	if strings.HasSuffix(target, ".descriptor.json") {
		return true
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return false
	}
	return !fileExists(filepath.Join(target, "record.json"))
}

// loadViewRecord resolves a record or run directory and reads its timeline
// beside it. A missing timeline is not an error: a row written before the
// timeline existed still has its series and phases to draw.
func loadViewRecord(target string) (viewRecord, *viewTimeline, string, error) {
	path, err := resolveRecordPath(target)
	if err != nil {
		return viewRecord{}, nil, "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return viewRecord{}, nil, "", fmt.Errorf("view: read %s: %w", path, err)
	}
	var full runner.Record
	if err := json.Unmarshal(b, &full); err != nil {
		return viewRecord{}, nil, "", fmt.Errorf("view: %s is not a record.json: %w", path, err)
	}
	rec := viewRecord{
		Bench: full.Bench, Seed: full.Seed, Exp: full.Exp, Arm: full.Arm, Profile: full.Profile,
		Outcome: full.Outcome, Failure: full.Failure, Describe: full.Describe,
		Fingerprint: full.Fingerprint, Envelope: full.Envelope, At: full.At,
		HorizonMs: full.HorizonMs, WallMs: full.WallMs, Nodes: full.Nodes,
		Checks: full.Checks, Series: full.Series, Phases: full.Phases, Story: full.Story,
		Faults: full.Faults, VFS: full.VFS, Sched: full.Sched,
	}
	if rec.Bench == "" {
		rec.Bench = filepath.Base(filepath.Dir(path))
	}
	tl, err := loadTimeline(filepath.Join(filepath.Dir(path), runner.TimelineFileName))
	if err != nil {
		return viewRecord{}, nil, "", err
	}
	return rec, tl, path, nil
}

func resolveRecordPath(target string) (string, error) {
	st, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("view: %w", err)
	}
	if st.IsDir() {
		return filepath.Join(target, "record.json"), nil
	}
	return target, nil
}

// loadTimeline reads NDJSON. It returns a non-nil, Present=false timeline for a
// record written before the file existed, and an error for a malformed one: a
// half-read timeline must not be drawn as the whole run.
func loadTimeline(path string) (*viewTimeline, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return &viewTimeline{Present: false}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("view: read %s: %w", path, err)
	}
	defer f.Close()
	out := &viewTimeline{Present: true}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, fmt.Errorf("view: %s:%d: %w", path, line, err)
		}
		switch head.Type {
		case "meta":
			var m viewMeta
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, fmt.Errorf("view: %s:%d: meta: %w", path, line, err)
			}
			out.Meta = &m
		case "sample":
			var s viewSample
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, fmt.Errorf("view: %s:%d: sample: %w", path, line, err)
			}
			out.Samples = append(out.Samples, s)
		case "event":
			var e viewEvent
			if err := json.Unmarshal(raw, &e); err != nil {
				return nil, fmt.Errorf("view: %s:%d: event: %w", path, line, err)
			}
			out.Events = append(out.Events, e)
		default:
			return nil, fmt.Errorf("view: %s:%d: unknown timeline line type %q", path, line, head.Type)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("view: %s: %w", path, err)
	}
	if out.Meta == nil {
		return nil, fmt.Errorf("view: %s has no meta line", path)
	}
	return out, nil
}
