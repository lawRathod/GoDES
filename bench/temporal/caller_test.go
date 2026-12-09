package temporal

import (
	"testing"
)

func TestCallerExecutionID(t *testing.T) {
	tests := []struct {
		name       string
		base       string
		generation int
		reuse      bool
		want       string
	}{
		{name: "first generation is the arrival", base: "tn-00001", generation: 1, want: "tn-00001"},
		{name: "second generation gets a suffix", base: "tn-00001", generation: 2, want: "tn-00001-a2"},
		{name: "fourth generation gets a suffix", base: "tn-00001", generation: 4, want: "tn-00001-a4"},
		{name: "reuse keeps the original id", base: "tn-00001", generation: 2, reuse: true, want: "tn-00001"},
		{name: "reuse keeps the original id every time", base: "tn-00001", generation: 4, reuse: true, want: "tn-00001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := callerExecutionID(tt.base, tt.generation, tt.reuse); got != tt.want {
				t.Fatalf("callerExecutionID(%q, %d, %v) = %q, want %q",
					tt.base, tt.generation, tt.reuse, got, tt.want)
			}
		})
	}
}

func TestCallerAfterWait(t *testing.T) {
	const maxGen = 4
	tests := []struct {
		name       string
		completed  bool
		generation int
		atMs       int64
		killSwitch int64
		want       callerDecision
	}{
		{name: "control: completed inside the timeout", completed: true, generation: 1, want: callerObserved},
		{name: "control: completed would not resubmit even at the bound", completed: true, generation: maxGen, want: callerObserved},
		{name: "timeout: first generation resubmits", generation: 1, want: callerResubmit},
		{name: "timeout: last allowed generation resubmits", generation: maxGen - 1, want: callerResubmit},
		{name: "timeout: generation bound stops the chain", generation: maxGen, want: callerGiveUp},
		{name: "kill switch: before the instant still resubmits", generation: 1, atMs: 999, killSwitch: 1000, want: callerResubmit},
		{name: "kill switch: at the instant stops", generation: 1, atMs: 1000, killSwitch: 1000, want: callerGiveUp},
		{name: "kill switch: after the instant stops", generation: 1, atMs: 2000, killSwitch: 1000, want: callerGiveUp},
		{name: "zero kill switch never fires", generation: 1, atMs: 1 << 40, killSwitch: 0, want: callerResubmit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := callerAfterWait(tt.completed, tt.generation, maxGen, tt.atMs, tt.killSwitch)
			if got != tt.want {
				t.Fatalf("callerAfterWait(completed=%v, gen=%d, at=%d, kill=%d) = %v, want %v",
					tt.completed, tt.generation, tt.atMs, tt.killSwitch, got, tt.want)
			}
		})
	}
}

// TestCallerGenerationsDefault pins the arm's default and its off state: four executions per arrival
// when a timeout is armed without a bound, and zero when the arm is off.
func TestCallerGenerationsDefault(t *testing.T) {
	off := Config{}
	if got := off.callerGenerations(); got != 0 {
		t.Fatalf("callerGenerations() with the arm off = %d, want 0", got)
	}
	armed := Config{CallerTimeoutMs: 1}
	if got := armed.callerGenerations(); got != defaultCallerGenerations {
		t.Fatalf("callerGenerations() with no bound = %d, want %d", got, defaultCallerGenerations)
	}
	bounded := Config{CallerTimeoutMs: 1, CallerMaxGenerations: 3}
	if got := bounded.callerGenerations(); got != 3 {
		t.Fatalf("callerGenerations() with a bound = %d, want 3", got)
	}
}

// TestCallerPinsParse pins the four env pins and their effect on the world: applied by WithPins, and
// named in the identity so two cells cannot share a row.
func TestCallerPinsParse(t *testing.T) {
	spec := "caller_timeout_ms=500,caller_max=3,caller_id_reuse=1,kill_switch_ms=9000"
	p, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return spec
		}
		return ""
	})
	if err != nil {
		t.Fatalf("PinsFromEnv(%q): %v", spec, err)
	}
	if p.CallerTimeoutMs != 500 || p.CallerMaxGenerations != 3 || !p.CallerIDReuse || p.KillSwitchAtMs != 9000 {
		t.Fatalf("parsed pins = %+v, want the four caller values", p)
	}

	cfg := SampleConfig(1)
	off := cfg.String()
	cfg.Pins = p
	cfg = cfg.WithPins()
	if cfg.CallerTimeoutMs != 500 || cfg.CallerMaxGenerations != 3 || !cfg.CallerIDReuse || cfg.KillSwitchAtMs != 9000 {
		t.Fatalf("pinned world = %+v, want the four caller values applied", cfg)
	}
	if contains(off, "caller_timeout_ms") {
		t.Fatalf("an unarmed world's identity names the caller arm: %s", off)
	}
	if want := "caller_timeout_ms=500 caller_max=3 caller_id_reuse=true kill_switch_ms=9000"; !contains(cfg.String(), want) {
		t.Fatalf("identity %q does not name the arm as %q", cfg.String(), want)
	}
	for _, name := range []string{"caller_timeout_ms", "caller_max", "caller_id_reuse", "kill_switch_ms"} {
		if !contains(cfg.String(), name) {
			t.Fatalf("identity %q does not name the %s pin", cfg.String(), name)
		}
	}
	if want := "pinned=caller_timeout_ms,caller_max,caller_id_reuse,kill_switch_ms"; !contains(cfg.String(), want) {
		t.Fatalf("identity %q does not name the pins as %q", cfg.String(), want)
	}
}

// TestCallerPinRefusals pins the strict-parse contract: a malformed caller pin is an error, never a
// silently inert arm.
func TestCallerPinRefusals(t *testing.T) {
	tests := []struct {
		name string
		spec string
	}{
		{name: "negative timeout", spec: "caller_timeout_ms=-1"},
		{name: "zero max", spec: "caller_max=0"},
		{name: "negative max", spec: "caller_max=-2"},
		{name: "negative kill switch", spec: "kill_switch_ms=-1"},
		{name: "non-bool reuse", spec: "caller_id_reuse=yes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := PinsFromEnv(func(k string) string {
				if k == PinsEnv {
					return tt.spec
				}
				return ""
			})
			if err == nil {
				t.Fatalf("PinsFromEnv(%q) was accepted", tt.spec)
			}
		})
	}
}

// TestCallerValidate pins the bounds the arm refuses: negative values, and a generation bound above
// the run's own execution cap (which is also the outcome channel's size).
func TestCallerValidate(t *testing.T) {
	valid := Config{Workload: "charge", CallerTimeoutMs: 100}
	if err := valid.Validate(); err != nil {
		t.Fatalf("a valid armed world was refused: %v", err)
	}
	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "negative timeout", cfg: Config{Workload: "charge", CallerTimeoutMs: -1}},
		{name: "negative max", cfg: Config{Workload: "charge", CallerTimeoutMs: 100, CallerMaxGenerations: -1}},
		{name: "negative kill switch", cfg: Config{Workload: "charge", KillSwitchAtMs: -1}},
		{name: "max above the execution cap", cfg: Config{Workload: "charge", CallerTimeoutMs: 100, CallerMaxGenerations: maxRuns + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cfg.Validate(); err == nil {
				t.Fatalf("invalid world was accepted: %+v", tt.cfg)
			}
		})
	}
}
