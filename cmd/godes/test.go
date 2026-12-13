package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

const testUsage = `godes test <package> [godes flags] [go test flags]

Run ordinary tests that call godes.Run with the runtime overlay, the dstseam
and dstfault tags, one processor and a generated -modfile for the tracked
x/sys copy. The user's go.mod and go.sum are never written.

godes flags:
  -seed N              run one seed (DSTSEED); repeat any failing seed with this
  -faults PROFILE      DSTFAULTS (quiet|degraded|adversarial|slowlink|...)
  -sched POLICY        DSTSCHED (fifo|seeded|lifo|priority|randprio:K|pct:d)
  -pct-steps N         pct:d's k-step budget (DSTPCTSTEPS)
  -budget DUR          DSTBUDGET, the wall-clock budget for one seed
  -record DIR          write record.json, trace.events and timeline.ndjson under DIR

Everything else is passed to go test; -overlay, -modfile and -mod are refused
because godes test supplies them. Run from inside the module under test.

A module needs GoDES as a requirement (a local replace is fine) and
  tool github.com/lawRathod/GoDES/cmd/godes
in its go.mod, one line added with "go get -tool" or by hand. godes test
never writes the module's go.mod or go.sum.

The generated modfile is a copy of the module's go.mod and go.sum with
  replace golang.org/x/sys => <GoDES checkout>/third_party/x-sys
added. It is named .godes-*.mod beside go.mod and removed when the command
exits.

example:
  go tool godes test ./pkg -v
  go tool godes test ./pkg -seed 3 -run '^TestClient$' -v
`

// godesTags are the tags a godes test needs: dstseam for the runtime, net and
// filesystem seams, dstfault for a scheduled pause or crash. A test without
// faults still builds both, so adding one to Options needs no rebuild.
const godesTags = "dstseam,dstfault"

// testOptions is what `godes test` extracts from the caller's command line.
type testOptions struct {
	seed     string
	faults   string
	sched    string
	pctSteps string
	budget   string
	record   string
	tags     []string
	args     []string
	help     bool
}

func testCommand(args []string) error { return runGodesTest(args, os.Stdout, os.Stderr) }

func runGodesTest(args []string, stdout, stderr io.Writer) error {
	opts, err := parseTestArgs(args)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	if opts.help {
		fmt.Fprint(stdout, testUsage)
		return nil
	}
	opts.args, _, err = normalizeTestTimeout(opts.args)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	if opts.seed != "" {
		if _, err := parsePositiveInt(opts.seed, "-seed"); err != nil {
			return &exitErr{code: 2, err: err}
		}
	}
	if opts.sched != "" {
		spec, err := seam.ParseSched(opts.sched)
		if err != nil {
			return &exitErr{code: 2, err: err}
		}
		if (spec.Policy == seam.SchedPCT) != (opts.pctSteps != "") {
			if spec.Policy == seam.SchedPCT {
				return &exitErr{code: 2, err: fmt.Errorf("godes test: scheduler policy %s needs -pct-steps N: a pct run never guesses k (the old pct:K policy is now randprio:K)", opts.sched)}
			}
			return &exitErr{code: 2, err: errors.New("godes test: -pct-steps is only valid with a pct:d scheduler policy")}
		}
	} else if opts.pctSteps != "" {
		return &exitErr{code: 2, err: errors.New("godes test: -pct-steps needs -sched pct:d")}
	}
	if opts.pctSteps != "" {
		if _, err := parsePCTSteps(opts.pctSteps); err != nil {
			return &exitErr{code: 2, err: err}
		}
	}
	if opts.budget != "" {
		if d, err := time.ParseDuration(opts.budget); err != nil || d <= 0 {
			return &exitErr{code: 2, err: fmt.Errorf("-budget=%q: want a positive Go duration", opts.budget)}
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if opts.record != "" && !filepath.IsAbs(opts.record) {
		opts.record = filepath.Join(cwd, opts.record)
	}
	recordKey := strings.Join([]string{
		"test", cwd, profileOr(opts.faults, "quiet"), firstNonEmpty(opts.sched, "fifo"),
		opts.pctSteps, testTimeoutOf(opts.args), canonicalDuration(opts.budget), mergeTags(opts.tags),
	}, "\x00")
	recordEnvPath, cleanupRecord, err := canonicalRecordPath(opts.record, recordKey)
	if err != nil {
		return &exitErr{code: 2, err: err}
	}
	defer cleanupRecord()
	opts.record = recordEnvPath
	moduleDir, err := mainModuleDir(cwd)
	if err != nil {
		return err
	}
	root, err := testRootFor(moduleDir)
	if err != nil {
		return err
	}

	tags := mergeTags(opts.tags)
	overlay, err := overlayFor(root, tags)
	if err != nil {
		return err
	}

	versions, copyRel, err := xsysOverlayMeta(root)
	if err != nil {
		return err
	}
	if copyRel == "" {
		return fmt.Errorf("godes test: the overlay names no %s copy; run `go tool godes overlay gen`", xsysModule)
	}
	if len(versions) > 0 {
		require, err := moduleXSysVersion(moduleDir)
		if err != nil {
			return err
		}
		if require != "" && !containsString(versions, require) {
			return unsupportedXSysError(moduleDir, require, versions)
		}
	}

	mf, err := generateModfile(moduleDir, filepath.Join(root, copyRel))
	if err != nil {
		return err
	}
	defer mf.cleanup()

	cmdArgs := []string{
		"test",
		"-tags", tags,
		"-overlay", overlay,
		"-modfile", mf.path,
		"-mod=mod",
		"-count=1",
	}
	cmdArgs = append(cmdArgs, opts.args...)

	// Options.Env is code, not shell state. Run the selected test once with a
	// probe file and no world, then launch the real run from a closed
	// environment containing exactly the names it reported. The probe uses
	// the same build, overlay and selector, so its binary is the one the real
	// run reuses from the Go cache.
	probe, err := os.CreateTemp("", "godes-env-probe-")
	if err != nil {
		return fmt.Errorf("godes test: env probe: %w", err)
	}
	probePath := probe.Name()
	_ = probe.Close()
	defer os.Remove(probePath)
	probeCmd := exec.Command("go", cmdArgs...)
	probeCmd.Dir = cwd
	probeCmd.Env = testEnv(opts, cwd, root, tags, overlay, nil, probePath)
	var probeOut bytes.Buffer
	probeCmd.Stdout = &probeOut
	probeCmd.Stderr = &probeOut
	probeErr := probeCmd.Run()
	declared, readErr := readEnvProbe(probePath)
	if readErr != nil {
		return fmt.Errorf("godes test: env probe: %w", readErr)
	}
	if probeErr != nil && len(declared) == 0 {
		return fmt.Errorf("godes test: env probe failed before reporting Options.Env (exit: %v):\n%s", probeErr, tailLines(probeOut.String(), 12))
	}

	cmd := exec.Command("go", cmdArgs...)
	cmd.Dir = cwd
	cmd.Env = testEnv(opts, cwd, root, tags, overlay, declared, "")
	cmd.Stdin = os.Stdin
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(stdout, &out)
	cmd.Stderr = io.MultiWriter(stderr, &out)

	fmt.Fprintf(stdout, "# godes test: tags=%s profile=%s\n", tags, profileOr(opts.faults, "quiet"))
	if len(declared) > 0 {
		fmt.Fprintf(stdout, "# godes test: env probe: %d declared name(s)\n", len(declared))
	}
	fmt.Fprintf(stdout, "# modfile: %s (removed after the run)\n", mf.path)
	fmt.Fprintf(stdout, "# cd %s && go %s\n", cwd, strings.Join(cmdArgs, " "))

	if err := run(cmd); err != nil {
		if hint := godesTestHint(out.String()); hint != "" {
			return fmt.Errorf("godes test: %s", hint)
		}
		return err
	}
	return nil
}

// godesTestHint turns the common stock-build failure into the reason and the
// fix, the same way benchBuildHint does for a bench.
func godesTestHint(output string) string {
	switch {
	case strings.Contains(output, "godes: this build carries no runtime seam"):
		return "the test was built without the overlay; run it through `go tool godes test`"
	case strings.Contains(output, "build constraints exclude all Go files"):
		return "the package is excluded by a build constraint; godes test builds with -tags " + godesTags
	}
	return ""
}

func parseTestArgs(args []string) (testOptions, error) {
	var o testOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			o.args = append(o.args, args[i+1:]...)
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name == a || !strings.HasPrefix(a, "-") {
			o.args = append(o.args, a)
			continue
		}
		need := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "h", "help":
			o.help = true
		case "seed", "faults", "sched", "pct-steps", "budget", "record":
			v, err := need()
			if err != nil {
				return o, err
			}
			switch name {
			case "seed":
				o.seed = v
			case "faults":
				o.faults = v
			case "sched":
				o.sched = v
			case "pct-steps":
				o.pctSteps = v
			case "budget":
				o.budget = v
			case "record":
				o.record = v
			}
		case "tags":
			v, err := need()
			if err != nil {
				return o, err
			}
			o.tags = append(o.tags, splitTags(v)...)
		case "overlay", "modfile", "mod":
			return o, fmt.Errorf("godes test supplies -%s; pass other go test flags through", name)
		case "cover", "coverprofile", "covermode", "coverpkg":
			return o, fmt.Errorf("godes test: -%s is not supported across the per-seed processes", name)
		default:
			o.args = append(o.args, a)
		}
	}
	return o, nil
}

// testEnv is the child go test process's environment: one P, no async
// preemption, the seed/profile/policy the caller named, and no prior DSTSEED
// (which would otherwise override every declared seed). The GODES_RUN_* names
// are the replay description a record writes: where the command ran, which
// checkout supplied the overlay, and whether its tree was dirty.
func testEnv(o testOptions, cwd, root, tags, overlay string, declared []string, probe string) []string {
	env := map[string]string{
		"GOMAXPROCS":  "1",
		"GODEBUG":     appendDebug(os.Getenv("GODEBUG"), "asyncpreemptoff=1"),
		"GOTOOLCHAIN": firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local"),
		// -modfile cannot be used in workspace mode; the generated file is the
		// module graph for this run.
		"GOWORK":                 "off",
		"PATH":                   runPath,
		"DSTFAULTS":              profileOr(o.faults, "quiet"),
		"DSTSCHED":               firstNonEmpty(o.sched, "fifo"),
		"GODES_RUN_DIR":          cwd,
		"GODES_RUN_TEST_TIMEOUT": testTimeoutOf(o.args),
		"GODES_RUN_GODES_ROOT":   root,
		"GODES_RUN_DIRTY":        boolToken(runner.DirtyWorktree(root)),
		"DST_RECORD_TAGS":        tagsOrStock(tags),
	}
	if overlay != "" {
		env["DST_RECORD_OVERLAY"] = overlay
	}
	if o.seed != "" {
		// Unlike a bench, a test can run several seeds in one invocation.
		// godes.Run re-execs a seed with DSTSEED set; setting it in the parent
		// would make the parent adopt seed 1 and never reach the others.
		env["DSTSEED"] = o.seed
	}
	if o.pctSteps != "" {
		env["DSTPCTSTEPS"] = o.pctSteps
	}
	if o.budget != "" {
		env["DSTBUDGET"] = canonicalDuration(o.budget)
	}
	if o.record != "" {
		record := o.record
		if !filepath.IsAbs(record) {
			record = filepath.Join(cwd, record)
		}
		env["DST_RECORD"] = record
	}
	if probe != "" {
		env["GODES_ENV_PROBE"] = probe
	}
	out := mergeEnv(launchEnv(declared), env)
	// These names are selectors, not ambient world state. godes.Run re-execs
	// a seed with its own DSTSEED; the parent must not adopt the shell's.
	drop := map[string]bool{"GODES_SEED_CHILD": true}
	if o.seed == "" {
		drop["DSTSEED"] = true
	}
	if o.pctSteps == "" {
		drop["DSTPCTSTEPS"] = true
	}
	if o.record == "" {
		drop["DST_RECORD"] = true
	}
	filtered := out[:0]
	for _, kv := range out {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[name] {
			filtered = append(filtered, kv)
		}
	}
	return filtered
}

// readEnvProbe returns the distinct Options.Env names the probe test binary
// wrote, in a stable order. A missing file is an empty declaration.
func readEnvProbe(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for _, line := range strings.Split(string(b), "\n") {
		name := strings.TrimSpace(line)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// boolToken is a boolean's environment form: "1" or "0".
func boolToken(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// appendDebug adds one GODEBUG setting without dropping the caller's others.
func appendDebug(current, setting string) string {
	if current == "" {
		return setting
	}
	for _, part := range strings.Split(current, ",") {
		if strings.TrimSpace(part) == setting {
			return current
		}
	}
	return current + "," + setting
}

// mergeTags is godes's tags plus the caller's, deduplicated in first-seen order.
func mergeTags(user []string) string {
	seen := map[string]bool{}
	var out []string
	for _, t := range append(user, splitTags(godesTags)...) {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return strings.Join(out, ",")
}

// splitTags accepts go test's comma- or space-separated tag list.
func splitTags(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
}

// mainModuleDir is the module directory whose go.mod the generated modfile
// stands in for.
func mainModuleDir(dir string) (string, error) {
	cmd := exec.Command("go", "env", "GOMOD")
	cmd.Dir = dir
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local")})
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("godes test: go env GOMOD: %w", err)
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		return "", fmt.Errorf("godes test: %s is not inside a Go module; run it from the module under test", dir)
	}
	return filepath.Dir(gomod), nil
}

// testRootFor finds the GoDES checkout that supplies the overlay and the
// tracked x/sys copy. A module that requires GoDES and replaces it locally
// needs no GODES_ROOT.
func testRootFor(dir string) (string, error) {
	if v := os.Getenv("GODES_ROOT"); v != "" {
		if !filepath.IsAbs(v) {
			cwd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			v = filepath.Join(cwd, v)
		}
		if !isDir(v) {
			return "", fmt.Errorf("GODES_ROOT=%s is not a directory; point it at the GoDES checkout", v)
		}
		return v, nil
	}
	if root, ok := findRepoRoot(dir); ok {
		return root, nil
	}
	moduleDir, err := listRootModuleDir(dir)
	if err == nil {
		if root, ok := rootFromModuleDir(moduleDir); ok {
			return root, nil
		}
		return "", fmt.Errorf("godes test: github.com/lawRathod/GoDES resolves to %s, which is not a checkout (want go.mod + runner/); use a local replace or set GODES_ROOT", moduleDir)
	}
	return "", fmt.Errorf("godes test: cannot find the GoDES checkout from %s: set GODES_ROOT, or require and replace github.com/lawRathod/GoDES (go list: %v)", dir, err)
}

// modFile is one generated -modfile and its derived .sum, removed together.
type modFile struct {
	path string
	once sync.Once
}

// generateModfile copies the module's go.mod and go.sum to .godes-<random>.mod
// and .sum beside go.mod, then replaces golang.org/x/sys with the tracked copy.
// It sits in the module root so the user's relative replace directives keep
// meaning what they meant, and it is removed by cleanup.
func generateModfile(moduleDir, xsysDir string) (*modFile, error) {
	mod, err := os.ReadFile(filepath.Join(moduleDir, "go.mod"))
	if err != nil {
		return nil, fmt.Errorf("godes test: %w", err)
	}
	f, err := os.CreateTemp(moduleDir, ".godes-*.mod")
	if err != nil {
		return nil, fmt.Errorf("godes test: creating the modfile: %w", err)
	}
	mf := &modFile{path: f.Name()}
	fail := func(err error) (*modFile, error) {
		_ = f.Close()
		mf.cleanup()
		return nil, err
	}
	if _, err := f.Write(mod); err != nil {
		return fail(fmt.Errorf("godes test: writing the modfile: %w", err))
	}
	if err := f.Close(); err != nil {
		return fail(fmt.Errorf("godes test: writing the modfile: %w", err))
	}
	sumPath := strings.TrimSuffix(mf.path, ".mod") + ".sum"
	if sum, err := os.ReadFile(filepath.Join(moduleDir, "go.sum")); err == nil {
		if err := os.WriteFile(sumPath, sum, 0o644); err != nil {
			return fail(fmt.Errorf("godes test: writing the modfile sum: %w", err))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(fmt.Errorf("godes test: %w", err))
	} else if err := os.WriteFile(sumPath, nil, 0o644); err != nil {
		return fail(fmt.Errorf("godes test: writing the modfile sum: %w", err))
	}

	edit := exec.Command("go", "mod", "edit", "-modfile="+mf.path,
		"-replace="+xsysModule+"="+xsysDir)
	edit.Dir = moduleDir
	edit.Env = withEnv(os.Environ(), map[string]string{
		"GOTOOLCHAIN": firstNonEmpty(os.Getenv("GOTOOLCHAIN"), "local"),
		"GOWORK":      "off",
	})
	if out, err := edit.CombinedOutput(); err != nil {
		return fail(fmt.Errorf("godes test: adding the %s replace: %v\n%s", xsysModule, err, strings.TrimSpace(string(out))))
	}

	// A Ctrl-C reaches the whole process group, including go test. Remove the
	// file now rather than leave a hidden modfile in the user's module.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		mf.cleanup()
		os.Exit(130)
	}()
	return mf, nil
}

func (m *modFile) cleanup() {
	if m == nil {
		return
	}
	m.once.Do(func() {
		_ = os.Remove(m.path)
		_ = os.Remove(strings.TrimSuffix(m.path, ".mod") + ".sum")
	})
}

// parsePositiveInt is the seed parser for the command line; the seed package
// panics on malformed input, so the CLI checks before setting the environment.
func parsePositiveInt(v, flag string) (int64, error) {
	var n int64
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n <= 0 || fmt.Sprint(n) != v {
		return 0, fmt.Errorf("%s=%q: want a positive decimal seed", flag, v)
	}
	return n, nil
}
