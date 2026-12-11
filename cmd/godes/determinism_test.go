package main

import (
	"fmt"
	"io"
	"testing"
)

// TestParseSeamTraceKeepsFullUint64 is the failing control for the trace
// hash's width: SEAMTRACE prints a uint64, so a hash above MaxInt64 must
// survive parsing and must still distinguish two runs.
func TestParseSeamTraceKeepsFullUint64(t *testing.T) {
	const high uint64 = 9861140298048889703 // > MaxInt64
	got := parseSeamTrace(fmt.Sprintf("SEAMTRACE events=36526 hash=%d", high))
	if len(got) != 1 || got[0].Events != 36526 || got[0].Hash != high {
		t.Fatalf("parseSeamTrace = %+v, want events=36526 hash=%d", got, high)
	}
	runs := [][]detEvent{
		{{Events: 36526, Hash: high}},
		{{Events: 36526, Hash: high + 1}},
	}
	if err := compareDetEvents(runs, io.Discard); err == nil {
		t.Fatal("compareDetEvents accepted two hashes that differ above bit 63")
	}
}

func TestParseDetSeeds(t *testing.T) {
	cases := []struct {
		in   string
		want []int64
		bad  bool
	}{
		{in: "", want: []int64{1}},
		{in: "1", want: []int64{1}},
		{in: "1,2,3", want: []int64{1, 2, 3}},
		{in: " 7 , 42 ", want: []int64{7, 42}},
		{in: "1,1", bad: true},
		{in: "x", bad: true},
		{in: "1,,2", bad: true},
	}
	for _, c := range cases {
		got, err := parseDetSeeds(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("parseDetSeeds(%q) = %v, want an error", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseDetSeeds(%q): %v", c.in, err)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("parseDetSeeds(%q) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("parseDetSeeds(%q) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}
