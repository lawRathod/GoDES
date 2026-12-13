package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeTestTimeout(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
		ms   int64
	}{
		{name: "separate", in: []string{"-run", "^X$", "-timeout", "2m"}, want: "00000000120000ms", ms: 120000},
		{name: "equals", in: []string{"-timeout=10m", "-v"}, want: "00000000600000ms", ms: 600000},
		{name: "default", in: []string{"-v"}, want: "00000000600000ms", ms: 600000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, timeout, err := normalizeTestTimeout(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if timeout != tc.want {
				t.Fatalf("timeout = %q, want %q", timeout, tc.want)
			}
			joined := strings.Join(got, " ")
			if !strings.Contains(joined, "-timeout "+tc.want) {
				t.Fatalf("normalized args %q do not carry %q", joined, tc.want)
			}
			if strings.Count(joined, "-timeout") != 1 {
				t.Fatalf("normalized args %q carry more than one timeout", joined)
			}
			d, err := time.ParseDuration(tc.want)
			if err != nil {
				t.Fatalf("the normalized timeout does not parse: %v", err)
			}
			if d.Milliseconds() != tc.ms {
				t.Fatalf("normalized timeout parses to %dms, want %dms", d.Milliseconds(), tc.ms)
			}
		})
	}
	if _, _, err := normalizeTestTimeout([]string{"-timeout", "soon"}); err == nil {
		t.Fatal("a non-duration timeout was accepted")
	}
	if _, _, err := normalizeTestTimeout([]string{"-timeout", "-1m"}); err == nil {
		t.Fatal("a negative timeout was accepted")
	}
}

func TestCanonicalRecordPathPinsTheWidth(t *testing.T) {
	dir := t.TempDir()
	firstRoot := filepath.Join(dir, "a")
	first, cleanupFirst, err := canonicalRecordPath(firstRoot, "cell-a")
	if err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(first)
	if err != nil {
		t.Fatalf("link %s: %v", first, err)
	}
	if target == firstRoot || !strings.HasPrefix(target, os.TempDir()+string(os.PathSeparator)) {
		t.Fatalf("link %s -> %q, want a fresh temp target, not the real root", first, target)
	}
	if err := os.WriteFile(filepath.Join(first, "record.json"), []byte("evidence\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanupFirst()
	if b, err := os.ReadFile(filepath.Join(firstRoot, "record.json")); err != nil || string(b) != "evidence\n" {
		t.Fatalf("cleanup did not move the record to the real root: %q, %v", b, err)
	}

	secondRoot := filepath.Join(dir, "a-much-longer-record-root-name")
	second, cleanupSecond, err := canonicalRecordPath(secondRoot, "cell-b")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupSecond()
	if len(first) != len(second) {
		t.Fatalf("record paths %q (%d) and %q (%d) have different widths", first, len(first), second, len(second))
	}
}

func TestCanonicalPathAndDuration(t *testing.T) {
	if got, want := canonicalPath("/a:/b:/a::/c"), "/a:/b:/c"; got != want {
		t.Fatalf("canonicalPath = %q, want %q", got, want)
	}
	if got, want := canonicalDuration("5m"), "5m0s"; got != want {
		t.Fatalf("canonicalDuration(5m) = %q, want %q", got, want)
	}
	if got, want := canonicalDuration("300s"), "5m0s"; got != want {
		t.Fatalf("canonicalDuration(300s) = %q, want %q", got, want)
	}
	if got, want := canonicalDuration("bogus"), "bogus"; got != want {
		t.Fatalf("canonicalDuration(bogus) = %q, want %q", got, want)
	}
}

func TestCanonicalRecordPathEmptyIsNoop(t *testing.T) {
	got, cleanup, err := canonicalRecordPath("", "cell")
	if err != nil || got != "" {
		t.Fatalf("canonicalRecordPath(\"\") = %q, %v; want empty, nil", got, err)
	}
	cleanup()
}
