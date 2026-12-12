package runner

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestPinsApplyInsideBubble is the pinning contract inside the synctest
// bubble: a bench's SampleConfig and Build call ApplyPins there, where
// os.Getenv is the node's environment. The runner must serve the pins it
// captured before the bubble, or the record says "pinned" while the world is
// the unpinned draw.
func TestPinsApplyInsideBubble(t *testing.T) {
	t.Setenv("DSTPIN", "puts=7")
	worldFn := func(int64) world {
		w := world{Puts: 50, EveryMs: 1}
		if _, err := ApplyPins(&w); err != nil {
			t.Fatalf("ApplyPins: %v", err)
		}
		return w
	}
	Run(t, Bench[world]{
		Name:   "pinned-in-bubble",
		Seeds:  []int64{1},
		Budget: time.Minute,
		World:  func(seed int64) any { return worldFn(seed) },
		Build: func(bt *testing.T, e Env) (world, error) {
			w := worldFn(e.Seed)
			if w.Puts != 7 {
				bt.Errorf("pinned world puts=%d, want 7: ApplyPins inside the bubble read no DSTPIN", w.Puts)
			}
			return w, nil
		},
		Drive: func(*testing.T, world) error { return nil },
	})
}

// TestGetenvServesDeclaredNameInsideBubble pins the other half of the guard:
// a name declared in Bench.Env is in the record, so a read inside the bubble
// returns the captured value. The Temporal bench reads its dump knobs here; on
// main they silently saw "".
func TestGetenvServesDeclaredNameInsideBubble(t *testing.T) {
	t.Setenv("GODES_DECLARED_PROBE", "captured-value")
	var got string
	Run(t, Bench[struct{}]{
		Name:   "declared-in-bubble",
		Seeds:  []int64{1},
		Budget: time.Minute,
		Env:    []string{"GODES_DECLARED_PROBE"},
		Build: func(*testing.T, Env) (struct{}, error) {
			got = Getenv("GODES_DECLARED_PROBE")
			if v := Getenv("DST_UNSET_PROBE"); v != "" {
				t.Errorf("an unset DST_* knob inside the bubble = %q, want the empty state the runner owns", v)
			}
			return struct{}{}, nil
		},
		Drive: func(*testing.T, struct{}) error { return nil },
	})
	if got != "captured-value" {
		t.Fatalf("Getenv inside the bubble = %q, want the captured value: a declared name is served from the pre-bubble snapshot", got)
	}
}

const envGuardHelperEnv = "RUNNER_ENV_GUARD_HELPER"

// TestGetenvGuardHelperProcess is the child half of the guard test: it reads a
// host variable inside the bubble, which must abort the process loudly.
func TestGetenvGuardHelperProcess(t *testing.T) {
	if os.Getenv(envGuardHelperEnv) != "1" {
		t.Skip("helper for TestGetenvRefusesInsideBubble; the parent runs it with -test.run")
	}
	Drive(t, Options{
		Name: "env-guard", BenchName: "env-guard", BenchSeed: 1, BenchArm: "quiet", BenchProfile: "quiet",
		Budget: time.Minute, Unfaulted: true,
	}, func(*testing.T) error {
		Getenv("GODES_ENV_GUARD_PROBE")
		return nil
	})
}

// TestGetenvRefusesInsideBubble is the guard: a bench that reads the host
// environment from inside the bubble gets a loud refusal, not the node's empty
// value. A panic inside a bubble is not recoverable by the test that started
// it, so the assertion runs the read in a child process and checks both the
// exit and the message.
func TestGetenvRefusesInsideBubble(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestGetenvGuardHelperProcess")
	cmd.Env = append(os.Environ(), envGuardHelperEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the child passed; a host environment read inside the bubble must fail loudly. Output:\n%s", out)
	}
	if msg := string(out); !strings.Contains(msg, "inside the synctest bubble") {
		t.Fatalf("the child failed without naming the bubble:\n%s", msg)
	}
}

// TestHostGetenvRefusesInsideBubble pins the same guard for the runner's own
// reads: the helper a runner uses for host settings must not quietly return "".
func TestHostGetenvRefusesInsideBubble(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("hostGetenv inside the bubble returned; want a loud refusal")
		}
		if msg := fmt.Sprint(r); !strings.Contains(msg, "inside the synctest bubble") {
			t.Fatalf("refusal = %q, want it to name the bubble", msg)
		}
	}()
	inBubble.Store(true)
	defer inBubble.Store(false)
	hostGetenv("GODES_INTERNAL_GUARD_PROBE")
}
