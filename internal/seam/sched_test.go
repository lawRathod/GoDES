package seam

import "testing"

// TestParseSched pins the accepted spellings and the fail-closed cases:
// randprio needs K in 1..MaxRandPrioLevels, pct needs d in 1..MaxPCTDepth, and
// nothing unknown falls back to fifo.
func TestParseSched(t *testing.T) {
	good := map[string]SchedSpec{
		"fifo":         {Policy: SchedFIFO},
		"seeded":       {Policy: SchedSeeded},
		"lifo":         {Policy: SchedLIFO},
		"priority":     {Policy: SchedPriority},
		"randprio:1":   {Policy: SchedRandPrio, K: 1},
		"randprio:3":   {Policy: SchedRandPrio, K: 3},
		"randprio:254": {Policy: SchedRandPrio, K: 254},
		"pct:1":        {Policy: SchedPCT, Depth: 1},
		"pct:3":        {Policy: SchedPCT, Depth: 3},
		"pct:1024":     {Policy: SchedPCT, Depth: 1024},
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
	for _, in := range []string{"", "bogus", "pct", "pct:", "pct:0", "pct:1025", "pct:-1", "pct:x", "pct3", "PCT:3", "pct:3 ",
		"randprio", "randprio:", "randprio:0", "randprio:255", "randprio:x", "randprio3"} {
		if got, err := ParseSched(in); err == nil {
			t.Errorf("ParseSched(%q) accepted %+v", in, got)
		}
	}
}

// TestSchedValidate pins the parameter rules: pct needs a step budget, and a
// policy may not carry another policy's parameter.
func TestSchedValidate(t *testing.T) {
	good := []SchedSpec{
		{Policy: SchedFIFO},
		{Policy: SchedRandPrio, K: 3},
		{Policy: SchedPCT, Depth: 2, Steps: 100},
	}
	for _, s := range good {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := []SchedSpec{
		{Policy: SchedFIFO, K: 1},
		{Policy: SchedRandPrio},
		{Policy: SchedRandPrio, K: 3, Steps: 1},
		{Policy: SchedPCT, Depth: 2},
		{Policy: SchedPCT, Depth: 0, Steps: 1},
		{Policy: SchedPCT, Depth: 2, Steps: 1, K: 1},
		{Policy: SchedPCT, Depth: 1025, Steps: 1},
	}
	for _, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("%+v was accepted", s)
		}
	}
	if got := (SchedSpec{Policy: SchedPCT, Depth: 2}).WithSteps(7); got.Steps != 7 {
		t.Errorf("WithSteps = %+v", got)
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
