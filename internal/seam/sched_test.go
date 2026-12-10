package seam

import "testing"

// TestParseSched pins the accepted spellings and the fail-closed cases: pct
// needs K in 1..MaxPCTLevels, and nothing unknown falls back to fifo.
func TestParseSched(t *testing.T) {
	good := map[string]SchedSpec{
		"fifo":     {Policy: SchedFIFO},
		"seeded":   {Policy: SchedSeeded},
		"lifo":     {Policy: SchedLIFO},
		"priority": {Policy: SchedPriority},
		"pct:1":    {Policy: SchedPCT, K: 1},
		"pct:3":    {Policy: SchedPCT, K: 3},
		"pct:254":  {Policy: SchedPCT, K: 254},
	}
	for in, want := range good {
		got, err := ParseSched(in)
		if err != nil || got != want {
			t.Errorf("ParseSched(%q) = %+v, %v; want %+v", in, got, err, want)
		}
		if got.String() != in {
			t.Errorf("ParseSched(%q).String() = %q", in, got.String())
		}
	}
	for _, in := range []string{"", "bogus", "pct", "pct:", "pct:0", "pct:255", "pct:-1", "pct:x", "pct3", "PCT:3", "pct:3 "} {
		if got, err := ParseSched(in); err == nil {
			t.Errorf("ParseSched(%q) accepted %+v", in, got)
		}
	}
}

// TestNodePrioritiesReset: the table is the run's, so ResetNodes clears it and
// the record of a later run does not carry an earlier table.
func TestNodePrioritiesReset(t *testing.T) {
	ResetNodes()
	defer ResetNodes()
	SetNodePriorities(map[string]uint8{"a": 2, "": 1})
	if got := NodePriorities(); len(got) != 2 || got["a"] != 2 || got[""] != 1 {
		t.Fatalf("NodePriorities = %v", got)
	}
	SetNode("a")
	SetNodeIndex(0)
	ResetNodes()
	if got := NodePriorities(); got != nil {
		t.Fatalf("ResetNodes left %v", got)
	}
}
