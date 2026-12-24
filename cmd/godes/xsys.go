package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/build"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// The x/sys replacement module. Go refuses -overlay replacements beneath
// GOMODCACHE, so the benches build a tracked copy instead. The copy is
// pruned to the one platform GoDES supports (linux/amd64) and the
// packages the benches import (xsysPackages); every other file is proved
// identical to the official module by TestXSysCopyPristine, and `godes xsys
// copy` rebuilds it from a version after its go.sum entry is in the benches.
const (
	xsysModule     = "golang.org/x/sys"
	xsysRepoPath   = "third_party/x-sys"
	xsysProvenance = "PROVENANCE.json"
	xsysSumFiles   = "bench/etcd/go.sum,bench/etcdwatch/go.sum,bench/etcdwatch/fixed/go.sum,bench/temporal/go.sum,runtime_overlay/check/go.sum"
)

// xsysPackages are the module's packages the benches import. go list -deps in
// bench/etcd and bench/temporal names unix and cpu; bench/cockroach adds
// execabs, which sentry-go imports.
var xsysPackages = []string{"unix", "cpu", "execabs"}

// xsysRootFiles are the module-root files the copy keeps besides the packages.
// LICENSE and PATENTS are not optional: the copy redistributes the module.
var xsysRootFiles = []string{"go.mod", "LICENSE", "PATENTS", "README.md"}

// xsysProvenanceFile records how the copy was produced. The test does not trust
// it: it re-prunes the official module and compares every byte.
type xsysProvenanceFile struct {
	Module   string            `json:"module"`
	Version  string            `json:"version"`
	Sum      string            `json:"sum"`
	GoModSum string            `json:"go_mod_sum"`
	Target   string            `json:"target"`
	Packages []string          `json:"packages"`
	Files    map[string]string `json:"files"` // repo-relative to the module root -> sha256
}

type xsysModuleInfo struct {
	Path     string `json:"Path"`
	Version  string `json:"Version"`
	Dir      string `json:"Dir"`
	Sum      string `json:"Sum"`
	GoModSum string `json:"GoModSum"`
}

// xsysCopyCommand implements `godes xsys copy -version V [-dir DIR] [-check]`.
func xsysCopyCommand(args []string) error {
	version, dir, check := "", xsysRepoPath, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-version", "--version":
			if i+1 >= len(args) {
				return errors.New("xsys copy: -version needs a module version, for example v0.47.0")
			}
			version = args[i+1]
			i++
		case "-dir", "--dir":
			if i+1 >= len(args) {
				return errors.New("xsys copy: -dir needs a directory")
			}
			dir = args[i+1]
			i++
		case "-check", "--check":
			check = true
		case "-h", "--help":
			fmt.Print(xsysUsage)
			return nil
		default:
			return fmt.Errorf("xsys copy: unknown argument %q", args[i])
		}
	}
	if check && version == "" {
		var err error
		if version, err = xsysProvenanceVersion(dir); err != nil {
			return err
		}
	}
	if version == "" {
		return errors.New("xsys copy: -version is required, for example -version v0.47.0")
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	supported, err := mkpatchSupportedModules(root)
	if err != nil {
		return err
	}
	if !containsPair(supported, xsysModule, version) {
		return fmt.Errorf("xsys copy: %s %s is not a supported module version in runtime_overlay/mkpatch.py (supported: %s)\n"+
			"       Add it to MODULE_SPECS and add its recipes first, the same way a new Go release needs its anchors and patch",
			xsysModule, version, formatPairs(supported))
	}
	mod, err := fetchXSysModule(root, version)
	if err != nil {
		return err
	}
	if check {
		diffs, err := compareXSysCopy(dir, mod.Dir)
		if err != nil {
			return err
		}
		if len(diffs) > 0 {
			return fmt.Errorf("xsys copy: %s differs from %s %s:\n  %s", dir, xsysModule, version, strings.Join(diffs, "\n  "))
		}
		files, err := xsysPrunedFiles(mod.Dir)
		if err != nil {
			return err
		}
		fmt.Printf("xsys: %s matches %s %s (%d files)\n", dir, xsysModule, version, len(files))
		return nil
	}
	n, err := writeXSysCopy(dir, mod)
	if err != nil {
		return err
	}
	fmt.Printf("xsys: wrote %d files from %s %s to %s (linux/amd64, %s; sum %s)\n",
		n, xsysModule, version, dir, strings.Join(xsysPackages, "+"), mod.Sum)
	return nil
}

const xsysUsage = `usage:
  godes xsys copy -version V [-dir DIR] [-check]

Rebuilds the tracked golang.org/x/sys replacement module (default
third_party/x-sys) from the module cache or proxy. The copy keeps only the
linux/amd64 build of the unix, cpu and execabs packages plus go.mod, LICENSE, PATENTS
and README, and records the official module sum in PROVENANCE.json. -check
compares an existing copy with a fresh prune and writes nothing.
`

// fetchXSysModule downloads (or reads from the cache) one module version and
// verifies it against the h1 sums the bench go.sum files already commit.
func fetchXSysModule(root, version string) (*xsysModuleInfo, error) {
	want, err := xsysGoSum(root, version)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "godes-xsys-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module godes-xsys\n\ngo 1.27.3\n"), 0o644); err != nil {
		return nil, err
	}
	cmd := exec.Command("go", "mod", "download", "-json", xsysModule+"@"+version)
	cmd.Dir = tmp
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local", "GOFLAGS": ""})
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("xsys copy: go mod download %s@%s: %w (a new version must first be a bench requirement, so its go.sum entry exists)", xsysModule, version, err)
	}
	var mod xsysModuleInfo
	if err := json.Unmarshal(out, &mod); err != nil {
		return nil, fmt.Errorf("xsys copy: parse go mod download: %w", err)
	}
	if mod.Dir == "" || mod.Sum == "" {
		return nil, fmt.Errorf("xsys copy: go mod download named no directory or sum for %s@%s", xsysModule, version)
	}
	if mod.Sum != want {
		return nil, fmt.Errorf("xsys copy: %s@%s has sum %s, but the bench go.sum files commit %s; refusing the copy", xsysModule, version, mod.Sum, want)
	}
	return &mod, nil
}

// xsysGoSum returns the one h1 sum every bench module commits for version.
func xsysGoSum(root, version string) (string, error) {
	want := ""
	for _, rel := range strings.Split(xsysSumFiles, ",") {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return "", fmt.Errorf("xsys copy: read %s: %w", rel, err)
		}
		found := ""
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[0] == xsysModule && fields[1] == version && strings.HasPrefix(fields[2], "h1:") {
				found = fields[2]
				break
			}
		}
		if found == "" {
			return "", fmt.Errorf("xsys copy: %s has no %s %s h1 entry; add the requirement with `go get %s@%s` in that module first",
				rel, xsysModule, version, xsysModule, version)
		}
		if want == "" {
			want = found
		} else if found != want {
			return "", fmt.Errorf("xsys copy: %s commits %s for %s %s, but another bench commits %s; the go.sum files disagree",
				rel, found, xsysModule, version, want)
		}
	}
	return want, nil
}

// writeXSysCopy replaces dir with a fresh prune of mod.Dir and its provenance.
func writeXSysCopy(dir string, mod *xsysModuleInfo) (int, error) {
	files, err := xsysPrunedFiles(mod.Dir)
	if err != nil {
		return 0, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return 0, err
	}
	prov := xsysProvenanceFile{
		Module:   mod.Path,
		Version:  mod.Version,
		Sum:      mod.Sum,
		GoModSum: mod.GoModSum,
		Target:   "linux/amd64",
		Packages: append([]string(nil), xsysPackages...),
		Files:    map[string]string{},
	}
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(mod.Dir, rel))
		if err != nil {
			return 0, err
		}
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return 0, err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return 0, err
		}
		prov.Files[rel] = sha256Hex(b)
	}
	raw, err := json.MarshalIndent(prov, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(dir, xsysProvenance), append(raw, '\n'), 0o644); err != nil {
		return 0, err
	}
	return len(files), nil
}

// xsysPrunedFiles lists the files the copy keeps, relative to the module root.
// It uses go/build's MatchFile, the same rule the go command uses to choose a
// package's files, for both cgo settings so a later cgo build still has its
// alternatives. Test files and the generators' //go:build ignore files are
// excluded because neither is part of a bench build.
func xsysPrunedFiles(moduleDir string) ([]string, error) {
	var files []string
	for _, name := range xsysRootFiles {
		if _, err := os.Stat(filepath.Join(moduleDir, name)); err != nil {
			return nil, fmt.Errorf("xsys copy: %s is missing from %s: %w", name, moduleDir, err)
		}
		files = append(files, name)
	}
	for _, pkg := range xsysPackages {
		dir := filepath.Join(moduleDir, pkg)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("xsys copy: read %s: %w", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasSuffix(name, "_test.go") || !xsysBuildFile(name) {
				continue
			}
			matched := false
			for _, cgo := range []bool{true, false} {
				for _, tags := range [][]string{nil, {"race"}, {"msan"}, {"asan"}} {
					ctx := build.Default
					ctx.GOOS, ctx.GOARCH = "linux", "amd64"
					ctx.CgoEnabled = cgo
					ctx.BuildTags = tags
					ok, err := ctx.MatchFile(dir, name)
					if err != nil {
						return nil, fmt.Errorf("xsys copy: match %s: %w", filepath.Join(pkg, name), err)
					}
					if ok {
						matched = true
						break
					}
				}
				if matched {
					break
				}
			}
			if matched {
				files = append(files, filepath.ToSlash(filepath.Join(pkg, name)))
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

func xsysBuildFile(name string) bool {
	return strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".s") || strings.HasSuffix(name, ".S")
}

// compareXSysCopy checks an existing copy against a fresh prune of moduleDir.
// It reports every missing, extra or changed file; an empty slice is a match.
func compareXSysCopy(dir, moduleDir string) ([]string, error) {
	files, err := xsysPrunedFiles(moduleDir)
	if err != nil {
		return nil, err
	}
	want := map[string]string{}
	for _, rel := range files {
		b, err := os.ReadFile(filepath.Join(moduleDir, rel))
		if err != nil {
			return nil, err
		}
		want[rel] = sha256Hex(b)
	}
	have := map[string]string{}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == xsysProvenance {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		have[rel] = sha256Hex(b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	var diffs []string
	for rel, sum := range want {
		switch got, ok := have[rel]; {
		case !ok:
			diffs = append(diffs, "missing "+rel)
		case got != sum:
			diffs = append(diffs, "changed "+rel)
		}
	}
	for rel := range have {
		if _, ok := want[rel]; !ok {
			diffs = append(diffs, "extra "+rel)
		}
	}
	sort.Strings(diffs)
	return diffs, nil
}

func xsysProvenanceVersion(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, xsysProvenance))
	if err != nil {
		return "", fmt.Errorf("xsys copy: read %s: %w", filepath.Join(dir, xsysProvenance), err)
	}
	var prov xsysProvenanceFile
	if err := json.Unmarshal(b, &prov); err != nil {
		return "", fmt.Errorf("xsys copy: parse %s: %w", filepath.Join(dir, xsysProvenance), err)
	}
	return prov.Version, nil
}

// mkpatchSupportedModules asks the one source of truth, mkpatch.py, which
// module versions have recipes. It prints "module version" lines.
func mkpatchSupportedModules(root string) ([][2]string, error) {
	cmd := exec.Command("python3", "-I", "runtime_overlay/mkpatch.py", "--supported-modules")
	cmd.Dir = root
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("xsys: mkpatch.py --supported-modules: %w", err)
	}
	var pairs [][2]string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 {
			pairs = append(pairs, [2]string{fields[0], fields[1]})
		}
	}
	if len(pairs) == 0 {
		return nil, errors.New("xsys: mkpatch.py --supported-modules printed nothing")
	}
	return pairs, nil
}

func containsPair(pairs [][2]string, a, b string) bool {
	for _, p := range pairs {
		if p[0] == a && p[1] == b {
			return true
		}
	}
	return false
}

func formatPairs(pairs [][2]string) string {
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p[0] + " " + p[1]
	}
	return strings.Join(out, ", ")
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// checkBenchXSysDir refuses a bench whose module does not build the tracked
// x/sys copy. Go refuses overlays beneath GOMODCACHE, so a module that requires
// x/sys without the replace silently gets the host wrappers. The check runs for
// godes bench/check/build; a plain go build or go vet uses the committed replace
// and needs no godes.
func checkBenchXSysDir(root, dir string) error {
	versions, copyRel, err := xsysOverlayMeta(root)
	if err != nil {
		return err
	}
	if len(versions) == 0 {
		return nil
	}
	require, err := moduleXSysVersion(dir)
	if err != nil {
		return err
	}
	if require == "" {
		return nil
	}
	if !containsString(versions, require) {
		return unsupportedXSysError("bench "+dir, require, versions)
	}
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = dir
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("bench %s: go mod edit -json: %w", dir, err)
	}
	var mod struct {
		Replace []struct {
			Old struct{ Path string }
			New struct {
				Path    string
				Version string
			}
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return fmt.Errorf("bench %s: go mod edit -json printed no usable JSON: %w", dir, err)
	}
	var replace *struct {
		Old struct{ Path string }
		New struct {
			Path    string
			Version string
		}
	}
	for i := range mod.Replace {
		if mod.Replace[i].Old.Path == xsysModule {
			replace = &mod.Replace[i]
			break
		}
	}
	if replace == nil || replace.New.Version != "" {
		return fmt.Errorf("bench %s: requires %s %s but has no directory replace for it.\n"+
			"       Add `replace %s => %s` to its go.mod: Go refuses -overlay entries beneath GOMODCACHE, so x/sys must build from the tracked copy.\n"+
			"       A module run with `go tool godes test` gets that replace from a generated -modfile instead",
			dir, xsysModule, require, xsysModule, filepath.Join(root, copyRel))
	}
	got := replace.New.Path
	if !filepath.IsAbs(got) {
		got = filepath.Join(dir, got)
	}
	if filepath.Clean(got) != filepath.Clean(filepath.Join(root, copyRel)) {
		return fmt.Errorf("bench %s: replaces %s with %s, not the tracked copy %s.\n"+
			"       Use `replace %s => %s`, or run `go tool godes overlay gen` if the copy moved",
			dir, xsysModule, replace.New.Path, filepath.Join(root, copyRel), xsysModule, filepath.Join(root, copyRel))
	}
	return nil
}

// xsysOverlayMeta is the generated overlay's statement of which x/sys versions
// the tracked copy covers and where that copy lives, relative to the checkout.
// No metadata means no overlay has been generated, which its own caller reports.
func xsysOverlayMeta(root string) (versions []string, copyRel string, err error) {
	metaPath := filepath.Join(root, "runtime_overlay", "patch", "overlay.meta.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, "", nil
	}
	var meta overlayMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, "", fmt.Errorf("overlay metadata %s is malformed: %w", metaPath, err)
	}
	versions, copyRel = meta.Modules[xsysModule], meta.ModuleRoots[xsysModule]
	if len(versions) > 0 && copyRel == "" {
		return nil, "", fmt.Errorf("overlay metadata names %s versions but no module root; run `go tool godes overlay gen`", xsysModule)
	}
	return versions, copyRel, nil
}

// moduleXSysVersion is the module's golang.org/x/sys requirement, or "" when it
// names none.
func moduleXSysVersion(dir string) (string, error) {
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = dir
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local"})
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("module %s: go mod edit -json: %w", dir, err)
	}
	var mod struct {
		Require []struct {
			Path    string
			Version string
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return "", fmt.Errorf("module %s: go mod edit -json printed no usable JSON: %w", dir, err)
	}
	for _, r := range mod.Require {
		if r.Path == xsysModule {
			return r.Version, nil
		}
	}
	return "", nil
}

// unsupportedXSysError is the one refusal both a bench and `godes test` give: a
// requirement the tracked copy cannot satisfy must never build silently.
func unsupportedXSysError(where, got string, versions []string) error {
	supported := strings.Join(versions, ", ")
	return fmt.Errorf("%s: requires %s %s, but this checkout supports %s.\n"+
		"       Go refuses -overlay entries beneath GOMODCACHE, so x/sys is built from a tracked copy.\n"+
		"       Pin %s %s, or add this version to runtime_overlay/mkpatch.py's MODULE_SPECS with its recipes and run `go tool godes xsys copy -version %s`",
		where, xsysModule, got, supported, xsysModule, versions[0], got)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
