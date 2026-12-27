package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

const usage = `godes — run one GoDES cell, or the tools around it.

usage:
  godes bench list [--json]
  godes bench run <bench|dir> [flags] [-- go-test-flags]
  godes bench check <bench|dir> [--run] [-faults PROFILE] [-- go-test-flags]
  godes bench build [<bench|dir>] [--full]
  godes bench determinism <bench|dir> [-n N] [-seeds LIST] [-run REGEX] [-budget DUR] [-record DIR]
  godes test <package> [flags] [go test flags]
  godes view <record.json|run dir|sweep root> [-control <record.json>] [-o out.html] [-axis NAME]
  godes replay <record.json>
  godes shrink <record.json> [-o DIR] [-max-runs N] [-v]
  godes branch <record.json> -at N [-salt HEX] [-o DIR]
  godes record check [<root>] [--strict]
  godes sweep -spec FILE | -bench B[,B] -seeds RANGE -record ROOT [flags]
  godes overlay gen [-goroot DIR]
  godes overlay verify
  godes xsys copy -version V [-dir DIR] [-check]
  godes profiles [flags]
  godes calibrate [-record DIR] [-trials N]
  godes docs

bench run flags:
  -seed N              DSTSEED (a seed is one world)
  -faults PROFILE      DSTFAULTS (quiet|degraded|adversarial|slowlink|...)
  -sched POLICY        DSTSCHED (fifo|seeded|lifo|priority|randprio:K|pct:d; default fifo)
  -pct-steps N         pct:d's k-step budget (DSTPCTSTEPS); required for pct:d
  -pin K=V             force one world knob; repeatable (runner-pin benches)
                       cpu.dispatch_ps, cpu.syscall_ps, cpu.byte_ps and cpu.message_ps
                       set the CPU ledger's rates for the run instead;
                       cpu.clock=1 makes charged CPU advance virtual time;
                       vfs.fsync_mean_ms=N gives every fsync on a mounted disk a
                       seeded exponential latency with mean N milliseconds (off by default)
  -pinfile FILE        a named world; repeatable, -pin wins
  -pins                ask the bench to list its pinnable knobs (DSTPINS=1)
  -arms                ask the bench to list the arms it would run (DSTARMS=1)
  -budget DUR          wall-clock budget for the cell (DSTBUDGET)
  -record DIR          write records under DIR (one per arm and seed)
  -strict              fail the run on a raw syscall the seam does not virtualise
  -cover PKG           coverage arm; one profile under out/cov
  -h                   this help

The world comes from -pin/-pinfile on benches whose config is runner-pinned. Temporal has its
own pins and reads TEMPORAL_PINS instead; -pin does not reach it.

examples:
  # quiet smoke: one drawn world, no fault
  go tool godes bench etcd -seed 1

  # any package directory with a TestBench works too, in this checkout or another module
  go tool godes bench ./examples/kvstore -seed 1

  # Temporal: the workload and trigger are TEMPORAL_PINS, not -pin
  TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -- -run '^TestBenchZombie$'

  # etcd: the embedded member on the simulated network
  go tool godes bench etcd -pinfile bench/etcd/pins/thesis-duty.pins -pin rate=180

  # check both build arms before running anything, then one real quiet cell
  go tool godes bench check etcd --run

  # the same cell in separate processes; every record digest must agree
  go tool godes bench determinism ./examples/kvstore -n 5

  # a declared sweep: seeds x faults x pins, resumable, one record per run
  go tool godes sweep -spec bench/etcd/experiments/metastable/t1-2mib.json

  # validate the rows a run left behind
  go tool godes record check out

  # draw a run, with its quiet control faintly underneath
  go tool godes view out/etcd/quiet/20260101T000000Z-s1 -control out/etcd/control/20260101T000001Z-s1

  # draw a whole sweep as an outcome atlas (one axis x seed)
  go tool godes view out/showcase/etcd-burst-atlas

  # shrink a failing armed record to the smallest schedule that still fails
  go tool godes shrink out/etcd/partition/20260101T000000Z-s1/record.json
`

type benchSpec struct {
	Name      string `json:"name"`
	Dir       string `json:"dir"`
	QuietTags string `json:"quietTags"`
	FaultTags string `json:"faultTags"`
	Toolchain string `json:"toolchain"` // host
	// Env lists the host names the bench declares in Bench.Env. godes bench
	// starts the test process from an empty environment and passes only these
	// and the launch names, so a shell's unrelated variables cannot reach the
	// pre-bubble heap or the run.
	Env []string `json:"env,omitempty"`
}

// temporalBenchEnv mirrors bench/temporal's Bench.Env. It is the allowlist for
// the temporal registrations; go test builds for other targets still use their
// own declaration and the launch names.
var temporalBenchEnv = []string{
	"TEMPORAL_ARRIVAL", "TEMPORAL_BUDGET_MS", "TEMPORAL_DRAIN_MS",
	"TEMPORAL_DUMP_HISTORY", "TEMPORAL_DUMP_METRICS", "TEMPORAL_DUMP_OPENERS",
	"TEMPORAL_PINS", "TEMPORAL_R5_EXPECT", "TEMPORAL_RUN_MS",
	"TEMPORAL_SAMPLE_MS", "TEMPORAL_STORE_SETTLE_MS", "TEMPORAL_ZOMBIE_EXP",
}

var benches = []benchSpec{
	{Name: "etcd", Dir: "bench/etcd", QuietTags: "dstseam,dstfault", FaultTags: "dstseam,dstfault", Toolchain: "host"},
	// The etcd v3.6.1 multi-endpoint watch bench and its v3.6.2 control. Both
	// declare node/transport faults in NodeFaults selected by ETCDWATCH_FAULTS,
	// so the fault seam is present even in the quiet arm.
	{Name: "etcdwatch", Dir: "bench/etcdwatch", QuietTags: "dstseam,dstfault", FaultTags: "dstseam,dstfault", Toolchain: "host", Env: []string{"ETCDWATCH_FAULTS"}},
	{Name: "etcdwatch-fixed", Dir: "bench/etcdwatch/fixed", QuietTags: "dstseam,dstfault", FaultTags: "dstseam,dstfault", Toolchain: "host", Env: []string{"ETCDWATCH_FAULTS"}},
	// The tutorial example declares node faults for its clock and crash cells,
	// so even a quiet profile needs the fault seam to run those cells.
	{Name: "kvstore", Dir: "examples/kvstore", QuietTags: "dstseam,dstfault", FaultTags: "dstseam,dstfault", Toolchain: "host",
		Env: []string{"KVSTORE_FAULT"}},
	{Name: "temporal", Dir: "bench/temporal", QuietTags: "integration,dstseam", FaultTags: "integration,dstseam,dstfault", Toolchain: "host", Env: temporalBenchEnv},
	// temporal-faults is the same bench, built with the fault seam even for a
	// quiet profile. A node fault is declared by the bench (NodeFaults), not by
	// a profile name, so a cell that schedules one cannot run through the
	// ordinary quiet tags. The ordinary temporal entry keeps the exact tags its
	// record golden was made with.
	{Name: "temporal-faults", Dir: "bench/temporal", QuietTags: "integration,dstseam,dstfault", FaultTags: "integration,dstseam,dstfault", Toolchain: "host", Env: temporalBenchEnv},
	// stdmalloc makes CockroachDB's pkg/server/status use the Go allocator
	// instead of its cgo jemalloc binding (built only by CockroachDB's Bazel
	// build). untested_go_version allows github.com/cockroachdb/swiss, whose
	// runtime map-hasher file is gated to Go below 1.27 while Go 1.27.4's
	// abi.MapType still has the prefix it reads.
	{Name: "cockroach", Dir: "bench/cockroach", QuietTags: "dstseam,stdmalloc,untested_go_version", FaultTags: "dstseam,dstfault,stdmalloc,untested_go_version", Toolchain: "host"},
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "bench":
		err = benchCommand(os.Args[2:])
	case "test":
		err = testCommand(os.Args[2:])
	case "view":
		err = viewCommand(os.Args[2:])
	case "replay":
		err = replayCommand(os.Args[2:])
	case "shrink":
		err = shrinkCommand(os.Args[2:])
	case "branch":
		err = branchCommand(os.Args[2:])
	case "record":
		err = recordCommand(os.Args[2:])
	case "sweep":
		err = sweepCommand(os.Args[2:])
	case "overlay":
		err = overlayCommand(os.Args[2:])
	case "xsys":
		err = xsysCommand(os.Args[2:])
	case "profiles":
		err = profilesCommand(os.Args[2:])
	case "docs":
		err = docsCommand(os.Args[2:])
	case "calibrate":
		err = calibrateCommand(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "godes: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "godes: %v\n", err)
		os.Exit(exitCode(err))
	}
}

func xsysCommand(args []string) error {
	if len(args) == 0 || args[0] != "copy" {
		return errors.New("xsys: want copy (see godes xsys copy -h)")
	}
	return xsysCopyCommand(args[1:])
}

func benchCommand(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("bench: want list, run or check")
	}
	switch args[0] {
	case "list":
		return benchList(args[1:])
	case "run":
		return benchRun(args[1:])
	case "check":
		return benchCheck(args[1:])
	case "build":
		return benchBuild(args[1:])
	case "determinism":
		return benchDeterminism(args[1:])
	default:
		// `godes bench etcd` is the common form; `godes bench run etcd` is the explicit one.
		return benchRun(args)
	}
}

func findBench(name string) (benchSpec, bool) {
	for _, b := range benches {
		if b.Name == name {
			return b, true
		}
	}
	return benchSpec{}, false
}

func benchList(args []string) error {
	jsonOut := false
	for _, a := range args {
		if a == "--json" {
			jsonOut = true
		}
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(benches)
	}
	fmt.Printf("%-16s %-24s %-22s %-22s %-8s\n", "BENCH", "DIR", "QUIET TAGS", "FAULT TAGS", "TOOLCHAIN")
	for _, b := range benches {
		quiet, fault := b.QuietTags, b.FaultTags
		if quiet == "" {
			quiet = "-"
		}
		if fault == "" {
			fault = "-"
		}
		fmt.Printf("%-16s %-24s %-22s %-22s %-8s\n", b.Name, b.Dir, quiet, fault, b.Toolchain)
	}
	fmt.Println("\nAny package directory with a TestBench works too: go tool godes bench ./path/to/bench -seed 1")
	return nil
}

// multiFlag is a repeatable string flag, used by -pin and -pinfile.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// benchTarget is a resolved first argument: a registered bench or a package directory.
type benchTarget struct {
	spec benchSpec
	dir  string // absolute package directory; empty for a registered bench
	path bool
}

// resolveBenchTarget classifies the bench argument. A registered name wins over a directory with
// the same name. Otherwise the argument is a path when it is an existing directory or when it
// starts with ./, ../ or /; the prefixes count even when the directory is missing, so a typo gets
// "no directory" rather than "unknown bench".
func resolveBenchTarget(arg string) (benchTarget, error) {
	if spec, ok := findBench(arg); ok {
		return benchTarget{spec: spec}, nil
	}
	if !isPathArg(arg) {
		return benchTarget{}, fmt.Errorf("bench run: unknown bench %q (try `godes bench list`, or pass a directory such as ./mybench)", arg)
	}
	dir, err := filepath.Abs(arg)
	if err != nil {
		return benchTarget{}, fmt.Errorf("bench run: resolve path %q: %w", arg, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return benchTarget{}, fmt.Errorf("bench run: no directory at %s: %w", dir, err)
	}
	if !info.IsDir() {
		return benchTarget{}, fmt.Errorf("bench run: %s is a file, not a directory; pass the package directory that holds TestBench", dir)
	}
	return benchTarget{
		spec: benchSpec{Name: filepath.Base(dir), QuietTags: "dstseam", FaultTags: "dstseam,dstfault", Toolchain: "host"},
		dir:  dir,
		path: true,
	}, nil
}

func isPathArg(arg string) bool {
	if strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../") || filepath.IsAbs(arg) {
		return true
	}
	info, err := os.Stat(arg)
	return err == nil && info.IsDir()
}

// takePositional pulls a leading non-flag argument out of args, so a command
// accepts both "cmd target -flag" and "cmd -flag target".
func takePositional(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

// runSelectorOf is the go test -run expression a bench command used. It is
// part of the replay description: `godes bench` defaults to TestBench, but a
// determinism cell names another test function.
func runSelectorOf(extra []string) string {
	for i, a := range extra {
		if a == "-run" && i+1 < len(extra) {
			return extra[i+1]
		}
		if v, ok := strings.CutPrefix(a, "-run="); ok {
			return v
		}
	}
	return "^TestBench$"
}

// testTimeoutOf is the go test -timeout value a command used. Go's default is
// 10m. The value is a replay input because the test binary receives it in its
// argv, and argv width is part of the process layout.
func testTimeoutOf(extra []string) string {
	for i, a := range extra {
		if a == "-timeout" && i+1 < len(extra) {
			return extra[i+1]
		}
		if v, ok := strings.CutPrefix(a, "-timeout="); ok {
			return v
		}
	}
	return "10m0s"
}

// canonicalPath removes duplicate PATH entries. A replay started by the go
// tool can inherit GOROOT/bin one more time than the original shell did; the
// difference is a launch input because the test process's environment decides
// its heap and initial-stack layout.
func canonicalPath(v string) string {
	seen := map[string]bool{}
	var out []string
	for _, p := range filepath.SplitList(v) {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// canonicalDuration is the one spelling of a budget the test process sees.
// "5m" and "5m0s" select the same guard, but they are different environment
// bytes, and the environment is part of the launch layout.
func canonicalDuration(v string) string {
	if v == "" {
		return ""
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return v
	}
	return d.String()
}

// normalizeTestTimeout replaces the caller's -timeout with one fixed-width
// spelling of the same duration. The test binary parses the duration, so the
// zeros do not change its meaning, but the argv width is then the same for a
// 2m cell and a 10m cell. The normalized value is what the record stores.
func normalizeTestTimeout(extra []string) ([]string, string, error) {
	out := make([]string, 0, len(extra)+2)
	raw := "10m0s"
	for i := 0; i < len(extra); i++ {
		a := extra[i]
		if a == "-timeout" {
			if i+1 < len(extra) {
				raw = extra[i+1]
				i++
			}
			continue
		}
		if v, ok := strings.CutPrefix(a, "-timeout="); ok {
			raw = v
			continue
		}
		out = append(out, a)
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return nil, "", fmt.Errorf("-timeout=%q: %w", raw, err)
	}
	if d < 0 {
		return nil, "", fmt.Errorf("-timeout=%q: want a non-negative duration", raw)
	}
	canon := fmt.Sprintf("%014dms", d.Milliseconds())
	out = append(out, "-timeout", canon)
	return out, canon, nil
}

func benchRun(args []string) error {
	if len(args) == 0 {
		return errors.New("bench run: want a bench name or directory")
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Print(usage)
		return nil
	}
	target, err := resolveBenchTarget(args[0])
	if err != nil {
		return err
	}
	spec := target.spec
	name := spec.Name

	var (
		seed, faults, sched, pctSteps, budget, record, cover string
		pins, pinfiles                                       multiFlag
		listPins                                             bool
		arms                                                 bool
		strict                                               bool
	)
	flags := args[1:]
	var extra []string
	for i, a := range flags {
		if a == "--" {
			extra = append(extra, flags[i+1:]...)
			flags = flags[:i]
			break
		}
	}
	for i := 0; i < len(flags); i++ {
		a := flags[i]
		need := func() (string, error) {
			if i+1 >= len(flags) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return flags[i], nil
		}
		switch a {
		case "-seed":
			v, err := need()
			if err != nil {
				return err
			}
			seed = v
		case "-faults":
			v, err := need()
			if err != nil {
				return err
			}
			faults = v
		case "-sched":
			v, err := need()
			if err != nil {
				return err
			}
			if _, err := seam.ParseSched(v); err != nil {
				return err
			}
			sched = v
		case "-pct-steps":
			v, err := need()
			if err != nil {
				return err
			}
			if _, err := parsePCTSteps(v); err != nil {
				return err
			}
			pctSteps = v
		case "-budget":
			v, err := need()
			if err != nil {
				return err
			}
			budget = v
		case "-record":
			v, err := need()
			if err != nil {
				return err
			}
			record = v
		case "-cover":
			v, err := need()
			if err != nil {
				return err
			}
			cover = v
		case "-pin":
			v, err := need()
			if err != nil {
				return err
			}
			pins = append(pins, v)
		case "-pinfile":
			v, err := need()
			if err != nil {
				return err
			}
			pinfiles = append(pinfiles, v)
		case "-pins":
			listPins = true
		case "-arms":
			arms = true
		case "-strict":
			strict = true
		case "-h", "--help":
			fmt.Print(usage)
			return nil
		default:
			extra = append(extra, a)
		}
	}

	extra, testTimeout, err := normalizeTestTimeout(extra)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}

	if sched != "" {
		spec, err := seam.ParseSched(sched)
		if err != nil {
			return err
		}
		if (spec.Policy == seam.SchedPCT) != (pctSteps != "") {
			if spec.Policy == seam.SchedPCT {
				return fmt.Errorf("bench run: scheduler policy %s needs -pct-steps N: a pct run never guesses k (the old pct:K policy is now randprio:K)", sched)
			}
			return fmt.Errorf("bench run: -pct-steps is only valid with a pct:d scheduler policy")
		}
	} else if pctSteps != "" {
		return errors.New("bench run: -pct-steps needs -sched pct:d")
	}

	// A path target resolves relative -record and -pinfile against the caller's working directory,
	// because the package may live in another module. A registered name keeps the historic
	// behavior: relative paths are resolved against the GoDES checkout root.
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, err := benchRoot(target.dir)
	if err != nil {
		return err
	}
	tags := tagsForProfile(spec, faults)
	goBin := "go"
	overlay, err := overlayFor(root, tags)
	if err != nil {
		return err
	}
	benchDir := filepath.Join(root, spec.Dir)
	if target.path {
		benchDir = target.dir
	}
	if err := checkBenchXSysDir(root, benchDir); err != nil {
		return err
	}
	resolvedPins := make([]string, len(pinfiles))
	for i, p := range pinfiles {
		path := p
		if !filepath.IsAbs(path) {
			if target.path {
				path = filepath.Join(cwd, path)
			} else {
				path = filepath.Join(root, path)
			}
		}
		if !fileExists(path) {
			return &exitErr{code: 6, err: fmt.Errorf("pinfile %q does not exist", path)}
		}
		resolvedPins[i] = path
	}
	recordPath := record
	if recordPath != "" && !filepath.IsAbs(recordPath) && target.path {
		recordPath = filepath.Join(cwd, recordPath)
	}
	// The test process sees one stable record path for this cell even when the
	// caller's root and the replay's root have different lengths or the PID
	// differs; the link still writes to recordPath.
	recordKey := strings.Join([]string{
		args[0], firstNonEmpty(seed, "1"), profileOr(faults, "quiet"),
		firstNonEmpty(sched, "fifo"), pctSteps, testTimeout,
		canonicalDuration(budget), runSelectorOf(extra), tags,
	}, "\x00")
	recordEnvPath, cleanupRecord, err := canonicalRecordPath(recordPath, recordKey)
	if err != nil {
		return err
	}
	defer cleanupRecord()

	runFrom, where := root, "./"+spec.Dir+"/"
	switch {
	case target.path:
		runFrom, where = target.dir, "."
	case fileExists(filepath.Join(root, spec.Dir, "go.mod")):
		runFrom, where = filepath.Join(root, spec.Dir), "./..."
	}

	cmdArgs := []string{"test", "-trimpath", "-buildvcs=false"}
	if tags != "" {
		cmdArgs = append(cmdArgs, "-tags", tags)
	}
	if overlay != "" {
		cmdArgs = append(cmdArgs, "-overlay", overlay)
	}
	if cover != "" {
		coverBase := root
		if target.path {
			coverBase = cwd
		}
		dir := filepath.Join(coverBase, "out", "cov",
			fmt.Sprintf("%s_seed%s_%s_%s", name, seedOrZero(seed), profileOr(faults, "quiet"), time.Now().Format("20060102T150405")))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		cmdArgs = append(cmdArgs, "-cover", "-coverpkg", cover, "-covermode", "atomic",
			"-coverprofile", filepath.Join(dir, "cover.out"))
		fmt.Printf("# coverage: %s -> %s\n", cover, filepath.Join(dir, "cover.out"))
	}
	cmdArgs = append(cmdArgs, where, "-run", "^TestBench$", "-count=1", "-v")
	cmdArgs = append(cmdArgs, extra...)

	env := environment(root, spec, tags, overlay, seed, faults, sched, pctSteps, budget, recordEnvPath, pins, resolvedPins, listPins, arms, strict,
		runContext{
			Target:      args[0],
			Dir:         cwd,
			TestFn:      runSelectorOf(extra),
			TestTimeout: testTimeout,
			GodesRoot:   root,
			Dirty:       boolToken(runner.DirtyWorktree(root)),
		})

	fmt.Printf("# %s: %s%s\n", name, tagsOrNone(tags), faultsSuffix(faults))
	if target.path {
		fmt.Printf("# path: %s\n", target.dir)
	}
	if len(pinfiles) > 0 {
		fmt.Printf("# pinfile: %s\n", strings.Join(resolvedPins, ","))
	}
	if len(pins) > 0 {
		fmt.Printf("# pin: %s\n", strings.Join(pins, ","))
	}
	fmt.Printf("# cd %s && %s %s\n", runFrom, goBin, strings.Join(cmdArgs, " "))

	cmd := exec.Command(goBin, cmdArgs...)
	cmd.Dir = runFrom
	cmd.Env = env
	cmd.Stdin = os.Stdin
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(os.Stdout, &out)
	cmd.Stderr = io.MultiWriter(os.Stderr, &out)
	if err := run(cmd); err != nil {
		if target.path {
			if hint := benchBuildHint(out.String(), target.dir, tags); hint != "" {
				return fmt.Errorf("bench %s: %s", name, hint)
			}
		}
		return err
	}
	if target.path && !selectsOtherTests(extra) && !strings.Contains(out.String(), "=== RUN") {
		return fmt.Errorf("bench %s: go test ran no TestBench in %s; either the package has no func TestBench(t *testing.T), or its file is excluded by -tags %s (add //go:build dstseam to the bench file)",
			name, target.dir, tags)
	}
	return nil
}

// benchBuildHint turns go test's two common empty-package failures into the reason a bench author
// needs: the tag that hides the file, or the missing file itself.
func benchBuildHint(output, dir, tags string) string {
	switch {
	case strings.Contains(output, "build constraints exclude all Go files"):
		return fmt.Sprintf("the package is excluded by build constraints; this command builds with -tags %s, so the bench file needs //go:build dstseam (the net seam also accepts dstnet)", tags)
	case strings.Contains(output, "no Go files"):
		return fmt.Sprintf("%s has no Go files; a bench needs a _test.go file with func TestBench(t *testing.T)", dir)
	}
	return ""
}

// selectsOtherTests reports whether the caller replaced the default -run ^TestBench$ selection,
// in which case an empty result is their choice and not a missing bench.
func selectsOtherTests(extra []string) bool {
	for _, a := range extra {
		if a == "-run" || a == "-list" || strings.HasPrefix(a, "-run=") || strings.HasPrefix(a, "-list=") {
			return true
		}
	}
	return false
}

func overlayCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("overlay: want gen or verify")
	}
	switch args[0] {
	case "gen":
		return overlayGen(args[1:])
	case "verify":
		return overlayVerify()
	default:
		return fmt.Errorf("overlay: unknown subcommand %q (want gen or verify)", args[0])
	}
}

func overlayGen(args []string) error {
	goroot := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "-goroot" || args[i] == "--goroot" {
			if i+1 >= len(args) {
				return errors.New("overlay gen: -goroot needs a directory")
			}
			goroot = args[i+1]
			i++
		}
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	if goroot == "" {
		gorootCmd := exec.Command("go", "env", "GOROOT")
		gorootCmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
		out, err := gorootCmd.Output()
		if err != nil {
			return fmt.Errorf("overlay gen: go env GOROOT: %w", err)
		}
		goroot = strings.TrimSpace(string(out))
	}
	cmd := exec.Command("python3", "mkpatch.py", "--goroot", goroot)
	cmd.Dir = filepath.Join(root, "runtime_overlay")
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return run(cmd)
}

func overlayVerify() error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	env := withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	gorootCmd := exec.Command("go", "env", "GOROOT")
	gorootCmd.Env = env
	gorootOut, err := gorootCmd.Output()
	if err != nil {
		return fmt.Errorf("overlay verify: go env GOROOT: %w", err)
	}
	goroot := strings.TrimSpace(string(gorootOut))
	version, err := goRootVersion(goroot)
	if err != nil {
		return fmt.Errorf("overlay verify: %w", err)
	}

	// One tracked patch per supported release. The active toolchain chooses
	// which one must match; a release with no patch is unsupported, not a
	// reason to compare against another release's patch.
	patchDir := filepath.Join(root, "runtime_overlay", "patch")
	trackedRel := filepath.Join("runtime_overlay", "patch", "goroot-"+version+".patch")
	tracked, err := os.ReadFile(filepath.Join(root, trackedRel))
	if err != nil {
		return overlayUnsupported(patchDir, version)
	}

	// The workspace overlay carries the release and target it was generated
	// for. A tracked patch can be current for this release while overlay.json
	// is still the build input from another toolchain, so check provenance
	// before trusting either.
	goos, goarch, err := goEnvTarget()
	if err != nil {
		return fmt.Errorf("overlay verify: %w", err)
	}
	metaPath := filepath.Join(patchDir, "overlay.meta.json")
	workspaceMeta, err := os.ReadFile(metaPath)
	if err != nil {
		return fmt.Errorf("overlay verify: read %s: %w\n       run `go tool godes overlay gen`", metaPath, err)
	}
	if err := checkOverlayMeta(workspaceMeta, version, goos, goarch); err != nil {
		return fmt.Errorf("overlay verify: %w", err)
	}
	var workspaceMetaValue overlayMeta
	if err := json.Unmarshal(workspaceMeta, &workspaceMetaValue); err != nil {
		return fmt.Errorf("overlay verify: runtime_overlay/patch/overlay.meta.json is malformed: %w", err)
	}
	var moduleRoots []string
	for _, rel := range workspaceMetaValue.ModuleRoots {
		moduleRoots = append(moduleRoots, filepath.Join(root, rel))
	}
	overlayPath := filepath.Join(patchDir, "overlay.json")
	workspaceOverlay, err := os.ReadFile(overlayPath)
	if err != nil {
		return fmt.Errorf("overlay verify: read %s: %w\n       run `go tool godes overlay gen`", overlayPath, err)
	}
	if err := checkOverlayGOROOT(workspaceOverlay, goroot, moduleRoots...); err != nil {
		return fmt.Errorf("overlay verify: %w", err)
	}

	// The filename and header are not proof that the tracked patch is current:
	// an anchor, guard, or recipe could have changed without the Go version
	// moving. Generate the overlay from this GOROOT into a scratch directory
	// and compare the whole patch, so a stale or hand-edited file fails closed.
	tmp, err := os.MkdirTemp("", "godes-overlay-verify-")
	if err != nil {
		return fmt.Errorf("overlay verify: temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	cmd := exec.Command("python3", "mkpatch.py", "--goroot", goroot, "-o", tmp)
	cmd.Dir = filepath.Join(root, "runtime_overlay")
	cmd.Env = env
	var genLog strings.Builder
	cmd.Stdout, cmd.Stderr = &genLog, &genLog
	if err := run(cmd); err != nil {
		return fmt.Errorf("overlay verify: regenerate with mkpatch.py: %w\n%s", err, genLog.String())
	}
	fresh, err := os.ReadFile(filepath.Join(tmp, "goroot-"+version+".patch"))
	if err != nil {
		return fmt.Errorf("overlay verify: read regenerated patch for %s: %w", version, err)
	}
	if string(tracked) != string(fresh) {
		return fmt.Errorf("overlay verify: %s differs from a fresh generation:\n%s\nrun `go tool godes overlay gen`", trackedRel, firstOverlayDiff(tracked, fresh))
	}
	freshMeta, err := os.ReadFile(filepath.Join(tmp, "overlay.meta.json"))
	if err != nil {
		return fmt.Errorf("overlay verify: read regenerated overlay.meta.json: %w", err)
	}
	if string(workspaceMeta) != string(freshMeta) {
		return fmt.Errorf("overlay verify: runtime_overlay/patch/overlay.meta.json differs from a fresh generation:\n  workspace:\n%s\n  generated:\n%s\nrun `go tool godes overlay gen`", workspaceMeta, freshMeta)
	}
	freshPatches, err := filepath.Glob(filepath.Join(tmp, "modules-*.patch"))
	if err != nil {
		return fmt.Errorf("overlay verify: list regenerated module patches: %w", err)
	}
	trackedPatches, err := filepath.Glob(filepath.Join(patchDir, "modules-*.patch"))
	if err != nil {
		return fmt.Errorf("overlay verify: list tracked module patches: %w", err)
	}
	trackedNames := map[string]bool{}
	for _, path := range trackedPatches {
		trackedNames[filepath.Base(path)] = true
	}
	for _, freshPath := range freshPatches {
		name := filepath.Base(freshPath)
		trackedPath := filepath.Join(patchDir, name)
		tracked, err := os.ReadFile(trackedPath)
		if err != nil {
			return fmt.Errorf("overlay verify: tracked module patch %s is missing: %w\n       run `go tool godes overlay gen`", name, err)
		}
		fresh, err := os.ReadFile(freshPath)
		if err != nil {
			return fmt.Errorf("overlay verify: read regenerated %s: %w", name, err)
		}
		if string(tracked) != string(fresh) {
			return fmt.Errorf("overlay verify: runtime_overlay/patch/%s differs from a fresh generation:\n%s\nrun `go tool godes overlay gen`", name, firstOverlayDiff(tracked, fresh))
		}
		delete(trackedNames, name)
	}
	for name := range trackedNames {
		return fmt.Errorf("overlay verify: runtime_overlay/patch/%s names a module version mkpatch.py no longer supports; delete it or add the version to MODULE_SPECS", name)
	}
	fmt.Printf("overlay: %s matches a fresh generation for this toolchain (%s, %s/%s)\n", version, trackedRel, goos, goarch)
	return nil
}

// overlayMeta is the provenance mkpatch.py writes beside overlay.json.
type overlayMeta struct {
	Go               string              `json:"go"`
	GOOS             string              `json:"goos"`
	GOARCH           string              `json:"goarch"`
	SupportedTargets []string            `json:"supported_targets"`
	Modules          map[string][]string `json:"modules"`
	ModuleRoots      map[string]string   `json:"module_roots"`
}

// checkOverlayMeta fails closed when the workspace overlay was generated for
// another toolchain or another target than the active one.
func checkOverlayMeta(raw []byte, version, goos, goarch string) error {
	var meta overlayMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("runtime_overlay/patch/overlay.meta.json is malformed: %w\n       run `go tool godes overlay gen`", err)
	}
	if meta.Go != version {
		return fmt.Errorf("overlay was generated for %s, but the active toolchain is %s\n       run `make overlay` to regenerate it", meta.Go, version)
	}
	if meta.GOOS != goos || meta.GOARCH != goarch {
		return fmt.Errorf("overlay was generated for %s/%s, but the active target is %s/%s\n       run `make overlay` to regenerate it", meta.GOOS, meta.GOARCH, goos, goarch)
	}
	return nil
}

// checkOverlayGOROOT fails closed when overlay.json names source files from a
// different GOROOT. go build silently ignores such a replacement map, which is
// the "overlay does nothing" case a version check inside the runtime cannot see.
func checkOverlayGOROOT(raw []byte, goroot string, extraRoots ...string) error {
	var overlay struct {
		Replace map[string]string `json:"Replace"`
	}
	if err := json.Unmarshal(raw, &overlay); err != nil {
		return fmt.Errorf("runtime_overlay/patch/overlay.json is malformed: %w\n       run `go tool godes overlay gen`", err)
	}
	if len(overlay.Replace) == 0 {
		return fmt.Errorf("runtime_overlay/patch/overlay.json replaces no files\n       run `go tool godes overlay gen`")
	}
	roots := []string{filepath.Clean(goroot) + string(os.PathSeparator) + "src" + string(os.PathSeparator)}
	for _, extra := range extraRoots {
		roots = append(roots, filepath.Clean(extra)+string(os.PathSeparator))
	}
	keys := make([]string, 0, len(overlay.Replace))
	for key := range overlay.Replace {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		ok := false
		for _, prefix := range roots {
			if strings.HasPrefix(filepath.Clean(key), prefix) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("overlay.json names %s, which is outside this toolchain's %s and the tracked module copies (%s)\n       the overlay was generated for another checkout; run `make overlay`", key, filepath.Clean(goroot), strings.Join(extraRoots, ", "))
		}
	}
	return nil
}

func goEnvTarget() (string, string, error) {
	cmd := exec.Command("go", "env", "-json", "GOOS", "GOARCH")
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("go env GOOS GOARCH: %w", err)
	}
	var v struct {
		GOOS   string
		GOARCH string
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return "", "", fmt.Errorf("go env GOOS GOARCH printed no JSON: %w", err)
	}
	if v.GOOS == "" || v.GOARCH == "" {
		return "", "", fmt.Errorf("go env GOOS GOARCH printed an empty target")
	}
	return v.GOOS, v.GOARCH, nil
}

// overlayUnsupported fails closed when the active toolchain has no tracked
// patch. The tracked patch names are the supported list the verify tool can
// see; mkpatch.py's SUPPORTED_GO is the authority that produces them.
func overlayUnsupported(patchDir, version string) error {
	tracked := trackedPatchVersions(patchDir)
	supported := "none"
	if len(tracked) > 0 {
		supported = strings.Join(tracked, ", ")
	}
	suffix := ""
	if strings.Contains(version, "-") {
		suffix = "\n       a suffixed version names a patched tree, not a stock release; point GOROOT at a stock Go release"
	}
	return fmt.Errorf("overlay verify: unsupported toolchain %s: no tracked patch runtime_overlay/patch/goroot-%s.patch (tracked: %s)%s\n       to support it, add it to SUPPORTED_GO in runtime_overlay/mkpatch.py, re-check the hook anchors, run `go tool godes overlay gen`, and commit the generated patch",
		version, version, supported, suffix)
}

func trackedPatchVersions(dir string) []string {
	matches, _ := filepath.Glob(filepath.Join(dir, "goroot-*.patch"))
	versions := make([]string, 0, len(matches))
	for _, path := range matches {
		base := filepath.Base(path)
		versions = append(versions, strings.TrimSuffix(strings.TrimPrefix(base, "goroot-"), ".patch"))
	}
	sort.Strings(versions)
	return versions
}

// goRootVersion names the source tree the active GOROOT holds. VERSION is the
// release the tree was cut from; `go env GOVERSION` can add an experiment
// suffix that the VERSION file does not carry.
func goRootVersion(goroot string) (string, error) {
	if data, err := os.ReadFile(filepath.Join(goroot, "VERSION")); err == nil {
		if line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0]); line != "" {
			return line, nil
		}
	}
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read %s/VERSION and go env GOVERSION failed: %w", goroot, err)
	}
	version := strings.TrimSpace(string(out))
	if version == "" {
		return "", fmt.Errorf("%s/VERSION is empty and go env GOVERSION printed nothing", goroot)
	}
	return version, nil
}

// firstOverlayDiff names the first line where the tracked patch and a fresh
// generation disagree, so a stale hunk is visible without a second diff tool.
func firstOverlayDiff(tracked, fresh []byte) string {
	a := strings.Split(string(tracked), "\n")
	b := strings.Split(string(fresh), "\n")
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return fmt.Sprintf("first difference at line %d\n  tracked:   %s\n  generated: %s", i+1, x, y)
		}
	}
	return "the files differ only in trailing bytes"
}

func profilesCommand(args []string) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	cmd := exec.Command("go", append([]string{"run", "./cmd/dstprofiles"}, args...)...)
	cmd.Dir = root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return run(cmd)
}

func docsCommand(args []string) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	cmd := exec.Command("make", append([]string{"docs"}, args...)...)
	cmd.Dir = root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return run(cmd)
}

func overlayFor(root, tags string) (string, error) {
	if !strings.Contains(tags, "dstfault") && !strings.Contains(tags, "dstnet") && !strings.Contains(tags, "dstseam") {
		return "", nil
	}
	path := filepath.Join(root, "runtime_overlay", "patch", "overlay.json")
	if !fileExists(path) {
		return "", fmt.Errorf("overlay missing at %s; run `go tool godes overlay gen`", path)
	}
	// A workspace overlay generated for another toolchain may not even name
	// this GOROOT's files, in which case go build applies nothing and says
	// nothing. Refuse to run a bench on it.
	metaPath := filepath.Join(root, "runtime_overlay", "patch", "overlay.meta.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return "", fmt.Errorf("overlay metadata missing at %s: %w; run `go tool godes overlay gen`", metaPath, err)
	}
	gorootCmd := exec.Command("go", "env", "GOROOT")
	gorootCmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	gorootOut, err := gorootCmd.Output()
	if err != nil {
		return "", fmt.Errorf("overlay: go env GOROOT: %w", err)
	}
	goroot := strings.TrimSpace(string(gorootOut))
	version, err := goRootVersion(goroot)
	if err != nil {
		return "", fmt.Errorf("overlay: %w", err)
	}
	goos, goarch, err := goEnvTarget()
	if err != nil {
		return "", fmt.Errorf("overlay: %w", err)
	}
	if err := checkOverlayMeta(raw, version, goos, goarch); err != nil {
		return "", fmt.Errorf("overlay is stale: %w", err)
	}
	var meta overlayMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("overlay metadata is malformed: %w", err)
	}
	var moduleRoots []string
	for _, rel := range meta.ModuleRoots {
		moduleRoots = append(moduleRoots, filepath.Join(root, rel))
	}
	overlayRaw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("overlay: %w", err)
	}
	if err := checkOverlayGOROOT(overlayRaw, goroot, moduleRoots...); err != nil {
		return "", fmt.Errorf("overlay is stale: %w", err)
	}
	return path, nil
}

// parsePCTSteps validates the -pct-steps flag: a positive step budget in the
// range the runtime accepts.
func parsePCTSteps(v string) (uint32, error) {
	n, err := parsePositiveInt(v, "-pct-steps")
	if err != nil {
		return 0, err
	}
	if n > seam.MaxPCTSteps {
		return 0, fmt.Errorf("-pct-steps=%d: want at most %d", n, seam.MaxPCTSteps)
	}
	return uint32(n), nil
}

// runContext is the replay-relevant description of the command that launched
// a bench: the target exactly as the user wrote it, the directory it ran from,
// the go test -run selector, and the checkout whose build identity the records
// carry.
type runContext struct {
	Target      string
	Dir         string
	TestFn      string
	TestTimeout string
	GodesRoot   string
	Dirty       string
}

func environment(root string, spec benchSpec, tags, overlay, seed, faults, sched, pctSteps, budget, record string,
	pins, pinfiles []string, listPins, arms, strict bool, rc runContext) []string {
	env := map[string]string{
		"GOMAXPROCS":             "1",
		"GODEBUG":                "asyncpreemptoff=1",
		"GOMEMLIMIT":             firstNonEmpty(os.Getenv("GOMEMLIMIT"), "2GiB"),
		"GOTOOLCHAIN":            firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local"),
		"GOWORK":                 "off",
		"PATH":                   runPath,
		"DSTSEED":                firstNonEmpty(seed, "1"),
		"DSTFAULTS":              profileOr(faults, "quiet"),
		"DSTSCHED":               firstNonEmpty(sched, "fifo"),
		"GODES_RUN_TARGET":       rc.Target,
		"GODES_RUN_DIR":          rc.Dir,
		"GODES_RUN_TEST_FN":      rc.TestFn,
		"GODES_RUN_TEST_TIMEOUT": rc.TestTimeout,
		"GODES_RUN_GODES_ROOT":   rc.GodesRoot,
		"GODES_RUN_DIRTY":        rc.Dirty,
	}
	if len(pins) > 0 {
		env["DSTPIN"] = strings.Join(pins, ",")
	}
	if len(pinfiles) > 0 {
		paths := make([]string, len(pinfiles))
		for i, p := range pinfiles {
			if !filepath.IsAbs(p) {
				p = filepath.Join(root, p)
			}
			paths[i] = p
		}
		env["DSTPINFILE"] = strings.Join(paths, ",")
	}
	if listPins {
		env["DSTPINS"] = "1"
	}
	if arms {
		env["DSTARMS"] = "1"
	}
	if pctSteps != "" {
		env["DSTPCTSTEPS"] = pctSteps
	}
	if budget != "" {
		env["DSTBUDGET"] = canonicalDuration(budget)
	}
	if strict {
		env["DSTSTRICT"] = "1"
	}
	if record != "" {
		if !filepath.IsAbs(record) {
			record = filepath.Join(root, record)
		}
		env["DST_RECORD"] = record
		env["DST_RECORD_TAGS"] = tagsOrStock(tags)
		if overlay != "" {
			env["DST_RECORD_OVERLAY"] = overlay
		}
	}
	return mergeEnv(launchEnv(spec.Env), env)
}

// runPath is the child's PATH. It is deliberately fixed: the child is an
// already-built test binary, and a shell's PATH length must not move the
// pre-bubble heap or the launch digest.
const runPath = "/usr/local/bin:/usr/bin:/bin"

// launchEnv is the only inherited environment a child may see: the names that
// shape the launch, plus the bench's declared names. Everything else in the
// parent shell is dropped.
func launchEnv(declared []string) []string {
	names := []string{
		"PATH", "GOMAXPROCS", "GODEBUG", "GOTOOLCHAIN", "GOWORK", "GOMEMLIMIT",
		"GOFLAGS", "GOROOT", "GOPATH", "GOCACHE", "CGO_ENABLED", "GOOS", "GOARCH",
		"HOME", "TMPDIR", "TMP", "TEMP", "GODES_EXPERIMENT", "GODES_SEED_CHILD",
	}
	names = append(names, declared...)
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] || name == "" || strings.HasPrefix(name, "DST") ||
			strings.HasPrefix(name, "GODES_RUN_") || strings.HasPrefix(name, "GODES_REPLAY_") {
			continue
		}
		seen[name] = true
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}
	// DST world knobs are a runner-owned namespace; the selectors themselves
	// are restated by the environment map below. The GODES_RUN_* and
	// GODES_REPLAY_* names are a fixed set, not a prefix wildcard: a shell
	// must not be able to invent a launch input.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(name, "DST_"):
			out = append(out, kv)
		case name == "DSTSEED", name == "DSTFAULTS", name == "DSTSCHED",
			name == "DSTBUDGET", name == "DSTDOSE", name == "DSTANCHOR",
			name == "DSTRATE", name == "DSTWINDOW", name == "DSTPIN",
			name == "DSTPINFILE", name == "DSTPINS", name == "DSTARMS",
			name == "DSTPCTSTEPS", name == "DSTSTRICT", name == "DSTFAULTS_RESOLVED":
			out = append(out, kv)
		case name == "GODES_RUN_TARGET", name == "GODES_RUN_DIR",
			name == "GODES_RUN_TEST_FN", name == "GODES_RUN_TEST_TIMEOUT",
			name == "GODES_RUN_GODES_ROOT", name == "GODES_RUN_DIRTY",
			name == "GODES_REPLAY_TAGS", name == "GODES_REPLAY_BINARY",
			name == "GODES_REPLAY_LAUNCH":
			out = append(out, kv)
		}
	}
	// The Antithesis SDK reads its output path during package init. The runner captures writes
	// on that descriptor, so every child gets the same constant path; a shell's value is never
	// inherited. The value is constant, so it does not move the launch digest between runs.
	return append(out, runner.AntithesisOutputEnv+"="+runner.AntithesisOutput)
}

// benchRoot finds the GoDES checkout that supplies the overlay and the registered benches.
// Order: $GODES_ROOT; a go.mod plus runner/ above the current directory; then, for a path
// target, the target module's own requirement/replace of github.com/lawRathod/GoDES.
func benchRoot(targetDir string) (string, error) {
	return resolveBenchRoot(targetDir, os.Getenv, os.Getwd, listRootModuleDir)
}

func resolveBenchRoot(targetDir string, getenv func(string) string, getwd func() (string, error),
	listModule func(string) (string, error)) (string, error) {
	if v := getenv("GODES_ROOT"); v != "" {
		dir := v
		if !filepath.IsAbs(dir) {
			cwd, err := getwd()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(cwd, dir)
		}
		if !isDir(dir) {
			return "", fmt.Errorf("GODES_ROOT=%s is not a directory; point it at the GoDES checkout", dir)
		}
		return dir, nil
	}
	cwd, err := getwd()
	if err != nil {
		return "", err
	}
	if root, ok := findRepoRoot(cwd); ok {
		return root, nil
	}
	if targetDir != "" {
		moduleDir, listErr := listModule(targetDir)
		if listErr == nil {
			if root, ok := rootFromModuleDir(moduleDir); ok {
				return root, nil
			}
			listErr = fmt.Errorf("go list returned %q, want a GoDES checkout (go.mod + runner/)", moduleDir)
		}
		return "", fmt.Errorf("cannot find the GoDES checkout from %s: set GODES_ROOT, run from inside the checkout, or make the target module require and replace github.com/lawRathod/GoDES (go list: %v)", cwd, listErr)
	}
	return "", errors.New("not inside the GoDES repository (no go.mod + runner/ above); set GODES_ROOT or run from inside the checkout")
}

func findRepoRoot(dir string) (string, bool) {
	for {
		if fileExists(filepath.Join(dir, "go.mod")) && isDir(filepath.Join(dir, "runner")) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// rootFromModuleDir validates go list's module directory for the GoDES library
// module: a checkout has a go.mod and the runner package. A module from the
// module cache has a version suffix on its last element and is refused.
func rootFromModuleDir(dir string) (string, bool) {
	if strings.Contains(filepath.Base(dir), "@") {
		return "", false
	}
	if !fileExists(filepath.Join(dir, "go.mod")) || !isDir(filepath.Join(dir, "runner")) {
		return "", false
	}
	return dir, true
}

func listRootModuleDir(dir string) (string, error) {
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/lawRathod/GoDES")
	cmd.Dir = dir
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local")})
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(bytes.TrimSpace(ee.Stderr)) > 0 {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func repoRoot() (string, error) { return benchRoot("") }

func run(cmd *exec.Cmd) error {
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return &exitErr{code: ee.ExitCode(), err: err}
		}
		return err
	}
	return nil
}

type exitErr struct {
	code int
	err  error
}

func (e *exitErr) Error() string { return e.err.Error() }
func (e *exitErr) Unwrap() error { return e.err }

func exitCode(err error) int {
	var ee *exitErr
	if errors.As(err, &ee) {
		return ee.code
	}
	return 1
}

func mergeEnv(base []string, extra map[string]string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k := strings.SplitN(kv, "=", 2)[0]
		if v, ok := extra[k]; ok {
			out = append(out, k+"="+v)
			seen[k] = true
			continue
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		if !seen[k] {
			out = append(out, k+"="+v)
		}
	}
	sort.Strings(out)
	return out
}

func withEnv(base []string, extra map[string]string) []string { return mergeEnv(base, extra) }

// tagsForProfile is the one place a bench's build tags are chosen from its
// registration and the cell's profile. A bench that needs the fault seam even
// for a quiet cell has its own registration with dstfault in QuietTags; the
// ordinary temporal registration deliberately keeps the tag set its showcase
// records were made with.
func tagsForProfile(spec benchSpec, profile string) string {
	if isQuiet(profile) {
		return spec.QuietTags
	}
	return spec.FaultTags
}

func isQuiet(profile string) bool {
	switch profile {
	case "", "0", "off", "false", "no", "none", "quiet":
		return true
	}
	return false
}

func tagsOrNone(tags string) string {
	if tags == "" {
		return "no tags (stock build)"
	}
	return tags
}

func tagsOrStock(tags string) string {
	if tags == "" {
		return "stock"
	}
	return tags
}

func faultsSuffix(faults string) string {
	if isQuiet(faults) {
		return ""
	}
	return ", faults=" + faults
}

func seedOrZero(seed string) string {
	if seed == "" {
		return "0"
	}
	return seed
}

func profileOr(profile, def string) string {
	if profile == "" {
		return def
	}
	return profile
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
