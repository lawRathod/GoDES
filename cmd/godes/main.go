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
	"regexp"
	"strings"
	"time"
)

const usage = `godes — run one GoDES cell, or the tools around it.

usage:
  godes bench list [--json]
  godes bench run <bench|dir> [flags] [-- go-test-flags]
  godes bench check <bench|dir> [flags]
  godes repro list [--json] [<experiment>]
  godes repro <experiment> [-cells LIST] [-quick] [-seeds 1,2] [-dry-run] [-verbose]
  godes overlay gen [-goroot DIR]
  godes overlay verify
  godes profiles [flags]
  godes docs

bench run flags:
  -seed N              DSTSEED (a seed is one world)
  -faults PROFILE      DSTFAULTS (quiet|degraded|adversarial|slowlink|...)
  -pin K=V             force one world knob; repeatable (runner-pin benches)
  -pinfile FILE        a named world; repeatable, -pin wins
  -pins                ask the bench to list its pinnable knobs (DSTPINS=1)
  -budget DUR          wall-clock budget for the cell (DSTBUDGET)
  -record DIR          write records under DIR (one per arm and seed)
  -cover PKG           coverage arm; one profile under out/cov
  -h                   this help

The world comes from -pin/-pinfile on benches whose config is runner-pinned. Temporal has its
own pins and reads TEMPORAL_PINS instead; -pin does not reach it.

examples:
  # quiet smoke: one drawn world, no fault
  go tool godes bench raft -seed 1

  # any package directory with a TestBench works too, in this checkout or another module
  go tool godes bench ./examples/workerpool -seed 1

  # a full raft cell: the fault window must cover the run, or it reports "declared / 0 fired"
  RAFT_LOG=WARN DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
  LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  go tool godes bench raft -faults slowlink -seed 1 -- -run '^TestLeaseBoundary$'

  # Temporal: the workload and trigger are TEMPORAL_PINS, not -pin
  TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -- -run '^TestBenchZombie$'

  # etcd: the embedded member on the simulated network
  go tool godes bench etcd -pinfile spotlight/etcd/pins/thesis-duty.pins -pin rate=180
`

type benchSpec struct {
	Name      string `json:"name"`
	Dir       string `json:"dir"`
	QuietTags string `json:"quietTags"`
	FaultTags string `json:"faultTags"`
	Toolchain string `json:"toolchain"` // host|pinned
	Overlay   string `json:"overlay"`   // empty = repo overlay
}

var benches = []benchSpec{
	{Name: "nats", Dir: "spotlight/nats", QuietTags: "dstseam", FaultTags: "dstseam,dstfault", Toolchain: "host"},
	{Name: "tasqueue", Dir: "spotlight/tasqueue", QuietTags: "dstseam", FaultTags: "dstseam,dstfault", Toolchain: "host"},
	{Name: "raft", Dir: "spotlight/raft", QuietTags: "dstseam", FaultTags: "dstseam,dstfault", Toolchain: "host"},
	{Name: "etcd", Dir: "spotlight/etcd", QuietTags: "dstseam", FaultTags: "dstseam,dstfault", Toolchain: "host"},
	{Name: "temporal", Dir: "spotlight/temporal", QuietTags: "integration,dstseam", FaultTags: "integration,dstseam,dstfault", Toolchain: "host"},
	{Name: "cockroach", Dir: "spotlight/cockroach", QuietTags: "dstnet", FaultTags: "dstnet,dstfault", Toolchain: "pinned", Overlay: "$HOME/.cache/godes/ov126full/overlay.json"},
	{Name: "asynq", Dir: "spotlight/asynq", QuietTags: "dstseam", FaultTags: "dstseam,dstfault", Toolchain: "host"},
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
	case "repro":
		err = reproCommand(os.Args[2:])
	case "overlay":
		err = overlayCommand(os.Args[2:])
	case "profiles":
		err = profilesCommand(os.Args[2:])
	case "docs":
		err = docsCommand(os.Args[2:])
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
	default:
		// `godes bench raft` is the common form; `godes bench run raft` is the explicit one.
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
	fmt.Printf("%-16s %-24s %-22s %-22s %-8s %s\n", "BENCH", "DIR", "QUIET TAGS", "FAULT TAGS", "TOOLCHAIN", "OVERLAY")
	for _, b := range benches {
		quiet, fault := b.QuietTags, b.FaultTags
		if quiet == "" {
			quiet = "-"
		}
		if fault == "" {
			fault = "-"
		}
		ov := b.Overlay
		if ov == "" {
			ov = "repo"
		}
		fmt.Printf("%-16s %-24s %-22s %-22s %-8s %s\n", b.Name, b.Dir, quiet, fault, b.Toolchain, ov)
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
		seed, faults, budget, record, cover string
		pins, pinfiles                      multiFlag
		listPins                            bool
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
		case "-h", "--help":
			fmt.Print(usage)
			return nil
		default:
			extra = append(extra, a)
		}
	}

	// A path target resolves relative -record and -pinfile against the caller's working directory,
	// because the package may live in another module. A registered name keeps the historic
	// behavior: relative paths are resolved against the GoDES checkout root.
	cwd := ""
	if target.path {
		cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	root, err := benchRoot(target.dir)
	if err != nil {
		return err
	}
	tags := spec.QuietTags
	if !isQuiet(faults) {
		tags = spec.FaultTags
	}
	goBin, err := toolchain(spec)
	if err != nil {
		return err
	}
	overlay, err := overlayFor(root, spec, tags)
	if err != nil {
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

	runFrom, where := root, "./"+spec.Dir+"/"
	switch {
	case target.path:
		runFrom, where = target.dir, "."
	case fileExists(filepath.Join(root, spec.Dir, "go.mod")):
		runFrom, where = filepath.Join(root, spec.Dir), "./..."
	}

	cmdArgs := []string{"test"}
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

	env := environment(root, spec, tags, overlay, seed, faults, budget, recordPath, pins, resolvedPins, listPins)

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

func benchCheck(args []string) error {
	if len(args) == 0 {
		return errors.New("bench check: want a bench name or directory")
	}
	targetDir := ""
	if _, ok := findBench(args[0]); !ok && isPathArg(args[0]) {
		dir, err := filepath.Abs(args[0])
		if err != nil {
			return err
		}
		info, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("bench check: no directory at %s: %w", dir, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("bench check: %s is a file, not a directory", dir)
		}
		args = append([]string{dir}, args[1:]...)
		targetDir = dir
	}
	root, err := benchRoot(targetDir)
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(root, "scripts", "bench_check.sh"), args...)
	cmd.Dir = root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return run(cmd)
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
		out, err := exec.Command("go", "env", "GOROOT").Output()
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
	trackedPath := filepath.Join(root, "runtime_overlay", "patch", "goroot.patch")
	tracked, err := os.ReadFile(trackedPath)
	if err != nil {
		return fmt.Errorf("overlay verify: read tracked patch: %w", err)
	}
	re := regexp.MustCompile(`against (go[^\s]+)`)
	m := re.FindSubmatch(tracked)
	if m == nil {
		return errors.New("overlay verify: patch header has no 'against goX.Y.Z' line")
	}
	want := normalizeGoVersion(string(m[1]))

	env := withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	gorootCmd := exec.Command("go", "env", "GOROOT")
	gorootCmd.Env = env
	gorootOut, err := gorootCmd.Output()
	if err != nil {
		return fmt.Errorf("overlay verify: go env GOROOT: %w", err)
	}
	goroot := strings.TrimSpace(string(gorootOut))
	versionCmd := exec.Command("go", "env", "GOVERSION")
	versionCmd.Env = env
	versionOut, err := versionCmd.Output()
	if err != nil {
		return fmt.Errorf("overlay verify: go env GOVERSION: %w", err)
	}
	have := normalizeGoVersion(strings.TrimSpace(string(versionOut)))
	if have != want {
		return fmt.Errorf("overlay verify: tracked patch was generated for %s, this toolchain is %s; run `go tool godes overlay gen`", want, have)
	}

	// A header match is not proof that the tracked patch is current: an anchor,
	// guard, or recipe could have changed without the Go version moving. Generate
	// the overlay from this GOROOT into a scratch directory and compare the whole
	// patch, so a stale or hand-edited file fails closed.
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
	fresh, err := os.ReadFile(filepath.Join(tmp, "goroot.patch"))
	if err != nil {
		return fmt.Errorf("overlay verify: read regenerated patch: %w", err)
	}
	if string(tracked) != string(fresh) {
		return fmt.Errorf("overlay verify: runtime_overlay/patch/goroot.patch differs from a fresh generation:\n%s\nrun `go tool godes overlay gen`", firstOverlayDiff(tracked, fresh))
	}
	fmt.Printf("overlay: %s matches a fresh generation for this toolchain\n", want)
	return nil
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

// normalizeGoVersion strips a Go experiment suffix such as "-X:nodwarf5" from
// `go env GOVERSION` while leaving the release version intact. A custom tree
// suffix such as "-dst.17" names a different source tree and must survive: an
// overlay generated for one tree must never look equal to another.
func normalizeGoVersion(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "devel ") {
		if i := strings.IndexByte(v, '-'); i >= 0 {
			return v[:i]
		}
		return v
	}
	if i := strings.Index(v, "-X:"); i >= 0 {
		return v[:i]
	}
	return v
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

func overlayFor(root string, spec benchSpec, tags string) (string, error) {
	if !strings.Contains(tags, "dstfault") && !strings.Contains(tags, "dstnet") && !strings.Contains(tags, "dstseam") {
		return "", nil
	}
	path := spec.Overlay
	if path == "" {
		path = filepath.Join(root, "runtime_overlay", "patch", "overlay.json")
	} else {
		path = os.ExpandEnv(path)
	}
	if !fileExists(path) {
		return "", fmt.Errorf("overlay missing at %s; run `go tool godes overlay gen` for this bench's toolchain", path)
	}
	return path, nil
}

func toolchain(spec benchSpec) (string, error) {
	if spec.Toolchain != "pinned" {
		return "go", nil
	}
	path := os.ExpandEnv("$HOME/toolchains/go1.26.6/bin/go")
	if !fileExists(path) {
		return "", fmt.Errorf("bench %s needs the pinned toolchain at %s", spec.Name, path)
	}
	return path, nil
}

func environment(root string, spec benchSpec, tags, overlay, seed, faults, budget, record string,
	pins, pinfiles []string, listPins bool) []string {
	env := map[string]string{
		"GOMAXPROCS":  "1",
		"GODEBUG":     "asyncpreemptoff=1",
		"GOMEMLIMIT":  firstNonEmpty(os.Getenv("GOMEMLIMIT"), "2GiB"),
		"GOTOOLCHAIN": firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local"),
	}
	if seed != "" {
		env["DSTSEED"] = seed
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
	if faults != "" {
		env["DSTFAULTS"] = faults
	}
	if budget != "" {
		env["DSTBUDGET"] = budget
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
	return mergeEnv(os.Environ(), env)
}

// benchRoot finds the GoDES checkout that supplies the overlay and the registered benches.
// Order: $GODES_ROOT; a go.mod plus spotlight/ above the current directory; then, for a path
// target, the target module's own requirement/replace of spotlight/runner.
func benchRoot(targetDir string) (string, error) {
	return resolveBenchRoot(targetDir, os.Getenv, os.Getwd, listRunnerModuleDir)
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
		runnerDir, listErr := listModule(targetDir)
		if listErr == nil {
			if root, ok := rootFromRunnerDir(runnerDir); ok {
				return root, nil
			}
			listErr = fmt.Errorf("go list returned %q, want a <root>/spotlight/runner directory", runnerDir)
		}
		return "", fmt.Errorf("cannot find the GoDES checkout from %s: set GODES_ROOT, run from inside the checkout, or make the target module require and replace github.com/lawRathod/GoDES/spotlight/runner (go list: %v)", cwd, listErr)
	}
	return "", errors.New("not inside the GoDES repository (no go.mod + spotlight/ above); set GODES_ROOT or run from inside the checkout")
}

func findRepoRoot(dir string) (string, bool) {
	for {
		if fileExists(filepath.Join(dir, "go.mod")) && isDir(filepath.Join(dir, "spotlight")) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// rootFromRunnerDir turns go list's module directory back into the checkout root. A module from the
// module cache has a version suffix on its last element and is refused.
func rootFromRunnerDir(dir string) (string, bool) {
	if filepath.Base(dir) != "runner" || filepath.Base(filepath.Dir(dir)) != "spotlight" {
		return "", false
	}
	root := filepath.Dir(filepath.Dir(dir))
	if !fileExists(filepath.Join(root, "go.mod")) || !isDir(filepath.Join(root, "spotlight")) {
		return "", false
	}
	return root, true
}

func listRunnerModuleDir(dir string) (string, error) {
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/lawRathod/GoDES/spotlight/runner")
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
	return out
}

func withEnv(base []string, extra map[string]string) []string { return mergeEnv(base, extra) }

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
