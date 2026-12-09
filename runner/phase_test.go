package runner

import (
	"reflect"
	"testing"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/seed"
)

func TestPhasesOfIsSortedByInstantThenName(t *testing.T) {
	got := phasesOf(nil, []Phase{
		{Name: "drain", StartMs: 20, EndMs: 30},
		{Name: "offering", StartMs: 0, EndMs: 20},
		{Name: "worker-down-1", StartMs: 20, EndMs: 25},
	})
	want := []Phase{
		{Name: "offering", StartMs: 0, EndMs: 20},
		// Same instant: the name breaks the tie, so two identical runs cannot list these in either order.
		{Name: "drain", StartMs: 20, EndMs: 30},
		{Name: "worker-down-1", StartMs: 20, EndMs: 25},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("phases = %+v, want %+v", got, want)
	}
}

func TestPhasesOfDerivesTheFaultWindowsFromTheSchedule(t *testing.T) {
	sched, err := faults.New(1, 0, faults.Fault{
		Site: "transport.write", Kind: "delay", Rate: 1000,
		Start: seed.SimTime(1000), End: seed.SimTime(2500),
	})
	if err != nil {
		t.Fatalf("arming the fault: %v", err)
	}
	got := phasesOf(sched, nil)
	var fault, merged bool
	for _, p := range got {
		switch p.Name {
		case "fault/transport.write/delay":
			fault = p.StartMs == 1000 && p.EndMs == 2500
		case "fault":
			merged = p.StartMs == 1000 && p.EndMs == 2500
		}
	}
	if !fault {
		t.Fatalf("no per-fault phase at [1000,2500): %+v", got)
	}
	if !merged {
		t.Fatalf("no merged fault phase at [1000,2500): %+v", got)
	}
}

func TestPhasesOfSkipsAFaultWithNoWindow(t *testing.T) {
	// A fault with no Start/End fires wherever its site is reached. It is not an interval, and a
	// zero-width phase on a chart is a mark a reader would take for an instant that meant something.
	sched, err := faults.New(1, 0, faults.Fault{Site: "message.rpc", Kind: "duplicate", Rate: 1000})
	if err != nil {
		t.Fatalf("arming the fault: %v", err)
	}
	for _, p := range phasesOf(sched, nil) {
		if p.StartMs == 0 && p.EndMs == 0 {
			t.Fatalf("a windowless fault produced a zero-width phase: %+v", p)
		}
	}
}

func TestPhasesOfNoScheduleNoDeclarationsIsNothing(t *testing.T) {
	if got := phasesOf(nil, nil); got != nil {
		t.Fatalf("phases = %+v, want nil: a quiet run with no marks has no interval to align on", got)
	}
}

func TestPhasesOfKeepsTheBenchPhaseBesideTheFaults(t *testing.T) {
	sched, err := faults.New(1, 0, faults.Fault{
		Site: "message.rpc", Kind: "duplicate", Rate: 1000,
		Start: seed.SimTime(500), End: seed.SimTime(1500),
	})
	if err != nil {
		t.Fatalf("arming the fault: %v", err)
	}
	got := phasesOf(sched, []Phase{{Name: "release", StartMs: 3000, EndMs: 3500}})
	if len(got) < 3 {
		t.Fatalf("phases = %+v, want the fault, the merged fault and the bench's mark", got)
	}
	if last := got[len(got)-1]; last.Name != "release" {
		t.Fatalf("the bench's last phase is %q, want release", last.Name)
	}
}
