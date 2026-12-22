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
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

const sweepUsage = `godes sweep -spec FILE | -bench B[,B] -seeds RANGE -record ROOT [flags]

Run a declared sweep: seeds x fault profiles x pin sets x scheduler policies.
Each cell is one process, and each run leaves its own record under ROOT. A cell
is skipped only when every expected arm is present and its record passes godes
record check; otherwise it is rerun. The run order is deterministic: bench, pin
set, profile (quiet first), policy (fifo first), seed ascending.

  -spec FILE        read the sweep declaration from FILE
  -bench B[,B]      registered bench name(s) or package directories
  -profiles P[,P]   fault profiles (quiet is added when a fault is named)
  -policies P[,P]   scheduler policies (fifo|seeded|lifo|priority|randprio:K|pct:d; default fifo)
  -pct-steps N      pct:d's k-step budget (a spec may state pct_steps instead)
  -pin K=V          force a world knob; repeatable, later wins
  -pinfile FILE     a named world; repeatable
  -env K=V          environment for every cell; repeatable
  -record ROOT      record root (one <bench>/<exp>/<run>/record.json per run)
  -budget DUR       per-run wall budget passed to the runner (DSTBUDGET)
  -cell-timeout DUR kill a cell after this long (default 15m)
  -run REGEX        go test -run selection (default '^TestBench$')

A spec is JSON: {"record","benches","profiles","policies","pct_steps","seeds",
"pinfile","pins","shapes":[{"name","pins","env"}],"env","run","budget",
"cell_timeout","note"}. A policy list naming pct:d needs pct_steps (or the
-pct-steps flag); a spec naming pct:K without pct_steps is refused because
pct:K is now the old policy's spelling, randprio:K. Pins named on the command
line are applied on top of every shape.
`

type sweepShape struct {
	Name string            `json:"name,omitempty"`
	Pins []string          `json:"pins,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
}

type sweepSpec struct {
	Note        string            `json:"note,omitempty"`
	Record      string            `json:"record"`
	Benches     []string          `json:"benches"`
	Profiles    []string          `json:"profiles"`
	Policies    []string          `json:"policies,omitempty"`
	PCTSteps    int               `json:"pct_steps,omitempty"`
	Seeds       string            `json:"seeds"`
	PinFiles    []string          `json:"pinfile,omitempty"`
	Pins        []string          `json:"pins,omitempty"`
	Shapes      []sweepShape      `json:"shapes,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Run         string            `json:"run,omitempty"`
	Budget      string            `json:"budget,omitempty"`
	CellTimeout string            `json:"cell_timeout,omitempty"`
}

type sweepBench struct {
	Arg  string
	Name string
}

type sweepCell struct {
	Bench    sweepBench
	Shape    sweepShape
	ShapeIx  int
	Profile  string
	Policy   string
	PCTSteps uint32
	Seed     int64
}

type sweepRow struct {
	Path    string
	Bench   string
	Seed    int64
	Profile string
	Policy  string
	Arm     string
	Outcome string
	Exp     string
	World   map[string]any
	// CPUModel is the row's cpu.model block: the rates a cpu.* pin is
	// matched against, since those pins are the runner's, not the world's.
	CPUModel map[string]any
	// CPUClock is the row's cpu.charged_to_clock: what a cpu.clock pin is
	// matched against.
	CPUClock bool
}

// armsProbe is the cached result of asking one bench for its expected arm set
// under one profile. A failed probe is cached too: the same broken bench must
// not be compiled once per seed.
type armsProbe struct {
	arms []string
	err  error
}

// listFlag is a repeatable string flag.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func sweepCommand(args []string) error { return runSweep(args, os.Stdout, os.Stderr) }

func runSweep(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		specPath                  string
		benchFlags, pinFlags      listFlag
		pinFileFlags, envFlags    listFlag
		profiles, policies, seeds string
		pctSteps                  string
		record, budget            string
		cellTimeout, runRegex     string
	)
	fs.StringVar(&specPath, "spec", "", "read the sweep declaration from this JSON file")
	fs.Var(&benchFlags, "bench", "bench name or directory; repeatable or comma-separated")
	fs.Var(&pinFlags, "pin", "force a world knob (K=V); repeatable, later wins")
	fs.Var(&pinFileFlags, "pinfile", "pin file; repeatable")
	fs.Var(&envFlags, "env", "environment for every cell (K=V); repeatable")
	fs.StringVar(&profiles, "profiles", "", "comma-separated fault profiles")
	fs.StringVar(&policies, "policies", "", "comma-separated scheduler policies (fifo|seeded|lifo|priority|randprio:K|pct:d)")
	fs.StringVar(&pctSteps, "pct-steps", "", "pct:d's k-step budget")
	fs.StringVar(&seeds, "seeds", "", "seed list or range, e.g. 1-20 or 1,7,42")
	fs.StringVar(&record, "record", "", "record root")
	fs.StringVar(&budget, "budget", "", "per-run wall budget (DSTBUDGET)")
	fs.StringVar(&cellTimeout, "cell-timeout", "15m", "time before a cell is killed")
	fs.StringVar(&runRegex, "run", "^TestBench$", "go test -run selection")
	fs.Usage = func() { fmt.Fprint(stderr, sweepUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return &exitErr{code: 2, err: err}
	}
	if fs.NArg() > 0 {
		return &exitErr{code: 2, err: fmt.Errorf("sweep: unexpected argument %q", fs.Arg(0))}
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var spec sweepSpec
	if specPath != "" {
		b, err := os.ReadFile(specPath)
		if err != nil {
			return fmt.Errorf("sweep: read spec: %w", err)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			return fmt.Errorf("sweep: decode %s: %w", specPath, err)
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			return fmt.Errorf("sweep: %s has trailing JSON after its object", specPath)
		}
		fmt.Fprintf(stdout, "# spec: %s\n", specPath)
		if spec.Note != "" {
			fmt.Fprintf(stdout, "# note: %s\n", spec.Note)
		}
	}

	root, err := benchRoot("")
	if err != nil {
		return err
	}

	if set["bench"] {
		spec.Benches = nil
		for _, v := range benchFlags {
			spec.Benches = append(spec.Benches, splitCSV(v)...)
		}
	}
	if set["profiles"] {
		spec.Profiles = splitCSV(profiles)
	}
	if set["policies"] {
		spec.Policies = splitCSV(policies)
	}
	if set["pct-steps"] {
		n, err := parsePCTSteps(pctSteps)
		if err != nil {
			return &exitErr{code: 2, err: err}
		}
		spec.PCTSteps = int(n)
	}
	if set["seeds"] {
		spec.Seeds = seeds
	}
	if set["record"] {
		spec.Record = record
	}
	if set["budget"] {
		spec.Budget = budget
	}
	if set["cell-timeout"] {
		spec.CellTimeout = cellTimeout
	}
	if set["run"] {
		spec.Run = runRegex
	}
	if len(spec.Benches) == 0 {
		return &exitErr{code: 2, err: errors.New("sweep: no benches (use -bench or a spec's \"benches\")")}
	}
	if strings.TrimSpace(spec.Seeds) == "" {
		return &exitErr{code: 2, err: errors.New("sweep: no seeds (use -seeds or a spec's \"seeds\")")}
	}
	if strings.TrimSpace(spec.Record) == "" {
		return &exitErr{code: 2, err: errors.New("sweep: no record root (use -record or a spec's \"record\")")}
	}
	if spec.Run == "" {
		spec.Run = "^TestBench$"
	}
	if spec.CellTimeout == "" {
		spec.CellTimeout = "15m"
	}
	timeout, err := time.ParseDuration(spec.CellTimeout)
	if err != nil || timeout <= 0 {
		return &exitErr{code: 2, err: fmt.Errorf("sweep: cell timeout %q is not a positive duration", spec.CellTimeout)}
	}

	benches, err := resolveSweepBenches(spec.Benches)
	if err != nil {
		return err
	}
	profilesList, addedQuiet, err := sweepProfiles(spec.Profiles)
	if err != nil {
		return err
	}
	if addedQuiet {
		fmt.Fprintln(stdout, "# sweep: added the quiet control cells (a faulted sweep without them measures nothing)")
	}
	if spec.PCTSteps < 0 {
		return &exitErr{code: 2, err: errors.New("sweep: pct_steps must be positive")}
	}
	policyList, err := sweepPolicies(spec.Policies, uint32(spec.PCTSteps))
	if err != nil {
		return err
	}
	seedList, err := parseSeedSpec(spec.Seeds)
	if err != nil {
		return err
	}
	shapes, err := sweepShapes(spec, pinFlags, set["pin"])
	if err != nil {
		return err
	}
	baseEnv := map[string]string{}
	for k, v := range spec.Env {
		baseEnv[k] = v
	}
	cliEnv, err := parseEnvFlags(envFlags)
	if err != nil {
		return err
	}
	for k, v := range cliEnv {
		baseEnv[k] = v
	}
	pinFiles := append(append([]string{}, spec.PinFiles...), pinFileFlags...)
	pinFiles, err = resolvePinFiles(root, pinFiles)
	if err != nil {
		return err
	}

	recordRoot := spec.Record
	if !filepath.IsAbs(recordRoot) {
		recordRoot, err = filepath.Abs(recordRoot)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(recordRoot, 0o755); err != nil {
		return fmt.Errorf("sweep: create record root: %w", err)
	}
	logDir := filepath.Join(recordRoot, ".sweep", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return fmt.Errorf("sweep: create log directory: %w", err)
	}

	cells := sweepOrder(benches, shapes, profilesList, policyList, uint32(spec.PCTSteps), seedList)
	descriptor := map[string]any{
		"tool":           "godes sweep",
		"started":        time.Now().UTC().Format(time.RFC3339),
		"benches":        benches,
		"profiles":       profilesList,
		"policies":       policyList,
		"pct_steps":      spec.PCTSteps,
		"seeds":          seedList,
		"pinfile":        pinFiles,
		"shapes":         shapes,
		"env":            baseEnv,
		"run":            spec.Run,
		"budget":         spec.Budget,
		"cell_timeout_s": timeout.Seconds(),
		"record":         recordRoot,
		"cells":          len(cells),
	}
	if err := writeJSONFile(strings.TrimRight(recordRoot, string(os.PathSeparator))+".descriptor.json", descriptor); err != nil {
		return fmt.Errorf("sweep: write descriptor: %w", err)
	}

	fmt.Fprintf(stdout, "# sweep: %d bench(es) x %d shape(s) x %d profile(s) x %d policy(ies) x %d seed(s) = %d cell(s)\n",
		len(benches), len(shapes), len(profilesList), len(policyList), len(seedList), len(cells))
	fmt.Fprintf(stdout, "# record: %s\n", recordRoot)
	fmt.Fprintf(stdout, "# descriptor: %s.descriptor.json\n", recordRoot)

	rows, err := scanSweepRows(recordRoot)
	if err != nil {
		return err
	}
	armsCache := map[string]armsProbe{}
	started := time.Now()
	var ok, failed, skipped int
	// done is every complete cell with the rows that completed it, skipped or run now: the
	// Antithesis SDK properties are judged across their seeds once the loop ends.
	var done []sweepCellRows
	for _, cell := range cells {
		shapeEnv := mergeStringMaps(baseEnv, cell.Shape.Env)
		pinList, err := effectivePinList(pinFiles, cell.Shape.Pins)
		if err != nil {
			return err
		}
		pins := pinMap(pinList)
		key := cell.Bench.Arg + "\x00" + cell.Profile + "\x00" + envKey(shapeEnv)
		probe, okProbe := armsCache[key]
		if !okProbe {
			arms, err := probeArms(root, cell.Bench.Arg, cell.Profile, spec.Run, shapeEnv)
			probe = armsProbe{arms: arms, err: err}
			armsCache[key] = probe
		}
		if probe.err != nil {
			failed++
			reason := "cannot list arms: " + probe.err.Error()
			if err := writeSweepDriverRow(recordRoot, cell, reason, "", reason); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "CELL %s seed=%d profile=%s shape=%s arms=0 | reason: %s\n",
				cell.Bench.Name, cell.Seed, cell.Profile, shapeLabel(cell), reason)
			continue
		}
		want := probe.arms
		complete, why, used := sweepDone(recordRoot, cell, shapeEnv, pins, want, rows)
		if complete {
			skipped++
			done = append(done, sweepCellRows{cell: cell, rows: used})
			continue
		}
		if why != "" {
			fmt.Fprintf(stdout, "RERUN %s seed=%d profile=%s shape=%s: %s\n",
				cell.Bench.Name, cell.Seed, cell.Profile, shapeLabel(cell), why)
		}

		seenRows := map[string]bool{}
		for _, row := range rows {
			seenRows[row.Path] = true
		}
		exit, output, note := runSweepCell(root, recordRoot, logDir, cell, pinList, shapeEnv, spec.Budget, timeout, spec.Run)
		rows, err = scanSweepRows(recordRoot)
		if err != nil {
			return err
		}
		// Only rows this run wrote count. An env-only shape cannot be told
		// apart from another shape by its world, so old rows must not complete it.
		fresh := freshSweepRows(rows, seenRows)
		summary := sweepCellSummary(fresh)
		if summary == "" {
			summary = "rows=0"
		}
		complete, used, missing := cellComplete(fresh, want)
		if complete {
			ok++
			if err := writeSweepMarker(recordRoot, cell, used); err != nil {
				return err
			}
			done = append(done, sweepCellRows{cell: cell, rows: used})
			fmt.Fprintf(stdout, "CELL %s seed=%d profile=%s shape=%s exit=%d %s\n",
				cell.Bench.Name, cell.Seed, cell.Profile, shapeLabel(cell), exit, summary)
			continue
		}

		failed++
		reason := "missing or unusable arms: " + strings.Join(missing, ",")
		if len(missing) == 0 {
			reason = "the cell's records do not pass record check"
		}
		if note != "" {
			reason = note
		} else if r := sweepFailureReason(output); r != "" && len(fresh) == 0 {
			reason = r
		}
		if err := writeSweepDriverRow(recordRoot, cell, reason, output, note); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "CELL %s seed=%d profile=%s shape=%s exit=%d %s | reason: %s\n",
			cell.Bench.Name, cell.Seed, cell.Profile, shapeLabel(cell), exit, summary, reason)
	}
	elapsed := time.Since(started)
	propFailed := sweepProperties(stdout, done)
	fmt.Fprintf(stdout, "SWEEP cells=%d ok=%d failed=%d skipped=%d wall_s=%.1f\n",
		len(cells), ok, failed, skipped, elapsed.Seconds())
	var errs []error
	if failed > 0 {
		errs = append(errs, fmt.Errorf("sweep: %d cell(s) produced no record", failed))
	}
	if propFailed > 0 {
		errs = append(errs, fmt.Errorf("sweep: %d Antithesis SDK property(ies) failed across seeds", propFailed))
	}
	if len(errs) > 0 {
		return &exitErr{code: 1, err: errors.Join(errs...)}
	}
	return nil
}

// sweepCellRows is one complete cell and the rows, one per arm, that completed it.
type sweepCellRows struct {
	cell sweepCell
	rows []sweepRow
}

// sweepProperties judges the Antithesis SDK assertions across seeds, the way a multi-seed
// godes.Run does: one table per bench, shape, profile, policy and arm, whose seeds are the
// cells that differ only in seed. A Sometimes never true, a must-hit assertion never reached, a
// false Always or a reached Unreachable is a failure. It prints a PROPERTY line per failure and
// returns their number. A group with no SDK assertion prints nothing.
func sweepProperties(w io.Writer, done []sweepCellRows) int {
	type group struct {
		label string
		runs  []*runner.AntithesisRecord
	}
	groups := map[string]*group{}
	var order []string
	for _, cr := range done {
		for _, row := range cr.rows {
			label := fmt.Sprintf("%s shape=%s profile=%s policy=%s arm=%s",
				cr.cell.Bench.Name, shapeLabel(cr.cell), cr.cell.Profile, cellPolicyKey(cr.cell), row.Arm)
			g := groups[label]
			if g == nil {
				g = &group{label: label}
				groups[label] = g
				order = append(order, label)
			}
			// A seed whose record has no antithesis block still counts: it ran and
			// reached none of the assertions.
			rec := &runner.AntithesisRecord{}
			if b, err := os.ReadFile(row.Path); err == nil {
				var doc struct {
					Antithesis *runner.AntithesisRecord `json:"antithesis"`
				}
				if json.Unmarshal(b, &doc) == nil && doc.Antithesis != nil {
					rec = doc.Antithesis
				}
			}
			g.runs = append(g.runs, rec)
		}
	}
	failures := 0
	for _, label := range order {
		g := groups[label]
		sums := runner.SummarizeProperties(g.runs)
		if len(sums) == 0 {
			continue
		}
		fmt.Fprintf(w, "PROPERTIES %s\n%s\n", label, runner.PropertyTable(sums, len(g.runs)))
		for _, s := range sums {
			if f := s.Failure(len(g.runs)); f != "" {
				failures++
				fmt.Fprintf(w, "PROPERTY %s %s %q: %s\n", label, s.Kind, s.ID, f)
			}
		}
	}
	return failures
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseSeedSpec(spec string) ([]int64, error) {
	seen := map[int64]bool{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			a, err := strconv.ParseInt(strings.TrimSpace(lo), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("sweep: seed range %q: %w", part, err)
			}
			b, err := strconv.ParseInt(strings.TrimSpace(hi), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("sweep: seed range %q: %w", part, err)
			}
			if b < a {
				return nil, fmt.Errorf("sweep: seed range %q counts backwards", part)
			}
			for s := a; s <= b; s++ {
				seen[s] = true
			}
			continue
		}
		s, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("sweep: seed %q is not an integer", part)
		}
		seen[s] = true
	}
	if len(seen) == 0 {
		return nil, errors.New("sweep: the seed list is empty")
	}
	out := make([]int64, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func resolveSweepBenches(names []string) ([]sweepBench, error) {
	var out []sweepBench
	seen := map[string]bool{}
	for _, name := range names {
		for _, part := range splitCSV(name) {
			target, err := resolveBenchTarget(part)
			if err != nil {
				return nil, fmt.Errorf("sweep: %w", err)
			}
			arg, label := target.spec.Name, target.spec.Name
			if target.path {
				arg, label = target.dir, filepath.Base(target.dir)
			}
			key := label + "|" + arg
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, sweepBench{Arg: arg, Name: label})
		}
	}
	return out, nil
}

// sweepPolicies validates the policy axis and puts fifo first, so the default
// policy's cells lead and an existing fifo-only sweep keeps its old shape.
// A pct policy needs pct_steps: without it, a spec's "pct:K" is the old
// randprio spelling and is refused rather than given the new meaning.
func sweepPolicies(in []string, pctSteps uint32) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		spec, err := seam.ParseSched(p)
		if err != nil {
			return nil, fmt.Errorf("sweep: %w", err)
		}
		if spec.Policy == seam.SchedPCT {
			if pctSteps == 0 {
				return nil, fmt.Errorf("sweep: policy %q: pct:K is now randprio:K; name randprio:K for the old policy, or add pct_steps (or -pct-steps N) for real pct:d", p)
			}
			spec.Steps = pctSteps
		}
		if err := spec.Validate(); err != nil {
			return nil, fmt.Errorf("sweep: %w", err)
		}
		// One spelling per policy, so the cell, its marker and its record agree.
		// pct's step budget is carried separately on the cell.
		p = spec.String()
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{"fifo"}, nil
	}
	ordered := make([]string, 0, len(out))
	if seen["fifo"] {
		ordered = append(ordered, "fifo")
	}
	for _, p := range out {
		if p != "fifo" {
			ordered = append(ordered, p)
		}
	}
	return ordered, nil
}

func sweepProfiles(in []string) ([]string, bool, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		base := strings.SplitN(p, "@", 2)[0]
		if _, ok := faults.Profile(base); !ok {
			return nil, false, fmt.Errorf("sweep: unknown fault profile %q: have %v", base, faults.Profiles())
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = []string{faults.ProfileQuiet}
	}
	hasFault := false
	for _, p := range out {
		if p != faults.ProfileQuiet {
			hasFault = true
		}
	}
	added := hasFault && !seen[faults.ProfileQuiet]
	var ordered []string
	for _, p := range out {
		if p == faults.ProfileQuiet {
			ordered = append(ordered, p)
		}
	}
	for _, p := range out {
		if p != faults.ProfileQuiet {
			ordered = append(ordered, p)
		}
	}
	return ordered, added, nil
}

func sweepShapes(spec sweepSpec, cliPins []string, cliPinsSet bool) ([]sweepShape, error) {
	shapes := append([]sweepShape{}, spec.Shapes...)
	if len(shapes) == 0 {
		shapes = []sweepShape{{Name: "default"}}
	}
	var out []sweepShape
	for i, shape := range shapes {
		if shape.Name == "" {
			shape.Name = fmt.Sprintf("shape-%d", i+1)
		}
		pins := append(append([]string{}, spec.Pins...), shape.Pins...)
		if cliPinsSet {
			pins = append(pins, cliPins...)
		}
		merged, err := overlayPinSpecs(pins)
		if err != nil {
			return nil, fmt.Errorf("sweep: shape %s: %w", shape.Name, err)
		}
		shape.Pins = merged
		out = append(out, shape)
	}
	return out, nil
}

// overlayPinSpecs validates a pin list and applies later values over earlier
// ones, keeping the first position of a name so the world reads in the order
// it was written. It uses the runner's parser, so the sweep and a bench cannot
// disagree about what a pin is.
func overlayPinSpecs(in []string) ([]string, error) {
	var out []string
	index := map[string]int{}
	for _, spec := range in {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		ps, err := runner.ParsePins(spec)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			normalized := p.Name + "=" + p.Value
			if i, ok := index[p.Name]; ok {
				out[i] = normalized
				continue
			}
			index[p.Name] = len(out)
			out = append(out, normalized)
		}
	}
	return out, nil
}

func resolvePinFiles(root string, files []string) ([]string, error) {
	var out []string
	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		path := f
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if !fileExists(path) {
			return nil, fmt.Errorf("sweep: pin file %q does not exist", path)
		}
		out = append(out, path)
	}
	return out, nil
}

func parseEnvFlags(vals []string) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range vals {
		name, value, ok := strings.Cut(v, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("sweep: -env %q is not name=value", v)
		}
		out[name] = value
	}
	return out, nil
}

func mergeStringMaps(base, over map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// envKey is a stable key for an environment map, so the arms probe is cached
// per (bench, profile, environment) without map iteration order leaking in.
func envKey(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(env[k])
		b.WriteByte('\x00')
	}
	return b.String()
}

// effectivePinList is the cell's world as one ordered list: pin files first,
// then the shape's pins on top, with an overridden knob keeping its first
// position. That is the order runner.Pins records, and the order replay passes
// back as DSTPIN, so a cell's launch digest is a function of the resolved pins
// and not of how the pin file was spelled.
func effectivePinList(files []string, pins []string) ([]runner.Pin, error) {
	var all []runner.Pin
	for _, f := range files {
		ps, err := readPinFile(f)
		if err != nil {
			return nil, err
		}
		all = runner.OverlayPins(all, ps)
	}
	merged, err := overlayPinSpecs(pins)
	if err != nil {
		return nil, err
	}
	for _, spec := range merged {
		ps, err := runner.ParsePins(spec)
		if err != nil {
			return nil, err
		}
		all = runner.OverlayPins(all, ps)
	}
	return all, nil
}

func pinMap(list []runner.Pin) map[string]string {
	out := make(map[string]string, len(list))
	for _, p := range list {
		out[p.Name] = p.Value
	}
	return out
}

func readPinFile(path string) ([]runner.Pin, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("sweep: pin file %s: %w", path, err)
	}
	var lines []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("sweep: pin file %s is empty", path)
	}
	return runner.ParsePins(strings.Join(lines, ","))
}

func sweepOrder(benches []sweepBench, shapes []sweepShape, profiles, policies []string, pctSteps uint32, seeds []int64) []sweepCell {
	var cells []sweepCell
	for _, bench := range benches {
		for i, shape := range shapes {
			for _, profile := range profiles {
				for _, policy := range policies {
					for _, seed := range seeds {
						cell := sweepCell{Bench: bench, Shape: shape, ShapeIx: i, Profile: profile, Policy: policy, Seed: seed}
						if spec, err := seam.ParseSched(policy); err == nil && spec.Policy == seam.SchedPCT {
							cell.PCTSteps = pctSteps
						}
						cells = append(cells, cell)
					}
				}
			}
		}
	}
	return cells
}

func shapeLabel(cell sweepCell) string {
	if cell.Shape.Name == "" {
		return fmt.Sprintf("shape-%d", cell.ShapeIx+1)
	}
	return cell.Shape.Name
}

// probeArms asks the bench's own runner for the arm set the resolved profile
// will produce. It returns before building anything, so the price is a cached
// test-binary compile, not a cell.
func probeArms(root, benchArg, profile, runRegex string, env map[string]string) ([]string, error) {
	args := []string{"tool", "godes", "bench", benchArg,
		"-seed", "1", "-faults", profile, "-arms", "--", "-run", runRegex}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = root
	cmd.Env = mergeEnv(os.Environ(), env)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := out.String()

	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ARMS ") {
			continue
		}
		for _, field := range strings.Fields(line) {
			if !strings.HasPrefix(field, "arms=") {
				continue
			}
			arms := splitCSV(strings.TrimPrefix(field, "arms="))
			if len(arms) == 0 {
				return nil, fmt.Errorf("the ARMS line names no arm")
			}
			return arms, nil
		}
	}
	if i := strings.Index(text, "SKIP:"); i >= 0 {
		reason := strings.TrimSpace(strings.SplitN(text[i+len("SKIP:"):], "\n", 2)[0])
		return nil, fmt.Errorf("the bench skipped before runner.Run: %s", reason)
	}
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, tailLines(text, 4))
	}
	return nil, fmt.Errorf("no ARMS line: %s", tailLines(text, 4))
}

// cellComplete reports whether every expected arm has a row whose outcome is
// "ran" and whose record passes `godes record check` without --strict. Units
// debt is usable; transcript, driver, aborted and failed rows are not.
func cellComplete(rows []sweepRow, want []string) (bool, []sweepRow, []string) {
	if len(want) == 0 {
		return false, nil, []string{"(the bench named no arms)"}
	}
	used := make([]sweepRow, 0, len(want))
	var missing []string
	for _, arm := range want {
		found := false
		for _, row := range rows {
			if row.Arm != arm || row.Outcome != "ran" {
				continue
			}
			kind, _, err := runner.CheckRecordFile(row.Path)
			if err != nil {
				continue
			}
			if kind != "" && kind != runner.RecordUnitsDebt {
				continue
			}
			used = append(used, row)
			found = true
			break
		}
		if !found {
			missing = append(missing, arm)
		}
	}
	return len(missing) == 0, used, missing
}

// markerRows reads the arm and outcome from a completed cell's marker rows.
// The record check itself is done by cellComplete, so a marker from an older
// godes version that recorded a partial cell is rejected too.
func markerRows(paths []string) []sweepRow {
	rows := make([]sweepRow, 0, len(paths))
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var meta struct {
			Arm     string `json:"arm"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(b, &meta) != nil {
			continue
		}
		rows = append(rows, sweepRow{Path: path, Arm: meta.Arm, Outcome: meta.Outcome})
	}
	return rows
}

// sweepDone reports whether the cell already has a complete set of rows, and returns them.
func sweepDone(root string, cell sweepCell, env map[string]string, pins map[string]string, want []string, rows []sweepRow) (bool, string, []sweepRow) {
	if marker := sweepMarkerPath(root, cell); fileExists(marker) {
		if b, err := os.ReadFile(marker); err == nil {
			var done struct {
				Rows []string `json:"rows"`
			}
			if json.Unmarshal(b, &done) == nil {
				if complete, used, _ := cellComplete(markerRows(done.Rows), want); complete {
					return true, "", used
				}
			}
		}
	}
	// A cell with environment-only identity cannot be matched from its record:
	// the record does not carry the environment. Require the marker for those.
	if len(env) > 0 {
		return false, "", nil
	}
	matched := matchingSweepRows(rows, cell, pins)
	complete, used, missing := cellComplete(matched, want)
	if complete {
		return true, "", used
	}
	if len(matched) > 0 {
		return false, "missing or unusable arms: " + strings.Join(missing, ","), nil
	}
	return false, "", nil
}

func cellPolicy(cell sweepCell) string {
	if cell.Policy == "" {
		return "fifo"
	}
	return cell.Policy
}

// cellPolicyKey is the cell's policy plus pct's step budget, the identity a
// record and a sweep marker must agree on.
func cellPolicyKey(cell sweepCell) string {
	p := cellPolicy(cell)
	if cell.PCTSteps != 0 {
		p += fmt.Sprintf("@%d", cell.PCTSteps)
	}
	return p
}

func sweepMarkerPath(root string, cell sweepCell) string {
	dir := filepath.Join(root, ".sweep", "done", sanitizeToken(cell.Bench.Name),
		fmt.Sprintf("shape-%d-%s", cell.ShapeIx+1, sanitizeToken(shapeLabel(cell))),
		sanitizeToken(cell.Profile))
	if p := cellPolicyKey(cell); p != "fifo" {
		dir = filepath.Join(dir, "policy-"+sanitizeToken(p))
	}
	return filepath.Join(dir, fmt.Sprintf("s%d", cell.Seed))
}

func writeSweepMarker(root string, cell sweepCell, rows []sweepRow) error {
	path := sweepMarkerPath(root, cell)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var produced []string
	for _, row := range rows {
		produced = append(produced, row.Path)
	}
	return writeJSONFile(path, map[string]any{
		"at":   time.Now().UTC().Format(time.RFC3339),
		"rows": produced,
	})
}

func sanitizeToken(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
	if out == "" {
		return "x"
	}
	return out
}

func scanSweepRows(root string) ([]sweepRow, error) {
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
		return nil, fmt.Errorf("sweep: walk records: %w", err)
	}
	sort.Strings(paths)
	var out []sweepRow
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Bench   string `json:"bench"`
			Seed    int64  `json:"seed"`
			Profile string `json:"profile"`
			Arm     string `json:"arm"`
			Outcome string `json:"outcome"`
			Exp     string `json:"exp"`
			World   any    `json:"world"`
			Sched   *struct {
				Policy string `json:"policy"`
				K      uint32 `json:"k"`
				Depth  uint32 `json:"depth"`
				Steps  uint32 `json:"steps"`
			} `json:"sched"`
			CPU *struct {
				Model          map[string]any `json:"model"`
				ChargedToClock bool           `json:"charged_to_clock"`
			} `json:"cpu"`
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		world, _ := doc.World.(map[string]any)
		policy := ""
		if doc.Sched != nil {
			policy = doc.Sched.Policy
			switch {
			case doc.Sched.Depth != 0:
				// Real pct: the cell key carries the step budget too.
				policy = fmt.Sprintf("%s:%d@%d", policy, doc.Sched.Depth, doc.Sched.Steps)
			case doc.Sched.K != 0:
				// randprio, or an old pct:K record (which no pct:d cell matches).
				policy = fmt.Sprintf("%s:%d", policy, doc.Sched.K)
			}
		}
		var model map[string]any
		clock := false
		if doc.CPU != nil {
			model, clock = doc.CPU.Model, doc.CPU.ChargedToClock
		}
		out = append(out, sweepRow{Path: path, Bench: doc.Bench, Seed: doc.Seed, Profile: doc.Profile,
			Policy: policy, Arm: doc.Arm, Outcome: doc.Outcome, Exp: doc.Exp, World: world, CPUModel: model, CPUClock: clock})
	}
	return out, nil
}

func matchingSweepRows(rows []sweepRow, cell sweepCell, pins map[string]string) []sweepRow {
	var out []sweepRow
	for _, row := range rows {
		if row.Bench != cell.Bench.Name || row.Seed != cell.Seed || row.Profile != cell.Profile {
			continue
		}
		if row.Outcome == "not-run" {
			continue
		}
		// A row written before the policy was recorded is a fifo row: that was
		// the only policy then. Everything else must match the cell's policy.
		policy := row.Policy
		if policy == "" {
			policy = "fifo"
		}
		if policy != cellPolicyKey(cell) {
			continue
		}
		if !rowMatchesPins(row, pins) {
			continue
		}
		out = append(out, row)
	}
	return out
}

// freshSweepRows is the rows written after the cell's run started. The sweep
// uses only these to prove completion: a row from an earlier attempt, or from
// another env-only shape with the same world, is not this cell's evidence.
func freshSweepRows(rows []sweepRow, seen map[string]bool) []sweepRow {
	var out []sweepRow
	for _, row := range rows {
		if !seen[row.Path] {
			out = append(out, row)
		}
	}
	return out
}

// rowMatchesPins splits a cell's pins: a cpu.* pin is a rate in the row's
// cpu.model block, every other pin is a knob of the row's world.
func rowMatchesPins(row sweepRow, pins map[string]string) bool {
	world := map[string]string{}
	for name, want := range pins {
		rate, isCPU := strings.CutPrefix(name, "cpu.")
		if !isCPU {
			world[name] = want
			continue
		}
		if rate == "clock" {
			if (want == "1") != row.CPUClock || (want != "0" && want != "1") {
				return false
			}
			continue
		}
		v, ok := row.CPUModel[rate]
		if !ok || valueString(v) != want {
			return false
		}
	}
	return len(world) == 0 || worldMatchesPins(row.World, world)
}

func worldMatchesPins(world map[string]any, pins map[string]string) bool {
	if world == nil {
		return false
	}
	for name, want := range pins {
		v, ok := world[name]
		if !ok {
			v, ok = world[snakeToCamel(name)]
		}
		if !ok || valueString(v) != want {
			return false
		}
	}
	return true
}

func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	for i := range parts {
		if parts[i] == "" {
			continue
		}
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	return strings.Join(parts, "")
}

func valueString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

func sweepCellSummary(rows []sweepRow) string {
	if len(rows) == 0 {
		return ""
	}
	var arms []string
	seen := map[string]bool{}
	for _, row := range rows {
		if !seen[row.Arm] {
			seen[row.Arm] = true
			arms = append(arms, row.Arm)
		}
	}
	return fmt.Sprintf("rows=%d arms=%s", len(rows), strings.Join(arms, ","))
}

func runSweepCell(root, recordRoot, logDir string, cell sweepCell, pins []runner.Pin, env map[string]string, budget string, timeout time.Duration, runRegex string) (int, string, string) {
	args := []string{"tool", "godes", "bench", cell.Bench.Arg,
		"-seed", strconv.FormatInt(cell.Seed, 10),
		"-faults", cell.Profile,
		"-sched", cellPolicy(cell),
		"-record", recordRoot}
	if cell.PCTSteps != 0 {
		args = append(args, "-pct-steps", strconv.FormatUint(uint64(cell.PCTSteps), 10))
	}
	// The child is launched with the resolved pins, never the pin file: replay
	// reconstructs the same DSTPIN from the record, so the launch digest is a
	// function of the world rather than of the file that spelled it.
	for _, p := range pins {
		args = append(args, "-pin", p.Name+"="+p.Value)
	}
	if budget != "" {
		args = append(args, "-budget", budget)
	}
	testTimeout := timeout - 30*time.Second
	if testTimeout < 10*time.Second {
		testTimeout = timeout / 2
	}
	if testTimeout < 5*time.Second {
		testTimeout = 5 * time.Second
	}
	args = append(args, "--", "-run", runRegex, "-timeout", testTimeout.String())

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = root
	cmd.Env = mergeEnv(os.Environ(), env)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := out.String()
	name := fmt.Sprintf("%s-%s-%s-s%d.log", sanitizeToken(cell.Bench.Name), sanitizeToken(shapeLabel(cell)), sanitizeToken(cell.Profile), cell.Seed)
	_ = os.WriteFile(filepath.Join(logDir, name), []byte(text), 0o644)
	note := ""
	if ctx.Err() == context.DeadlineExceeded {
		return 124, text, fmt.Sprintf("the cell did not finish within %s", timeout)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), text, ""
		}
		return 1, text, err.Error()
	}
	return 0, text, note
}

func sweepFailureReason(output string) string {
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "FAIL") {
			continue
		}
		for _, token := range []string{"runner:", "bench:", "seam:", "faults:", "panic:", "context deadline", "timed out", "unknown fault profile", "cannot ", "no simulated endpoint"} {
			if strings.Contains(l, token) {
				if len(l) > 300 {
					l = l[:300]
				}
				return l
			}
		}
	}
	var tail []string
	for _, line := range lines {
		if l := strings.TrimSpace(line); l != "" {
			tail = append(tail, l)
		}
	}
	if len(tail) > 0 {
		last := tail[len(tail)-1]
		if len(last) > 300 {
			last = last[:300]
		}
		return last
	}
	return ""
}

func writeSweepDriverRow(root string, cell sweepCell, reason, output, note string) error {
	base := filepath.Join(root, sanitizeToken(cell.Bench.Name), "driver")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	leaf := fmt.Sprintf("%s-s%d-shape%d", stamp, cell.Seed, cell.ShapeIx+1)
	var dir string
	for n := 1; ; n++ {
		name := leaf
		if n > 1 {
			name = fmt.Sprintf("%s-%d", leaf, n)
		}
		dir = filepath.Join(base, name)
		if err := os.Mkdir(dir, 0o755); err == nil {
			break
		} else if !os.IsExist(err) {
			return err
		}
	}
	var tail []string
	for _, line := range strings.Split(output, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			tail = append(tail, l)
		}
	}
	if len(tail) > 3 {
		tail = tail[len(tail)-3:]
	}
	row := map[string]any{
		"bench":         cell.Bench.Name,
		"seed":          cell.Seed,
		"profile":       cell.Profile,
		"policy":        cellPolicy(cell),
		"shape":         shapeLabel(cell),
		"outcome":       "not-run",
		"driver_note":   noteOrDefault(note),
		"driver_reason": reason,
		"driver_tail":   tail,
		"at":            time.Now().UTC().Format(time.RFC3339),
	}
	return writeJSONFile(filepath.Join(dir, "record.json"), row)
}

func noteOrDefault(note string) string {
	if note != "" {
		return note
	}
	return "the cell produced no record"
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
