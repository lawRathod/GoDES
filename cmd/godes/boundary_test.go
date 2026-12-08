package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// boundaryKnownFile is the committed list of violations that exist today. It
// may only shrink: a new violation fails, and so does an entry whose violation
// has disappeared. The target rules are in the Phase 1 roadmap.
const boundaryKnownFile = "cmd/godes/boundary_known.txt"

const (
	rootModulePath = "github.com/lawRathod/GoDES"
	// seamPackage is the one package allowed to use //go:linkname.
	seamPackage = rootModulePath + "/internal/seam"
)

// TestBoundaries encodes the target layout's dependency rules against the
// current tree. The tree violates them today; boundary_known.txt records each
// violation so the test can be committed and turned on before the refactor.
func TestBoundaries(t *testing.T) {
	root := boundaryRepoRoot(t)
	found, err := findBoundaryViolations(root)
	if err != nil {
		t.Fatalf("scanning %s: %v", root, err)
	}
	known, err := readBoundaryKnown(filepath.Join(root, boundaryKnownFile))
	if err != nil {
		t.Fatalf("reading %s: %v", boundaryKnownFile, err)
	}
	for _, msg := range compareBoundaries(known, found) {
		t.Error(msg)
	}
}

// boundaryRepoRoot is the checkout root from this test file's path.
func boundaryRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller cannot name this test file")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// findBoundaryViolations runs every rule and returns the violation IDs found.
func findBoundaryViolations(root string) (map[string]bool, error) {
	found := map[string]bool{}
	add := func(rule, id string) {
		found[rule+" "+id] = true
	}

	reqs, err := rootModuleRequires(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	for _, mod := range reqs {
		add("module-require", mod)
	}

	err = walkBoundaryFiles(root, func(rel, abs string) error {
		b, err := os.ReadFile(abs)
		if err != nil {
			return err
		}

		// Rule: only the future internal/seam package may contain
		// //go:linkname.
		if hasLinknameDirective(string(b)) {
			pkg := rootModulePath
			if dir := path.Dir(rel); dir != "." {
				pkg += "/" + dir
			}
			if pkg != seamPackage {
				add("linkname", pkg)
			}
		}

		// Rule: a library package must not import a bench. A bench is
		// anything under spotlight/ except the runner today, and anything
		// under bench/ in the target layout.
		if boundaryIsLibrary(rel) {
			f, err := parser.ParseFile(token.NewFileSet(), abs, b, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				if boundaryIsBenchImport(p) {
					add("imports-bench", rel+" imports "+p)
				}
			}
		}

		// Rule: nothing outside the runner constructs a simulation.
		if boundaryIsRunner(rel) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), abs, b, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if constructsSimulation(f) {
			add("simulation", rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// walkBoundaryFiles visits repository Go files, skipping generated overlay
// source, vendored trees, and build products.
func walkBoundaryFiles(root string, fn func(rel, abs string) error) error {
	return filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			base := d.Name()
			switch {
			case base == ".git", base == ".venv", base == ".amp", base == "out", base == "vendor",
				base == "third_party", base == "node_modules", base == "site":
				return fs.SkipDir
			case rel == "runtime_overlay":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}
		return fn(rel, abs)
	})
}

// hasLinknameDirective reports a real //go:linkname directive, not a mention of
// one in prose.
func hasLinknameDirective(src string) bool {
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(line, "//go:linkname ") {
			return true
		}
	}
	return false
}

// boundaryIsLibrary reports whether a file belongs to a library package the
// rule protects: not a command, example/bench, generated overlay, or vendored
// dependency. spotlight/runner is the library package inside spotlight today.
func boundaryIsLibrary(rel string) bool {
	switch {
	case strings.HasPrefix(rel, "cmd/"), strings.HasPrefix(rel, "examples/"):
		return false
	case strings.HasPrefix(rel, "spotlight/"):
		return boundaryIsRunner(rel)
	}
	return true
}

// boundaryIsRunner reports whether a file is in the runner package, today's or
// the target layout's.
func boundaryIsRunner(rel string) bool {
	return strings.HasPrefix(rel, "spotlight/runner/") || strings.HasPrefix(rel, "runner/")
}

// boundaryIsBenchImport names the packages that are benches: everything under
// spotlight/ except the runner today, and everything under bench/ in the target
// layout.
func boundaryIsBenchImport(importPath string) bool {
	if importPath == rootModulePath+"/bench" || strings.HasPrefix(importPath, rootModulePath+"/bench/") {
		return true
	}
	tail, ok := strings.CutPrefix(importPath, rootModulePath+"/spotlight/")
	if !ok || tail == "" {
		return importPath == rootModulePath+"/spotlight"
	}
	return tail != "runner" && !strings.HasPrefix(tail, "runner/")
}

// constructsSimulation reports whether the file calls core.NewSimulation or
// writes a core.Simulation composite literal.
func constructsSimulation(f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "core" && sel.Sel.Name == "NewSimulation" {
					found = true
				}
			}
		case *ast.CompositeLit:
			if sel, ok := n.Type.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "core" && sel.Sel.Name == "Simulation" {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// rootModuleRequires returns the root go.mod's third-party module paths, both
// direct and indirect. A first-party GoDES module is not a third-party
// dependency.
func rootModuleRequires(goMod string) ([]string, error) {
	f, err := os.Open(goMod)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var (
		out     []string
		inBlock bool
	)
	add := func(line string) {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return
		}
		mod := fields[0]
		if strings.HasPrefix(mod, rootModulePath) {
			return
		}
		out = append(out, mod)
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case inBlock && line == ")":
			inBlock = false
		case inBlock:
			add(line)
		case strings.HasPrefix(line, "require ("):
			inBlock = true
		case strings.HasPrefix(line, "require "):
			add(strings.TrimPrefix(line, "require "))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// readBoundaryKnown reads the committed exceptions. One violation per line:
// the rule name and the ID, separated by whitespace.
func readBoundaryKnown(file string) (map[string]bool, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]bool{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rule := strings.Fields(line)[0]
		switch rule {
		case "module-require", "linkname", "imports-bench", "simulation":
		default:
			return nil, fmt.Errorf("line %d: unknown rule %q", n, rule)
		}
		if out[line] {
			return nil, fmt.Errorf("line %d: duplicate entry %q", n, line)
		}
		out[line] = true
	}
	return out, sc.Err()
}

// compareBoundaries reports a new violation and a listed violation that no
// longer exists. Those are the two directions that make the list shrink-only.
func compareBoundaries(known, found map[string]bool) []string {
	var keys []string
	for k := range known {
		keys = append(keys, k)
	}
	for k := range found {
		if !known[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		switch {
		case known[key] && !found[key]:
			out = append(out, fmt.Sprintf("boundary: %s is listed in %s but no such violation exists; remove the line (the list may only shrink)", key, boundaryKnownFile))
		case !known[key] && found[key]:
			out = append(out, fmt.Sprintf("boundary: new violation: %s. Fix it, or if it is a deliberate temporary exception, add it to %s -- but the list may only shrink", key, boundaryKnownFile))
		}
	}
	return out
}

// TestBoundaryComparisonRejectsBothDirections is the boundary check's failing
// control: the test must reject a new violation and a stale exception.
func TestBoundaryComparisonRejectsBothDirections(t *testing.T) {
	known := map[string]bool{"linkname github.com/lawRathod/GoDES/export/seam": true}
	found := map[string]bool{"linkname github.com/lawRathod/GoDES/net/seam": true}
	msgs := strings.Join(compareBoundaries(known, found), "\n")
	if !strings.Contains(msgs, "new violation: linkname github.com/lawRathod/GoDES/net/seam") {
		t.Errorf("comparison missed the new violation:\n%s", msgs)
	}
	if !strings.Contains(msgs, "no such violation exists") {
		t.Errorf("comparison missed the stale exception:\n%s", msgs)
	}
	if msgs := compareBoundaries(known, known); len(msgs) != 0 {
		t.Errorf("comparison rejected an identical set: %v", msgs)
	}
}
