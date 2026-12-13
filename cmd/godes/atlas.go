package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/lawRathod/GoDES/runner"
)

// atlasTemplate is the whole page: inline CSS, no script, no external asset.
// A cell is an anchor to the run's own view.html, so clicking a cell opens the
// run the cell summarises.
//
//go:embed atlas_template.gohtml
var atlasTemplate string

var atlasTmpl = template.Must(template.New("atlas").Parse(atlasTemplate))

// atlasRecord is the part of a run record an atlas reads. World and Pins are
// the two places a sweep axis can live: a bench's declared world, and the
// resolved pin values replay carries.
type atlasRecord struct {
	Path    string
	Bench   string
	Seed    int64
	Exp     string
	Arm     string
	Profile string
	Outcome string
	Failure string
	Checks  []runner.CheckRecord
	Regime  *runner.Regime
	World   map[string]any
	Pins    map[string]string
	Inputs  *runner.Inputs
}

type atlasCell struct {
	Value   string `json:"value"`
	Seed    int64  `json:"seed"`
	Outcome string `json:"outcome"`
	Label   string `json:"label"`
	Detail  string `json:"detail,omitempty"`
	Check   string `json:"check,omitempty"`
	Arm     string `json:"arm,omitempty"`
	Profile string `json:"profile,omitempty"`
	Record  string `json:"record,omitempty"`
	Href    string `json:"view,omitempty"`
	// Class is the CSS class the page colours the cell with.
	Class string `json:"class"`
	// Title is the hover text: the record path and every failing check.
	Title string `json:"-"`
}

type atlasRow struct {
	Seed  int64       `json:"seed"`
	Cells []atlasCell `json:"cells"`
}

type atlasBench struct {
	Bench  string     `json:"bench"`
	Axis   string     `json:"axis"`
	Values []string   `json:"values"`
	Rows   []atlasRow `json:"rows"`
	Runs   int        `json:"runs"`
	Note   string     `json:"note,omitempty"`
	Table  string     `json:"-"`
}

type atlasLegend struct {
	Outcome string
	Class   string
	Meaning string
}

type atlasPage struct {
	Title   string
	Summary string
	Root    string
	Benches []atlasBench
	Legend  []atlasLegend
	Runs    int
}

type atlasJSON struct {
	Root    string       `json:"root"`
	Benches []atlasBench `json:"benches"`
	Runs    int          `json:"runs"`
}

var atlasOutcomes = []atlasLegend{
	{Outcome: "recovered", Class: "out-recovered", Meaning: "no failing check and the state returned"},
	{Outcome: "late", Class: "out-late", Meaning: "the state returned, but the recovery rule still failed"},
	{Outcome: "stuck", Class: "out-stuck", Meaning: "the state never returned, or the run wedged"},
	{Outcome: "failed check", Class: "out-check", Meaning: "a check other than the recovery verdict failed"},
	{Outcome: "no record", Class: "out-none", Meaning: "the sweep has no run for this cell"},
}

// runAtlas renders one sweep root: the outcome grid, one page per run it names,
// and a machine-readable atlas.json beside the page.
func runAtlas(target, out, axis string, stdout, stderr io.Writer) error {
	root := target
	if strings.HasSuffix(root, ".descriptor.json") {
		root = strings.TrimSuffix(root, ".descriptor.json")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("view: %s is not a sweep root directory", target)
	}
	records, err := loadAtlasRecords(root)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("view: no run records under %s (a sweep root holds <bench>/<exp>/<run>/record.json)", root)
	}
	byBench := map[string][]atlasRecord{}
	var benchNames []string
	for _, rec := range records {
		if _, ok := byBench[rec.Bench]; !ok {
			benchNames = append(benchNames, rec.Bench)
		}
		byBench[rec.Bench] = append(byBench[rec.Bench], rec)
	}
	sort.Strings(benchNames)

	dst := out
	if dst == "" {
		dst = filepath.Join(root, "atlas.html")
	} else if fi, err := os.Stat(dst); err == nil && fi.IsDir() {
		dst = filepath.Join(dst, "atlas.html")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("view: create %s: %w", filepath.Dir(dst), err)
	}

	page := atlasPage{
		Title:   "Sweep atlas",
		Summary: fmt.Sprintf("%d run(s) under %s", len(records), root),
		Root:    root,
		Legend:  atlasOutcomes,
		Runs:    len(records),
	}
	views := map[string]string{}
	for _, bench := range benchNames {
		section, err := buildAtlasBench(root, dst, axis, bench, byBench[bench], views, stderr)
		if err != nil {
			return err
		}
		page.Benches = append(page.Benches, section)
	}
	var buf bytes.Buffer
	if err := atlasTmpl.Execute(&buf, page); err != nil {
		return fmt.Errorf("view: render atlas: %w", err)
	}
	if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("view: write %s: %w", dst, err)
	}
	doc := atlasJSON{Root: root, Benches: page.Benches, Runs: len(records)}
	if err := writeJSONFile(filepath.Join(filepath.Dir(dst), "atlas.json"), doc); err != nil {
		return fmt.Errorf("view: write atlas.json: %w", err)
	}
	fmt.Fprintf(stdout, "view: wrote %s (%d run(s), %d bench(es), %d page(s))\n", dst, len(records), len(page.Benches), len(views))
	for _, b := range page.Benches {
		fmt.Fprintf(stdout, "view:   %s: axis %s, %d value(s) x %d seed(s)\n", b.Bench, b.Axis, len(b.Values), len(b.Rows))
	}
	return nil
}

// buildAtlasBench chooses one axis for a bench's records and lays the cells out
// as axis values (columns) by seed (rows). The axis may be named with -axis;
// otherwise the strongest varying trigger-like key wins. Every cell's record
// gets a single-run page, so the cell is a link to the run.
func buildAtlasBench(root, atlasPath, axis, bench string, recs []atlasRecord, views map[string]string, stderr io.Writer) (atlasBench, error) {
	if axis == "" {
		var err error
		axis, err = chooseAtlasAxis(recs)
		if err != nil {
			return atlasBench{}, fmt.Errorf("view: %s: %w", bench, err)
		}
	}
	values := map[string]bool{}
	type cellKey struct {
		value string
		seed  int64
	}
	cells := map[cellKey][]atlasRecord{}
	for _, rec := range recs {
		v, ok := atlasValue(rec, axis)
		if !ok {
			return atlasBench{}, fmt.Errorf("view: %s: run %s states no value for axis %q (have %s)", bench, rec.Path, axis, strings.Join(atlasAxisNames(recs), ", "))
		}
		values[v] = true
		k := cellKey{value: v, seed: rec.Seed}
		cells[k] = append(cells[k], rec)
	}
	ordered := sortedAtlasValues(values)
	var seeds []int64
	seenSeed := map[int64]bool{}
	for _, rec := range recs {
		if !seenSeed[rec.Seed] {
			seenSeed[rec.Seed] = true
			seeds = append(seeds, rec.Seed)
		}
	}
	sort.Slice(seeds, func(i, j int) bool { return seeds[i] < seeds[j] })

	out := atlasBench{Bench: bench, Axis: axis, Values: ordered, Runs: len(recs)}
	// The grid is "one column per axis value, one row per seed"; missing cells
	// are drawn as no-record rather than omitted, so the axis stays rectangular.
	for _, seed := range seeds {
		row := atlasRow{Seed: seed}
		for _, value := range ordered {
			rec, ok := pickAtlasRecord(cells[cellKey{value: value, seed: seed}])
			if !ok {
				row.Cells = append(row.Cells, atlasCell{
					Value: value, Seed: seed, Outcome: "no record", Label: "no record",
					Detail: "this sweep wrote no run here", Class: "out-none",
				})
				continue
			}
			cell, err := atlasCellFor(atlasPath, rec, views, stderr)
			if err != nil {
				return atlasBench{}, err
			}
			cell.Value = value
			cell.Seed = seed
			row.Cells = append(row.Cells, cell)
		}
		out.Rows = append(out.Rows, row)
	}
	if len(ordered) == 1 {
		out.Note = fmt.Sprintf("only one value of %s was run; the sweep has no threshold to show", axis)
	}
	return out, nil
}

func atlasCellFor(atlasPath string, rec atlasRecord, views map[string]string, stderr io.Writer) (atlasCell, error) {
	outcome, detail, check := classifyAtlasOutcome(rec)
	cell := atlasCell{
		Outcome: outcome, Label: outcome, Detail: detail, Check: check,
		Arm: rec.Arm, Profile: rec.Profile, Record: rec.Path,
		Class: atlasClass(outcome),
	}
	view, ok := views[rec.Path]
	if !ok {
		view = filepath.Join(filepath.Dir(rec.Path), "view.html")
		var sink bytes.Buffer
		if err := runView([]string{rec.Path, "-o", view}, io.Discard, &sink); err != nil {
			fmt.Fprintf(stderr, "view: atlas: %s: %v\n", rec.Path, err)
			view = ""
		}
		views[rec.Path] = view
	}
	if view != "" {
		if rel, err := filepath.Rel(filepath.Dir(atlasPath), view); err == nil {
			cell.Href = filepath.ToSlash(rel)
		} else {
			cell.Href = filepath.ToSlash(view)
		}
	}
	var fails []string
	for _, c := range rec.Checks {
		if c.State == "FAIL" {
			fails = append(fails, c.Name+": "+c.Detail)
		}
	}
	title := fmt.Sprintf("%s\n%s arm=%s profile=%s outcome=%s", rec.Path, rec.Bench, rec.Arm, rec.Profile, rec.Outcome)
	if len(fails) > 0 {
		title += "\nfailing:\n  " + strings.Join(fails, "\n  ")
	}
	if rec.Failure != "" {
		title += "\nfailure: " + rec.Failure
	}
	cell.Title = title
	return cell, nil
}

func atlasClass(outcome string) string {
	for _, l := range atlasOutcomes {
		if l.Outcome == outcome {
			return l.Class
		}
	}
	return "out-none"
}

// classifyAtlasOutcome reduces a record to the one word the grid colours. The
// order is the story: a live wedge is stuck; the metastable verdict failing is
// stuck (the state outlived its trigger); any other failing check is a failed
// check; a late regime return is late; otherwise the run recovered.
func classifyAtlasOutcome(rec atlasRecord) (outcome, detail, check string) {
	fails := map[string]string{}
	for _, c := range rec.Checks {
		if c.State == "FAIL" {
			fails[c.Name] = c.Detail
		}
	}
	switch rec.Outcome {
	case "wedged", "budget-aborted":
		return "stuck", "the run " + rec.Outcome, "no_wedge"
	case "refused", "setup-failed", "run-failed", "test-failed":
		return "failed check", "the run " + rec.Outcome, ""
	}
	if _, ok := fails["no_wedge"]; ok {
		return "stuck", "the run stopped making progress", "no_wedge"
	}
	if _, ok := fails["goodput_recovers"]; ok {
		// The tutorial uses goodput_recovers as its recovery rule. A failed
		// recovery with an empty queue still returned late; a full queue at the
		// horizon is the stuck branch.
		full := false
		if rec.Regime != nil {
			for _, m := range rec.Regime.Metrics {
				if m.Name == "queue_depth" && m.End > m.Baseline+1 {
					full = true
					break
				}
			}
		}
		if full {
			return "stuck", "queue still full at the horizon", "goodput_recovers"
		}
		return "late", "returned; the recovery window failed", "goodput_recovers"
	}
	if _, ok := fails["state_outlasts_the_trigger"]; ok {
		// The check is the bench's recovery rule: it can fail either because
		// the state never came back (stuck) or because it came back too close
		// to the horizon for the rule (late). The regime is what tells them
		// apart; the check's prose is the bench's, not the atlas's.
		if rec.Regime != nil && len(rec.Regime.NotReturned) == 0 &&
			(rec.Regime.HasRecoveryMs || len(rec.Regime.Late) > 0 || len(rec.Regime.Held) > 0) {
			return "late", "returned; the cell's recovery rule failed", "state_outlasts_the_trigger"
		}
		return "stuck", "state outlasted the trigger", "state_outlasts_the_trigger"
	}
	if len(fails) > 0 {
		names := make([]string, 0, len(fails))
		for name := range fails {
			names = append(names, name)
		}
		sort.Strings(names)
		return "failed check", names[0] + ": " + firstLine(fails[names[0]]), names[0]
	}
	if len(rec.Checks) == 0 {
		return "failed check", "the record states no checks", ""
	}
	if rec.Regime != nil {
		if len(rec.Regime.NotReturned) > 0 {
			return "stuck", "still out at the horizon: " + strings.Join(rec.Regime.NotReturned, ", "), ""
		}
		if len(rec.Regime.Late) > 0 {
			return "late", "returned late: " + strings.Join(rec.Regime.Late, ", "), ""
		}
		if rec.Regime.HasRecoveryMs {
			return "recovered", fmt.Sprintf("recovered in %d ms", rec.Regime.RecoveryMs), ""
		}
	}
	return "recovered", "no failing check", ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

// chooseAtlasAxis ranks every key the records vary on. A trigger-like name
// (burst, writes, size, rate, dose, load, quota, scale, delay, drop) wins over
// an incidental key; more distinct values beat fewer; a world key beats a pin.
// "profile" is a candidate because a sweep over fault profiles varies the fault
// magnitude without a numeric pin.
func chooseAtlasAxis(recs []atlasRecord) (string, error) {
	names := atlasAxisNames(recs)
	var best string
	bestScore := -1
	for _, name := range names {
		values := map[string]bool{}
		complete := true
		for _, rec := range recs {
			v, ok := atlasValue(rec, name)
			if !ok {
				complete = false
				break
			}
			values[v] = true
		}
		if !complete || len(values) < 2 {
			continue
		}
		score := 0
		lower := strings.ToLower(name)
		for _, token := range []string{"burst", "trigger", "writes", "size", "rate", "dose", "load", "quota", "scale", "delay", "drop"} {
			if strings.Contains(lower, token) {
				score += 20
				break
			}
		}
		score += len(values) * 2
		if name == "profile" {
			score += 10
		}
		if _, ok := recs[0].World[name]; ok {
			score += 3
		}
		if score > bestScore || (score == bestScore && name < best) {
			best, bestScore = name, score
		}
	}
	if best == "" {
		return "", errors.New("no sweep axis varies across its runs; name one with -axis")
	}
	return best, nil
}

// atlasAxisNames is the candidate set: every world key, every pin name, and the
// synthetic profile and fault-count axes. It is sorted, so ties are stable.
func atlasAxisNames(recs []atlasRecord) []string {
	set := map[string]bool{"profile": true}
	for _, rec := range recs {
		for k := range rec.World {
			set[k] = true
		}
		for k := range rec.Pins {
			if !strings.HasPrefix(k, "cpu.") {
				set[k] = true
			}
		}
		if rec.Inputs != nil {
			set["faults"] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// atlasValue resolves one record's value for an axis: a synthetic axis first,
// then the declared world (its JSON spelling or the pin spelling), then the
// resolved pins.
func atlasValue(rec atlasRecord, axis string) (string, bool) {
	switch axis {
	case "profile":
		return rec.Profile, rec.Profile != ""
	case "faults":
		if rec.Inputs == nil {
			return "", false
		}
		return strconv.Itoa(len(rec.Inputs.Faults)), true
	}
	if v, ok := rec.World[axis]; ok {
		return valueString(v), true
	}
	if v, ok := rec.World[snakeToCamel(axis)]; ok {
		return valueString(v), true
	}
	if v, ok := rec.Pins[axis]; ok {
		return v, true
	}
	return "", false
}

func sortedAtlasValues(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	allNumeric := true
	for _, v := range out {
		if _, err := strconv.ParseFloat(v, 64); err != nil {
			allNumeric = false
			break
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if allNumeric {
			a, _ := strconv.ParseFloat(out[i], 64)
			b, _ := strconv.ParseFloat(out[j], 64)
			if a != b {
				return a < b
			}
		}
		return out[i] < out[j]
	})
	return out
}

// pickAtlasRecord chooses one record for a cell when two shapes land on the
// same (axis value, seed): the worst outcome first, then the armed arm, then
// path order. That makes the grid report the interesting run, deterministically.
func pickAtlasRecord(recs []atlasRecord) (atlasRecord, bool) {
	if len(recs) == 0 {
		return atlasRecord{}, false
	}
	rank := func(r atlasRecord) int {
		outcome, _, _ := classifyAtlasOutcome(r)
		switch outcome {
		case "stuck":
			return 4
		case "failed check":
			return 3
		case "late":
			return 2
		default:
			return 1
		}
	}
	sort.SliceStable(recs, func(i, j int) bool {
		ri, rj := rank(recs[i]), rank(recs[j])
		if ri != rj {
			return ri > rj
		}
		if (recs[i].Arm == "armed") != (recs[j].Arm == "armed") {
			return recs[i].Arm == "armed"
		}
		return recs[i].Path < recs[j].Path
	})
	return recs[0], true
}

// loadAtlasRecords reads every run record under a sweep root. Driver rows
// ("outcome": "not-run") and rows without replay inputs are not runs: they are
// skipped rather than coloured as a cell.
func loadAtlasRecords(root string) ([]atlasRecord, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "record.json" {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("view: walk %s: %w", root, err)
	}
	sort.Strings(paths)
	out := make([]atlasRecord, 0, len(paths))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("view: read %s: %w", path, err)
		}
		var doc struct {
			Bench   string               `json:"bench"`
			Seed    int64                `json:"seed"`
			Exp     string               `json:"exp"`
			Arm     string               `json:"arm"`
			Profile string               `json:"profile"`
			Outcome string               `json:"outcome"`
			Failure string               `json:"failure"`
			Checks  []runner.CheckRecord `json:"checks"`
			Regime  *runner.Regime       `json:"regime"`
			World   map[string]any       `json:"world"`
			Inputs  *runner.Inputs       `json:"inputs"`
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return nil, fmt.Errorf("view: %s is not a record: %w", path, err)
		}
		if doc.Bench == "" || doc.Outcome == "not-run" {
			continue
		}
		pins := map[string]string{}
		for _, p := range doc.Inputs.Pins {
			name, value, ok := strings.Cut(p, "=")
			if ok {
				pins[name] = value
			}
		}
		out = append(out, atlasRecord{
			Path: path, Bench: doc.Bench, Seed: doc.Seed, Exp: doc.Exp, Arm: doc.Arm,
			Profile: doc.Profile, Outcome: doc.Outcome, Failure: doc.Failure,
			Checks: doc.Checks, Regime: doc.Regime, World: doc.World, Pins: pins, Inputs: doc.Inputs,
		})
	}
	return out, nil
}
