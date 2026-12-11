package runner

import (
	"encoding/json"
	"reflect"
	"strings"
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

// TestNodeRecordsCarryIdentity proves the record states the defaults a node
// reports, the overrides it declared, and the environment's keys but never its
// values.
func TestNodeRecordsCarryIdentity(t *testing.T) {
	seam.ResetNodes()
	defer seam.ResetNodes()

	(&Env{}).Node("n1", func() {})
	(&Env{}).ConfigureNode("n2", NodeConfig{
		PID: 4242,
		Env: []string{"SECRET=s3cr3t", "ROLE=beta"},
	})
	WithNodeOptions("n3", NodeOptions{
		Hostname: "host-three",
		UID:      2001,
		GID:      2002,
		NumCPU:   8,
		MemBytes: 6 << 30,
		Zone:     "CET",
	}, func() {})

	records := nodeRecords()
	if len(records) != 3 {
		t.Fatalf("recorded %d nodes, want 3: %+v", len(records), records)
	}
	want := []NodeRecord{
		{Name: "n1", Index: 1, Identity: NodeIdentityBlock{
			Hostname: "n1", PID: 1001, UID: 1000, GID: 1000, NumCPU: 4, MemBytes: 4 << 30, Zone: "UTC",
		}},
		{Name: "n2", Index: 2, Identity: NodeIdentityBlock{
			Hostname: "n2", PID: 4242, UID: 1000, GID: 1000, NumCPU: 4, MemBytes: 4 << 30, Zone: "UTC",
			EnvKeys: []string{"ROLE", "SECRET"},
		}},
		{Name: "n3", Index: 3, Identity: NodeIdentityBlock{
			Hostname: "host-three", PID: 1003, UID: 2001, GID: 2002, NumCPU: 8, MemBytes: 6 << 30, Zone: "CET",
		}},
	}
	for i, got := range records {
		if !reflect.DeepEqual(got, want[i]) {
			t.Fatalf("node %d = %+v, want %+v", i, got, want[i])
		}
	}
	encoded, err := json.Marshal(records)
	if err != nil {
		t.Fatalf("encoding the node records: %v", err)
	}
	if strings.Contains(string(encoded), "s3cr3t") {
		t.Fatalf("the record copied an environment value: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"env_keys":["ROLE","SECRET"]`) {
		t.Fatalf("the record does not name the environment keys: %s", encoded)
	}
}
