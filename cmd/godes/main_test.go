package main

import (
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

func TestNormalizeGoVersion(t *testing.T) {
	cases := map[string]string{
		"go1.27.3":            "go1.27.3",
		"go1.27.3-X:nodwarf5": "go1.27.3",
		"go1.26.6":            "go1.26.6",
		"devel go1.28-abcdef": "devel go1.28",
		// A custom tree suffix names different sources; it must not collapse to
		// the release version, or a -dst.N tree would look equal to stock.
		"go1.27.3-dst.17": "go1.27.3-dst.17",
	}
	for in, want := range cases {
		if got := normalizeGoVersion(in); got != want {
			t.Errorf("normalizeGoVersion(%q) = %q, want %q", in, got, want)
		}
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
	if b, ok := findBench("raft"); !ok || b.Dir != "spotlight/raft" {
		t.Fatalf("findBench(raft) = %+v, %v", b, ok)
	}
	if _, ok := findBench("no-such-bench"); ok {
		t.Fatal("findBench accepted an unknown bench")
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
	got, err := overlayFor(root, benchSpec{Name: "x"}, "")
	if err != nil || got != "" {
		t.Fatalf("overlayFor quiet = %q, %v; want empty, nil", got, err)
	}
}

func TestOverlayForMissingFails(t *testing.T) {
	root := t.TempDir()
	_, err := overlayFor(root, benchSpec{Name: "x"}, "dstseam")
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
	env := environment(root, benchSpec{Name: "x"}, "dstseam", "", "1", "", "", "",
		nil, []string{"world.pins"}, false)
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
