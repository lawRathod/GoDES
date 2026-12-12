package runner

import (
	"strings"
	"testing"
)

// restoreEnvAudit leaves the process-wide read registry able to record the
// next test's reads, whether this test passed or failed.
func restoreEnvAudit(t *testing.T) {
	t.Helper()
	t.Cleanup(envReadsResume)
	envReadsResume()
}

func TestCaptureEnvRecordsDeclaredAndRunnerOwned(t *testing.T) {
	restoreEnvAudit(t)
	t.Setenv("GODES_TEST_DECLARED", "yes")
	t.Setenv("GODES_TEST_UNSET", "")
	t.Setenv("DST_QUOTA", "7")
	t.Setenv("GODES_EXPERIMENT", "demo")
	t.Setenv("DSTSEED", "9")

	if got := Getenv("GODES_TEST_DECLARED"); got != "yes" {
		t.Fatalf("Getenv = %q, want yes", got)
	}
	Getenv("GODES_TEST_UNSET")
	Getenv("GODES_EXPERIMENT")

	got, err := captureEnv("probe", []string{"GODES_TEST_DECLARED", "GODES_TEST_UNSET"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"GODES_TEST_DECLARED": "yes",
		"GODES_TEST_UNSET":    "",
		"DST_QUOTA":           "7",
		"GODES_EXPERIMENT":    "demo",
	}
	if len(got) != len(want) {
		t.Fatalf("captured %v, want %v", got, want)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s = %q, want %q (all: %v)", name, got[name], value, got)
		}
	}
	if _, ok := got["DSTSEED"]; ok {
		t.Errorf("captured DSTSEED, which replay restates from the seed: %v", got)
	}
}

func TestCaptureEnvRefusesUndeclaredRead(t *testing.T) {
	restoreEnvAudit(t)
	t.Setenv("GODES_TEST_UNDECLARED", "selected")
	Getenv("GODES_TEST_UNDECLARED")

	_, err := captureEnv("probe", nil)
	if err == nil {
		t.Fatal("captureEnv accepted an undeclared host read")
	}
	for _, want := range []string{"GODES_TEST_UNDECLARED", "Bench.Env"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestCaptureEnvAllowsAnUndeclaredUnsetRead(t *testing.T) {
	restoreEnvAudit(t)
	t.Setenv("GODES_TEST_OFF", "")
	Getenv("GODES_TEST_OFF")

	if _, err := captureEnv("probe", nil); err != nil {
		t.Fatalf("an unset undeclared read cannot shape the world, but capture refused it: %v", err)
	}
}

func TestCaptureEnvRefusesARunnerControlledName(t *testing.T) {
	restoreEnvAudit(t)
	if _, err := captureEnv("probe", []string{"GODEBUG"}); err == nil {
		t.Fatal("captureEnv accepted GODEBUG, which the runner overwrites")
	}
}
