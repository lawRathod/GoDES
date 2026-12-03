// repro runs one named experiment from the thesis index: its cells, each with its
// control, and prints the recorded verdict beside the value the thesis reports.
//
// The experiment list is the index in THESIS.md; the cells are in repro_cells.json,
// embedded below and generated from the chapter tables, figures and the prose that
// states each result. A cell is one bench, one world and one seed. `repro -quick`
// takes the first seed of every cell; the default runs every seed the entry lists.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type reproExperiment struct {
	Name    string
	Section string // thesis section, for the printed header
	Claim   string
	Thesis  string // what the thesis reports
	Cells   []reproCell
}

type reproCell struct {
	Experiment string
	Label      string
	Bench      string
	Test       string
	Seeds      []int
	Env        map[string]string
	Pins       []string
	PinFile    []string
	Faults     string
	Budget     string
	Timeout    string
	Record     string
	Expect     map[string]string
	// Skip explains why a cell is not runnable in this checkout.
	Skip    string
	Command string
	// Cluster marks a cell run against a Kubernetes cluster prepared by make
	// setup-cluster. Its Seeds are repetitions, not seeds, and Setup/Command/
	// Cleanup run once per repetition with OUT pointing at that repetition.
	Cluster bool
	Setup   string
	Cleanup string
	// Source names the thesis table, figure or prose statement this cell backs.
	Source string
	// Derived marks a cell reconstructed from a reported aggregate rather than a
	// verbatim catalogue command.
	Derived bool
}

const reproUsage = `godes repro — run a thesis experiment and its controls.

usage:
  godes repro list [--json] [<experiment>]
  godes repro <experiment> [-cells LIST] [-quick] [-seeds 1,2] [-dry-run] [-verbose]

The experiment names are the entries in THESIS.md. A cell is one bench, one world
and one seed; the entry says which cells and seeds the thesis used. Records go to
out/repro/<experiment>/<cell>/.

flags:
  -cells LIST    comma-separated cell labels or globs (list one experiment's cells with
                 godes repro list EXPERIMENT)
  -quick        run only the first seed of every cell
  -seeds LIST    comma-separated seeds, overriding the entry (cluster cells: repetitions)
  -dry-run      print the commands, run nothing
  -verbose      also stream each run's stdout/stderr to the terminal
  -h            this help
`

var reproExperiments = []reproExperiment{
	{
		Name:    "temporal-loop",
		Section: "ch. 6, §6.1, sec:TemporalTimeoutLatch",
		Claim:   "the timeout loop begins between load 0.25 and 0.33 and is certain at 0.60",
		Thesis:  "latch-z060 9/9 stuck; ctrl-base060 all healthy",
	},
	{
		Name:    "temporal-congestion",
		Section: "ch. 6, §6.1, sec:TemporalCongestion",
		Claim:   "world A congests rather than latching when the deadline is above L(s)",
		Thesis:  "backlog grows; goodput 0.93--0.96 of control",
	},
	{
		Name:    "temporal-interventions",
		Section: "ch. 6, §6.1, sec:TemporalInterventions",
		Claim:   "each intervention is judged by whether the same world still latches",
		Thesis:  "one attempt with a zombie downstream recovers at 0.46 but not 0.71; an aware one recovers at both",
	},
	{
		Name:    "temporal-worlds",
		Section: "ch. 6, §6.1, sec:TemporalDownstreamWorlds",
		Claim:   "W1 and W2 do not latch, W3 and W4 do, all at load 0.60",
		Thesis:  "W1/W2 healthy; W3/W4 latch",
	},
	{
		Name:    "temporal-exponent",
		Section: "ch. 6, §6.1, sec:TemporalMechanism",
		Claim:   "the downstream exponent 2, 3 or 4 does not move the loop",
		Thesis:  "at load 0.61 all 9/9 stuck; at 0.20 all recover",
	},
	{
		Name:    "temporal-validation",
		Section: "ch. 6, §6.1, sec:TemporalOutOfSample",
		Claim:   "world N recovers at 1.438/s and holds a backlog at 1.613/s; the cluster repeats the bench",
		Thesis:  "1.438/s recovers; 1.613/s backlog 86--100; cluster rows in k8s/THESIS.md",
	},
	{
		Name:    "temporal-arrivals",
		Section: "ch. 6, §6.1, sec:TemporalArrival",
		Claim:   "the latch survives exponential gaps of the same mean",
		Thesis:  "armed 8/9, 9/9, 9/9 stuck at 0.35/0.45/0.60; controls 0/9, 2/9, 8/9",
	},
	{
		Name:    "temporal-remedies",
		Section: "ch. 6, §6.1, sec:TemporalRemedies",
		Claim:   "the remedies are judged one at a time against the base world",
		Thesis:  "deadline above L(s), slots at the knee, one attempt, and the kill switch each recover",
	},
	{
		Name:    "etcd-first-refusal",
		Section: "ch. 6, §6.2, sec:EtcdTlatch",
		Claim:   "the cost per write and the empty-file size predict the first refusal",
		Thesis:  "384 B per write at 256 B values; 4 120 B at 2 KiB; 3.06 MB file holding 52 kB live",
	},
	{
		Name:    "etcd-latch",
		Section: "ch. 6, §6.2, sec:EtcdLatch",
		Claim:   "after compact, defrag and disarm the released queue re-crosses the quota",
		Thesis:  "writes accepted for 375--379 ms; a 3 s hold refused about 1 200 writes",
	},
	{
		Name:    "etcd-queue-capacity",
		Section: "ch. 6, §6.2, sec:EtcdLatch",
		Claim:   "the step in the released queue is set by the snapshot count",
		Thesis:  "at snapshot 10 the step is at 320 (0/20 at 300, 9/20 at 310, 20/20 from 320); absent at 1 000 and 10 000",
	},
	{
		Name:    "etcd-cycle",
		Section: "ch. 6, §6.2, sec:EtcdMeta",
		Claim:   "a burst leaves the member cycling at 9 and 12 writes/s but not at 6",
		Thesis:  "recovered at 6; cycling at 9 and 12; backlog about 85 and 120",
	},
	{
		Name:    "etcd-interventions",
		Section: "ch. 6, §6.2, sec:EtcdInterventions",
		Claim:   "halving the poll moves the boundary above 12/s; doubling it moves it below 6/s",
		Thesis:  "P = 5 s cycles at 12/s; P = 20 s does not cycle at 6/s",
	},
	{
		Name:    "etcd-replication",
		Section: "ch. 6, §6.2, sec:EtcdCluster",
		Claim:   "three members cycle under the same arrival law",
		Thesis:  "boundary 13.5/s; at 18/s the burst leaves C3 cycling 3/3, backlog > 3 300",
	},
	{
		Name:    "etcd-cluster",
		Section: "ch. 6, §6.2, sec:EtcdCluster",
		Claim:   "world K repeats the cycle on one production-shaped member",
		Thesis:  "93 writes/s, 20 000-write burst, 31 min, boundary 62/s, queue 45 000",
	},
	{
		Name:    "etcd-c3-cluster",
		Section: "ch. 6, §6.2, sec:EtcdCluster",
		Claim:   "world C3 repeats on three Kubernetes members at the cluster's 60 s repair interval",
		Thesis:  "1 276 accepted, 8 340 refused, duty 0.887; bench at 60 s: 1 212 accepted, 0.899",
	},
	{
		Name:    "etcd-arrivals",
		Section: "ch. 6, §6.2, sec:EtcdArrival",
		Claim:   "the refusal law holds under exponential gaps",
		Thesis:  "twenty seeds per quota; within 10 % at 128 KiB and 1 % at 2 MiB",
	},
	{
		Name:    "etcd-remedies",
		Section: "ch. 6, §6.2, sec:EtcdRemedies",
		Claim:   "bounding the released queue below the headroom, shedding, or polling faster removes the cycle",
		Thesis:  "queue 100 held; drop 6/6; halved poll 6/6",
	},
	{
		Name:    "raft-lease",
		Section: "ch. 6, §6.3, sec:ff-raft",
		Claim:   "the leader lease is lost between 254 and 256 ms one-way delay",
		Thesis:  "254 ms serves 50/50; 256 ms serves 1/50 with 8 resignations, contact age 510.0 ms",
	},
	{
		Name:    "temporal-deletion",
		Section: "ch. 6, §6.3, sec:ff-sts",
		Claim:   "the schedule-to-start deadline deletes admitted work during a worker outage",
		Thesis:  "D = 5 s loses 13.4 %; D = 15 s loses 45.2 %; D = 15 s with S2S 5 s loses 4.1 %",
	},
	{
		Name:    "temporal-bystander",
		Section: "ch. 6, §6.3, sec:ff-bystander",
		Claim:   "a heartbeat blackout in two workflows deletes work in the unrelated simple cohort",
		Thesis:  "2/2 heartbeat recovered; simple lost 4/6 in seeds 1,2,6,7,8 and 3/6 in 3,4,5; control 8/8",
	},
	{
		Name:    "tasqueue-lost-job",
		Section: "ch. 6, §6.3, sec:ff-tasqueue",
		Claim:   "a job for an unregistered task is destroyed without a trace",
		Thesis:  "six jobs, five complete, the sixth dispatched with no handler; status stays queued; counters zero",
	},
	{
		Name:    "temporal-no-trigger",
		Section: "ch. 7, sec:syn-seed",
		Claim:   "runs with no trigger stay healthy at the base world's load",
		Thesis:  "ctrl-base060 and ctrl-base070 all healthy over 195 s",
	},
	{
		Name:    "godes-determinism",
		Section: "ch. 7, sec:eval-determinism",
		Claim:   "the same seed repeats its verdicts, and the level each bench claims",
		Thesis:  "verdicts identical; event evidence identical for the benches that claim it; Temporal event counts within 1 %",
	},
	{
		Name:    "godes-cost",
		Section: "ch. 7, sec:eval-cost",
		Claim:   "a run costs what it computes, not the simulated time it spans",
		Thesis:  "1 000 s etcd cell under a minute; 195 s Temporal in tens of seconds; 690 s in a few minutes",
	},
}

//go:embed repro_cells.json
var reproCellsJSON []byte

func init() {
	var cells []reproCell
	if err := json.Unmarshal(reproCellsJSON, &cells); err != nil {
		panic("repro: embedded cell manifest: " + err.Error())
	}
	by := make(map[string][]reproCell, len(reproExperiments))
	for _, c := range cells {
		by[c.Experiment] = append(by[c.Experiment], c)
	}
	for i := range reproExperiments {
		reproExperiments[i].Cells = by[reproExperiments[i].Name]
	}
}

type reproOptions struct {
	Cells   []string
	Quick   bool
	Seeds   []int
	DryRun  bool
	Verbose bool
}

func reproCommand(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, reproUsage)
		return nil
	}
	if args[0] == "list" {
		return reproList(args[1:])
	}
	exp, ok := findRepro(args[0])
	if !ok {
		return fmt.Errorf("repro: no experiment %q (see `godes repro list`)", args[0])
	}
	var opts reproOptions
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "-quick":
			opts.Quick = true
		case "-dry-run":
			opts.DryRun = true
		case "-verbose":
			opts.Verbose = true
		case "-h", "--help":
			fmt.Print(reproUsage)
			return nil
		case "-cells":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return errors.New("repro: -cells needs a list (see `godes repro list <experiment>`)")
			}
			i++
			cells, err := parseCellPatterns(args[i])
			if err != nil {
				return err
			}
			opts.Cells = cells
		case "-seeds":
			if i+1 >= len(args) {
				return errors.New("repro: -seeds needs a list")
			}
			i++
			seeds, err := parseSeeds(args[i])
			if err != nil {
				return err
			}
			opts.Seeds = seeds
		default:
			return fmt.Errorf("repro: unknown flag %q", args[i])
		}
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	return runRepro(root, exp, opts)
}

func reproList(args []string) error {
	jsonOut := false
	var name string
	for _, a := range args {
		switch {
		case a == "--json":
			jsonOut = true
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("repro: unknown flag %q", a)
		case name == "":
			name = a
		default:
			return errors.New("repro: list takes at most one experiment")
		}
	}
	if name != "" {
		exp, ok := findRepro(name)
		if !ok {
			return fmt.Errorf("repro: no experiment %q (see `godes repro list`)", name)
		}
		if jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(exp)
		}
		printCellList(exp)
		return nil
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(reproExperiments)
	}
	fmt.Printf("%-24s %-32s %s\n", "EXPERIMENT", "SECTION", "CLAIM")
	for _, e := range reproExperiments {
		fmt.Printf("%-24s %-32s %s\n", e.Name, e.Section, e.Claim)
	}
	return nil
}

func envPrefix(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(shellValue(env[k]))
		b.WriteByte(' ')
	}
	return b.String()
}

func shellValue(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			strings.ContainsRune("_-./:@%,+=~", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func printCellList(exp reproExperiment) {
	fmt.Printf("%s — %d cell(s)\n", exp.Name, len(exp.Cells))
	fmt.Printf("%-32s %-14s %s\n", "CELL", "SEEDS/REPS", "KIND")
	for _, c := range exp.Cells {
		kind := "bench"
		if c.Cluster {
			kind = "cluster"
		}
		if c.Skip != "" {
			if c.Cluster {
				kind = "cluster; SKIP: " + c.Skip
			} else {
				kind = "SKIP: " + c.Skip
			}
		}
		fmt.Printf("%-32s %-14s %s\n", c.Label, formatSeeds(c.Seeds), kind)
	}
}

func formatSeeds(seeds []int) string {
	if len(seeds) == 0 {
		return "-"
	}
	if len(seeds) == 1 {
		return strconv.Itoa(seeds[0])
	}
	contiguous := true
	for i := 1; i < len(seeds); i++ {
		if seeds[i] != seeds[i-1]+1 {
			contiguous = false
			break
		}
	}
	if contiguous {
		return fmt.Sprintf("%d-%d", seeds[0], seeds[len(seeds)-1])
	}
	parts := make([]string, len(seeds))
	for i, n := range seeds {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func parseCellPatterns(s string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errors.New("repro: -cells is empty")
	}
	return out, nil
}

func selectCells(exp reproExperiment, patterns []string) ([]reproCell, error) {
	if len(patterns) == 0 {
		return exp.Cells, nil
	}
	labels := make([]string, len(exp.Cells))
	for i, c := range exp.Cells {
		labels[i] = c.Label
	}
	selected := make([]bool, len(exp.Cells))
	for _, pattern := range patterns {
		found := false
		for i, c := range exp.Cells {
			ok, err := path.Match(pattern, c.Label)
			if err != nil {
				return nil, fmt.Errorf("repro: bad -cells pattern %q: %w", pattern, err)
			}
			if ok {
				selected[i] = true
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("repro: -cells %q matches no cell in %s; cells: %s",
				pattern, exp.Name, strings.Join(labels, ", "))
		}
	}
	out := make([]reproCell, 0, len(exp.Cells))
	for i, c := range exp.Cells {
		if selected[i] {
			out = append(out, c)
		}
	}
	return out, nil
}

func findRepro(name string) (reproExperiment, bool) {
	for _, e := range reproExperiments {
		if e.Name == name {
			return e, true
		}
	}
	return reproExperiment{}, false
}

func parseSeeds(s string) ([]int, error) {
	var out []int
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("repro: seed %q is not a positive integer", p)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, errors.New("repro: -seeds is empty")
	}
	sort.Ints(out)
	return out, nil
}

const (
	clusterMarkerNS = "faultlab-observability" // created by k8s/namespaces.yaml
	clusterMarker   = "godes-setup"
	clusterHint     = "run make setup-cluster with kubectl pointed at the cluster"
)

func runRepro(root string, exp reproExperiment, opts reproOptions) error {
	return runReproTo(os.Stdout, root, exp, opts)
}

func runReproTo(w io.Writer, root string, exp reproExperiment, opts reproOptions) error {
	cells, err := selectCells(exp, opts.Cells)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "== %s — %s\n", exp.Name, exp.Claim)
	fmt.Fprintf(w, "thesis: %s\n", exp.Thesis)

	var clusterCtx string
	var clusterErr error
	hasCluster := false
	for _, cell := range cells {
		if cell.Cluster && cell.Skip == "" {
			hasCluster = true
			break
		}
	}
	if hasCluster && opts.DryRun {
		fmt.Fprintln(w, "cluster: (dry run; gate not checked)")
	}
	if hasCluster && !opts.DryRun {
		clusterCtx, clusterErr = checkCluster()
		if clusterErr == nil {
			fmt.Fprintf(w, "cluster: %s (prepared by GoDES)\n", clusterCtx)
		}
	}

	var failures int
	var ran, skipped int
	stamp := time.Now().UTC().Format("20060102T150405Z")
	for _, cell := range cells {
		if cell.Cluster {
			if cell.Skip != "" {
				fmt.Fprintf(w, "-- %s: SKIP (%s)\n", cell.Label, cell.Skip)
				skipped++
				continue
			}
			reps := clusterReps(cell, opts)
			if !opts.DryRun && clusterErr != nil {
				fmt.Fprintf(w, "-- %s: SKIP (needs a Kubernetes cluster: %v; %s)\n", cell.Label, clusterErr, clusterHint)
				skipped++
				continue
			}
			r, f := runClusterCell(w, root, exp, cell, reps, stamp, opts.DryRun, opts.Verbose)
			if r > 0 {
				ran++
			}
			failures += f
			continue
		}
		if cell.Skip != "" {
			fmt.Fprintf(w, "-- %s: SKIP (%s)\n", cell.Label, cell.Skip)
			skipped++
			continue
		}
		if cell.Command != "" {
			if opts.DryRun {
				fmt.Fprintf(w, "-- %s: sh -c %q\n", cell.Label, cell.Command)
				continue
			}
			if err := runReproCommand(root, cell); err != nil {
				fmt.Fprintf(w, "-- %s: FAIL (%v)\n", cell.Label, err)
				failures++
				continue
			}
			ran++
			continue
		}
		seeds := cell.Seeds
		if len(opts.Seeds) > 0 {
			seeds = opts.Seeds
		} else if opts.Quick && len(seeds) > 1 {
			seeds = seeds[:1]
		}
		if len(seeds) == 0 {
			seeds = []int{1}
		}
		cellRan := false
		cellFailed := false
		counts := map[string][]string{}
		for _, seed := range seeds {
			record := cell.Record
			if record == "" {
				record = filepath.Join("out", "repro", exp.Name, slug(cell.Label))
			}
			args := benchArgs(cell, seed, record)
			if opts.DryRun {
				fmt.Fprintf(w, "-- %s seed %d: %sgo %s\n", cell.Label, seed, envPrefix(cell.Env), strings.Join(args, " "))
				continue
			}
			fmt.Fprintf(w, "-- %s seed %d\n", cell.Label, seed)
			started := time.Now()
			logPath, _ := runReproBenchLogged(root, cell, args, record, seed, started, opts.Verbose)
			if logPath != "" {
				fmt.Fprintf(w, "   log=%s\n", relTo(root, logPath))
			}
			cellRan = true
			if err := printRecordSummary(w, root, record, seed, started, cell.Expect, counts); err != nil {
				fmt.Fprintf(w, "   FAIL: %v\n", err)
				printLogTail(w, logPath, 20)
				failures++
				cellFailed = true
			}
		}
		if cellRan {
			ran++
			if !cellFailed {
				if err := printCellCounts(w, cell.Expect, counts); err != nil {
					fmt.Fprintf(w, "   FAIL: %v\n", err)
					failures++
				}
			}
		}
	}
	fmt.Fprintf(w, "== %s: %d of %d cell(s) selected, %d ran, %d skipped, %d failure(s)\n",
		exp.Name, len(cells), len(exp.Cells), ran, skipped, failures)
	if failures > 0 {
		return fmt.Errorf("repro: %s had %d failure(s)", exp.Name, failures)
	}
	return nil
}

// checkCluster answers the three gate questions: kubectl is installed, the
// current context answers, and make setup-cluster left its marker.
func checkCluster() (string, error) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		return "", errors.New("kubectl is not on PATH")
	}
	out, err := kubectlOutput(15*time.Second, "config", "current-context")
	if err != nil {
		return "", fmt.Errorf("kubectl config current-context failed")
	}
	ctx := strings.TrimSpace(out)
	if ctx == "" {
		return "", errors.New("kubectl has no current context")
	}
	if _, err := kubectlOutput(15*time.Second, "cluster-info"); err != nil {
		return "", fmt.Errorf("kubectl cluster-info failed for context %s", ctx)
	}
	if _, err := kubectlOutput(15*time.Second, "-n", clusterMarkerNS, "get", "configmap", clusterMarker, "-o", "name"); err != nil {
		return "", fmt.Errorf("%s ConfigMap not found in %s", clusterMarker, clusterMarkerNS)
	}
	return ctx, nil
}

func kubectlOutput(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "kubectl", args...).Output()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("timeout after %s", timeout)
	}
	return string(out), err
}

func clusterReps(cell reproCell, opts reproOptions) []int {
	reps := cell.Seeds
	if len(opts.Seeds) > 0 {
		reps = opts.Seeds
	} else if opts.Quick && len(reps) > 1 {
		reps = reps[:1]
	}
	if len(reps) == 0 {
		reps = []int{1}
	}
	return reps
}

func runClusterCell(w io.Writer, root string, exp reproExperiment, cell reproCell, reps []int, stamp string, dry, verbose bool) (ran, failed int) {
	timeout := reproTimeout(cell.Timeout)
	for _, rep := range reps {
		dir := filepath.Join(root, "out", "repro", exp.Name, slug(cell.Label), fmt.Sprintf("%s-r%d", stamp, rep))
		if dry {
			fmt.Fprintf(w, "-- %s repetition %d\n", cell.Label, rep)
			fmt.Fprintf(w, "   output: %s\n", relTo(root, dir))
			fmt.Fprintf(w, "   thesis: %s\n", exp.Thesis)
			printClusterStep(w, "setup", cell.Setup, dir, rep, nil)
			printClusterStep(w, "run", cell.Command, dir, rep, cell.Env)
			printClusterStep(w, "cleanup", cell.Cleanup, dir, rep, nil)
			continue
		}
		fmt.Fprintf(w, "-- %s repetition %d\n", cell.Label, rep)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(w, "   FAIL: create output: %v\n", err)
			failed++
			continue
		}
		if cell.Setup != "" {
			setupLog := filepath.Join(dir, "setup.log")
			if err := runClusterStep(w, root, dir, rep, cell.Setup, "setup.log", nil, 15*time.Minute, false); err != nil {
				fmt.Fprintf(w, "   log=%s\n", relTo(root, setupLog))
				fmt.Fprintf(w, "   FAIL setup: %v\n", err)
				printLogTail(w, setupLog, 20)
				failed++
				if cerr := runClusterCleanup(w, root, dir, rep, cell.Cleanup); cerr != nil {
					cleanupLog := filepath.Join(dir, "cleanup.log")
					fmt.Fprintf(w, "   log=%s\n", relTo(root, cleanupLog))
					fmt.Fprintf(w, "   FAIL cleanup: %v\n", cerr)
					printLogTail(w, cleanupLog, 20)
					failed++
				}
				continue
			}
		}
		runLog := filepath.Join(dir, "run.log")
		runErr := runClusterStep(w, root, dir, rep, cell.Command, "run.log", cell.Env, timeout, verbose)
		fmt.Fprintf(w, "   log=%s\n", relTo(root, runLog))
		// Cleanup always runs: the raft cells delete the scenario namespace, which removes a
		// lease-25 StatefulSet patched by setup; the next setup applies the committed manifest.
		cleanupErr := runClusterCleanup(w, root, dir, rep, cell.Cleanup)
		if runErr != nil {
			fmt.Fprintf(w, "   FAIL: %v\n", runErr)
			printLogTail(w, runLog, 20)
			failed++
		} else {
			ran++
		}
		if cleanupErr != nil {
			cleanupLog := filepath.Join(dir, "cleanup.log")
			fmt.Fprintf(w, "   log=%s\n", relTo(root, cleanupLog))
			fmt.Fprintf(w, "   FAIL cleanup: %v\n", cleanupErr)
			printLogTail(w, cleanupLog, 20)
			failed++
		}
		if out := clusterOutcome(dir); out != "" {
			fmt.Fprintf(w, "   outcome: %s\n", out)
		}
	}
	return ran, failed
}

func runClusterCleanup(w io.Writer, root, dir string, rep int, script string) error {
	if script == "" {
		return nil
	}
	return runClusterStep(w, root, dir, rep, script, "cleanup.log", nil, 10*time.Minute, false)
}

func runClusterStep(w io.Writer, root, dir string, rep int, script, logName string, env map[string]string, timeout time.Duration, console bool) error {
	f, err := os.Create(filepath.Join(dir, logName))
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Dir = root
	runEnv := make(map[string]string, len(env)+2)
	for k, v := range env {
		runEnv[k] = v
	}
	runEnv["OUT"] = dir
	runEnv["REP"] = strconv.Itoa(rep)
	cmd.Env = mergeEnv(os.Environ(), runEnv)
	sink := io.Writer(f)
	if console {
		sink = &lockedWriter{w: io.MultiWriter(w, f)}
	}
	cmd.Stdout, cmd.Stderr = sink, sink
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("timeout after %s", timeout)
	}
	return err
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func printClusterStep(w io.Writer, name, script, dir string, rep int, env map[string]string) {
	if strings.TrimSpace(script) == "" {
		return
	}
	fmt.Fprintf(w, "   %s (%sOUT=%s REP=%d):\n", name, envPrefix(env), dir, rep)
	for _, line := range strings.Split(strings.TrimRight(script, "\n"), "\n") {
		fmt.Fprintf(w, "     %s\n", line)
	}
}

func reproTimeout(s string) time.Duration {
	if s == "" {
		return 10 * time.Minute
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 10 * time.Minute
	}
	return d
}

func relTo(root, path string) string {
	if r, err := filepath.Rel(root, path); err == nil {
		return r
	}
	return path
}

func clusterOutcome(dir string) string {
	for _, name := range []string{"run.log", "driver.log"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var firstAlarm, last string
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "BUCKET ") && strings.Contains(line, "alarm=true") && firstAlarm == "" {
				firstAlarm = line
			}
			for _, prefix := range []string{"ZOMBIE_RESULT", "S2S_RESULT", "LOAD ", "DONE ", "FINDING ", "SUMMARY ", "STORM ", "PHASE ", "ARM "} {
				if strings.HasPrefix(line, prefix) {
					last = line
				}
			}
		}
		if firstAlarm != "" {
			return firstAlarm
		}
		if last != "" {
			return last
		}
	}
	return ""
}

func benchArgs(cell reproCell, seed int, record string) []string {
	args := []string{"tool", "godes", "bench", cell.Bench, "-seed", strconv.Itoa(seed)}
	if cell.Faults != "" {
		args = append(args, "-faults", cell.Faults)
	}
	if cell.Budget != "" {
		args = append(args, "-budget", cell.Budget)
	}
	for _, p := range cell.Pins {
		args = append(args, "-pin", p)
	}
	for _, p := range cell.PinFile {
		args = append(args, "-pinfile", p)
	}
	args = append(args, "-record", record)
	test := cell.Test
	if test == "" {
		test = "^TestBench$"
	}
	timeout := cell.Timeout
	if timeout == "" {
		timeout = "10m"
	}
	args = append(args, "--", "-run", test, "-timeout", timeout)
	return args
}

func runReproBenchLogged(root string, cell reproCell, args []string, record string, seed int, started time.Time, verbose bool) (string, error) {
	base := record
	if !filepath.IsAbs(base) {
		base = filepath.Join(root, base)
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(base, ".run-*.log")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = mergeEnv(os.Environ(), cell.Env)
	cmd.Stdin = os.Stdin
	sink := io.Writer(tmp)
	if verbose {
		sink = &lockedWriter{w: io.MultiWriter(os.Stdout, tmp)}
	}
	cmd.Stdout, cmd.Stderr = sink, sink
	runErr := run(cmd)
	if err := tmp.Close(); err != nil && runErr == nil {
		runErr = err
	}

	dest := tmpName
	if path, err := latestRecord(root, record, seed, started); err == nil {
		dest = filepath.Join(filepath.Dir(path), "run.log")
	} else if dir, err := os.MkdirTemp(base, fmt.Sprintf("%s-s%d-failed-*", started.UTC().Format("20060102T150405Z"), seed)); err == nil {
		dest = filepath.Join(dir, "run.log")
	}
	if dest != tmpName {
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err == nil {
			if err := os.Rename(tmpName, dest); err != nil {
				dest = tmpName
			}
		} else {
			dest = tmpName
		}
	}
	return dest, runErr
}

func printLogTail(w io.Writer, path string, n int) {
	if path == "" {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	text := strings.TrimRight(string(b), "\n")
	if text == "" {
		return
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	fmt.Fprintf(w, "   last %d line(s) of the log:\n", len(lines))
	for _, line := range lines {
		fmt.Fprintf(w, "   | %s\n", line)
	}
}

func runReproCommand(root string, cell reproCell) error {
	cmd := exec.Command("sh", "-c", cell.Command)
	cmd.Dir = root
	cmd.Env = mergeEnv(os.Environ(), cell.Env)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return run(cmd)
}

type recordVerdict struct {
	Outcome string  `json:"outcome"`
	Arm     string  `json:"arm"`
	WallMS  float64 `json:"wall_ms"`
	Checks  []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"checks"`
}

type expectSpec struct {
	state string
	want  int
	total int
	count bool
}

func parseExpect(v string) expectSpec {
	f := strings.Fields(v)
	if len(f) == 2 && strings.Contains(f[1], "/") {
		var a, b int
		if _, err := fmt.Sscanf(f[1], "%d/%d", &a, &b); err == nil {
			return expectSpec{state: f[0], want: a, total: b, count: true}
		}
	}
	if len(f) == 1 {
		return expectSpec{state: f[0]}
	}
	return expectSpec{state: v}
}

func expectationsForArm(expect map[string]string, arm string) map[string]string {
	if arm != "control" {
		return expect
	}
	out := make(map[string]string, len(expect))
	for name, v := range expect {
		if parseExpect(v).state == "FAIL" {
			out[name] = "PASS"
			continue
		}
		out[name] = v
	}
	return out
}

// evaluateStates applies the cell expectation to one record. Count expectations
// are returned for the cell-level check instead of being judged per seed.
func evaluateStates(states map[string]string, expect map[string]string) ([]string, map[string]string) {
	var problems []string
	counts := map[string]string{}
	names := make([]string, 0, len(expect))
	for name := range expect {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sp := parseExpect(expect[name])
		got, ok := states[name]
		if !ok {
			got = "MISSING"
		}
		switch {
		case sp.state == "ANY":
			continue
		case sp.count:
			counts[name] = got
		case got != sp.state:
			problems = append(problems, fmt.Sprintf("%s: expected %s, got %s", name, sp.state, got))
		}
	}
	for name, state := range states {
		if state != "FAIL" {
			continue
		}
		if _, named := expect[name]; !named {
			problems = append(problems, fmt.Sprintf("%s: unexpected FAIL", name))
		}
	}
	sort.Strings(problems)
	return problems, counts
}

func printRecordSummary(w io.Writer, root, record string, seed int, since time.Time, expect map[string]string, counts map[string][]string) error {
	path, err := latestRecord(root, record, seed, since)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var r recordVerdict
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var pass, fail, na int
	states := map[string]string{}
	for _, c := range r.Checks {
		states[c.Name] = c.State
		switch c.State {
		case "PASS":
			pass++
		case "FAIL":
			fail++
		case "NA":
			na++
		}
	}
	fmt.Fprintf(w, "   outcome=%s checks=%d pass, %d fail, %d na wall_ms=%.0f\n", r.Outcome, pass, fail, na, r.WallMS)
	fmt.Fprintf(w, "   record=%s\n", path)
	problems, got := evaluateStates(states, expectationsForArm(expect, r.Arm))
	for name, state := range got {
		if counts != nil {
			counts[name] = append(counts[name], state)
		}
		fmt.Fprintf(w, "   %s=%s\n", name, state)
	}
	if len(problems) > 0 {
		msg := "not reproduced (" + strings.Join(problems, ", ") + ")"
		fmt.Fprintf(w, "   %s\n", msg)
		return errors.New(msg)
	}
	if len(got) == 0 {
		fmt.Fprintln(w, "   reproduced")
	}
	if r.Outcome != "ran" {
		return fmt.Errorf("outcome is %q", r.Outcome)
	}
	return nil
}

func printCellCounts(w io.Writer, expect map[string]string, counts map[string][]string) error {
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sp := parseExpect(expect[name])
		states := counts[name]
		fails := 0
		for _, st := range states {
			if st == "FAIL" {
				fails++
			}
		}
		word := name
		if name == "system_drained" {
			word = "stuck"
		}
		if len(states) < sp.total {
			fmt.Fprintf(w, "   partial: %d/%d seeds, %d/%d %s (thesis %d/%d)\n", len(states), sp.total, fails, sp.total, word, sp.want, sp.total)
			continue
		}
		if fails == sp.want {
			fmt.Fprintf(w, "   reproduced (%d/%d %s, thesis %d/%d)\n", fails, sp.total, word, sp.want, sp.total)
			continue
		}
		fmt.Fprintf(w, "   not reproduced (%d/%d, thesis %d/%d)\n", fails, sp.total, sp.want, sp.total)
		return fmt.Errorf("%s: %d/%d, thesis %d/%d", name, fails, sp.total, sp.want, sp.total)
	}
	return nil
}

func latestRecord(root, base string, seed int, since time.Time) (string, error) {
	dir := base
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*", "*", "record.json"))
	if err != nil {
		return "", fmt.Errorf("find record under %s: %w", dir, err)
	}
	suffix := fmt.Sprintf("-s%d", seed)
	// The harness writes the primary run as ...-s<seed> and the companion
	// (second arm) as ...-s<seed>-N. Judge the primary, never the companion.
	var primary, companion string
	var primaryAt, companionAt time.Time
	for _, path := range paths {
		dirName := filepath.Base(filepath.Dir(path))
		isPrimary := strings.HasSuffix(dirName, suffix)
		isCompanion := !isPrimary && strings.Contains(dirName, suffix+"-")
		if !isPrimary && !isCompanion {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if info.ModTime().Before(since) {
			continue
		}
		if isPrimary && info.ModTime().After(primaryAt) {
			primary, primaryAt = path, info.ModTime()
		}
		if isCompanion && info.ModTime().After(companionAt) {
			companion, companionAt = path, info.ModTime()
		}
	}
	if primary != "" {
		return primary, nil
	}
	if companion != "" {
		return "", fmt.Errorf("no primary record for seed %d under %s (only companion %s)", seed, dir, filepath.Base(filepath.Dir(companion)))
	}
	return "", fmt.Errorf("no record for seed %d under %s", seed, dir)
}

func slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
