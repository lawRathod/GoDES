package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestBenchEnvironmentReadsGoThroughRunner keeps a bench from reading the host
// environment behind Run's back. A direct os.Getenv would select a world the
// record never captures, so replay could run something else; runner.Getenv
// records the name and Run refuses it unless Bench.Env declares it.
func TestBenchEnvironmentReadsGoThroughRunner(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller cannot name this test file")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	dirs := []string{
		filepath.Join(root, "bench", "cockroach"),
		filepath.Join(root, "bench", "etcd"),
		filepath.Join(root, "bench", "etcdwatch"),
		filepath.Join(root, "bench", "temporal"),
		filepath.Join(root, "examples", "kvstore"),
		filepath.Join(root, "cmd", "godes", "testdata", "godestest"),
	}
	reads := map[string]bool{"Getenv": true, "LookupEnv": true, "Environ": true}
	found := map[string][]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "third_party" || d.Name() == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "os" {
					return true
				}
				if _, ok := reads[sel.Sel.Name]; ok {
					found[rel] = append(found[rel], "os."+sel.Sel.Name)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("scanning %s: %v", dir, err)
		}
	}
	for path, calls := range found {
		t.Errorf("%s calls %s: read through runner.Getenv (or godes.Getenv) and declare the name in Env, "+
			"so the value is recorded and replay restores it", path, strings.Join(calls, ", "))
	}
}
