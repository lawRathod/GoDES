package seam

import (
	"reflect"
	"testing"
)

// TestNodeTable pins the name-to-index table every record is written from: the
// first name registered is index 1, a repeated name keeps its index, index 0 is
// never handed out, and the table can be emptied between runs.
func TestNodeTable(t *testing.T) {
	ResetNodes()
	defer ResetNodes()

	if nodes := Nodes(); nodes != nil {
		t.Fatalf("a fresh table has %v, want nil", nodes)
	}
	SetNode("alpha")
	SetNode("beta")
	SetNode("alpha")
	SetNode("")
	want := []Node{
		{Name: "alpha", Index: 1, Hostname: "alpha", PID: 1001, UID: 1000, GID: 1000, NumCPU: 4, MemBytes: 4 << 30, Zone: "UTC"},
		{Name: "beta", Index: 2, Hostname: "beta", PID: 1002, UID: 1000, GID: 1000, NumCPU: 4, MemBytes: 4 << 30, Zone: "UTC"},
	}
	if got := Nodes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("table = %+v, want %+v", got, want)
	}
	if !SeamPresent() {
		// A stock binary registers what a bench declared, but no goroutine
		// carries the label: there is no simulated node to carry it.
		if got := NodeIndex(); got != 0 {
			t.Fatalf("stock build reports node %d, want the unlabelled 0", got)
		}
		return
	}
	if got := NodeIndex(); got != 0 {
		t.Fatalf("cleared label reports node %d, want 0", got)
	}
	if prev := SetNode("beta"); prev != 0 {
		t.Fatalf("SetNode returned previous index %d, want 0", prev)
	}
	if got := NodeIndex(); got != 2 {
		t.Fatalf("labelled goroutine reports node %d, want 2", got)
	}
	if got := NodeName(); got != "beta" {
		t.Fatalf("NodeName = %q, want beta", got)
	}
	if prev := SetNodeIndex(1); prev != 2 {
		t.Fatalf("SetNodeIndex returned previous index %d, want 2", prev)
	}
	if got := NodeName(); got != "alpha" {
		t.Fatalf("after SetNodeIndex(1), NodeName = %q, want alpha", got)
	}
}
