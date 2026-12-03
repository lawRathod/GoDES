package tasqueue

import (
	"strings"
	"testing"
)

// TestPinsFromEnv covers the parser's contract: the pins a study can ask for parse, and everything else is REFUSED with the reason.
func TestPinsFromEnv(t *testing.T) {
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}

	cases := []struct {
		name  string
		value string
		want  Pins
		ok    bool
		token string
	}{
		{name: "unset", value: "", want: Pins{}, ok: true},
		{name: "steps only", value: "steps=2", want: Pins{ChainSteps: ptr(2)}, ok: true},
		{name: "all", value: "steps=3,save=1,unroutable=1,timeout_ms=0,drain_ms=2000",
			want: Pins{ChainSteps: ptr(3), SaveResult: ptr(true), Unroutable: ptr(1), TimeoutMs: ptr(0),
				DrainBoundMs: ptr(2000)}, ok: true},
		{name: "whitespace", value: " steps=2 , save=false ", want: Pins{ChainSteps: ptr(2), SaveResult: ptr(false)}, ok: true},
		{name: "steps below two", value: "steps=1", ok: false, token: ">= 2"},
		{name: "negative deadline", value: "timeout_ms=-1", ok: false, token: "non-negative"},
		{name: "save not a bool", value: "save=yes", ok: false, token: "true/false"},
		{name: "unknown key", value: "steps=2,chains=3", ok: false, token: "unknown pin"},
		{name: "panic is refused", value: "panic=1", ok: false, token: "NOT panic"},
		{name: "not key=value", value: "steps", ok: false, token: "key=value"},
	}

	for _, c := range cases {
		got, err := PinsFromEnv(env(map[string]string{PinsEnv: c.value}))
		if c.ok {
			if err != nil {
				t.Errorf("%s: unexpected error: %v", c.name, err)
				continue
			}
			if !equalPins(got, c.want) {
				t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: want a refusal, got %+v", c.name, got)
			continue
		}
		if !strings.Contains(err.Error(), c.token) {
			t.Errorf("%s: the refusal does not name its reason: want %q in %q", c.name, c.token, err.Error())
		}
	}
}

// TestWithPinsAppliesEveryAxis is the identity guard: a pin that is set must reach the world the run
// builds, because the pin is printed in the world's identity and compared by the determinism gate.
func TestWithPinsAppliesEveryAxis(t *testing.T) {
	cfg := SampleConfig(1).WithPins(Pins{
		ChainSteps:   ptr(2),
		SaveResult:   ptr(true),
		Unroutable:   ptr(1),
		DrainBoundMs: ptr(2000),
		TimeoutMs:    ptr(0),
	})
	if cfg.ChainSteps != 2 || !cfg.SaveResult || cfg.Unroutable != 1 || cfg.DrainBoundMs != 2000 ||
		cfg.TimeoutMs != 0 {
		t.Fatalf("a pin did not reach the world: %+v", cfg)
	}
	// And the whole arm is in the identity, or two arms could share a fingerprint.
	line := cfg.String()
	for _, want := range []string{"origin=unroutable", "chain_steps=2", "save=true", "unroutable=1", "drain_ms=2000"} {
		if !strings.Contains(line, want) {
			t.Errorf("the world's line does not carry %q: %s", want, line)
		}
	}
}

// TestOriginIsDerivedFromThePins is what makes the arm's NAME trustworthy: the origin is computed from
// the knobs, so a chain world cannot call itself `job`.
func TestOriginIsDerivedFromThePins(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  Config
		want Origin
	}{
		{"drawn", Config{ChainSteps: 1}, OriginJob},
		{"chain", Config{ChainSteps: 2}, OriginChain},
		{"unroutable", Config{Unroutable: 1}, OriginUnroutable},
		{"panic", Config{Panic: true}, OriginPanic},
	} {
		if got := c.cfg.Origin(); got != c.want {
			t.Errorf("%s: origin %q, want %q", c.name, got, c.want)
		}
	}
}

// TestDrawnDeadlineCanFire is the guard against the deadline axis going decorative again.
func TestDrawnDeadlineCanFire(t *testing.T) {
	firing := 0
	for seed := int64(1); seed <= 64; seed++ {
		cfg := SampleConfig(seed)
		if cfg.TimeoutMs == 0 {
			continue
		}
		if cfg.TimeoutMs == cfg.ServiceMs {
			t.Fatalf("seed %d: timeout and service are both %dms, so the attempt's outcome is a coin flip",
				seed, cfg.TimeoutMs)
		}
		if cfg.TimeoutMs < cfg.ServiceMs {
			firing++
		}
	}
	if firing == 0 {
		t.Fatal("no drawn world's deadline can expire: the timeout axis is decorative again")
	}
}

func ptr[T any](v T) *T { return &v }

func equalPins(a, b Pins) bool {
	eq := func(x, y *int) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	beq := func(x, y *bool) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return eq(a.ChainSteps, b.ChainSteps) && eq(a.Unroutable, b.Unroutable) &&
		eq(a.DrainBoundMs, b.DrainBoundMs) && eq(a.TimeoutMs, b.TimeoutMs) &&
		beq(a.SaveResult, b.SaveResult) && beq(a.Panic, b.Panic)
}
