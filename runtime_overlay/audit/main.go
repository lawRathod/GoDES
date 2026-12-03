package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// sources are the roots of nondeterminism: a call to any of these returns a value that differs between runs (or reads a clock the simulation does not control).
var sources = map[string]string{
	// runtime/rand.go -- three independent PRNG states, not one.
	"cheaprand":    "per-M wyrand state (mp.cheaprand)",
	"cheaprandn":   "scaled cheaprand",
	"cheaprand64":  "per-M wyrand state (mp.cheaprand64)",
	"cheaprandu64": "per-M wyrand state (mp.cheaprand64)",
	"rand":         "per-M chacha8 state; funnels math/rand, math/rand/v2, hash/maphash, sync.Pool",
	"rand32":       "scaled rand (compiler-generated callers)",
	"randn":        "scaled rand",
	"randuint64":   "rand", // historical name, kept for older trees

	// Host clocks. time.Now() is virtual inside a bubble; these are not.
	"nanotime1":  "raw monotonic host clock",
	"walltime1":  "raw wall clock (assembly on linux/amd64; unreachable by a source overlay)",
	"nanotime":   "monotonic clock (virtualised by the seam inside bubbles)",
	"cputicks":   "raw CPU cycle counter",
	"usleep":     "host sleep (real-time parking)",
	"getRandom":  "OS entropy",
	"readRandom": "OS entropy",
	"urandom":    "OS entropy",

	// Blocking syscalls. The seam counts them (feature B) but does not route
	// them: a real syscall from inside a bubble is an escape, not a decision.
	"entersyscall":      "blocking syscall entry (counted by the seam, not routed)",
	"entersyscallblock": "blocking syscall entry (counted by the seam, not routed)",

	// Scheduling decisions the runtime makes on its own behalf.
	"ready":       "makes a goroutine runnable",
	"goready":     "makes a goroutine runnable",
	"injectglist": "injects goroutines from outside the program (netpoll, sysmon)",
	"wakep":       "starts an extra P",
	"globrunqput": "run-queue mutation from outside the program",

	// Host memory state.
	"gcPaceScavenger": "scavenge goal from real mapped memory",
}

var denied = map[string]bool{"nil": true, "true": true, "false": true}

// programSources are the classes to look for when auditing a *target* tree (temporal/, the Temporal SDK, gRPC) rather than the runtime.
var programSources = []struct{ qual, name, why string }{
	// math/rand + math/rand/v2: reached the runtime funnel through runtime.rand,
	// but only when the caller is inside the traced tree AND the funnel is on.
	{"rand", "Int", "math/rand global"},
	{"rand", "Intn", "math/rand global"},
	{"rand", "Int31n", "math/rand global"},
	{"rand", "Int63", "math/rand global"},
	{"rand", "Int63n", "math/rand global"},
	{"rand", "IntN", "math/rand/v2 global"},
	{"rand", "Uint64", "math/rand/v2 global"},
	{"rand", "Uint32", "math/rand/v2 global"},
	{"rand", "Float64", "math/rand global"},
	{"rand", "N", "math/rand/v2 global"},
	{"rand", "Shuffle", "math/rand global"},
	{"rand", "Perm", "math/rand global"},
	{"rand", "Read", "math/rand or crypto/rand (syntactically ambiguous)"},
	{"rand", "NewSource", "private generator seeded by the caller"},
	{"rand", "New", "private generator"},
	{"rand", "NewPCG", "private generator"},

	// Identifiers. minted from crypto/rand via google/uuid.
	{"uuid", "New", "random v4 UUID"},
	{"uuid", "NewString", "random v4 UUID"},
	{"uuid", "NewRandom", "random v4 UUID"},
	{"uuid", "NewV4", "random v4 UUID"},

	// Host clocks. time.Now is virtualised by synctest; these are not.
	{"time", "Now", "virtualised by synctest inside a bubble"},
	{"time", "Since", "virtualised by synctest inside a bubble"},
	{"time", "Tick", "real ticker"},
	{"time", "NewTicker", "virtualised by synctest inside a bubble"},

	// Host identity and paths: these change per run or per host.
	{"os", "MkdirTemp", "random path suffix"},
	{"os", "CreateTemp", "random path suffix"},
	{"os", "Getpid", "host identity"},
	{"os", "Getppid", "host identity"},
	{"os", "Hostname", "host identity"},
	{"os", "Getuid", "host identity"},
	{"os", "Getgid", "host identity"},
	{"os", "Geteuid", "host identity"},
	{"os", "Getegid", "host identity"},

	// Identity-derived randomness: libraries that seed from the goroutine id.
	{"routine", "Goid", "runtime-internal goroutine id"},
}

type fn struct {
	name    string
	file    string
	line    int
	added   bool // seam-ADDED file: no upstream counterpart
	callees map[string]bool
	calls   []string // qualified or bare call sites
}

func main() {
	goroot := flag.String("goroot", "", "GOROOT to audit (default: $GOROOT)")
	patched := flag.String("patched", "", "directory of seam-patched files to overlay (e.g. patch/)")
	dirFlag := flag.String("dir", "", "audit this directory tree instead of $GOROOT/src/<pkg>")
	mode := flag.String("mode", "runtime", "runtime (private PRNG state, clocks) or program (library entry points)")
	pkg := flag.String("pkg", "runtime", "package directory under $GOROOT/src")
	intFile := flag.String("intercepted", "", "file listing intercepted function names, one per line")
	showCallers := flag.Bool("callers", false, "print callers for un-intercepted sources")
	flag.Parse()

	if *dirFlag != "" {
		os.Exit(auditProgram(*dirFlag, *mode, *showCallers))
	}

	root := *goroot
	if root == "" {
		root = os.Getenv("GOROOT")
	}
	if root == "" {
		fmt.Fprintln(os.Stderr, "audit: set -goroot or GOROOT")
		os.Exit(2)
	}
	dir := filepath.Join(root, "src", *pkg)

	intercepted := map[string]bool{}
	if *intFile != "" {
		raw, err := os.ReadFile(*intFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "audit:", err)
			os.Exit(1)
		}
		for _, l := range strings.Split(string(raw), "\n") {
			l = strings.TrimSpace(l)
			if i := strings.IndexByte(l, '#'); i >= 0 {
				l = strings.TrimSpace(l[:i])
			}
			if l != "" {
				intercepted[l] = true
			}
		}
	}

	funcs, err := parseDir(dir, *patched, *pkg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit:", err)
		os.Exit(1)
	}

	if *patched != "" {
		counts := map[string]int{}
		for _, f := range funcs {
			if f.added {
				counts[filepath.Base(f.file)]++
			}
		}
		if len(counts) > 0 {
			names := make([]string, 0, len(counts))
			for n := range counts {
				names = append(names, n)
			}
			sort.Strings(names)
			fmt.Print("  added modules: ")
			for i, n := range names {
				if i > 0 {
					fmt.Print(", ")
				}
				fmt.Printf("%s (%d funcs)", n, counts[n])
			}
			fmt.Println()
		} else {
			fmt.Println("  added modules: none read (--patched had no file absent from GOROOT)")
		}
	}

	// Taint: a function is tainted if it calls a source, directly or through
	// other functions in the same package.
	tainted := map[string]bool{}
	for name := range sources {
		tainted[name] = true
	}
	for changed := true; changed; {
		changed = false
		for name, f := range funcs {
			if tainted[name] {
				continue
			}
			for c := range f.callees {
				if tainted[c] {
					tainted[name] = true
					changed = true
					break
				}
			}
		}
	}

	// Reverse edges, to report who reaches a source.
	callers := map[string][]string{}
	for name, f := range funcs {
		for c := range f.callees {
			callers[c] = append(callers[c], name)
		}
	}

	direct := 0
	for name := range funcs {
		if _, ok := sources[name]; ok {
			direct++
		}
	}
	fmt.Printf("audit: %s — %d functions, %d direct sources, %d tainted, %d intercepted\n",
		*pkg, len(funcs), direct, len(tainted), len(intercepted))

	fmt.Printf("\n== intercepted sources ==\n")
	for _, name := range sortedKeys(sources) {
		if intercepted[name] {
			fmt.Printf("  ok   %-18s %s\n", name, sources[name])
		}
	}

	fmt.Printf("\n== NOT intercepted ==\n")
	for _, name := range sortedKeys(sources) {
		if intercepted[name] {
			continue
		}
		f := funcs[name]
		where := ""
		if f != nil {
			where = fmt.Sprintf("%s:%d", filepath.Base(f.file), f.line)
			if f.added {
				where = "ADDED " + where
			}
		}
		fmt.Printf("  MISS %-18s %-55s %s\n", name, sources[name], where)
		if *showCallers && f != nil {
			cs := callers[name]
			sort.Strings(cs)
			for _, c := range cs {
				fmt.Printf("         called by %s\n", c)
			}
		}
	}

	fmt.Printf("\n== tainted helpers with no interception of their own (top 20 by caller count) ==\n")
	type row struct {
		name string
		n    int
	}
	var rows []row
	for name := range tainted {
		if _, isSource := sources[name]; isSource {
			continue
		}
		if intercepted[name] {
			continue
		}
		rows = append(rows, row{name, len(callers[name])})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n != rows[j].n {
			return rows[i].n > rows[j].n
		}
		return rows[i].name < rows[j].name
	})
	for i, r := range rows {
		if i == 20 {
			break
		}
		fmt.Printf("  %-34s callers=%d\n", r.name, r.n)
	}
	fmt.Printf("  (%d total tainted helpers not intercepted)\n", len(rows))
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// parseOne records every function declared in one file.
func parseOne(fset *token.FileSet, path string, added bool, funcs map[string]*fn) {
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return // a variant file for another platform will not parse everywhere
	}
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		name := fd.Name.Name
		f := &fn{name: name, file: path, line: fset.Position(fd.Pos()).Line, added: added, callees: map[string]bool{}}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if !denied[fun.Name] {
					f.callees[fun.Name] = true
					f.calls = append(f.calls, fun.Name)
				}
			case *ast.SelectorExpr:
				// runtime.x / mp.cheaprand reads are not calls; keep the
				// method name, which is what matters for taint here.
				f.callees[fun.Sel.Name] = true
				f.calls = append(f.calls, fun.Sel.Name)
			}
			return true
		})
		funcs[name] = f
	}
}

func parseDir(dir, patched, pkgName string) (map[string]*fn, error) {
	funcs := map[string]*fn{}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	isGo := func(name string) bool {
		return !strings.HasSuffix(name, "_test.go") && strings.HasSuffix(name, ".go")
	}
	usedPatched := false
	for _, e := range entries {
		if e.IsDir() || !isGo(e.Name()) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		// Prefer the seam-patched copy when one exists: the report should
		// describe the tree that is built, not the pristine runtime.
		if patched != "" {
			if alt := filepath.Join(patched, pkgName, e.Name()); fileExists(alt) {
				path = alt
				usedPatched = true
			}
		}
		parseOne(fset, path, false, funcs)
	}
	if patched != "" {
		if added, err := os.ReadDir(filepath.Join(patched, pkgName)); err == nil {
			for _, e := range added {
				if e.IsDir() || !isGo(e.Name()) || fileExists(filepath.Join(dir, e.Name())) {
					continue
				}
				parseOne(fset, filepath.Join(patched, pkgName, e.Name()), true, funcs)
				usedPatched = true
			}
		}
	}
	if patched != "" && !usedPatched {
		return nil, fmt.Errorf("no seam-patched files under %s/%s -- pass the patch ROOT (e.g. -patched runtime_overlay/patch), not the package subdirectory",
			patched, pkgName)
	}
	return funcs, nil
}

// auditProgram walks a source tree and reports which library entry points that introduce run-to-run variation are called, grouped by directory.
func auditProgram(root, mode string, showCallers bool) int {
	type hit struct {
		rel   string
		line  int
		fn    string
		qual  string
		name  string
		why   string
		goStm int
	}
	var hits []hit
	goSites := map[string]int{}
	fset := token.NewFileSet()
	nfiles, nfuncs := 0, 0

	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			base := filepath.Base(path)
			if base == "vendor" || base == "testdata" || base == ".git" || base == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil
		}
		nfiles++
		rel, _ := filepath.Rel(root, path)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			nfuncs++
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.GoStmt:
					goSites[filepath.Dir(rel)]++
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					id, ok := sel.X.(*ast.Ident)
					if !ok {
						return true
					}
					for _, s := range programSources {
						if id.Name == s.qual && sel.Sel.Name == s.name {
							hits = append(hits, hit{rel, fset.Position(x.Pos()).Line,
								fd.Name.Name, s.qual, s.name, s.why, 0})
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "audit:", err)
		return 1
	}

	byClass := map[string][]hit{}
	for _, h := range hits {
		byClass[h.qual+"."+h.name] = append(byClass[h.qual+"."+h.name], h)
	}
	fmt.Printf("audit: %s — %d files, %d functions, %d source calls, %d go statements\n",
		root, nfiles, nfuncs, len(hits), sumCounts(goSites))

	fmt.Printf("\n== source calls by class ==\n")
	var classes []string
	for c := range byClass {
		classes = append(classes, c)
	}
	sort.Slice(classes, func(i, j int) bool {
		if len(byClass[classes[i]]) != len(byClass[classes[j]]) {
			return len(byClass[classes[i]]) > len(byClass[classes[j]])
		}
		return classes[i] < classes[j]
	})
	for _, c := range classes {
		hs := byClass[c]
		fmt.Printf("  %-22s %5d  %s\n", c, len(hs), hs[0].why)
		if showCallers {
			byDir := map[string]int{}
			for _, h := range hs {
				byDir[filepath.Dir(h.rel)]++
			}
			type d struct {
				k string
				n int
			}
			var ds []d
			for k, n := range byDir {
				ds = append(ds, d{k, n})
			}
			sort.Slice(ds, func(i, j int) bool { return ds[i].n > ds[j].n })
			for i, x := range ds {
				if i == 6 {
					break
				}
				fmt.Printf("         %-58s %d\n", x.k, x.n)
			}
		}
	}

	fmt.Printf("\n== go statements by directory (scheduling points we could reach) ==\n")
	type d struct {
		k string
		n int
	}
	var ds []d
	for k, n := range goSites {
		ds = append(ds, d{k, n})
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].n > ds[j].n })
	for i, x := range ds {
		if i == 12 {
			break
		}
		fmt.Printf("  %-58s %d\n", x.k, x.n)
	}
	fmt.Printf("  (%d directories with go statements)\n", len(ds))
	return 0
}

func sumCounts(m map[string]int) int {
	t := 0
	for _, n := range m {
		t += n
	}
	return t
}
