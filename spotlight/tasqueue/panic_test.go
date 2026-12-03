package tasqueue

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// panicChildEnv marks the subprocess.
const panicChildEnv = "TQ_PANIC_CHILD"

func TestHandlerPanicKillsTheProcess(t *testing.T) {
	if os.Getenv(panicChildEnv) == "1" {
		t.Skip("child arm: run by TestHandlerPanicKillsTheProcess as a subprocess")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHandlerPanicChild$", "-test.v", "-test.timeout=2m")
	cmd.Env = append(os.Environ(), panicChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a panicking handler did NOT kill the server process: the child exited 0\n%s", out)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the child did not exit normally: %v\n%s", err, out)
	}
	if exit.ExitCode() == 0 {
		t.Fatalf("the child exited 0: the panic was swallowed\n%s", out)
	}

	// The stack, not merely the failure: the claim is that the panic escapes the handler goroutine, so
	// the evidence must name the goroutine the server created for the attempt.
	s := string(out)
	for _, want := range []string{panicProbe, "execJob"} {
		if !strings.Contains(s, want) {
			t.Errorf("the child's output does not name %q, so the panic is not attributable to the "+
				"handler goroutine the server spawns: \n%s", want, s)
		}
	}
	t.Logf("PANICREPRO the panicking handler terminated the process: exit=%d, stack names execJob()",
		exit.ExitCode())
}

// TestHandlerPanicChild is the arm itself: one world, one job, one handler that panics.
func TestHandlerPanicChild(t *testing.T) {
	if os.Getenv(panicChildEnv) != "1" {
		t.Skip("child arm: run by TestHandlerPanicKillsTheProcess as a subprocess")
	}
	panics := true
	runner.Run(t, benchFor("tasqueue-panic", Pins{Panic: &panics}))
}
