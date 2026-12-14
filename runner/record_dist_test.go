package runner

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

// TestFaultInputKeepsDist pins the resolved schedule as the thing replay and
// shrink carry: exp survives the JSON round trip, uniform stays absent so a
// record written before Dist existed is unchanged, and an unknown spelling is
// refused rather than silently drawn another way.
func TestFaultInputKeepsDist(t *testing.T) {
	exp := FaultInputOf(faults.Fault{Site: faults.SiteWrite, Kind: faults.Delay, Rate: 1000,
		Jitter: 40 * time.Millisecond, Dist: faults.DistExp})
	if exp.Dist != "exp" {
		t.Fatalf("rendered dist = %q, want exp", exp.Dist)
	}
	raw, err := json.Marshal(exp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"dist":"exp"`) {
		t.Fatalf("record row %s does not state dist=exp", raw)
	}
	var back FaultInput
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	f, err := back.Fault()
	if err != nil {
		t.Fatalf("parsing the rendered row: %v", err)
	}
	if f.Dist != faults.DistExp || f.Jitter != 40*time.Millisecond {
		t.Fatalf("round trip = dist %q jitter %v, want exp 40ms", f.Dist, f.Jitter)
	}

	uniform := FaultInputOf(faults.Fault{Site: faults.SiteWrite, Kind: faults.Delay, Rate: 1000,
		Jitter: 40 * time.Millisecond})
	if uniform.Dist != "" {
		t.Fatalf("uniform rendered dist = %q, want absent", uniform.Dist)
	}
	raw, err = json.Marshal(uniform)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"dist"`) {
		t.Fatalf("record row %s states the default draw shape", raw)
	}
	f, err = uniform.Fault()
	if err != nil || f.Dist != faults.DistUniform {
		t.Fatalf("uniform parsed to dist %q, %v; want the default", f.Dist, err)
	}

	bad := exp
	bad.Dist = "pareto"
	if _, err := bad.Fault(); err == nil || !strings.Contains(err.Error(), "dist") {
		t.Fatalf("an unknown dist parsed to %v, want a refusal naming dist", err)
	}
}
