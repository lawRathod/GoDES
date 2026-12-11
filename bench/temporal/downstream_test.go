package temporal

import (
	"math"
	"testing"
)

// TestDownstreamServiceDefaultIsFixed pins the compatibility rule: a world that names no service
// model keeps the exact latency every earlier record was made with.
func TestDownstreamServiceDefaultIsFixed(t *testing.T) {
	w := DownstreamWorld{KillAtMs: 0}.withDefaults()
	if w.Service != serviceFixed {
		t.Fatalf("default service = %q, want %q", w.Service, serviceFixed)
	}
	if got, want := w.latency(0, w.Concurrency), w.LatencyMs; got != want {
		t.Fatalf("fixed service at concurrency = %d ms, want %d", got, want)
	}
	if got := w.String(); contains(got, "service=") {
		t.Fatalf("the default world names a service model: %q", got)
	}
}

// TestExponentialServiceIsSeeded pins the draw: the same run seed and call order give the same
// sequence, and a different seed gives a different one.
func TestExponentialServiceIsSeeded(t *testing.T) {
	draw := func(seed int64) []int64 {
		d := newDownstreamSim("t", DownstreamWorld{Service: serviceExp}.withDefaults(), seed)
		out := make([]int64, 8)
		for i := range out {
			out[i] = d.exponential(1000).Milliseconds()
		}
		return out
	}
	a, b, c := draw(7), draw(7), draw(8)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("draw %d: seed 7 gave %d then %d", i, a[i], b[i])
		}
	}
	same := true
	for i := range a {
		if a[i] != c[i] {
			same = false
		}
	}
	if same {
		t.Fatalf("seeds 7 and 8 drew the same sequence: %v", a)
	}
}

// TestExponentialServiceMean pins the distribution's mean against the latency it is given, so a
// draw that is exponential in shape but wrong in scale cannot pass.
func TestExponentialServiceMean(t *testing.T) {
	const meanMs, n = 1000, 20_000
	d := newDownstreamSim("t", DownstreamWorld{Service: serviceExp}.withDefaults(), 11)
	var sum float64
	for i := 0; i < n; i++ {
		sum += float64(d.exponential(meanMs).Milliseconds())
	}
	got := sum / n
	// The standard error at n = 20 000 is mean/sqrt(n) = 7 ms, so 5% is seven sigma; the seed is
	// fixed, so this is a scale check, not a flaky statistical one.
	if math.Abs(got-meanMs) > 0.05*meanMs {
		t.Fatalf("mean draw = %.1f ms, want %.0f +/- 5%%", got, float64(meanMs))
	}
}

// TestDownstreamServicePin pins the environment spelling and its refusal of anything else.
func TestDownstreamServicePin(t *testing.T) {
	env := func(v string) func(string) string {
		return func(key string) string {
			if key == PinsEnv {
				return v
			}
			return ""
		}
	}
	p, err := PinsFromEnv(env("workload=downstream,every_ms=833,ds_service=exp"))
	if err != nil {
		t.Fatalf("ds_service=exp refused: %v", err)
	}
	if p.DownstreamService == nil || *p.DownstreamService != serviceExp {
		t.Fatalf("pinned service = %v, want %q", p.DownstreamService, serviceExp)
	}
	if _, err := PinsFromEnv(env("workload=downstream,every_ms=833,ds_service=lognormal")); err == nil {
		t.Fatal("ds_service=lognormal was accepted")
	}
}
