package runner

import (
	"testing"

	"github.com/lawRathod/GoDES/internal/seam"
)

// TestEnvNodeScopesTheLabel proves the runner's node API is a scope: fn and the
// goroutines it starts see the node, and the caller is back on the harness when
// fn returns. The table records the declared node in both builds; only a seam
// build can stamp goroutines.
func TestEnvNodeScopesTheLabel(t *testing.T) {
	seam.ResetNodes()
	defer seam.ResetNodes()

	var inside []string
	(&Env{}).Node("n1", func() {
		inside = append(inside, seam.NodeName())
		ch := make(chan string, 1)
		go func() { ch <- seam.NodeName() }()
		inside = append(inside, <-ch)
	})

	want := ""
	if seam.SeamPresent() {
		want = "n1"
	}
	for i, got := range inside {
		if got != want {
			t.Fatalf("inside the node, observation %d = %q, want %q", i, got, want)
		}
	}
	if got := seam.NodeName(); got != "" {
		t.Fatalf("the caller is still labelled %q after the scope returned, want the harness", got)
	}
	nodes := seam.Nodes()
	if len(nodes) != 1 || nodes[0].Name != "n1" || nodes[0].Index != 1 {
		t.Fatalf("node table = %+v, want n1 at index 1", nodes)
	}
}
