package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestXSysCopyPristine is the drift gate: every tracked file in
// third_party/x-sys must be byte-identical to the official
// golang.org/x/sys@<version> module, fetched through the module cache or proxy
// and verified against the h1 sums the bench modules commit. The copy may be
// pruned (the pruner is re-run and its file set compared), but no byte of a
// kept file may differ. LICENSE and PATENTS are kept and hashed like the rest.
func TestXSysCopyPristine(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	copyDir := filepath.Join(root, xsysRepoPath)
	version, err := xsysProvenanceVersion(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	supported, err := mkpatchSupportedModules(root)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPair(supported, xsysModule, version) {
		t.Fatalf("%s %s is not in mkpatch.py's MODULE_SPECS (supported: %s)",
			xsysModule, version, formatPairs(supported))
	}
	mod, err := fetchXSysModule(root, version)
	if err != nil {
		t.Fatal(err)
	}
	diffs, err := compareXSysCopy(copyDir, mod.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 0 {
		t.Fatalf("%s has drifted from %s %s:\n  %s", xsysRepoPath, xsysModule, version, strings.Join(diffs, "\n  "))
	}
}

// TestXSysCopyRejectsDrift is the failing control for the comparison: one
// changed byte in a copied file must be reported.
func TestXSysCopyRejectsDrift(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	copyDir := filepath.Join(root, xsysRepoPath)
	version, err := xsysProvenanceVersion(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	mod, err := fetchXSysModule(root, version)
	if err != nil {
		t.Fatal(err)
	}
	tampered := filepath.Join(t.TempDir(), "xsys")
	if err := os.CopyFS(tampered, os.DirFS(copyDir)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tampered, "unix", "syscall.go")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	diffs, err := compareXSysCopy(tampered, mod.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || diffs[0] != "changed unix/syscall.go" {
		t.Fatalf("compareXSysCopy = %v, want one changed unix/syscall.go", diffs)
	}
}

// TestBenchRefusesUnsupportedXSys exercises the refusal check with fake
// module files: a mismatch names the supported version, and a missing or
// wrong replace names the tracked copy. No download is involved; go mod edit
// only parses the go.mod.
func TestBenchRefusesUnsupportedXSys(t *testing.T) {
	requireOverlay(t)
	root, err := benchRoot("")
	if err != nil {
		t.Fatal(err)
	}
	writeMod := func(require, replace string) string {
		dir := t.TempDir()
		body := "module fakebench\n\ngo 1.27.3\n"
		if require != "" {
			body += "\nrequire golang.org/x/sys " + require + "\n"
		}
		if replace != "" {
			body += "\nreplace golang.org/x/sys => " + replace + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	good := filepath.Join(root, xsysRepoPath)

	err = checkBenchXSysDir(root, writeMod("v0.48.0", ""))
	if err == nil || !strings.Contains(err.Error(), "v0.47.0") || !strings.Contains(err.Error(), "supports") {
		t.Fatalf("unsupported version error = %v, want the supported version named", err)
	}
	err = checkBenchXSysDir(root, writeMod("v0.47.0", ""))
	if err == nil || !strings.Contains(err.Error(), "tracked copy") || !strings.Contains(err.Error(), good) {
		t.Fatalf("missing replace error = %v, want the tracked copy named", err)
	}
	err = checkBenchXSysDir(root, writeMod("v0.47.0", t.TempDir()))
	if err == nil || !strings.Contains(err.Error(), "not the tracked copy") {
		t.Fatalf("wrong replace error = %v, want the tracked copy named", err)
	}
	if err := checkBenchXSysDir(root, writeMod("v0.47.0", good)); err != nil {
		t.Fatalf("correct require and replace refused: %v", err)
	}
	if err := checkBenchXSysDir(root, writeMod("", "")); err != nil {
		t.Fatalf("module without x/sys refused: %v", err)
	}
	for _, rel := range []string{"bench/etcd", "bench/etcdwatch", "bench/etcdwatch/fixed", "bench/temporal", "runtime_overlay/check"} {
		if err := checkBenchXSysDir(root, filepath.Join(root, rel)); err != nil {
			t.Fatalf("committed %s module refused: %v", rel, err)
		}
	}
}
