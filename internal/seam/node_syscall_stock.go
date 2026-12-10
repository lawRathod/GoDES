//go:build !dstseam && !dstseed

package seam

// The stock build has no overlay, so a node has no syscall identity to
// install. The node table itself still works: it is the runner's bookkeeping,
// not the runtime's.

func installNodeName(index uint32, name string) {}

func installNodeConfig(index uint32, name string, cfg NodeConfig) {}

func resetNodeSyscall() {}

func syscallNodeValues(index uint32) (pid, ppid, tid, uid, euid, gid, egid int, name string, ok bool) {
	if index == 0 {
		return 1000, 1000, 1000, 1000, 1000, 1000, 1000, "", true
	}
	return 0, 0, 0, 0, 0, 0, 0, "", false
}
