//go:build !dstseam

package seam

// The stock build has no overlay, so a node has no syscall identity to
// install. The node table itself still works: it is the runner's bookkeeping,
// not the runtime's.

func installNodeName(index uint32, name string) {}

func installNodeConfig(index uint32, name string, cfg NodeConfig) {}

func resetNodeSyscall() {}
