package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
)

// LaunchInput is the canonical command vector a record was written by. The
// digest covers the test binary's own argv, cwd and environment after the
// checkout root is replaced with <ROOT>; it is therefore independent of where
// the checkout lives, but changes when the flags, PATH or environment change.
type LaunchInput struct {
	Digest string `json:"digest"`
}

// BinaryInput is the content hash of the test binary that wrote the record.
// Replay rebuilds the binary and refuses a different one before the bubble.
type BinaryInput struct {
	SHA256 string `json:"sha256"`
}

// BinaryUnreadable is the sentinel a record carries when the test binary could
// not be hashed. It is never a valid content hash, and replay refuses it.
const BinaryUnreadable = "unreadable"

// launchInput canonicalises the child's launch vector. The record already
// stores the typed selectors and the declared environment; this digest is the
// backstop for everything else that can change a build or a run, such as
// GOFLAGS, an extra -test flag, or a different cwd.
func launchInput() LaunchInput {
	vector := launchVector()
	sum := sha256.Sum256([]byte(vector))
	return LaunchInput{Digest: hex.EncodeToString(sum[:])}
}

func launchVector() string {
	cwd, _ := os.Getwd()
	root := os.Getenv("GODES_RUN_GODES_ROOT")
	if root == "" {
		root = os.Getenv("GODES_ROOT")
	}
	root = filepath.Clean(root)
	if root == "." || root == string(filepath.Separator) {
		root = ""
	}
	normPath := func(p string) string {
		p = filepath.Clean(p)
		if root != "" {
			if rel, err := filepath.Rel(root, p); err == nil && rel != ".." &&
				!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				if rel == "." {
					return "<ROOT>"
				}
				return "<ROOT>/" + filepath.ToSlash(rel)
			}
			p = strings.ReplaceAll(p, root, "<ROOT>")
		}
		return filepath.ToSlash(p)
	}
	normValue := func(s string) string {
		if root != "" {
			s = strings.ReplaceAll(s, root, "<ROOT>")
		}
		return s
	}

	var b strings.Builder
	fmt.Fprintf(&b, "cwd=%s\n", normPath(cwd))
	if len(os.Args) > 0 {
		// go test names the binary after a fresh, random build directory.
		// Its basename is the stable part; the content hash is recorded
		// separately.
		fmt.Fprintf(&b, "argv=<BIN>/%s\n", filepath.Base(os.Args[0]))
	}
	args := make([]string, 0, len(os.Args))
	for _, arg := range os.Args[1:] {
		if cosmeticTestFlag(arg) {
			continue
		}
		args = append(args, normValue(arg))
	}
	sort.Strings(args)
	for _, arg := range args {
		fmt.Fprintf(&b, "argv=%s\n", arg)
	}
	env := os.Environ()
	sort.Strings(env)
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if !launchEnvName(name) {
			continue
		}
		switch name {
		case "GODES_SEED_CHILD":
			// A multi-seed godes test runs each seed in a child with this
			// marker; replay with -seed runs the same seed in the parent.
			// The seed is a typed input and is compared separately.
			continue
		case "GODES_RUN_TARGET", "GODES_RUN_TEST_FN":
			// The record states the target and the test selector as typed
			// inputs. Replay may spell an equivalent selector, so the env
			// form is not a separate launch input.
			continue
		case "DSTFAULTS_RESOLVED":
			// Replay restates the record's resolved schedule through this
			// variable; the schedule is a typed input compared separately.
			continue
		case "DSTBUDGET":
			// The record states the effective budget as a typed input. A
			// rerun passes it explicitly even when the original used the
			// command's default, so its presence here is not a new input.
			continue
		case "PWD", "OLDPWD":
			// The shell's PWD is a hint, not the child's cwd; the cwd line
			// above is the value exec actually used.
			continue
		case "GODES_REPLAY_TAGS", "GODES_REPLAY_BINARY", "GODES_REPLAY_LAUNCH":
			// Replay injects these after the launch being compared; they are
			// not part of the original vector.
			continue
		case "DST_RECORD":
			// The output sink is not an input to the run. Its canonical path
			// is already independent of the caller's root.
			continue
		}
		fmt.Fprintf(&b, "env=%s=%s\n", name, normValue(value))
	}
	return b.String()
}

// cosmeticTestFlag names go test flags that do not change which world runs.
// A multi-seed godes test puts the seed in -test.run's child selector; replay
// names the same test through the typed inputs. Output flags are also not
// inputs.
// launchEnvName is the environment that can shape the launch itself. Names a
// bench declares are typed inputs and are compared by compareReplayInputs, not
// duplicated here; arbitrary ambient names are outside the world and must not
// make a replay of a recorded world refuse.
func launchEnvName(name string) bool {
	if strings.HasPrefix(name, "DST") ||
		strings.HasPrefix(name, "GODES_RUN_") ||
		name == "GODES_EXPERIMENT" || name == "GODES_SEED_CHILD" ||
		strings.HasPrefix(name, "GODES_REPLAY_") {
		return true
	}
	switch name {
	case "PATH", "GOMAXPROCS", "GODEBUG", "GOTOOLCHAIN", "GOWORK", "GOMEMLIMIT",
		"GOFLAGS", "GOROOT", "GOPATH", "GOCACHE", "CGO_ENABLED", "GOOS", "GOARCH",
		"HOME", "TMPDIR", "TMP", "TEMP":
		return true
	}
	return false
}

func cosmeticTestFlag(arg string) bool {
	return strings.HasPrefix(arg, "-test.run=") ||
		strings.HasPrefix(arg, "--test.run=") ||
		arg == "-test.run" || arg == "--test.run" ||
		strings.HasPrefix(arg, "-test.v=") ||
		strings.HasPrefix(arg, "--test.v=") ||
		arg == "-test.v" || arg == "--test.v" ||
		strings.HasPrefix(arg, "-test.testlogfile=") ||
		strings.HasPrefix(arg, "--test.testlogfile=") ||
		strings.HasPrefix(arg, "-test.coverprofile=") ||
		strings.HasPrefix(arg, "--test.coverprofile=")
}

// currentBuildTags is the actual -tags setting the linker recorded. It is the
// value a record and a replay compare; a selected-tag environment variable is
// only a fallback for a stock build that has none.
func currentBuildTags() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "-tags" {
			return s.Value
		}
	}
	return ""
}

var (
	binaryOnce   sync.Once
	binaryDigest string
)

// binaryInput hashes the running test binary once per process. A bench runs
// one arm per process, so the 150 MiB read is paid once, before the bubble.
func binaryInput() BinaryInput {
	binaryOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			binaryDigest = BinaryUnreadable
			return
		}
		f, err := os.Open(exe)
		if err != nil {
			binaryDigest = BinaryUnreadable
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			binaryDigest = BinaryUnreadable
			return
		}
		binaryDigest = hex.EncodeToString(h.Sum(nil))
	})
	return BinaryInput{SHA256: binaryDigest}
}

// checkReplayGuard runs before the bubble. A replay sets the two expected
// values from the record; a mismatch is named before the world starts rather
// than showing up later as a different trace. When the arm has already
// resolved its Inputs, reuse them: recomputing the launch digest here would
// add a pre-bubble allocation that a normal run did not make, which can move
// pointer-keyed state and make a replay diverge from the record it verifies.
func checkReplayGuard(t interface{ Fatalf(string, ...any) }, host *hostEnv, captured *Inputs) {
	if host == nil {
		return
	}
	if want := host.get("GODES_REPLAY_TAGS"); want != "" {
		if got := currentBuildTags(); got != want {
			t.Fatalf("runner: the rerun was built with tags %q, but the record was built with tags %q", got, want)
		}
	}
	if want := host.get("GODES_REPLAY_BINARY"); want != "" {
		got := ""
		if captured != nil {
			got = captured.Binary.SHA256
		} else {
			got = binaryInput().SHA256
		}
		if got != want {
			t.Fatalf("runner: the rerun's test binary is %s, but the record was written by %s; the replay would not be the same build", got, want)
		}
	}
	if want := host.get("GODES_REPLAY_LAUNCH"); want != "" {
		got := ""
		if captured != nil {
			got = captured.Launch.Digest
		} else {
			got = launchInput().Digest
		}
		if got != want {
			t.Fatalf("runner: the rerun's launch digest is %s, but the record was written by %s; the replay would not be the same command", got, want)
		}
	}
}
