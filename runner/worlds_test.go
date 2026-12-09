package runner

import (
	"encoding/json"
	"strings"
	"testing"
)

// The index's own logic, at the size it deserves: a spec parser and a line format, both of which a sweep parses.

func TestParseSeedSpec(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want []int64
	}{
		{"1", []int64{1}},
		{"1,7,42", []int64{1, 7, 42}},
		{"1-4", []int64{1, 2, 3, 4}},
		{"1-3,9,20-22", []int64{1, 2, 3, 9, 20, 21, 22}},
		{" 1 - 3 , 5 ", []int64{1, 2, 3, 5}}, // a spec pasted from a shell gains spaces
		{"1,1,2-3,3", []int64{1, 2, 3}},      // a duplicate is one seed, not two rows
		{"0", []int64{0}},                    // seed 0 is a real seed (DSTSEED=0 is the stock switch)
	} {
		got, err := parseSeedSpec(tc.spec)
		if err != nil {
			t.Fatalf("parseSeedSpec(%q): %v", tc.spec, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("parseSeedSpec(%q) = %v, want %v", tc.spec, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("parseSeedSpec(%q) = %v, want %v", tc.spec, got, tc.want)
			}
		}
	}
	for _, bad := range []string{"", ",", "abc", "1-", "-3", "64-1"} {
		if _, err := parseSeedSpec(bad); err == nil {
			t.Fatalf("parseSeedSpec(%q) accepted a spec that names no seed", bad)
		}
	}
}

func TestWorldIndexLineIsJSONAndNamesTheSeed(t *testing.T) {
	b := Bench[any]{Name: "temporal"}
	line, err := worldIndexLine(b, 7, struct {
		Workload string `json:"Workload"`
		Offered  int    `json:"Offered"`
	}{"heartbeat_guarantee", 1})
	if err != nil {
		t.Fatal(err)
	}
	const want = `WORLD temporal@seed7 {"Workload":"heartbeat_guarantee","Offered":1}`
	if line != want {
		t.Fatalf("index line = %q, want %q", line, want)
	}
	if !json.Valid([]byte(strings.TrimPrefix(line, "WORLD temporal@seed7 "))) {
		t.Fatal("the index line's tail is not JSON, so a reader cannot parse it")
	}
}

func TestScanWorldsRefusesABenchThatCannotBeIndexed(t *testing.T) {
	// A bench with no World hook: the answer is "cannot say", never "no worlds".
	b := Bench[any]{Name: "opaque"}
	if _, err := scanWorlds(b, "1-3", func(string, ...any) {}); err == nil {
		t.Fatal("scanWorlds indexed a bench that declares no World hook")
	}
	// And the happy path: one line per seed, in spec order, counted.
	b.World = func(seed int64) any { return map[string]any{"seed": seed} }
	var lines []string
	n, err := scanWorlds(b, "1-3,9", func(_ string, args ...any) {
		lines = append(lines, args[0].(string))
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 || len(lines) != 4 {
		t.Fatalf("scanWorlds counted %d seed(s) and logged %d line(s), want 4 and 4", n, len(lines))
	}
}
