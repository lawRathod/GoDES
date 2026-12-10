package runner

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
)

// TestClockRecordsStateTheSchedule: the record's clocks block is the declared
// node clock, in milliseconds, with the monotonic rule spelled out.
func TestClockRecordsStateTheSchedule(t *testing.T) {
	s, err := faults.NewFor(1, 0, []string{"n1", "n2"},
		faults.Fault{Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
			Offset: 100 * time.Millisecond, Rate: 1000},
		faults.Fault{Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
			Offset: 250 * time.Millisecond, Rate: 1000, Start: time.Second},
		faults.Fault{Site: faults.SiteClock, Kind: faults.Delay, Node: "n1",
			Scale: 2000, Rate: 1000, Start: 2 * time.Second, End: 4 * time.Second},
		faults.Fault{Site: faults.SiteClock, Kind: faults.Delay, Node: "n2",
			Scale: 500, Rate: 1000, Start: time.Second},
	)
	if err != nil {
		t.Fatal(err)
	}
	got := clockRecords(s)
	if len(got) != 2 {
		t.Fatalf("clockRecords = %+v, want two nodes", got)
	}
	n1 := got[0]
	if n1.Node != "n1" || n1.OffsetMs != 100 || n1.Monotonic != clockMonotonic {
		t.Fatalf("n1 = %+v", n1)
	}
	if len(n1.Steps) != 2 || n1.Steps[1].AtMs != 1000 || n1.Steps[1].OffsetMs != 250 {
		t.Fatalf("n1 steps = %+v", n1.Steps)
	}
	if len(n1.Drift) != 1 || n1.Drift[0].StartMs != 2000 || n1.Drift[0].EndMs != 4000 || n1.Drift[0].Scale != 2000 {
		t.Fatalf("n1 drift = %+v", n1.Drift)
	}
	if got[1].Drift[0].EndMs != 0 || got[1].Drift[0].Scale != 500 {
		t.Fatalf("n2 drift = %+v, want open-ended 500 permille", got[1].Drift)
	}
	if clockRecords(nil) != nil {
		t.Fatal("a nil schedule reported clocks")
	}
	untargeted, err := faults.New(1, 0, faults.Fault{Site: faults.SiteClock, Kind: faults.Delay, Scale: 2000, Rate: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if clockRecords(untargeted) != nil {
		t.Fatal("an untargeted clock reported per-node settings")
	}
}

// TestTargetedRowsAreOnePerTargetedFault: the record can be read one target at
// a time, and an untargeted fault does not appear in the targeted list.
func TestTargetedRowsAreOnePerTargetedFault(t *testing.T) {
	s, err := faults.NewFor(7, 0, []string{"n1", "n2"},
		faults.Fault{Site: faults.SiteWrite, Kind: faults.Drop, Rate: 1000},
		faults.Fault{Site: faults.SiteWrite, Kind: faults.Fail, Node: "n1", Peer: "n2", Rate: 1000},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.At(faults.SiteWrite).HitKindFrom(0, "peer", faults.Fail, "n1", "n2"); !ok {
		t.Fatal("the targeted link fault did not fire")
	}
	rows := targetedRows(s)
	if len(rows) != 1 {
		t.Fatalf("targetedRows = %+v, want the one targeted fault", rows)
	}
	row := rows[0]
	if row.Site != string(faults.SiteWrite) || row.Kind != string(faults.Fail) ||
		row.Node != "n1" || row.Peer != "n2" || !row.Armed || !row.Reached || row.Fired != 1 {
		t.Fatalf("targeted row = %+v, want armed/reached/fired 1/1/1", row)
	}
	if got := targetedRows(nil); got != nil {
		t.Fatalf("nil schedule targetedRows = %+v", got)
	}
}

// TestTargetedRowsMachine: a targeted machine slot has a row, and its counters
// come from the runtime's per-window table rather than the schedule's (which
// the machine plane never updates). A stock runner reports the row armed and
// not reached, because no runtime window exists here.
func TestTargetedRowsMachine(t *testing.T) {
	s, err := faults.NewFor(1, 0, []string{"n1"}, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Skew, Node: "n1",
		Offset: 10 * time.Millisecond, Rate: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = machine.Install(s)
	defer func() { _, _ = machine.Install(nil) }()
	rows := targetedRows(s)
	if len(rows) != 1 {
		t.Fatalf("targetedRows = %+v, want one machine row", rows)
	}
	if row := rows[0]; row.Node != "n1" || row.Site != string(faults.SiteClock) || !row.Armed {
		t.Fatalf("machine row = %+v, want an armed n1 clock row", row)
	}
}
