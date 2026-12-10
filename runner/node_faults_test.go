package runner

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

// TestNodeFaultRecord proves a node window's engagement lands in its own plane
// and its targeted row, not in the transport or machine counters. The schedule
// is the director's account: MarkNodeFired is what a fired window calls, and
// MarkNodeHealed closes it.
func TestNodeFaultRecord(t *testing.T) {
	s, err := faults.NewFor(7, 0, []string{"n1"}, faults.Fault{
		Site: faults.SiteNode, Kind: faults.Pause, Node: "n1",
		Rate: 1000, Start: time.Second, End: 3 * time.Second,
	}, faults.Fault{
		Site: faults.SiteNode, Kind: faults.CrashHost, Node: "n1",
		Rate: 1000, Start: 4 * time.Second, End: 6 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.MarkNodeFired(0)
	s.MarkNodeHealed(0, 3*time.Second)

	f, line := coverageOf(s, false)
	if f.Node == nil {
		t.Fatalf("no node plane in %+v (line %q)", f, line)
	}
	if f.Node.Declared != 2 || f.Node.Reached != 1 || f.Node.Fired != 1 {
		t.Fatalf("node plane = %+v, want declared=2 reached=1 fired=1", *f.Node)
	}
	if f.Transport.Declared != 0 || f.Machine.Declared != 0 {
		t.Fatalf("node faults counted in transport=%+v machine=%+v", f.Transport, f.Machine)
	}
	if len(f.NoPlane) != 0 {
		t.Fatalf("node faults reported no plane: %v", f.NoPlane)
	}
	rows := targetedRows(s)
	var got []TargetRow
	for _, r := range rows {
		if r.Site == string(faults.SiteNode) {
			got = append(got, r)
		}
	}
	if len(got) != 2 {
		t.Fatalf("targeted rows = %+v, want two node rows", rows)
	}
	if !got[0].Armed || !got[0].Reached || got[0].Fired != 1 {
		t.Fatalf("fired pause row = %+v, want armed/reached/fired=1", got[0])
	}
	if !got[1].Armed || got[1].Reached || got[1].Fired != 0 {
		t.Fatalf("unfired crash row = %+v, want armed only", got[1])
	}
}
