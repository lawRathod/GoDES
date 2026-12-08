package main

import (
	"encoding/json"
	"errors"
	"fmt"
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
  godes bench run <bench> [flags] [-- go-test-flags]
  godes bench check <bench> [flags]
  godes repro list [--json]
  godes repro <experiment> [-quick] [-seeds 1,2] [-dry-run]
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
	return nil
}

// multiFlag is a repeatable string flag, used by -pin and -pinfile.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func benchRun(args []string) error {
	if len(args) == 0 {
		return errors.New("bench run: want a bench name")
	}
	name := args[0]
	spec, ok := findBench(name)
	if !ok {
		return fmt.Errorf("bench run: unknown bench %q (try `godes bench list`)", name)
	}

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

	root, err := repoRoot()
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
	for _, p := range pinfiles {
		path := p
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if !fileExists(path) {
			return &exitErr{code: 6, err: fmt.Errorf("pinfile %q does not exist", path)}
		}
	}

	runFrom := root
	where := "./" + spec.Dir + "/"
	if fileExists(filepath.Join(root, spec.Dir, "go.mod")) {
		runFrom = filepath.Join(root, spec.Dir)
		where = "./..."
	}

	cmdArgs := []string{"test"}
	if tags != "" {
		cmdArgs = append(cmdArgs, "-tags", tags)
	}
	if overlay != "" {
		cmdArgs = append(cmdArgs, "-overlay", overlay)
	}
	if cover != "" {
		dir := filepath.Join(root, "out", "cov",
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

	env := environment(root, spec, tags, overlay, seed, faults, budget, record, pins, pinfiles, listPins)

	fmt.Printf("# %s: %s%s\n", name, tagsOrNone(tags), faultsSuffix(faults))
	if len(pinfiles) > 0 {
		fmt.Printf("# pinfile: %s\n", strings.Join(pinfiles, ","))
	}
	if len(pins) > 0 {
		fmt.Printf("# pin: %s\n", strings.Join(pins, ","))
	}
	fmt.Printf("# cd %s && %s %s\n", runFrom, goBin, strings.Join(cmdArgs, " "))

	cmd := exec.Command(goBin, cmdArgs...)
	cmd.Dir = runFrom
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return run(cmd)
}

func benchCheck(args []string) error {
	if len(args) == 0 {
		return errors.New("bench check: want a bench name")
	}
	root, err := repoRoot()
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

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if fileExists(filepath.Join(dir, "go.mod")) && fileExists(filepath.Join(dir, "spotlight")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("not inside the GoDES repository (no go.mod + spotlight/ above)")
		}
		dir = parent
	}
}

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
