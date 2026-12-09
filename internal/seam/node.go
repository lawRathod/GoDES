package seam

import (
	"sync"
)

// Node is one simulated node in the run's identity table: the name a bench
// declared and the index the runtime stamps on the goroutines it started.
// Index 0 is the unlabelled harness and is never listed.
type Node struct {
	Name  string `json:"name"`
	Index uint32 `json:"index"`
}

// The table is process-wide, like the rest of the seam's instruments. The
// runner resets it at the start of every run, so a record lists the nodes that
// run declared rather than an earlier one's. Registration is by first use, so
// indices are stable in a deterministic run.
var nodeTable = struct {
	mu    sync.Mutex
	names []string
	index map[string]uint32
}{index: map[string]uint32{}}

// SetNode registers name (if it is new) and makes it the calling goroutine's
// node. Every goroutine spawned from this one, directly or transitively,
// inherits the node. It returns the index that was current before the call, so
// a scoped caller can restore it with SetNodeIndex. An empty name restores
// node 0, the unlabelled harness.
func SetNode(name string) (prev uint32) {
	return SetNodeIndex(nodeIndex(name))
}

// SetNodeIndex makes index the calling goroutine's node and returns the
// previous one. It is the restore half of SetNode; a goroutine that starts
// outside a node is index 0.
func SetNodeIndex(index uint32) uint32 { return setNode(index) }

// NodeIndex is the calling goroutine's node index; 0 means unlabelled.
func NodeIndex() uint32 { return currentNode() }

// NodeName is the name registered for the calling goroutine's node, or "" for
// the unlabelled harness.
func NodeName() string {
	i := NodeIndex()
	if i == 0 {
		return ""
	}
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	if int(i) <= len(nodeTable.names) {
		return nodeTable.names[i-1]
	}
	return ""
}

// Nodes is the node table in index order. Index 0 is implicit: an empty slice
// means the run declared no nodes.
func Nodes() []Node {
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	if len(nodeTable.names) == 0 {
		return nil
	}
	out := make([]Node, len(nodeTable.names))
	for i, name := range nodeTable.names {
		out[i] = Node{Name: name, Index: uint32(i + 1)}
	}
	return out
}

// ResetNodes empties the table. The runner calls it at the start of each run.
func ResetNodes() {
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	nodeTable.names = nil
	nodeTable.index = map[string]uint32{}
}

// nodeIndex returns name's index, registering it at the end of the table when
// it is new. Index 0 is the unlabelled harness.
func nodeIndex(name string) uint32 {
	if name == "" {
		return 0
	}
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	if i, ok := nodeTable.index[name]; ok {
		return i
	}
	nodeTable.names = append(nodeTable.names, name)
	i := uint32(len(nodeTable.names))
	nodeTable.index[name] = i
	return i
}
