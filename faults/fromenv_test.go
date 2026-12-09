package faults

import (
	"errors"
	"testing"
	"time"
)

// env builds a getenv from a map, so a test declares an environment explicitly and the package
// never reads ambient state.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// TestFromEnvVocabulary: every carrier maps to the primitive and site the runtime sites expect,
// with the window and the permille read the way that carrier means them.
func TestFromEnvVocabulary(t *testing.T) {
	got, err := FromEnv(env(map[string]string{
		"DSTCLOCK":        "100:200:2000",
		"DSTDEADLINE":     "0:0:500",
		"DSTTIMERDROP":    "10:20:250",
		"DSTSTRAND":       "30:40:100",
		"DSTLOSTWAKE":     "50:60:750",
		"DSTSEEDCOLLAPSE": "70:80:1000",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := []Fault{
		{Site: SiteClock, Kind: Delay, Start: 100 * time.Millisecond, End: 200 * time.Millisecond, Scale: 2000, Rate: 1000},
		{Site: SiteTimer, Kind: Delay, Scale: 500, Rate: 1000},
		{Site: SiteTimer, Kind: Drop, Start: 10 * time.Millisecond, End: 20 * time.Millisecond, Rate: 250},
		{Site: SiteSched, Kind: Drop, Key: "runq", Start: 30 * time.Millisecond, End: 40 * time.Millisecond, Rate: 100},
		{Site: SiteSched, Kind: Drop, Key: "sem", Start: 50 * time.Millisecond, End: 60 * time.Millisecond, Rate: 750},
		{Site: SiteRand, Kind: Collapse, Start: 70 * time.Millisecond, End: 80 * time.Millisecond, Rate: 1000},
	}
	if len(got) != len(want) {
		t.Fatalf("want %d faults, got %d: %+v", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fault %d:\n want %+v\n  got %+v", i, want[i], got[i])
		}
	}
	if len(mustFaults(t, nil)) != 0 {
		t.Fatal("an empty environment declared a fault")
	}
}

// TestFromEnvFailClosed: a typo must be refused with the carrier named. Silently disarming a
// fault is the failure this vocabulary exists to make impossible.
func TestFromEnvFailClosed(t *testing.T) {
	for _, bad := range []map[string]string{
		{"DSTCLOCK": "not-a-spec"},
		{"DSTCLOCK": "1:2"},                                // too few fields
		{"DSTCLOCK": "1:2:3:4"},                            // too many
		{"DSTCLOCK": "0:0:"},                               // empty field
		{"DSTCLOCK": "0:-1:1000"},                          // negative
		{"DSTCLOCK": "0:0:999"},                            // would slow the clock
		{"DSTSTRAND": "0:0:1001"},                          // rate out of range
		{"DSTDEADLINE": "100:100:1000"},                    // empty window
		{"DSTSEEDCOLLAPSE": "0:0:99999999999999999999999"}, // overflow
	} {
		_, err := FromEnv(env(bad))
		if err == nil {
			t.Fatalf("%v was accepted", bad)
		}
		// Any of the fail-closed sentinels is acceptable; what matters is that nothing is
		// accepted silently. ErrBadScale is the clock-slowdown case.
		switch {
		case errors.Is(err, ErrBadSpec), errors.Is(err, ErrBadRate),
			errors.Is(err, ErrBadWindow), errors.Is(err, ErrBadScale):
		default:
			t.Fatalf("%v: want a fail-closed error, got %v", bad, err)
		}
	}
}

// TestSeedFromEnv: the fault seed is its own input, and a malformed one is an error
// rather than a silent zero.
func TestSeedFromEnv(t *testing.T) {
	if v, err := SeedFromEnv(env(map[string]string{"DSTFAULTSEED": "12345"})); err != nil || v != 12345 {
		t.Fatalf("want 12345, got %d err=%v", v, err)
	}
	if v, err := SeedFromEnv(env(nil)); err != nil || v != 0 {
		t.Fatalf("an unset seed must be zero, got %d err=%v", v, err)
	}
	if _, err := SeedFromEnv(env(map[string]string{"DSTFAULTSEED": "12x"})); err == nil {
		t.Fatal("a malformed seed was accepted")
	}
}

func TestEnvAndGoDeclarationsAgree(t *testing.T) {
	fromEnv := mustFaults(t, map[string]string{"DSTSTRAND": "0:0:500"})
	byGo := []Fault{{Site: SiteSched, Kind: Drop, Key: "runq", Rate: 500}}

	run := func(fs []Fault) []bool {
		s, err := New(31, 0, fs...)
		if err != nil {
			t.Fatal(err)
		}
		w := s.At(SiteSched)
		out := make([]bool, 128)
		for i := range out {
			_, out[i] = w.Hit(0, "runq")
		}
		return out
	}
	a, b := run(fromEnv), run(byGo)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("decision %d differs between the env and Go declarations", i)
		}
	}
	if len(a) == 0 {
		t.Fatal("no decisions taken")
	}
}

func mustFaults(t *testing.T, m map[string]string) []Fault {
	t.Helper()
	fs, err := FromEnv(env(m))
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	return fs
}
