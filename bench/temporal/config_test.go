package temporal

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/seed"
)

// TestConfigStringIgnoresMapOrder pins the world's identity: the same world rendered
// twice must be one string, whatever order its dynamic config map iterates in.
func TestConfigStringIgnoresMapOrder(t *testing.T) {
	a := Config{EveryMs: 50, ActivityMs: 25, OpsPerWorkflow: 2, DynamicConfig: map[string]any{
		"matching.numTaskqueueReadPartitions": 1,
		"matching.backlogNegligibleAge":       "1h",
	}}
	b := Config{EveryMs: 50, ActivityMs: 25, OpsPerWorkflow: 2, DynamicConfig: map[string]any{
		"matching.backlogNegligibleAge":       "1h",
		"matching.numTaskqueueReadPartitions": 1,
	}}
	for i := 0; i < 5; i++ {
		if a.String() != b.String() {
			t.Fatalf("run %d: same world, two identities:\n  %s\n  %s", i, a.String(), b.String())
		}
	}
}

func TestLayoutPinChangesTheTopologyOnly(t *testing.T) {
	pins, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return "layout=multi"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("layout=multi was refused: %v", err)
	}
	if pins.Layout == nil || *pins.Layout != LayoutMulti {
		t.Fatalf("layout pin = %v, want %q", pins.Layout, LayoutMulti)
	}
	multi := Config{Pins: pins}.WithPins()
	if multi.Layout != LayoutMulti {
		t.Fatalf("WithPins layout = %q, want %q", multi.Layout, LayoutMulti)
	}
	if want := "layout=multi pinned=layout"; !contains(multi.String(), want) {
		t.Fatalf("identity %q does not name %q", multi.String(), want)
	}
	// The default stays byte-identical: no layout in the envelope and no
	// Layout key in the world JSON a record carries.
	single := Config{}
	if contains(single.String(), "layout=") {
		t.Fatalf("default identity names a layout: %s", single.String())
	}
	if b, err := json.Marshal(single); err != nil {
		t.Fatalf("marshal: %v", err)
	} else if strings.Contains(string(b), "Layout") {
		t.Fatalf("default world JSON carries a Layout key: %s", b)
	}

	if _, err := PinsFromEnv(func(k string) string {
		if k == PinsEnv {
			return "layout=cluster"
		}
		return ""
	}); err == nil {
		t.Fatal("layout=cluster was accepted")
	}
}

// TestMultiNodeNames pins the declared node set: unique, and every Temporal
// service plus the SDK worker and downstream service has one.
func TestMultiNodeNames(t *testing.T) {
	names := multiNodeNames()
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" || seen[n] {
			t.Fatalf("node name %q is empty or repeated in %v", n, names)
		}
		seen[n] = true
	}
	for _, want := range []string{nodeFrontend, nodeHistory, nodeMatching, nodeInternalWork, workerNode, nodeDownstream} {
		if !seen[want] {
			t.Fatalf("%q is not a declared multi node: %v", want, names)
		}
	}
}

func TestPinnedWorldChangesIdentity(t *testing.T) {
	every := int64(7)
	workload := "charge"
	pinned := SampleConfig(1)
	pinned.Pins = Pins{EveryMs: &every, Workload: &workload}
	pinned = pinned.WithPins()

	if pinned.EveryMs != every {
		t.Fatalf("pinned every_ms = %d, want %d", pinned.EveryMs, every)
	}
	if pinned.Workload != workload {
		t.Fatalf("pinned workload = %q, want %q", pinned.Workload, workload)
	}
	if drawn := SampleConfig(1).String(); drawn == pinned.String() {
		t.Fatalf("a pinned world has the drawn world's identity: %s", drawn)
	}
	if want := "pinned=workload,every_ms"; !contains(pinned.String(), want) {
		t.Fatalf("identity %q does not name the pins %q", pinned.String(), want)
	}
}

// TestWorkloadRegistryIsDrawable pins the registry's contract: every name resolves, and the
// draw can only ever return a name the bench can actually run.
func TestWorkloadRegistryIsDrawable(t *testing.T) {
	names := workloadNames()
	if len(names) < 4 {
		t.Fatalf("registry has %d behaviours (%v), want the four the bench ships", len(names), names)
	}
	for _, name := range names {
		w, ok := lookupWorkload(name)
		if !ok || w.Workflow == nil || w.Register == nil || w.Args == nil {
			t.Fatalf("workload %q is not runnable: %+v", name, w)
		}
	}
	for seed := int64(1); seed <= 12; seed++ {
		cfg := SampleConfig(seed)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("seed %d drew an unrunnable world: %v", seed, err)
		}
	}
}

// TestUnknownWorkloadRefused pins the failure mode: a pinned world naming a behaviour this
// bench does not have must be refused, not registered as nothing and reported as quiet.
func TestUnknownWorkloadRefused(t *testing.T) {
	cfg := SampleConfig(1)
	cfg.Workload = "does-not-exist"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("unknown workload %q was accepted", cfg.Workload)
	}
}

// TestSampleConfigDeterministic pins the seed contract: the same seed draws the same
// world five times over, and different seeds do not all draw the same one.
func TestSampleConfigDeterministic(t *testing.T) {
	want := SampleConfig(7).String()
	for i := 0; i < 5; i++ {
		if got := SampleConfig(7).String(); got != want {
			t.Fatalf("run %d: seed 7 drew %q, first draw was %q", i, got, want)
		}
	}
	distinct := map[string]bool{}
	for seed := int64(1); seed <= 12; seed++ {
		distinct[SampleConfig(seed).String()] = true
	}
	if len(distinct) < 3 {
		t.Fatalf("12 seeds drew only %d distinct worlds: the seed barely selects anything", len(distinct))
	}
}

// TestWindowEnvCapturesBeforeBubble pins the bug the M3 showcase exposed: the instrument windows are
// read before the bubble, because inside it runner.Getenv is the node's empty environment. A cell that
// asks for 195s must really run 195s, not silently fall back to the 10s default.
func TestWindowEnvCapturesBeforeBubble(t *testing.T) {
	t.Setenv("TEMPORAL_RUN_MS", "195000")
	t.Setenv("TEMPORAL_DRAIN_MS", "20000")
	t.Setenv("TEMPORAL_SAMPLE_MS", "250")
	t.Setenv("TEMPORAL_STORE_SETTLE_MS", "1000")
	runMs, drainMs, sampleMs, settleMs := windowEnv()
	if runMs != 195000 || drainMs != 20000 {
		t.Fatalf("windows = %d/%d ms, want 195000/20000", runMs, drainMs)
	}
	if sampleMs != 250 || settleMs != 1000 {
		t.Fatalf("sample/settle = %d/%d ms, want 250/1000", sampleMs, settleMs)
	}
	c := Config{RunMs: runMs, DrainMs: drainMs, SampleMs: sampleMs, StoreSettleMs: settleMs}
	if c.runWindowMs() != runMs || c.drainWindowMs() != drainMs ||
		c.sampleEveryMs() != sampleMs || c.storeSettleMs() != settleMs {
		t.Fatalf("Config did not carry the captured windows: %+v", c)
	}
}

func TestGenerateProgramHonoursVocabulary(t *testing.T) {
	r := seed.NewSubstreamRNG(1, "temporal.test.program")
	prog := generateProgram(r, []OpKind{OpActivity}, 20, 10)
	for i, op := range prog {
		if op.Kind != OpActivity {
			t.Fatalf("op %d has kind %q, vocabulary was activity only", i, op.Kind)
		}
	}
}

// TestGenerateProgramDeterministic pins the per-workflow substream: the same workflow
// index draws the same program, so a found trace replays exactly.
func TestGenerateProgramDeterministic(t *testing.T) {
	draw := func() []Op {
		return generateProgram(seed.NewSubstreamRNG(9, "temporal.program.3"), AllKinds(), 4, 25)
	}
	want := draw()
	for i := 0; i < 5; i++ {
		got := draw()
		if len(got) != len(want) {
			t.Fatalf("run %d: %d ops, first draw had %d", i, len(got), len(want))
		}
		for j := range want {
			if got[j] != want[j] {
				t.Fatalf("run %d: op %d = %+v, first draw had %+v", i, j, got[j], want[j])
			}
		}
	}
}

// TestSpacingStaysWithinItsBand pins the jitter contract: arrivals are the world's
// cadence plus up to half again, never zero and never unbounded.
func TestSpacingStaysWithinItsBand(t *testing.T) {
	r := seed.NewSubstreamRNG(2, "temporal.test.arrival")
	for i := 0; i < 100; i++ {
		got := spacingMs(r, 50, ArrivalConst)
		if got < 25 || got >= 75 {
			t.Fatalf("draw %d: spacing %dms outside [25,75) for every_ms=50", i, got)
		}
	}
	if got := spacingMs(r, 0, ArrivalConst); got <= 0 {
		t.Fatalf("zero cadence produced spacing %d, which would spin", got)
	}
}

func TestPoissonGapsAreSeededAndKeepTheirMean(t *testing.T) {
	draw := func() []int64 {
		r := seed.NewSubstreamRNG(7, "temporal.arrival")
		out := make([]int64, 20_000)
		for i := range out {
			out[i] = spacingMs(r, 100, ArrivalPoisson)
		}
		return out
	}
	a, b := draw(), draw()
	if hashInt64s(a) != hashInt64s(b) {
		t.Fatalf("one seed drew two gap sequences: %s vs %s", hashInt64s(a), hashInt64s(b))
	}
	var sum int64
	for _, g := range a {
		if g < 1 {
			t.Fatalf("gap %d is below the 1ms floor", g)
		}
		sum += g
	}
	if mean := float64(sum) / float64(len(a)); mean < 96 || mean > 104 {
		t.Fatalf("mean gap %.1fms is not the 100ms cadence", mean)
	}
	if hashInt64s(a) == hashInt64s(make([]int64, 20_000)) {
		t.Fatal("poisson gaps hash like a degenerate sequence")
	}
}

// TestBaseConfigFixedPorts pins the addresses the seam and the client target all have to agree on.
func TestBaseConfigFixedPorts(t *testing.T) {
	spec, err := storeDSN(1, false, "test")
	if err != nil {
		t.Fatalf("store spec: %v", err)
	}
	base := buildBaseConfig(1, spec, defaultHistoryShards, false)
	for name, want := range map[string]int{
		"frontend": 7233,
		"history":  7234,
		"matching": 7235,
	} {
		svc, ok := base.Services[name]
		if !ok {
			t.Fatalf("%s service missing from the server config", name)
		}
		if got := svc.RPC.GRPCPort; got != want {
			t.Fatalf("%s port = %d, want %d", name, got, want)
		}
	}
	if FrontendTarget != "passthrough:///127.0.0.1:7233" {
		t.Fatalf("client target = %q, want the frontend's passthrough address", FrontendTarget)
	}
}

// contains is a local substring check, so the test does not import strings for one call.
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
