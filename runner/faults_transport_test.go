package runner

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

// TestTransportFaultsAccountInRecord pins the record's account for the three
// link primitives: each is declared once, reaches once, fires once, and gets
// its own targeted row. The plain-conn tests prove the transport actually
// injects them; this proves the record states it.
func TestTransportFaultsAccountInRecord(t *testing.T) {
	sched, err := faults.NewFor(1, 0, []string{"A", "B"},
		faults.Fault{Site: faults.SiteWrite, Kind: faults.Drop, Node: "A", Peer: "B", Rate: 1000},
		faults.Fault{Site: faults.SiteConn, Kind: faults.Reset, Node: "A", Peer: "B",
			Rate: 1000, Start: time.Second},
		faults.Fault{Site: faults.SiteWrite, Kind: faults.Bandwidth, Node: "A", Peer: "B",
			Rate: 1000, Bandwidth: 1000},
	)
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	write := sched.At(faults.SiteWrite)
	if _, ok := write.HitKindFrom(0, "peer", faults.Drop, "A", "B"); !ok {
		t.Fatal("the directed drop did not fire")
	}
	if bps, ok := write.BandwidthFrom(0, "peer", "A", "B"); !ok || bps != 1000 {
		t.Fatalf("bandwidth = %d, %v; want 1000 B/s", bps, ok)
	}
	conn := sched.At(faults.SiteConn)
	at, ok := conn.NextResetFrom(0, "peer", "A", "B")
	if !ok || at != time.Second {
		t.Fatalf("next reset = %v, %v; want 1s", at, ok)
	}
	if _, ok := conn.FireResetFrom(at, "peer", "A", "B"); !ok {
		t.Fatal("the reset did not fire at its instant")
	}

	f, _ := coverageOf(sched, true)
	if f.Transport.Declared != 3 || f.Transport.Reached != 3 || f.Transport.Fired != 3 {
		t.Fatalf("transport plane = %+v, want 3 declared/reached/fired", f.Transport)
	}
	rows := targetedRows(sched)
	if len(rows) != 3 {
		t.Fatalf("targeted rows = %d, want one per kind: %+v", len(rows), rows)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		key := row.Site + "/" + row.Kind
		seen[key] = true
		if !row.Armed || !row.Reached || row.Fired != 1 {
			t.Fatalf("%s row = %+v, want armed+reached+fired once", key, row)
		}
	}
	for _, key := range []string{"transport.write/drop", "transport.conn/reset", "transport.write/bandwidth"} {
		if !seen[key] {
			t.Fatalf("the record has no %s row: %v", key, seen)
		}
	}
}
