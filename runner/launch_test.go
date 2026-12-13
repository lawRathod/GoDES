package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchDigestIsRootIndependent(t *testing.T) {
	a := filepath.Join(t.TempDir(), "short")
	b := filepath.Join(t.TempDir(), "a-much-longer-checkout-directory")
	for _, root := range []string{a, b} {
		if err := os.MkdirAll(filepath.Join(root, ".godes-sample"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GODES_ROOT", a)
	t.Setenv("DST_RECORD", filepath.Join(a, "one-record-root"))
	t.Chdir(filepath.Join(a, ".godes-sample"))
	first := launchInput()
	t.Setenv("GODES_ROOT", b)
	t.Setenv("DST_RECORD", filepath.Join(b, "another-record-root"))
	t.Chdir(filepath.Join(b, ".godes-sample"))
	second := launchInput()
	if first.Digest != second.Digest {
		t.Fatalf("launch digest moved with cwd under the root: %s vs %s", first.Digest, second.Digest)
	}
	if len(first.Digest) != 64 {
		t.Fatalf("launch digest = %q, want 64 hex characters", first.Digest)
	}
	t.Setenv("PATH", os.Getenv("PATH")+":/guard-test")
	if third := launchInput(); third.Digest == first.Digest {
		t.Fatal("launch digest ignored PATH")
	}
}

func TestBinaryInputIsContentHash(t *testing.T) {
	got := binaryInput()
	if len(got.SHA256) != 64 {
		t.Fatalf("binary hash = %q, want 64 hex characters", got.SHA256)
	}
	if again := binaryInput(); again.SHA256 != got.SHA256 {
		t.Fatalf("binary hash changed within one process: %s vs %s", got.SHA256, again.SHA256)
	}
}

type fatalCapture struct{ msg string }

func (f *fatalCapture) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
}

func TestReplayGuardNamesTagMismatch(t *testing.T) {
	// The test binary is built without tags; the record claims a tag set.
	h := &hostEnv{values: map[string]string{"GODES_REPLAY_TAGS": "integration,dstseam"}}
	var f fatalCapture
	checkReplayGuard(&f, h, nil)
	if !strings.Contains(f.msg, "tags") || !strings.Contains(f.msg, "integration,dstseam") {
		t.Fatalf("tag guard message = %q, want the record tags named", f.msg)
	}
}

func TestReplayGuardUsesCapturedInputs(t *testing.T) {
	// Drive has already resolved the arm's Inputs before the guard runs. The
	// guard must compare those values rather than recompute them: a second
	// launch digest there is an extra pre-bubble allocation, and on a run with
	// pointer-keyed state it changes the trace a replay is meant to verify.
	h := &hostEnv{values: map[string]string{
		"GODES_REPLAY_BINARY": "cafebabe",
		"GODES_REPLAY_LAUNCH": "feedface",
	}}
	captured := &Inputs{
		Binary: BinaryInput{SHA256: "cafebabe"},
		Launch: LaunchInput{Digest: "feedface"},
	}
	var f fatalCapture
	checkReplayGuard(&f, h, captured)
	if f.msg != "" {
		t.Fatalf("captured inputs were not used: %s", f.msg)
	}
}
