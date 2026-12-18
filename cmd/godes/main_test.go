package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsQuiet(t *testing.T) {
	quiet := []string{"", "quiet", "0", "off", "false", "no", "none"}
	for _, p := range quiet {
		if !isQuiet(p) {
			t.Errorf("isQuiet(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"slowlink", "degraded", "adversarial@2", "stalleddisk"} {
		if isQuiet(p) {
			t.Errorf("isQuiet(%q) = true, want false", p)
		}
	}
}

func TestGoRootVersion(t *testing.T) {
	dir := t.TempDir()
	// A stock VERSION file carries the release then a build time line; only
	// the first line names the source tree.
	if err := os.WriteFile(filepath.Join(dir, "VERSION"), []byte("go1.27.4\ntime 2026-11-02T20:36:20Z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := goRootVersion(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "go1.27.4" {
		t.Errorf("goRootVersion = %q, want go1.27.4", got)
	}
}

func TestTrackedPatchVersions(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"goroot-go1.27.4.patch", "goroot-go1.27.3.patch", "overlay.json", "goroot.patch"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := trackedPatchVersions(dir)
	want := []string{"go1.27.3", "go1.27.4"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("trackedPatchVersions = %v, want %v", got, want)
	}
}

func TestOverlayUnsupported(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"goroot-go1.27.4.patch", "goroot-go1.27.3.patch"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := overlayUnsupported(dir, "go1.27.5")
	if err == nil {
		t.Fatal("overlayUnsupported accepted go1.27.5")
	}
	for _, want := range []string{"unsupported toolchain go1.27.5", "tracked: go1.27.3, go1.27.4", "SUPPORTED_GO"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("overlayUnsupported error %q does not contain %q", err, want)
		}
	}
	err = overlayUnsupported(dir, "go1.27.4-dst.17")
	if err == nil || !strings.Contains(err.Error(), "patched tree") {
		t.Errorf("overlayUnsupported for a patched tree = %v, want the stock-release hint", err)
	}
}

func TestCheckOverlayMeta(t *testing.T) {
	good := []byte(`{"go":"go1.27.4","goos":"linux","goarch":"amd64"}`)
	if err := checkOverlayMeta(good, "go1.27.4", "linux", "amd64"); err != nil {
		t.Fatalf("checkOverlayMeta rejected a matching overlay: %v", err)
	}
	stale := []byte(`{"go":"go1.27.3","goos":"linux","goarch":"amd64"}`)
	err := checkOverlayMeta(stale, "go1.27.4", "linux", "amd64")
	if err == nil {
		t.Fatal("checkOverlayMeta accepted an overlay generated for go1.27.3")
	}
	for _, want := range []string{"generated for go1.27.3", "active toolchain is go1.27.4", "make overlay"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("stale meta error %q does not contain %q", err, want)
		}
	}
	wrongTarget := []byte(`{"go":"go1.27.4","goos":"darwin","goarch":"arm64"}`)
	err = checkOverlayMeta(wrongTarget, "go1.27.4", "linux", "amd64")
	if err == nil || !strings.Contains(err.Error(), "generated for darwin/arm64") {
		t.Errorf("checkOverlayMeta for another target = %v, want the target mismatch", err)
	}
	if err := checkOverlayMeta([]byte("not json"), "go1.27.4", "linux", "amd64"); err == nil {
		t.Error("checkOverlayMeta accepted malformed JSON")
	}
}

func TestCheckOverlayGOROOT(t *testing.T) {
	good := []byte(`{"Replace":{"/opt/go/src/runtime/proc.go":"/tmp/proc.go","/opt/go/src/runtime/zz_seam_platform.go":"/tmp/zz.go"}}`)
	if err := checkOverlayGOROOT(good, "/opt/go"); err != nil {
		t.Fatalf("checkOverlayGOROOT rejected its own GOROOT: %v", err)
	}
	foreign := []byte(`{"Replace":{"/other/go/src/runtime/proc.go":"/tmp/proc.go"}}`)
	err := checkOverlayGOROOT(foreign, "/opt/go")
	if err == nil {
		t.Fatal("checkOverlayGOROOT accepted a foreign GOROOT")
	}
	for _, want := range []string{"/other/go/src/runtime/proc.go", "/opt/go", "make overlay"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("foreign overlay error %q does not contain %q", err, want)
		}
	}
	if err := checkOverlayGOROOT([]byte(`{"Replace":{}}`), "/opt/go"); err == nil {
		t.Error("checkOverlayGOROOT accepted an empty replacement map")
	}
	if err := checkOverlayGOROOT([]byte("not json"), "/opt/go"); err == nil {
		t.Error("checkOverlayGOROOT accepted malformed JSON")
	}
}

func TestFirstOverlayDiff(t *testing.T) {
	got := firstOverlayDiff([]byte("a\nb\nc\n"), []byte("a\nB\nc\n"))
	for _, want := range []string{"line 2", "tracked:   b", "generated: B"} {
		if !strings.Contains(got, want) {
			t.Errorf("firstOverlayDiff = %q, want it to contain %q", got, want)
		}
	}
	if got := firstOverlayDiff([]byte("same\n"), []byte("same\n")); !strings.Contains(got, "trailing") {
		t.Errorf("firstOverlayDiff on equal input = %q, want the trailing-bytes fallback", got)
	}
}

func TestFindBench(t *testing.T) {
	if b, ok := findBench("etcd"); !ok || b.Dir != "bench/etcd" {
		t.Fatalf("findBench(etcd) = %+v, %v", b, ok)
	}
	if b, ok := findBench("cockroach"); !ok || b.Dir != "bench/cockroach" ||
		b.QuietTags != "dstseam,stdmalloc,untested_go_version" ||
		b.FaultTags != "dstseam,dstfault,stdmalloc,untested_go_version" {
		t.Fatalf("findBench(cockroach) = %+v, %v", b, ok)
	}
	if _, ok := findBench("no-such-bench"); ok {
		t.Fatal("findBench accepted an unknown bench")
	}
	if _, ok := findBench("example"); ok {
		t.Fatal("the moved worker-pool bench is still registered as example")
	}
}

func TestResolveBenchTarget(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "mybench")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, "etcd"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(parent, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(parent, "notadir.go")
	if err := os.WriteFile(file, []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		arg      string
		cwd      string
		wantPath bool
		wantName string
		wantDir  string
		wantErr  string
	}{
		{name: "registered name", arg: "etcd", wantName: "etcd"},
		{name: "registered name wins", arg: "etcd", cwd: parent, wantName: "etcd"},
		{name: "cockroach registered name", arg: "cockroach", wantName: "cockroach"},
		{name: "absolute directory", arg: dir, wantPath: true, wantName: "mybench", wantDir: dir},
		{name: "relative directory", arg: "mybench", cwd: parent, wantPath: true, wantName: "mybench", wantDir: dir},
		{name: "parent relative directory", arg: "../mybench", cwd: nested, wantPath: true, wantName: "mybench", wantDir: dir},
		{name: "dot", arg: ".", cwd: parent, wantPath: true, wantName: filepath.Base(parent), wantDir: parent},
		{name: "explicit relative missing", arg: "./absent", cwd: parent, wantErr: "no directory at"},
		{name: "parent relative missing", arg: "../absent", cwd: nested, wantErr: "no directory at"},
		{name: "absolute missing", arg: filepath.Join(parent, "absent"), wantErr: "no directory at"},
		{name: "existing file", arg: file, wantErr: "is a file"},
		{name: "unknown name", arg: "no-such-bench", cwd: parent, wantErr: "unknown bench"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.cwd != "" {
				t.Chdir(c.cwd)
			}
			got, err := resolveBenchTarget(c.arg)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("resolveBenchTarget(%q) error = %v, want it to contain %q", c.arg, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBenchTarget(%q): %v", c.arg, err)
			}
			if got.path != c.wantPath {
				t.Errorf("resolveBenchTarget(%q).path = %v, want %v", c.arg, got.path, c.wantPath)
			}
			if got.spec.Name != c.wantName {
				t.Errorf("resolveBenchTarget(%q).spec.Name = %q, want %q", c.arg, got.spec.Name, c.wantName)
			}
			if c.wantPath {
				if got.dir != c.wantDir {
					t.Errorf("resolveBenchTarget(%q).dir = %q, want %q", c.arg, got.dir, c.wantDir)
				}
				if !filepath.IsAbs(got.dir) {
					t.Errorf("resolveBenchTarget(%q).dir = %q, want absolute", c.arg, got.dir)
				}
			} else if got.dir != "" {
				t.Errorf("resolveBenchTarget(%q).dir = %q for a registered bench, want empty", c.arg, got.dir)
			}
		})
	}
}

func TestResolveBenchRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	runnerDir := root

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "go.mod"), []byte("module example.com/ext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "mybench")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outside, "relroot"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		env       string
		cwd       string
		target    string
		runnerDir string
		listErr   error
		want      string
		wantErr   []string
		wantCalls int
	}{
		{name: "GODES_ROOT wins", env: root, cwd: outside, target: target, want: root},
		{name: "GODES_ROOT relative", env: "relroot", cwd: outside, want: filepath.Join(outside, "relroot")},
		{name: "walk up from nested directory", cwd: nested, want: root},
		{name: "target module go list", cwd: outside, target: target, runnerDir: runnerDir, want: root, wantCalls: 1},
		{name: "go list returns a non-checkout", cwd: outside, target: target, runnerDir: target,
			wantErr: []string{"go list returned", "GoDES checkout"}, wantCalls: 1},
		{name: "go list fails", cwd: outside, target: target, listErr: errors.New("module not found"),
			wantErr: []string{"set GODES_ROOT", "module not found"}, wantCalls: 1},
		{name: "GODES_ROOT is missing", env: filepath.Join(outside, "absent"), cwd: outside,
			wantErr: []string{"not a directory"}},
		{name: "no target and no checkout", cwd: outside, wantErr: []string{"set GODES_ROOT"}, wantCalls: 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			getenv := func(k string) string {
				if k == "GODES_ROOT" {
					return c.env
				}
				return ""
			}
			getwd := func() (string, error) { return c.cwd, nil }
			listModule := func(dir string) (string, error) {
				calls++
				if dir != c.target {
					t.Errorf("go list ran in %q, want the target %q", dir, c.target)
				}
				return c.runnerDir, c.listErr
			}
			got, err := resolveBenchRoot(c.target, getenv, getwd, listModule)
			if len(c.wantErr) > 0 {
				if err == nil {
					t.Fatalf("resolveBenchRoot() = %q, want an error", got)
				}
				for _, want := range c.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("resolveBenchRoot() error = %q, want it to contain %q", err, want)
					}
				}
				if calls != c.wantCalls {
					t.Errorf("go list called %d times, want %d", calls, c.wantCalls)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBenchRoot(): %v", err)
			}
			if got != c.want {
				t.Errorf("resolveBenchRoot() = %q, want %q", got, c.want)
			}
			if calls != c.wantCalls {
				t.Errorf("go list called %d times, want %d", calls, c.wantCalls)
			}
		})
	}
}

func TestRootFromModuleDir(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		dir  string
		want string
		ok   bool
	}{
		{name: "checkout", dir: root, want: root, ok: true},
		{name: "module cache", dir: "/tmp/mod/github.com/lawRathod/GoDES@v0.0.0", ok: false},
		{name: "not the module root", dir: filepath.Join(root, "bench", "etcd"), ok: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := rootFromModuleDir(c.dir)
			if ok != c.ok || got != c.want {
				t.Fatalf("rootFromModuleDir(%q) = %q, %v; want %q, %v", c.dir, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestBenchBuildHint(t *testing.T) {
	tags := "dstseam,dstfault"
	cases := []struct {
		name   string
		output string
		want   string
	}{
		{name: "tag excludes the package", output: "package x: build constraints exclude all Go files in /x", want: "build constraints"},
		{name: "no go files", output: "no Go files in /x", want: "no Go files"},
		{name: "unrelated failure", output: "cannot find package", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := benchBuildHint(c.output, "/x", tags)
			if c.want == "" {
				if got != "" {
					t.Fatalf("benchBuildHint(%q) = %q, want empty", c.output, got)
				}
				return
			}
			if !strings.Contains(got, c.want) {
				t.Fatalf("benchBuildHint(%q) = %q, want it to contain %q", c.output, got, c.want)
			}
		})
	}
}

func TestSelectsOtherTests(t *testing.T) {
	cases := []struct {
		extra []string
		want  bool
	}{
		{nil, false},
		{[]string{"-timeout", "10m"}, false},
		{[]string{"-run", "^TestFoo$"}, true},
		{[]string{"-run=^TestFoo$"}, true},
		{[]string{"-list", "."}, true},
	}
	for _, c := range cases {
		if got := selectsOtherTests(c.extra); got != c.want {
			t.Errorf("selectsOtherTests(%v) = %v, want %v", c.extra, got, c.want)
		}
	}
}

func TestMergeEnvOverridesWithoutDuplicates(t *testing.T) {
	base := []string{"A=1", "B=2", "C=3"}
	got := mergeEnv(base, map[string]string{"B": "20", "D": "4"})
	want := map[string]string{"A": "1", "B": "20", "C": "3", "D": "4"}
	seen := map[string]int{}
	for _, kv := range got {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("environment entry %q has no '='", kv)
		}
		seen[k]++
	}
	for k := range want {
		if seen[k] != 1 {
			t.Errorf("env %s appears %d times, want once", k, seen[k])
		}
	}
}

func TestOverlayForQuietNeedsNoFile(t *testing.T) {
	root := t.TempDir()
	got, err := overlayFor(root, "")
	if err != nil || got != "" {
		t.Fatalf("overlayFor quiet = %q, %v; want empty, nil", got, err)
	}
}

func TestOverlayForMissingFails(t *testing.T) {
	root := t.TempDir()
	_, err := overlayFor(root, "dstseam")
	if err == nil {
		t.Fatal("overlayFor accepted a missing overlay")
	}
}

func TestEnvironmentResolvesPinFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "world.pins")
	if err := os.WriteFile(path, []byte("x=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := environment(root, benchSpec{Name: "x"}, "dstseam", "", "1", "", "", "", "", "",
		nil, []string{"world.pins"}, false, false, false, runContext{})
	found := false
	for _, kv := range env {
		if kv == "DSTPINFILE="+path {
			found = true
		}
	}
	if !found {
		t.Fatalf("DSTPINFILE not resolved to %s in %v", path, env)
	}
}

func TestTagsForProfileIsOneRule(t *testing.T) {
	temporal := benchSpec{QuietTags: "integration,dstseam", FaultTags: "integration,dstseam,dstfault"}
	if got := tagsForProfile(temporal, "quiet"); got != temporal.QuietTags {
		t.Fatalf("quiet tags = %q, want %q", got, temporal.QuietTags)
	}
	if got := tagsForProfile(temporal, "adversarial"); got != temporal.FaultTags {
		t.Fatalf("fault tags = %q, want %q", got, temporal.FaultTags)
	}
	faults := benchSpec{QuietTags: "integration,dstseam,dstfault", FaultTags: "integration,dstseam,dstfault"}
	if got := tagsForProfile(faults, "quiet"); got != faults.QuietTags {
		t.Fatalf("faults-registration quiet tags = %q, want %q", got, faults.QuietTags)
	}
}

func TestEnvironmentDropsAmbientShell(t *testing.T) {
	t.Setenv("TERM", "xterm-junk")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh-junk")
	t.Setenv("LANG", "junk")
	t.Setenv("PATH", "/a/very/long/path:/another/long/path:/usr/bin")
	t.Setenv("TEMPORAL_PINS", "layout=multi")
	root := t.TempDir()
	env := environment(root, benchSpec{Name: "temporal", Env: temporalBenchEnv},
		"integration,dstseam", "", "1", "", "", "", "", "",
		nil, nil, false, false, false, runContext{})
	seen := map[string]string{}
	for i, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("environment entry %q has no '='", kv)
		}
		if i > 0 && env[i-1] > kv {
			t.Fatalf("environment is not sorted: %q before %q", env[i-1], kv)
		}
		seen[name] = value
	}
	for _, name := range []string{"TERM", "SSH_AUTH_SOCK", "LANG"} {
		if _, ok := seen[name]; ok {
			t.Errorf("%s leaked from the shell", name)
		}
	}
	if got := seen["PATH"]; got != runPath {
		t.Errorf("PATH = %q, want fixed %q", got, runPath)
	}
	if got := seen["TEMPORAL_PINS"]; got != "layout=multi" {
		t.Errorf("declared TEMPORAL_PINS = %q, want layout=multi", got)
	}
}

func TestEnvironmentKeepsResolvedSchedule(t *testing.T) {
	t.Setenv("DSTFAULTS_RESOLVED", `[{"site":"plant.toxic","kind":"delay"}]`)
	env := environment(t.TempDir(), benchSpec{Name: "shrink"}, "dstseam,dstfault", "", "1", "", "", "", "", "",
		nil, nil, false, false, false, runContext{})
	found := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "DSTFAULTS_RESOLVED=") {
			found = true
		}
	}
	if !found {
		t.Fatal("DSTFAULTS_RESOLVED was dropped from a shrink candidate's environment")
	}
}
