package fake

import (
	"context"
	"testing"
	"time"
)

// A node crash cuts that node's listener and both sides of its connection, while another
// node's endpoint keeps accepting and carrying bytes.
func TestCloseNodeCutsOnlyThatNodesEndpoints(t *testing.T) {
	d := NewFakeDialer(time.Millisecond)
	crashing := d.RegisterListener("node1:1")
	crashing.SetOwner("n1")
	surviving := d.RegisterListener("node2:1")
	surviving.SetOwner("n2")

	toCrash, err := d.DialContext(context.Background(), "node1:1")
	if err != nil {
		t.Fatalf("dial n1: %v", err)
	}
	alive, err := d.DialContext(context.Background(), "node2:1")
	if err != nil {
		t.Fatalf("dial n2: %v", err)
	}

	if n := d.CloseNode("n1"); n != 2 {
		t.Fatalf("CloseNode(n1) = %d, want 2 (one listener and one server endpoint)", n)
	}
	if _, err := crashing.Accept(); err == nil {
		t.Fatal("the crashed node's listener still accepts")
	}
	d.mu.Lock()
	_, stillThere := d.listeners["node1:1"]
	d.mu.Unlock()
	if stillThere {
		t.Fatal("the crashed node's address is still registered")
	}
	if _, err := d.DialContext(context.Background(), "node2:1"); err != nil {
		t.Fatalf("a dial to the surviving node failed: %v", err)
	}

	// The surviving connection still carries a byte.
	if _, err := alive.Write([]byte("x")); err != nil {
		t.Fatalf("write on the surviving connection: %v", err)
	}
	// The crashed connection is closed on both ends: a deadline would be a different outcome,
	// so the read must report a close rather than a timeout.
	_ = toCrash.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := toCrash.Read(make([]byte, 1)); err == nil {
		t.Fatal("read on the crashed connection succeeded")
	}
}
