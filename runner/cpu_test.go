package runner

import (
	"strings"
	"testing"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// TestCPUModelPins pins the rate pins' contract: no pin means the calibrated
// constants, a cpu.* pin replaces one rate and marks the model pinned, and a
// bad name or value is refused rather than defaulted.
func TestCPUModelPins(t *testing.T) {
	t.Setenv(pinsFileEnv, "")
	t.Setenv(pinsEnv, "")
	m, err := cpuModel()
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != "calibrated" || m.CPUModel != rtseam.CalibratedCPUModel() {
		t.Fatalf("default model = %+v, want the calibrated constants", m)
	}

	t.Setenv(pinsEnv, "puts=5,cpu.syscall_ps=7,cpu.message_ps=0")
	m, err = cpuModel()
	if err != nil {
		t.Fatal(err)
	}
	want := rtseam.CalibratedCPUModel()
	want.SyscallPs, want.MessagePs = 7, 0
	if m.Source != "pinned" || m.CPUModel != want {
		t.Fatalf("pinned model = %+v, want %+v", m, want)
	}
	// A bench sees only its world's pins.
	ps, err := Pins()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Name != "puts" {
		t.Fatalf("Pins() = %+v, want only the world pin puts", ps)
	}

	t.Setenv(pinsEnv, "cpu.bogus_ps=1")
	if _, err := cpuModel(); err == nil || !strings.Contains(err.Error(), "unknown CPU pin") {
		t.Fatalf("an unknown cpu pin was accepted: %v", err)
	}
	t.Setenv(pinsEnv, "cpu.byte_ps=-1")
	if _, err := cpuModel(); err == nil {
		t.Fatal("a negative rate was accepted")
	}
	if !rtseam.SeamPresent() {
		t.Setenv(pinsEnv, "cpu.byte_ps=1")
		if err := applyCPUModel(); err == nil {
			t.Fatal("a stock build accepted a pinned rate it cannot apply")
		}
	}

	// cpu.clock is a mode, not a rate: it leaves the model calibrated, takes
	// only 0 or 1, and a stock build refuses it.
	t.Setenv(pinsEnv, "cpu.clock=1")
	if m, err := cpuModel(); err != nil || m.Source != "calibrated" {
		t.Fatalf("cpu.clock changed the rate model: %+v, %v", m, err)
	}
	if set, on, err := cpuClock(); err != nil || !set || !on {
		t.Fatalf("cpu.clock=1 read as set=%v on=%v err=%v", set, on, err)
	}
	t.Setenv(pinsEnv, "cpu.clock=2")
	if _, _, err := cpuClock(); err == nil {
		t.Fatal("cpu.clock=2 was accepted")
	}
	if !rtseam.SeamPresent() {
		t.Setenv(pinsEnv, "cpu.clock=1")
		if err := applyCPUModel(); err == nil {
			t.Fatal("a stock build accepted a CPU clock it cannot apply")
		}
	}
}
