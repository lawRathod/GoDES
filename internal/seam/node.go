package seam

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Node is one simulated node in the run's identity table: the name a bench
// declared, the index the runtime stamps on the goroutines it started, and the
// effective identity and declared environment the record states. Index 0 is the
// unlabelled harness and is never listed.
type Node struct {
	Name  string `json:"name"`
	Index uint32 `json:"index"`
	// Hostname, PID, UID, GID, NumCPU and Zone are the values this node reports
	// through os, runtime.NumCPU and the raw-syscall layer, with defaults
	// filled. PID comes from the node's syscall configuration (1000+index when
	// unset); the other fields come from its NodeIdentity.
	Hostname string `json:"hostname"`
	PID      int    `json:"pid"`
	UID      int    `json:"uid"`
	GID      int    `json:"gid"`
	NumCPU   int    `json:"num_cpu"`
	// MemBytes is the memory the node reports in /proc/meminfo's MemTotal.
	MemBytes int64  `json:"mem_bytes"`
	Zone     string `json:"zone"`
	// EnvKeys is the environment variable names the node declared, sorted. It
	// carries keys only: a record must not copy a service's secret values.
	EnvKeys []string `json:"env_keys,omitempty"`
}

// NodeIdentity is the fixed identity a simulated node reports through package
// os, os/user, time and runtime.NumCPU. The zero value means the default:
// hostname is the node name, user godes (uid/gid 1000, home /home/godes), 4
// CPUs, and UTC. A zero UID, GID, NumCPU or ZoneOffset in a partly filled
// value also means the default; NumCPU must be positive.
type NodeIdentity struct {
	Hostname string
	Username string
	Name     string
	UID      int
	GID      int
	Home     string
	NumCPU   int
	// MemBytes is the node's physical memory, as /proc/meminfo's MemTotal.
	// The zero value means DefaultNodeIdentity's 4 GiB.
	MemBytes   int64
	Zone       string
	ZoneOffset time.Duration
}

// DefaultNodeIdentity is what a node called name reports when nothing is
// overridden. The unlabelled harness (name "") reports hostname godes.
func DefaultNodeIdentity(name string) NodeIdentity {
	hostname := name
	if hostname == "" {
		hostname = "godes"
	}
	return NodeIdentity{
		Hostname: hostname,
		Username: "godes",
		Name:     "godes",
		UID:      1000,
		GID:      1000,
		Home:     "/home/godes",
		NumCPU:   4,
		MemBytes: 4 << 30,
		Zone:     "UTC",
	}
}

// withDefaults fills the fields a partly declared identity leaves zero. A
// display name follows the login name when only the login name is overridden.
func (id NodeIdentity) withDefaults(name string) NodeIdentity {
	def := DefaultNodeIdentity(name)
	if id.Hostname == "" {
		id.Hostname = def.Hostname
	}
	if id.Username == "" {
		id.Username = def.Username
	}
	if id.Name == "" {
		id.Name = id.Username
	}
	if id.Home == "" {
		id.Home = def.Home
	}
	if id.UID <= 0 {
		id.UID = def.UID
	}
	if id.GID <= 0 {
		id.GID = def.GID
	}
	if id.NumCPU <= 0 {
		id.NumCPU = def.NumCPU
	}
	if id.MemBytes <= 0 {
		id.MemBytes = def.MemBytes
	}
	if id.Zone == "" {
		id.Zone = def.Zone
	}
	return id
}

// The table is process-wide, like the rest of the seam's instruments. The
// runner resets it at the start of every run, so a record lists the nodes that
// run declared rather than an earlier one's. Registration is by first use, so
// indices are stable in a deterministic run.
var nodeTable = struct {
	mu         sync.Mutex
	names      []string
	index      map[string]uint32
	identities map[uint32]NodeIdentity
	configs    map[uint32]NodeConfig
	// priority is the priority policy's table by node name ("" is the
	// harness); a node not named is class 0.
	priority map[string]uint8
}{index: map[string]uint32{}, identities: map[uint32]NodeIdentity{}, configs: map[uint32]NodeConfig{}}

// SetNodePriorities declares the priority policy's classes by node name: a
// higher class runs first, and "" names the unlabelled harness. A node not in
// the table is class 0. Names are resolved to indices as nodes register, so a
// table can be declared before the run starts its nodes. It replaces any
// earlier table; ResetNodes clears it.
func SetNodePriorities(classes map[string]uint8) {
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	nodeTable.priority = make(map[string]uint8, len(classes))
	for name, class := range classes {
		nodeTable.priority[name] = class
	}
	installNodePriority(0, nodeTable.priority[""])
	for i, name := range nodeTable.names {
		installNodePriority(uint32(i+1), nodeTable.priority[name])
	}
}

// NodePriorities is the declared priority table, or nil when none was set.
func NodePriorities() map[string]uint8 {
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	if len(nodeTable.priority) == 0 {
		return nil
	}
	out := make(map[string]uint8, len(nodeTable.priority))
	for name, class := range nodeTable.priority {
		out[name] = class
	}
	return out
}

// SetNode registers name (if it is new) and makes it the calling goroutine's
// node. Every goroutine spawned from this one, directly or transitively,
// inherits the node. It returns the index that was current before the call, so
// a scoped caller can restore it with SetNodeIndex. An empty name restores
// node 0, the unlabelled harness.
func SetNode(name string) (prev uint32) {
	index := nodeIndex(name)
	installNodeName(index, name)
	return SetNodeIndex(index)
}

// NodeConfig is what a simulated node reports to raw syscalls and what its
// goroutines see as their environment. Zero values keep the defaults: pid is
// 1000+index, ppid/tid/uid/euid/gid/egid are 1000, uname's nodename is the
// node's name, and the environment is empty.
type NodeConfig struct {
	PID, PPID, TID, UID, EUID, GID, EGID int
	// Env is the node's whole environment, as "KEY=VALUE" entries. A runner
	// that needs a variable inside the bubble declares it here; the host
	// environment is never visible there.
	Env []string
}

// ConfigureNode registers name (if it is new) and declares its identity and
// environment. A configuration is part of the node, not the goroutine: it
// applies to every goroutine that runs under the name. ConfigureNode("") sets
// node 0, the unlabelled harness.
func ConfigureNode(name string, cfg NodeConfig) {
	index := nodeIndex(name)
	// The declaration is the seam's: copy the environment so a caller that
	// reuses its slice cannot change what the record says the node declared.
	cfg.Env = append([]string(nil), cfg.Env...)
	nodeTable.mu.Lock()
	nodeTable.configs[index] = cfg
	nodeTable.mu.Unlock()
	installNodeConfig(index, name, cfg)
}

// DeclareNode registers name with the identity the node reports and returns
// its index. It does not move the calling goroutine; SetNode or SetNodeIndex
// does. A later declaration for the same name replaces the identity, so a
// caller can start a node's goroutines with SetNodeIndex(DeclareNode(...)).
func DeclareNode(name string, identity NodeIdentity) uint32 {
	if name == "" {
		return 0
	}
	identity = identity.withDefaults(name)
	nodeTable.mu.Lock()
	index, _ := nodeIndexLocked(name)
	nodeTable.identities[index] = identity
	nodeTable.mu.Unlock()
	registerNodeIdentity(index, identity)
	// uname's nodename and os.Hostname are the same fact; a declared identity
	// keeps them in step when the hostname is overridden.
	installNodeName(index, identity.Hostname)
	return index
}

// SetNodeIndex makes index the calling goroutine's node and returns the
// previous one. It is the restore half of SetNode; a goroutine that starts
// outside a node is index 0.
func SetNodeIndex(index uint32) uint32 { return setNode(index) }

// NodeIndex is the calling goroutine's node index; 0 means unlabelled.
func NodeIndex() uint32 { return currentNode() }

// NodeIndexByName is name's registered index, and false when the run never
// registered it. A node director resolves a fault target through this before
// freezing it, so a name the run did not declare is refused rather than
// silently freezing the harness.
func NodeIndexByName(name string) (uint32, bool) {
	if name == "" {
		return 0, false
	}
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	index, ok := nodeTable.index[name]
	return index, ok
}

// NodeName is the name registered for the calling goroutine's node, or "" for
// the unlabelled harness.
func NodeName() string { return NodeNameAt(NodeIndex()) }

// NodeNameAt is the name registered at index, or "" for index 0 (the unlabelled harness) and for
// an index no node holds.
func NodeNameAt(index uint32) string {
	if index == 0 {
		return ""
	}
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	if int(index) <= len(nodeTable.names) {
		return nodeTable.names[index-1]
	}
	return ""
}

// NodeNumCPU is the processor count the calling goroutine's node reports. It
// is the same value runtime.NumCPU returns inside the bubble and the one
// /proc/cpuinfo enumerates; ok is false outside a bubble.
func NodeNumCPU() (int, bool) { return nodeNumCPU() }

// NodeMemoryBytes is the physical memory the calling goroutine's node reports
// as /proc/meminfo's MemTotal; zero means the default in DefaultNodeIdentity.
// ok is false outside a bubble.
func NodeMemoryBytes() (int64, bool) { return nodeMemBytes() }

// NodeSyscallValues is the pid, ppid, tid and uid/gid family the raw-syscall
// layer answers for index, plus the node's name. The values use the same
// defaults as the runtime table: pid 1000+index, every other id 1000, unless
// the node's NodeConfig overrides a field. Index 0 is the unlabelled harness.
// The synthetic /proc view uses these values, so a process reading
// /proc/self/status sees the same identity as getpid(2) and getuid(2).
func NodeSyscallValues(index uint32) (pid, ppid, tid, uid, euid, gid, egid int, name string, ok bool) {
	return syscallNodeValues(index)
}

// Nodes is the node table in index order, with each node's effective identity
// and declared environment keys filled in. Index 0 is implicit: an empty slice
// means the run declared no nodes.
func Nodes() []Node {
	nodeTable.mu.Lock()
	defer nodeTable.mu.Unlock()
	if len(nodeTable.names) == 0 {
		return nil
	}
	out := make([]Node, len(nodeTable.names))
	for i, name := range nodeTable.names {
		index := uint32(i + 1)
		identity := nodeTable.identities[index].withDefaults(name)
		cfg := nodeTable.configs[index]
		pid := cfg.PID
		if pid <= 0 {
			pid = 1000 + int(index)
		}
		uid, gid := identity.UID, identity.GID
		if cfg.UID > 0 {
			uid = cfg.UID
		}
		if cfg.GID > 0 {
			gid = cfg.GID
		}
		out[i] = Node{
			Name:     name,
			Index:    index,
			Hostname: identity.Hostname,
			PID:      pid,
			UID:      uid,
			GID:      gid,
			NumCPU:   identity.NumCPU,
			MemBytes: identity.MemBytes,
			Zone:     identity.Zone,
			EnvKeys:  envKeys(cfg.Env),
		}
	}
	return out
}

// envKeys returns the variable names in a declared environment, sorted and
// deduplicated. Values never leave the seam.
func envKeys(env []string) []string {
	if len(env) == 0 {
		return nil
	}
	seen := map[string]bool{}
	keys := make([]string, 0, len(env))
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		key := kv[:i]
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ResetNodes empties the table. The runner calls it at the start of each run.
func ResetNodes() {
	nodeTable.mu.Lock()
	for i := range len(nodeTable.names) + 1 {
		installNodePriority(uint32(i), 0)
	}
	// Clear the runtime's node-name bindings too: an index this run does not
	// reuse must not answer with the previous run's target hash.
	for i := 1; i <= len(nodeTable.names); i++ {
		installFaultNodeName(uint32(i), "")
	}
	nodeTable.priority = nil
	nodeTable.names = nil
	nodeTable.index = map[string]uint32{}
	nodeTable.identities = map[uint32]NodeIdentity{}
	nodeTable.configs = map[uint32]NodeConfig{}
	nodeTable.mu.Unlock()
	resetNodeIdentities()
	resetNodeSyscall()
}

// nodeIndex returns name's index, registering it at the end of the table with
// the default identity when it is new. Index 0 is the unlabelled harness.
func nodeIndex(name string) uint32 {
	if name == "" {
		return 0
	}
	nodeTable.mu.Lock()
	index, isNew := nodeIndexLocked(name)
	var identity NodeIdentity
	if isNew {
		identity = DefaultNodeIdentity(name)
		nodeTable.identities[index] = identity
	}
	nodeTable.mu.Unlock()
	if isNew {
		registerNodeIdentity(index, identity)
	}
	return index
}

// nodeIndexLocked registers name if it is new and reports whether it did. The
// caller holds nodeTable.mu.
func nodeIndexLocked(name string) (index uint32, isNew bool) {
	if i, ok := nodeTable.index[name]; ok {
		return i, false
	}
	nodeTable.names = append(nodeTable.names, name)
	i := uint32(len(nodeTable.names))
	nodeTable.index[name] = i
	installNodePriority(i, nodeTable.priority[name])
	// A targeted fault compares this stable hash, so binding it here means a
	// schedule may be installed before the node's first goroutine starts.
	installFaultNodeName(i, name)
	return i, true
}
