//go:build dstseed

package overlaycheck

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// nodeIdentity is the identity the contracts install for a node: the same
// fields seam.NodeIdentity declares, reduced to what the four OS and runtime
// values expose.
type nodeIdentity struct {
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
}

var (
	nodeOne = nodeIdentity{"node-one", "alice", "Alice", "/home/alice", "CET", 2001, 2001, 2, 2 << 30, 3600}
	nodeTwo = nodeIdentity{"node-two", "bob", "Bob", "/home/bob", "PST", 2002, 2002, 3, 6 << 30, -8 * 3600}
)

func identityFor(index uint32) nodeIdentity {
	switch index {
	case 1:
		return nodeOne
	case 2:
		return nodeTwo
	}
	return nodeIdentity{}
}

func installIdentity(index uint32, id nodeIdentity) {
	dstNodeIdentitySet(index, id.hostname, id.username, id.name, id.home, id.zone,
		id.uid, id.gid, id.ncpu, id.mem, id.offset)
}

// observeAtNodes runs observe under nodes 1..n and then on the unlabelled
// harness. Each goroutine installs its own identity before carrying the index,
// so a reader never sees another node's row.
func observeAtNodes[T any](t *testing.T, n int, observe func() T) []T {
	t.Helper()
	out := make([]T, n+1)
	var wg sync.WaitGroup
	for i := 1; i <= n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			installIdentity(uint32(i), identityFor(uint32(i)))
			dstNodeSet(uint32(i))
			out[i] = observe()
		}()
	}
	wg.Wait()
	dstNodeSet(0)
	out[0] = observe()
	return out
}

// TestContractNodeHostname proves os.Hostname reports the node's declared
// hostname, not the host's /proc/sys/kernel/hostname (Linux does not use uname
// for this).
func TestContractNodeHostname(t *testing.T) {
	declareContract(t, "hooks/os/sys.hook:6")

	synctest.Test(t, func(t *testing.T) {
		got := observeAtNodes(t, 2, func() string {
			name, err := os.Hostname()
			if err != nil {
				return "error: " + err.Error()
			}
			return name
		})
		if got[0] != "godes" {
			t.Fatalf("the unlabelled harness reports hostname %q, want the default godes", got[0])
		}
		if got[1] != nodeOne.hostname || got[2] != nodeTwo.hostname {
			t.Fatalf("nodes report hostnames %q and %q, want %q and %q",
				got[1], got[2], nodeOne.hostname, nodeTwo.hostname)
		}
	})
}

// userView is everything the contract asserts about os/user: Current, the
// current-uid LookupId path, and Lookup by the reported username.
type userView struct {
	username, name, uid, gid, home string
	lookupUID, lookupName          string
	err                            string
}

func observeUser() userView {
	u, err := user.Current()
	if err != nil {
		return userView{err: "Current: " + err.Error()}
	}
	v := userView{username: u.Username, name: u.Name, uid: u.Uid, gid: u.Gid, home: u.HomeDir}
	byID, err := user.LookupId(u.Uid)
	if err != nil {
		v.err = "LookupId(" + u.Uid + "): " + err.Error()
		return v
	}
	v.lookupUID = byID.Username + "|" + byID.Uid + "|" + byID.Gid + "|" + byID.HomeDir
	byName, err := user.Lookup(u.Username)
	if err != nil {
		v.err = "Lookup(" + u.Username + "): " + err.Error()
		return v
	}
	v.lookupName = byName.Username + "|" + byName.Uid + "|" + byName.Gid + "|" + byName.HomeDir
	return v
}

// TestContractNodeUser proves os/user.Current and LookupId of the node's uid
// return the node's fixed user. Both the cgo and pure-Go implementations sit
// below the common Current wrapper, so one hook covers either build mode.
func TestContractNodeUser(t *testing.T) {
	declareContract(t, "hooks/os/user/lookup.hook:7")

	synctest.Test(t, func(t *testing.T) {
		got := observeAtNodes(t, 2, observeUser)
		want := []userView{
			{username: "godes", name: "godes", uid: "1000", gid: "1000", home: "/home/godes",
				lookupUID: "godes|1000|1000|/home/godes", lookupName: "godes|1000|1000|/home/godes"},
			{username: "alice", name: "Alice", uid: "2001", gid: "2001", home: "/home/alice",
				lookupUID: "alice|2001|2001|/home/alice", lookupName: "alice|2001|2001|/home/alice"},
			{username: "bob", name: "Bob", uid: "2002", gid: "2002", home: "/home/bob",
				lookupUID: "bob|2002|2002|/home/bob", lookupName: "bob|2002|2002|/home/bob"},
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("node %d reports %+v, want %+v", i, got[i], want[i])
			}
		}
	})
}

// TestContractNodeNumCPU proves runtime.NumCPU reports the node's declared
// count, including the default of 4 for the unlabelled harness.
func TestContractNodeNumCPU(t *testing.T) {
	declareContract(t, "hooks/runtime/debug.hook:6")

	synctest.Test(t, func(t *testing.T) {
		// NumCPU is identity; GOMAXPROCS is scheduling. The runner still sets
		// GOMAXPROCS=1 and the process default stays the host/container value,
		// so declaring a node's CPUs must not silently reschedule the world.
		before := runtime.GOMAXPROCS(0)
		got := observeAtNodes(t, 2, runtime.NumCPU)
		if after := runtime.GOMAXPROCS(0); after != before {
			t.Fatalf("declaring node NumCPU changed GOMAXPROCS from %d to %d", before, after)
		}
		if got[0] != 4 || got[1] != 2 || got[2] != 3 {
			t.Fatalf("NumCPU by node = %v, want [4 2 3]", got[:3])
		}
	})
}

// zoneView is what time.Local resolves to: its name, and the zone a Time in it
// reports.
type zoneView struct {
	local, name string
	offset      int
}

func observeZone() zoneView {
	name, offset := time.Now().In(time.Local).Zone()
	return zoneView{local: time.Local.String(), name: name, offset: offset}
}

// TestContractNodeTimeLocal proves time.Local is the node's fixed zone, UTC by
// default. The child probe additionally initialises the host's Local from a
// TZif file before entering the bubble, so UTC there is the seam ignoring TZ,
// not the host happening to be UTC.
func TestContractNodeTimeLocal(t *testing.T) {
	declareContract(t, "hooks/time/zoneinfo.hook:7")

	synctest.Test(t, func(t *testing.T) {
		got := observeAtNodes(t, 2, observeZone)
		want := []zoneView{
			{local: "UTC", name: "UTC", offset: 0},
			{local: "CET", name: "CET", offset: 3600},
			{local: "PST", name: "PST", offset: -8 * 3600},
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("node %d reports Local %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	tz := writeFixedZone(t, 5*3600)
	obs := childIdentity(t, 0, map[string]string{"TZ": tz})
	if obs.hostOffset != "18000" {
		t.Fatalf("test setup: host Local offset = %s, want 18000 from TZ=%s", obs.hostOffset, tz)
	}
	if obs.fields["zone"] != "UTC" || obs.fields["offset"] != "0" {
		t.Fatalf("with TZ=%s the bubble reports zone=%s offset=%s, want UTC/0",
			tz, obs.fields["zone"], obs.fields["offset"])
	}
}

// TestContractNodeIdentityAcrossProcesses proves the same node sees the same
// declared values in three fresh processes. Hostname, user, NumCPU and zone are
// all read inside the bubble; no host value is compared.
func TestContractNodeIdentityAcrossProcesses(t *testing.T) {
	declareContract(t,
		"hooks/os/sys.hook:6",
		"hooks/os/user/lookup.hook:7",
		"hooks/runtime/debug.hook:6",
		"hooks/time/zoneinfo.hook:7",
	)

	want := map[string]string{
		"hostname": "node-one",
		"ncpu":     "2",
		"username": "alice",
		"name":     "Alice",
		"uid":      "2001",
		"gid":      "2001",
		"home":     "/home/alice",
		"zone":     "CET",
		"offset":   "3600",
	}
	var first map[string]string
	for i := 0; i < 3; i++ {
		got := childIdentity(t, 1, nil).fields
		if i == 0 {
			first = got
			continue
		}
		for key := range want {
			if got[key] != first[key] {
				t.Fatalf("process %d reports %s=%q, process 1 reported %q: node identity is not stable across processes",
					i+1, key, got[key], first[key])
			}
		}
	}
	for key, value := range want {
		if first[key] != value {
			t.Fatalf("node 1 reports %s=%q, want %q", key, first[key], value)
		}
	}
}

// ---- child probes --------------------------------------------------------

type childObservation struct {
	hostZone   string
	hostOffset string
	fields     map[string]string
}

// TestChildNodeIdentity prints the host's Local zone before entering the
// bubble, then the node's four values inside it. The parent compares the IDENT
// fields across fresh processes and uses HOSTLOCAL to prove a TZ file was read.
func TestChildNodeIdentity(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_IDENTITY") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	node, err := strconv.Atoi(os.Getenv("OVERLAY_CHILD_NODE"))
	if err != nil {
		t.Fatalf("OVERLAY_CHILD_NODE: %v", err)
	}
	hostZone, hostOffset := time.Now().Zone()
	fmt.Printf("HOSTLOCAL %s %d\n", hostZone, hostOffset)

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		if node != 0 {
			installIdentity(uint32(node), identityFor(uint32(node)))
			dstNodeSet(uint32(node))
		}
		name, err := os.Hostname()
		if err != nil {
			t.Fatalf("hostname: %v", err)
		}
		u, err := user.Current()
		if err != nil {
			t.Fatalf("user.Current: %v", err)
		}
		zone, offset := time.Now().In(time.Local).Zone()
		fmt.Printf("IDENT hostname=%s ncpu=%d username=%s name=%s uid=%s gid=%s home=%s zone=%s offset=%d\n",
			name, runtime.NumCPU(), u.Username, u.Name, u.Uid, u.Gid, u.HomeDir, zone, offset)
	})
}

func childIdentity(t *testing.T, node int, env map[string]string) childObservation {
	t.Helper()
	overrides := map[string]string{
		"OVERLAY_CHILD_IDENTITY": "1",
		"OVERLAY_CHILD_NODE":     strconv.Itoa(node),
	}
	for k, v := range env {
		overrides[k] = v
	}
	out := mustChild(t, "TestChildNodeIdentity", overrides, 30*time.Second)

	host := strings.Fields(field(t, out, "HOSTLOCAL"))
	if len(host) != 2 {
		t.Fatalf("child HOSTLOCAL line = %q, want a zone and an offset", field(t, out, "HOSTLOCAL"))
	}
	fields := map[string]string{}
	for _, part := range strings.Fields(field(t, out, "IDENT")) {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			t.Fatalf("child IDENT field %q has no =", part)
		}
		fields[key] = value
	}
	return childObservation{hostZone: host[0], hostOffset: host[1], fields: fields}
}

// writeFixedZone writes a minimal TZif v1 file with one zone at offset seconds
// east of UTC. The test sets TZ to its absolute path, which the stock
// initLocal reads without depending on a system zoneinfo database.
func writeFixedZone(t *testing.T, offset int) string {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("TZif")
	b.WriteByte(0)                       // version 1
	b.Write(make([]byte, 15))            // reserved
	counts := [6]int32{0, 0, 0, 0, 1, 5} // utcnt, stdcnt, leapcnt, timecnt, typecnt, charcnt
	if err := binary.Write(&b, binary.BigEndian, counts); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&b, binary.BigEndian, int32(offset)); err != nil {
		t.Fatal(err)
	}
	b.WriteByte(0) // not DST
	b.WriteByte(0) // designation index 0
	b.WriteString("TEST\x00")
	path := filepath.Join(t.TempDir(), "zone")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
