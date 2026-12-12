package runtime

import _ "unsafe" // for go:linkname

// The fixed identity a simulated node reports through package os, os/user,
// time and runtime.NumCPU. The table is indexed by g.dstNode; index 0 is the
// unlabelled harness and keeps the defaults below, and a named node's row is
// installed by internal/seam before the goroutine carries its index.
//
// These values are identity only: no draw, scheduling or fault decision reads
// them, so changing one cannot change a run's decisions.
const (
	dstIdentityDefaultHostname = "godes"
	dstIdentityDefaultUsername = "godes"
	dstIdentityDefaultHome     = "/home/godes"
	dstIdentityDefaultUID      = 1000
	dstIdentityDefaultGID      = 1000
	dstIdentityDefaultNumCPU   = 4
	dstIdentityDefaultMemBytes = 4 << 30
	dstIdentityDefaultZone     = "UTC"
	dstIdentityMaxNodes        = 1024
)

type dstNodeIdentity struct {
	hostname string
	username string
	name     string
	home     string
	zone     string
	uid      uint32
	gid      uint32
	ncpu     int32
	mem      int64
	offset   int32
	set      bool
}

var dstNodeIdentities [dstIdentityMaxNodes]dstNodeIdentity

// dstInBubble reports whether the calling goroutine is inside a
// testing/synctest bubble. Outside one the identity hooks fall through to the
// host, so package initialisation and the harness keep stock behaviour.
//
//go:linkname dstInBubble
//go:nosplit
func dstInBubble() bool {
	g := getg()
	return g != nil && g.bubble != nil
}

// dstNodeIdentitySet installs the identity one node reports. internal/seam
// calls it before the goroutine that carries index starts, so no reader can
// observe a partially written row. Different node rows are distinct memory,
// and the seam declares nodes under GOMAXPROCS=1.
//
//go:linkname dstNodeIdentitySet
func dstNodeIdentitySet(index uint32, hostname, username, name, home, zone string, uid, gid uint32, ncpu int32, mem int64, offset int32) {
	if index == 0 || index >= dstIdentityMaxNodes {
		return
	}
	d := &dstNodeIdentities[index]
	d.hostname = hostname
	d.username = username
	d.name = name
	d.home = home
	d.zone = zone
	d.uid = uid
	d.gid = gid
	d.ncpu = ncpu
	d.mem = mem
	d.offset = offset
	d.set = true
}

// dstNodeIdentityReset clears every declared row. The seam calls it when a run
// starts, so one arm's identity cannot be observed by the next.
//
//go:linkname dstNodeIdentityReset
func dstNodeIdentityReset() {
	for i := range dstNodeIdentities {
		dstNodeIdentities[i] = dstNodeIdentity{}
	}
}

// dstIdentityForNode returns the calling goroutine's row. inside is false
// outside a bubble; d is nil when the node has no declared row and the caller
// must use the defaults.
//
//go:nosplit
func dstIdentityForNode() (d *dstNodeIdentity, inside bool) {
	if !dstInBubble() {
		return nil, false
	}
	index := dstNodeGet()
	if index == 0 || index >= dstIdentityMaxNodes || !dstNodeIdentities[index].set {
		return nil, true
	}
	return &dstNodeIdentities[index], true
}

// dstNodeHostname is the hostname os.Hostname reports for this goroutine.
//
//go:linkname dstNodeHostname
//go:nosplit
func dstNodeHostname() (string, bool) {
	d, inside := dstIdentityForNode()
	if !inside {
		return "", false
	}
	if d == nil {
		return dstIdentityDefaultHostname, true
	}
	return d.hostname, true
}

// dstNodeUser is the user os/user.Current reports for this goroutine.
//
//go:linkname dstNodeUser
//go:nosplit
func dstNodeUser() (username, name, home string, uid, gid uint32, ok bool) {
	d, inside := dstIdentityForNode()
	if !inside {
		return "", "", "", 0, 0, false
	}
	if d == nil {
		return dstIdentityDefaultUsername, dstIdentityDefaultUsername,
			dstIdentityDefaultHome, dstIdentityDefaultUID, dstIdentityDefaultGID, true
	}
	return d.username, d.name, d.home, d.uid, d.gid, true
}

// dstNodeNumCPU is the CPU count runtime.NumCPU reports for this goroutine.
//
//go:linkname dstNodeNumCPU
//go:nosplit
func dstNodeNumCPU() (int, bool) {
	d, inside := dstIdentityForNode()
	if !inside {
		return 0, false
	}
	if d == nil {
		return dstIdentityDefaultNumCPU, true
	}
	return int(d.ncpu), true
}

// dstNodeMemBytes is the memory /proc/meminfo reports for this goroutine's
// node. It is the node's declared MemBytes, or the 4 GiB default.
//
//go:linkname dstNodeMemBytes
//go:nosplit
func dstNodeMemBytes() (int64, bool) {
	d, inside := dstIdentityForNode()
	if !inside {
		return 0, false
	}
	if d == nil {
		return dstIdentityDefaultMemBytes, true
	}
	return d.mem, true
}

// dstNodeZone is the fixed time zone time.Local resolves to for this goroutine.
//
//go:linkname dstNodeZone
//go:nosplit
func dstNodeZone() (name string, offset int32, ok bool) {
	d, inside := dstIdentityForNode()
	if !inside {
		return "", 0, false
	}
	if d == nil {
		return dstIdentityDefaultZone, 0, true
	}
	return d.zone, d.offset, true
}
