package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

const benchCheckUsage = `godes bench check <bench|dir> [--run] [-faults PROFILE] [-- go-test-flags]

Check a bench before running it: which runner.Bench fields it sets, whether it
builds in the quiet and fault arms, whether its seam/determinism claims match
its tags, and -- with --run -- whether one real cell produces a BENCH line.
A registered bench's existing records under out/<bench> are validated too.
`

type benchCheckState struct {
	out    io.Writer
	failed bool
}

func (c *benchCheckState) ok(name, msg string) {
	fmt.Fprintf(c.out, "  ok    %-12s %s\n", name, msg)
}
func (c *benchCheckState) warn(name, msg string) {
	fmt.Fprintf(c.out, "  warn  %-12s %s\n", name, msg)
}
func (c *benchCheckState) fail(name, msg string) {
	c.failed = true
	fmt.Fprintf(c.out, "  FAIL  %-12s %s\n", name, msg)
}
func (c *benchCheckState) fact(name, msg string) {
	fmt.Fprintf(c.out, "  %-6s%-12s %s\n", "", name, msg)
}

func benchCheck(args []string) error { return runBenchCheck(args, os.Stdout, os.Stderr) }

func runBenchCheck(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "usage: godes bench check <bench|dir> [--run] [-faults PROFILE] [-- go-test-flags]\n")
		fmt.Fprintf(stderr, "known benches: %s\n", benchNames())
		fmt.Fprintf(stderr, "any package directory with a TestBench also works, e.g. ./examples/workerpool\n")
		return &exitErr{code: 2, err: errors.New("bench check: want a bench name or directory")}
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, benchCheckUsage)
		return nil
	}
	target, err := resolveBenchTarget(args[0])
	if err != nil {
		return fmt.Errorf("bench check: %s", strings.TrimPrefix(err.Error(), "bench run: "))
	}
	runCell := false
	faults := ""
	var extra []string
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		switch a := rest[i]; {
		case a == "--run":
			runCell = true
		case a == "-faults" || a == "--faults":
			if i+1 >= len(rest) {
				return &exitErr{code: 2, err: errors.New("bench check: -faults needs a profile")}
			}
			i++
			faults = rest[i]
		case a == "--":
			extra = append(extra, rest[i+1:]...)
			i = len(rest)
		case a == "-h" || a == "--help":
			fmt.Fprint(stdout, benchCheckUsage)
			return nil
		default:
			return &exitErr{code: 2, err: fmt.Errorf("bench check: unexpected argument %q (go test flags go after --)", a)}
		}
	}

	root, err := benchRoot(target.dir)
	if err != nil {
		return err
	}
	spec := target.spec
	spec.Name = targetDisplayName(target)
	dir := filepath.Join(root, spec.Dir)
	runFrom, pkg := root, "./"+spec.Dir+"/"
	module := "root module"
	switch {
	case target.path:
		dir = target.dir
		runFrom, pkg = target.dir, "."
		module = "package in a module"
		if fileExists(filepath.Join(dir, "go.mod")) {
			module = "own module (" + filepath.Join(dir, "go.mod") + ")"
		}
	case fileExists(filepath.Join(dir, "go.mod")):
		runFrom, pkg = dir, "./..."
		module = "own module (" + filepath.Join(dir, "go.mod") + ")"
	}

	if err := checkBenchXSysDir(root, dir); err != nil {
		return err
	}
	state := &benchCheckState{out: stdout}
	fmt.Fprintf(stdout, "bench_check: %s (%s)\n", spec.Name, dir)

	fields, err := scanBenchFields(dir)
	if err != nil {
		return err
	}
	if len(fields.set) == 0 {
		state.fail("struct", fmt.Sprintf("no 'runner.Bench[' literal in %s: nothing for runner.Run to take", dir))
	} else {
		group := func(label string, required bool, names ...string) {
			var have, miss []string
			for _, name := range names {
				if _, ok := fields.set[name]; ok {
					have = append(have, name)
				} else {
					miss = append(miss, name)
				}
			}
			h, m := strings.Join(have, " "), strings.Join(miss, " ")
			if h == "" {
				h = "none"
			}
			if m == "" {
				m = "(all set)"
			}
			state.fact(label, "set: "+h+" | unset: "+m)
			if required && len(miss) > 0 {
				state.fail("struct", label+" missing: "+strings.Join(miss, " "))
			}
		}
		group("runner", true, "Budget", "Build", "Drive")
		group("world", true, "Name", "Seeds", "Checks", "Stop", "Describe", "World", "Details")
		group("planes", false, "RequiresNet", "StreamDrop", "OneBubblePerProcess", "Determinism", "Faults", "Settle", "Exp")
		group("record", false, "Envelope", "Samples", "Units", "PushWindow", "Tolerance", "Monitor", "Deadlines")
		_, samples := fields.set["Samples"]
		_, units := fields.set["Units"]
		switch {
		case samples && units:
			state.fact("series", "samples with declared units: the row's series is plottable")
		case samples:
			state.warn("series", "Samples is set but Units is not: every measure is written with an undeclared unit (D7)")
		default:
			state.warn("series", "Samples is unset: the row carries no series and the regime channel is unfed (D7; legal only when the system has no state worth a baseline)")
		}
		for _, name := range []string{"Budget", "Seeds"} {
			if v, ok := fields.set[name]; ok {
				state.fact(strings.ToLower(name), name+": "+v)
			}
		}
		if fileExists(filepath.Join(dir, "checks_test.go")) {
			state.fact("controls", "checks_test.go: each check is proved to fire")
		} else {
			state.warn("controls", "no checks_test.go: this bench's checks are never shown to fire")
		}
	}

	state.fact("module", module)
	quietTags, faultTags := spec.QuietTags, spec.FaultTags
	if faultTags == "" {
		faultTags = quietTags
	}
	tags := func(v string) string {
		if v == "" {
			return "stock"
		}
		return v
	}
	state.fact("build", fmt.Sprintf("quiet: %s | fault: %s | go", tags(quietTags), tags(faultTags)))
	if strings.Contains(","+faultTags+",", "dstfault") {
		state.fact("faults", "machine plane installable (dstfault); sites and fired counts need --run -faults")
	} else {
		state.warn("faults", fmt.Sprintf("fault tags '%s' cannot install machine faults: a faulted cell is refused", tags(faultTags)))
	}

	for _, arm := range []struct{ label, tags string }{
		{"vet quiet", quietTags},
		{"vet fault", faultTags},
	} {
		if err := vetBenchArm(root, runFrom, pkg, arm.tags); err != nil {
			state.fail(arm.label, err.Error())
		} else {
			state.ok(arm.label, tags(arm.tags))
		}
	}

	declares := func(name string) bool { return fields.set[name] == "true" }
	seamTag := strings.Contains(","+quietTags+",", "dstnet") || strings.Contains(","+quietTags+",", "dstseam")
	fullTag := strings.Contains(","+quietTags+",", "dstseam")
	if declares("RequiresNet") {
		if seamTag {
			state.ok("net seam", fmt.Sprintf("RequiresNet with %s", tags(quietTags)))
		} else {
			state.fail("net seam", fmt.Sprintf("RequiresNet:true but quiet tags '%s': the run self-SKIPs", tags(quietTags)))
		}
	} else if seamTag {
		state.ok("net seam", "not required, seam present anyway")
	} else {
		state.ok("net seam", "not required")
	}
	if declares("Determinism") {
		if fullTag {
			state.ok("determinism", fmt.Sprintf("Determinism with %s", tags(quietTags)))
		} else {
			state.fail("determinism", fmt.Sprintf("Determinism:true but quiet tags '%s': needs dstseam, not the net-only arm", tags(quietTags)))
		}
	} else {
		state.ok("determinism", "not claimed")
	}
	state.fact("clock", "synctest bubble (the requirement, not a mode)")

	if runCell {
		runArg := spec.Name
		if target.path {
			runArg = target.dir
		}
		if err := checkOneCell(root, runArg, faults, extra, declares("Determinism"), state); err != nil {
			state.fail("run", err.Error())
		}
	}

	if !target.path {
		rowsRoot := filepath.Join(root, "out", spec.Name)
		if isDir(rowsRoot) {
			audit, err := runner.CheckRecordTree(rowsRoot)
			switch {
			case err != nil:
				state.fail("rows", err.Error())
			case audit.Failed > 0:
				state.fail("rows", fmt.Sprintf("%d row(s) not usable under %s", audit.Failed, rowsRoot))
			case audit.HasDebt():
				state.fact("rows", fmt.Sprintf("ok=%d aborted=%d known debt (transcript=%d driver=%d units=%d)",
					audit.OK, audit.Aborted, audit.TranscriptDebt, audit.DriverDebt, audit.UnitsDebt))
			default:
				state.ok("rows", fmt.Sprintf("ok=%d aborted=%d under %s", audit.OK, audit.Aborted, rowsRoot))
			}
		}
	}

	if state.failed {
		fmt.Fprintln(stdout, "BENCHCHECK FAIL")
		return &exitErr{code: 1, err: errors.New("bench check failed")}
	}
	fmt.Fprintln(stdout, "BENCHCHECK PASS")
	return nil
}

func targetDisplayName(t benchTarget) string {
	if t.path {
		return filepath.Base(t.dir)
	}
	return t.spec.Name
}

func benchNames() string {
	names := make([]string, 0, len(benches))
	for _, b := range benches {
		names = append(names, b.Name)
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

// vetBenchArm compiles one arm. A bench that only builds in one mode is a
// check failure, because the fault arm is what a faulted cell runs.
func vetBenchArm(root, dir, pkg, tags string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	args := []string{"vet"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	overlay, err := overlayFor(root, tags)
	if err != nil {
		return err
	}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, pkg)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) > 2 {
			lines = lines[:2]
		}
		msg := strings.Join(lines, " ")
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

var (
	runTokenRE   = regexp.MustCompile(`arm=[^ ]+|checks=[^ ]+ [^ ]+ [^ ]+|applied=[0-9]+|leaders=[0-9]+`)
	faultTokenRE = regexp.MustCompile(`net=[^ ]+|faults=[^ ]+|transport=[^ ]+|machine=[^ ]+|unreached=[^ ]+`)
)

func checkOneCell(root, runArg, faults string, extra []string, determinism bool, state *benchCheckState) error {
	args := []string{"tool", "godes", "bench", runArg, "-budget", "60s"}
	if faults != "" {
		args = append(args, "-faults", faults)
	}
	if len(extra) > 0 {
		args = append(args, "--")
		args = append(args, extra...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = root
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	_ = cmd.Run()
	text := out.String()

	if i := strings.Index(text, "SKIP:"); i >= 0 {
		reason := strings.TrimSpace(strings.SplitN(text[i+len("SKIP:"):], "\n", 2)[0])
		return fmt.Errorf("SKIP: %s", reason)
	}
	var line string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "BENCH ") && strings.Contains(l, "@seed") {
			line = strings.TrimSpace(l)
			break
		}
	}
	if line == "" {
		why := ""
		for _, l := range strings.Split(text, "\n") {
			if strings.Contains(l, "FAIL") || strings.Contains(l, "panic") || strings.HasPrefix(l, "go: ") {
				why = strings.TrimSpace(l)
				break
			}
		}
		if why == "" {
			why = "no BENCH line"
		}
		return errors.New(why)
	}
	state.ok("run", strings.Join(runTokenRE.FindAllString(line, -1), " "))
	if strings.Contains(line, "faults=") {
		state.fact("faults", strings.Join(faultTokenRE.FindAllString(line, -1), " "))
		state.fact("faults", "declared/reached/fired per plane (faults = all sites, transport = net seam, machine = clock)")
	} else {
		state.fact("faults", "quiet cell: nothing armed (use -faults <profile> for site counts)")
	}
	if determinism && strings.Contains(line, "profile=quiet") {
		if strings.Count(text, "arm=quiet") >= 2 {
			state.ok("gate", "quiet-again arm ran: determinism gate checked")
		} else {
			state.fail("gate", "quiet-again arm missing, so Determinism was claimed but never gate-checked")
		}
	}
	return nil
}

// benchFields is the set of runner.Bench fields a package sets, with the
// source text of each value. It is read from the AST rather than by grepping
// so a field inside a comment cannot satisfy the check.
type benchFields struct {
	set map[string]string
}

func scanBenchFields(dir string) (benchFields, error) {
	out := benchFields{set: map[string]string{}}
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "third_party", "node_modules", "out":
				if path != dir {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil // vet reports a real syntax error; fields are simply unknown here
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isBenchLiteral(lit.Type) {
				return true
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				var buf bytes.Buffer
				if err := printer.Fprint(&buf, fset, kv.Value); err != nil {
					continue
				}
				out.set[key.Name] = buf.String()
			}
			return true
		})
		return nil
	})
	return out, err
}

func isBenchLiteral(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.IndexExpr:
		return isBenchLiteral(t.X)
	case *ast.IndexListExpr:
		return isBenchLiteral(t.X)
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		return ok && id.Name == "runner" && t.Sel.Name == "Bench"
	}
	return false
}
