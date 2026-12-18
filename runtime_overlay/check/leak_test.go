//go:build dstseed

package overlaycheck

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/lawRathod/GoDES/vfs"
)

// sysGetrandom is SYS_GETRANDOM on linux/amd64. The overlay's syscall recipes
// are zsyscall_linux_amd64, so the scoreboard runs on that target; package
// syscall does not export the number for amd64.
const sysGetrandom = 318

// The scoreboard declares two nodes once per child process. Their values are
// deliberately impossible host values: the hostname is not the host's, the CPU
// count is 4, and the zone is a fixed +7h offset. Every child declares the same
// pair, so a value that follows the host (or a process id) cannot agree across
// processes.
const (
	scoreboardNodeA uint32 = 200
	scoreboardNodeB uint32 = 201

	scoreboardUID      = 1000
	scoreboardGID      = 1000
	scoreboardNumCPU   = 4
	scoreboardZone     = "SIMST"
	scoreboardZoneOffs = 7 * 3600
	// scoreboardProbeUID and scoreboardProbeNCPU are identity overrides the
	// uid/gid and num_cpu rows install after reading the default. They prove
	// the traps read the node table rather than the host, even on a host whose
	// uid is 1000 or whose CPU count is the default 4 (as CI's may be).
	scoreboardProbeUID  = 43210
	scoreboardProbeNCPU = 4001
	// The two nodes declare different memory; the meminfo row proves the value
	// follows the node table.
	scoreboardMemBytesA int64 = 2 << 30
	scoreboardMemBytesB int64 = 6 << 30
	// /proc/cpuinfo is read once under these counts so its per-node content
	// differs and the processor blocks can be counted.
	scoreboardProbeNCPUA = 3
	scoreboardProbeNCPUB = 5
	// scoreboardEnvKey is declared with a different value on each node. The
	// child also puts it in the host environment, so the environ row proves the
	// host value is not visible inside the bubble.
	scoreboardEnvKey = "DST_LEAK_ENV"
)

type scoreboardNode struct {
	index    uint32
	name     string
	mem      int64
	env      string
	envValue string
}

var scoreboardNodes = []scoreboardNode{
	{index: scoreboardNodeA, name: "score-a", mem: scoreboardMemBytesA, env: "SCORE_ROLE", envValue: "alpha"},
	{index: scoreboardNodeB, name: "score-b", mem: scoreboardMemBytesB, env: "SCORE_ROLE", envValue: "beta"},
}

// scoreboardSource is one row of the committed table. A reason is written into
// leak_expected.txt beside the verdict when the source is a known leak owned by
// a later phase.
type scoreboardSource struct {
	name   string
	reason string
}

var scoreboardSources = []scoreboardSource{
	{name: "raw_clock_gettime"},
	{name: "raw_getrandom"},
	{name: "uname"},
	{name: "getpid"},
	{name: "hostname"},
	{name: "uid_gid"},
	{name: "num_cpu"},
	{name: "time_local"},
	{name: "environ"},
	{name: "file_mtime"},
	{name: "proc_self"},
	{name: "proc_exe"},
	{name: "proc_cpuinfo"},
	{name: "proc_meminfo"},
	{name: "proc_diskstats"},
	{name: "x_sys_unix_direct"},
	{name: "map_hash_seed"},
	{name: "pointer_map_order"},
	// Struct keys hash their pointer-bearing fields through the virtual
	// identity, so the order is a function of the seed even when DST_HEAPBASE
	// varies the heap base within one seed.
	{name: "pointer_struct_key_order"},
}

// scoreboardPerNodeKeys are the values every virtualised row reports for each
// node. They are compared across the three child processes for one node.
var scoreboardPerNodeKeys = []string{
	"hostname", "pid", "uid", "gid", "ncpu", "zone", "offset", "uname", "env", "clock", "random", "mtime",
	"procpid", "xpid", "xuid", "xtime", "xrandom", "exe", "cpuinfo", "meminfo", "diskstats",
}

// scoreboardNodeKeys must differ between the two nodes: the plan declares
// hostname, pid, uname's nodename, the environment and getrandom per node. Each node writes its
// file an hour later than the one before, so its mount's mtime differs too.
var scoreboardNodeKeys = []string{"hostname", "pid", "uname", "env", "random", "mtime", "procpid", "xpid", "xrandom", "exe", "cpuinfo", "meminfo", "diskstats"}

// scoreboardProcess is one child process's report.
type scoreboardProcess struct {
	nodes       map[uint32]map[string]string
	verdicts    map[string]string
	details     map[string]string
	mapOrder    string
	ptrOrder    string
	ptrBad      string
	structOrder string
	structBad   string
}

func readRawClock() (syscall.Timespec, error) {
	var ts syscall.Timespec
	_, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, uintptr(1 /* CLOCK_MONOTONIC */), uintptr(unsafe.Pointer(&ts)), 0)
	if errno != 0 {
		return ts, errno
	}
	return ts, nil
}

func rawGetrandom(n int) ([]byte, error) {
	b := make([]byte, n)
	_, _, errno := syscall.Syscall(sysGetrandom, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0)
	if errno != 0 {
		return nil, errno
	}
	return b, nil
}

func procPid() (int, error) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "Pid:") {
			return strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Pid:")))
		}
	}
	return 0, fmt.Errorf("no Pid line in /proc/self/status")
}

func cstrI8(b []int8) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		out = append(out, byte(c))
	}
	return string(out)
}

func verdict(leaks bool) string {
	if leaks {
		return "leak"
	}
	return "virtualised"
}

// hostFacts is what the host reports outside any bubble, captured before the
// scoreboard looks for the same facts from inside one.
type hostFacts struct {
	pid       int
	exe       string
	memTotal  int64
	hostname  string
	uid       int
	gid       int
	ncpu      int
	zone      string
	offset    int
	mtime     time.Time
	uname     syscall.Utsname
	procPid   int
	env       []string
	mtimePath string
}

func hostFactsOf(t *testing.T) hostFacts {
	t.Helper()
	dir := t.TempDir()
	path := dir + "/mtime.txt"
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var uname syscall.Utsname
	if err := syscall.Uname(&uname); err != nil {
		t.Fatalf("uname: %v", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	hostMem, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		t.Fatalf("host /proc/meminfo: %v", err)
	}
	pid, err := procPid()
	if err != nil {
		t.Fatalf("/proc/self before bubble: %v", err)
	}
	zone, offset := time.Now().In(time.Local).Zone()
	// A value only the host could have: the node declarations give every node a
	// different value for this key, so seeing the host's one inside the bubble
	// is a leak.
	if err := os.Setenv(scoreboardEnvKey, fmt.Sprintf("host-%d", os.Getpid())); err != nil {
		t.Fatal(err)
	}
	return hostFacts{
		pid:       os.Getpid(),
		exe:       exe,
		memTotal:  memTotal(t, hostMem),
		hostname:  hostname,
		uid:       os.Getuid(),
		gid:       os.Getgid(),
		ncpu:      runtime.NumCPU(),
		zone:      zone,
		offset:    offset,
		mtime:     fi.ModTime(),
		uname:     uname,
		procPid:   pid,
		env:       os.Environ(),
		mtimePath: path,
	}
}

// declareScoreboardNodes installs both nodes for a fresh child process. It is
// the same declaration in each child, so cross-process equality is evidence
// that the value came from the node table and not from the process.
func declareScoreboardNodes(t *testing.T) {
	t.Helper()
	dstNodeSeamReset()
	for _, n := range scoreboardNodes {
		declareScoreboardIdentity(n, scoreboardNumCPU)
		dstNodeDeclare(n.index, n.name)
		dstNodeValues(n.index, 0, 0, 0, 0, 0, 0, 0)
		dstNodeEnvReset(n.index)
		dstNodeEnvSet(n.index, n.env, n.envValue)
	}
}

// declareScoreboardIdentity installs the shared identity fields and one CPU
// count. The CPU row flips the count to prove the exported value follows the
// node table rather than a host that happens to report the same default.
func declareScoreboardIdentity(n scoreboardNode, ncpu int) {
	dstNodeIdentitySet(n.index, n.name, "godes", "godes", "/home/godes",
		scoreboardZone, scoreboardUID, scoreboardGID, int32(ncpu), n.mem, scoreboardZoneOffs)
}

// TestChildLeakScoreboard is the child half of TestLeakScoreboard. It declares
// two nodes and reports what each one sees. The parent runs it in three fresh
// processes and compares the reports.
func TestChildLeakScoreboard(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_LEAKSCORE") != "1" {
		t.Skip("child probe")
	}
	host := hostFactsOf(t)
	declareScoreboardNodes(t)

	var out strings.Builder
	// clockDelta records a virtual hour for each node: a raw clock that follows
	// the host does not move when the bubble sleeps.
	clockDeltas := make([]time.Duration, 0, len(scoreboardNodes))
	getrandomRepeat := make([]bool, 0, len(scoreboardNodes))
	getrandomValues := make([][]byte, 0, len(scoreboardNodes))
	unameNodenames := make([]string, 0, len(scoreboardNodes))
	pids := make([]int, 0, len(scoreboardNodes))
	hostnames := make([]string, 0, len(scoreboardNodes))
	uids := make([]int, 0, len(scoreboardNodes))
	gids := make([]int, 0, len(scoreboardNodes))
	ncpus := make([]int, 0, len(scoreboardNodes))
	ncpuProbes := make([]int, 0, len(scoreboardNodes))
	zones := make([]string, 0, len(scoreboardNodes))
	offsets := make([]int, 0, len(scoreboardNodes))
	envs := make([]string, 0, len(scoreboardNodes))
	uidOverrides := make([]int, 0, len(scoreboardNodes))
	gidOverrides := make([]int, 0, len(scoreboardNodes))
	mtimes := make([]time.Time, 0, len(scoreboardNodes))
	mtimeWant := make([]time.Time, 0, len(scoreboardNodes))
	exes := make([]string, 0, len(scoreboardNodes))
	cpuinfos := make([]string, 0, len(scoreboardNodes))
	meminfos := make([]string, 0, len(scoreboardNodes))
	diskstatss := make([]string, 0, len(scoreboardNodes))
	memTotals := make([]int64, 0, len(scoreboardNodes))
	diskBase := t.TempDir() + "/disk"

	synctest.Test(t, func(t *testing.T) {
		// file_mtime: each node writes a file on its own mount and stats it through package os.
		disk := vfs.NewAt(diskBase)
		defer disk.Close()
		ip, err := vfs.Install(disk, func(index uint32) string {
			for _, n := range scoreboardNodes {
				if n.index == index {
					return n.name
				}
			}
			return ""
		})
		if err != nil {
			t.Fatalf("vfs install: %v", err)
		}
		defer ip.Uninstall()
		for _, n := range scoreboardNodes {
			dstNodeSet(n.index)

			tsBefore, err := readRawClock()
			if err != nil {
				t.Fatalf("raw clock before: %v", err)
			}
			nowBefore := time.Now()
			time.Sleep(time.Hour)
			tsAfter, err := readRawClock()
			if err != nil {
				t.Fatalf("raw clock after: %v", err)
			}
			if got := time.Unix(tsBefore.Sec, tsBefore.Nsec); !got.Equal(nowBefore) {
				t.Logf("node %d: raw clock %v, time.Now %v", n.index, got, nowBefore)
			}
			clockDeltas = append(clockDeltas, time.Duration(tsAfter.Sec-tsBefore.Sec)*time.Second+
				time.Duration(tsAfter.Nsec-tsBefore.Nsec))

			dstSetSeed(42)
			a, err := rawGetrandom(16)
			if err != nil {
				t.Fatalf("raw getrandom: %v", err)
			}
			dstSetSeed(42)
			b, err := rawGetrandom(16)
			if err != nil {
				t.Fatalf("raw getrandom: %v", err)
			}
			getrandomRepeat = append(getrandomRepeat, bytes.Equal(a, b))
			getrandomValues = append(getrandomValues, a)

			var u syscall.Utsname
			if err := syscall.Uname(&u); err != nil {
				t.Fatalf("uname: %v", err)
			}
			unameNodenames = append(unameNodenames, cstrI8(u.Nodename[:]))

			pids = append(pids, os.Getpid())
			hostnames = append(hostnames, mustHostname(t))
			uids = append(uids, os.Getuid())
			gids = append(gids, os.Getgid())
			ncpus = append(ncpus, runtime.NumCPU())
			// Prove the exported count is the node's, even when the host also
			// reports the default 4.
			declareScoreboardIdentity(n, scoreboardProbeNCPU)
			ncpuProbes = append(ncpuProbes, runtime.NumCPU())
			declareScoreboardIdentity(n, scoreboardNumCPU)

			// os.Executable, its /proc link and the two synthesized files.
			exePath, err := os.Executable()
			if err != nil {
				t.Fatalf("node %s os.Executable: %v", n.name, err)
			}
			target, err := os.Readlink("/proc/self/exe")
			if err != nil || target != exePath {
				t.Fatalf("node %s readlink /proc/self/exe = %q/%v, os.Executable = %q", n.name, target, err, exePath)
			}
			fi, err := os.Stat(exePath)
			if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0555 {
				t.Fatalf("node %s stat %s = %v/%v, want a regular 0555 file", n.name, exePath, fi, err)
			}
			probeCPU, probeMEM := scoreboardProbeNCPUA, scoreboardMemBytesA
			if n.index == scoreboardNodeB {
				probeCPU, probeMEM = scoreboardProbeNCPUB, scoreboardMemBytesB
			}
			declareScoreboardIdentity(n, probeCPU)
			cpuinfo, err := os.ReadFile("/proc/cpuinfo")
			if err != nil {
				t.Fatalf("node %s /proc/cpuinfo: %v", n.name, err)
			}
			blocks := 0
			for _, line := range strings.Split(string(cpuinfo), "\n") {
				if strings.HasPrefix(line, "processor\t:") {
					blocks++
				}
			}
			if blocks != probeCPU {
				t.Fatalf("node %s /proc/cpuinfo has %d processor blocks, want %d", n.name, blocks, probeCPU)
			}
			declareScoreboardIdentity(n, scoreboardNumCPU)
			meminfo, err := os.ReadFile("/proc/meminfo")
			if err != nil {
				t.Fatalf("node %s /proc/meminfo: %v", n.name, err)
			}
			total := memTotal(t, meminfo)
			if total != probeMEM/1024 {
				t.Fatalf("node %s MemTotal = %d kB, want %d kB", n.name, total, probeMEM/1024)
			}
			memTotals = append(memTotals, total)
			exes = append(exes, exePath)
			cpuinfos = append(cpuinfos, digest(string(cpuinfo)))
			meminfos = append(meminfos, digest(string(meminfo)))
			zone, offset := time.Now().In(time.Local).Zone()
			zones = append(zones, zone)
			offsets = append(offsets, offset)
			envs = append(envs, strings.Join(os.Environ(), ","))

			// Read the default uid/gid, then prove the trap follows a per-node
			// override. Restore the defaults so the next node starts clean.
			dstNodeValues(n.index, 0, 0, 0, 0, 0, 0, 0)
			uidOverrides = append(uidOverrides, 0)
			gidOverrides = append(gidOverrides, 0)
			dstNodeValues(n.index, 0, 0, 0, scoreboardProbeUID, scoreboardProbeUID, scoreboardProbeUID, scoreboardProbeUID)
			uidOverrides[len(uidOverrides)-1] = os.Getuid()
			gidOverrides[len(gidOverrides)-1] = os.Getgid()
			dstNodeValues(n.index, 0, 0, 0, 0, 0, 0, 0)

			m, err := disk.Mount(n.name)
			if err != nil {
				t.Fatalf("mount %s: %v", n.name, err)
			}
			path := m.Dir() + "/mtime.txt"
			mtimeWant = append(mtimeWant, time.Now())
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatalf("write on %s's mount: %v", n.name, err)
			}
			fi, err = os.Stat(path)
			if err != nil {
				t.Fatalf("stat on %s's mount: %v", n.name, err)
			}
			mtimes = append(mtimes, fi.ModTime())
			diskstats, err := os.ReadFile("/proc/diskstats")
			if err != nil {
				t.Fatalf("node %s /proc/diskstats: %v", n.name, err)
			}
			diskstatss = append(diskstatss, digest(string(diskstats)))
		}

		// file_mtime leaks when a node's file reports anything but the bubble time of its write
		// (a host mtime is wall-clock time, decades after the bubble's 2000-01-01 start).
		fileLeaks := false
		for i := range mtimes {
			if !mtimes[i].Equal(mtimeWant[i]) || mtimes[i].Equal(host.mtime) {
				fileLeaks = true
			}
		}

		// /proc/self and x/sys are probed per node in the same bubble. Their
		// values join the NODE line, so the cross-process drift and per-node
		// separation checks cover them like every other virtualised source.
		procPids := make([]int, 0, len(scoreboardNodes))
		for _, n := range scoreboardNodes {
			dstNodeSet(n.index)
			pid, err := procPid()
			if err != nil {
				t.Fatalf("/proc/self on node %s in bubble: %v", n.name, err)
			}
			procPids = append(procPids, pid)
		}
		procLeaks := procPids[0] == host.procPid || procPids[1] == host.procPid || procPids[0] == procPids[1]

		xsys := make([]xsysValues, 0, len(scoreboardNodes))
		for _, n := range scoreboardNodes {
			xsys = append(xsys, xsysProbe(t, n))
		}
		xsysLeaks := xsys[0].pid == host.pid || xsys[1].pid == host.pid ||
			xsys[0].pid == xsys[1].pid || bytes.Equal(xsys[0].random, xsys[1].random)
		for _, x := range xsys {
			if x.uid != scoreboardProbeUID || x.timeDelta > 30*time.Minute || !x.repeat {
				xsysLeaks = true
			}
		}

		for i, n := range scoreboardNodes {
			fmt.Fprintf(&out, "NODE index=%d hostname=%s pid=%d uid=%d gid=%d ncpu=%d zone=%s offset=%d uname=%s env=%s clock=%s random=%x mtime=%d procpid=%d xpid=%d xuid=%d xtime=%d xrandom=%x exe=%s cpuinfo=%s meminfo=%s diskstats=%s\n",
				n.index, hostnames[i], pids[i], uids[i], gids[i], ncpus[i], zones[i], offsets[i],
				unameNodenames[i], envs[i], clockDeltas[i], getrandomValues[i], mtimes[i].UnixNano(),
				procPids[i], xsys[i].pid, xsys[i].uid, xsys[i].timeDelta, xsys[i].random,
				exes[i], cpuinfos[i], meminfos[i], diskstatss[i])
		}

		results := map[string]string{
			"raw_clock_gettime": verdict(clockDeltas[0] < 30*time.Minute || clockDeltas[1] < 30*time.Minute),
			"raw_getrandom":     verdict(!getrandomRepeat[0] || !getrandomRepeat[1] || bytes.Equal(getrandomValues[0], getrandomValues[1])),
			"uname":             verdict(unameNodenames[0] == cstrI8(host.uname.Nodename[:]) || unameNodenames[1] == cstrI8(host.uname.Nodename[:]) || unameNodenames[0] == unameNodenames[1]),
			"getpid":            verdict(pids[0] == host.pid || pids[1] == host.pid || pids[0] == pids[1]),
			"hostname":          verdict(hostnames[0] == host.hostname || hostnames[1] == host.hostname || hostnames[0] == hostnames[1]),
			"uid_gid":           verdict(uids[0] != scoreboardUID || uids[1] != scoreboardUID || gids[0] != scoreboardGID || gids[1] != scoreboardGID || uidOverrides[0] != scoreboardProbeUID || uidOverrides[1] != scoreboardProbeUID || gidOverrides[0] != scoreboardProbeUID || gidOverrides[1] != scoreboardProbeUID),
			"num_cpu":           verdict(ncpus[0] != scoreboardNumCPU || ncpus[1] != scoreboardNumCPU || ncpuProbes[0] != scoreboardProbeNCPU || ncpuProbes[1] != scoreboardProbeNCPU),
			"time_local":        verdict(zones[0] != scoreboardZone || zones[1] != scoreboardZone || offsets[0] != scoreboardZoneOffs || offsets[1] != scoreboardZoneOffs || (zones[0] == host.zone && offsets[0] == host.offset) || (zones[1] == host.zone && offsets[1] == host.offset)),
			"environ":           verdict(envs[0] != scoreboardNodes[0].env+"="+scoreboardNodes[0].envValue || envs[1] != scoreboardNodes[1].env+"="+scoreboardNodes[1].envValue || os.Getenv(scoreboardEnvKey) == fmt.Sprintf("host-%d", host.pid) || len(host.env) == 0),
			"file_mtime":        verdict(fileLeaks),
			"proc_self":         verdict(procLeaks),
			"proc_exe":          verdict(exes[0] == host.exe || exes[1] == host.exe || exes[0] == exes[1]),
			"proc_cpuinfo":      verdict(cpuinfos[0] == cpuinfos[1]),
			"proc_meminfo":      verdict(meminfos[0] == meminfos[1] || memTotals[0] == host.memTotal || memTotals[1] == host.memTotal),
			"proc_diskstats":    verdict(diskstatss[0] == diskstatss[1]),
			"x_sys_unix_direct": verdict(xsysLeaks),
		}
		for _, src := range scoreboardSources {
			if v, ok := results[src.name]; ok {
				fmt.Fprintf(&out, "VERDICT %s %s\n", src.name, v)
			}
		}
		for i, x := range xsys {
			fmt.Fprintf(&out, "XSYS node=%d pid=%d host_pid=%d uid=%d want_uid=%d time_delta=%s random_repeat=%v\n",
				scoreboardNodes[i].index, x.pid, host.pid, x.uid, scoreboardProbeUID, x.timeDelta, x.repeat)
		}
	})

	// Map hash seed: process-wide, so it is compared across children rather
	// than between nodes. The map is built after the bubble on purpose: the
	// hash key is fixed at startup from DSTSEED, and this mirrors the probe
	// the scoreboard has always used.
	dstSetSeed(42)
	m := map[int]int{}
	for i := 0; i < 32; i++ {
		m[i] = i
	}
	var order []byte
	for k := range m {
		order = append(order, byte(k))
	}
	fmt.Fprintf(&out, "MAPORDER %x\n", order)
	ptrOrder, ptrBad := ptrMapOrder(256)
	fmt.Fprintf(&out, "PTRORDER %s\n", ptrOrder)
	fmt.Fprintf(&out, "PTRORDERBAD %d\n", ptrBad)
	structOrder, structBad := ptrStructMapOrder(256)
	fmt.Fprintf(&out, "STRUCTORDER %s\n", structOrder)
	fmt.Fprintf(&out, "STRUCTORDERBAD %d\n", structBad)
	fmt.Print(out.String())
}

func mustHostname(t *testing.T) string {
	t.Helper()
	name, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	return name
}

// xsysValues is one node's direct x/sys report. The pid, uid, clock and random
// values are the ones the scoreboard compares across processes and nodes.
type xsysValues struct {
	pid       int
	uid       int
	timeDelta time.Duration
	random    []byte
	repeat    bool
}

// xsysProbe exercises the golang.org/x/sys/unix entry points that do not go
// through package syscall: RawSyscallNoError wrappers (Getpid, Getuid), the
// assembly gettimeofday, and the vDSO getrandom. It reports the raw values and
// leaves the verdict to the caller. The uid override proves the wrapper reads
// the node table even on a host whose uid is the default 1000 (as CI's may be).
func xsysProbe(t *testing.T, n scoreboardNode) xsysValues {
	t.Helper()
	prev := dstNodeSet(n.index)
	defer dstNodeSet(prev)
	dstNodeValues(n.index, 0, 0, 0, scoreboardProbeUID, scoreboardProbeUID, scoreboardProbeUID, scoreboardProbeUID)
	defer dstNodeValues(n.index, 0, 0, 0, 0, 0, 0, 0)
	v := xsysValues{pid: unix.Getpid(), uid: unix.Getuid()}
	var tv unix.Timeval
	if err := unix.Gettimeofday(&tv); err != nil {
		t.Fatalf("unix.Gettimeofday: %v", err)
	}
	v.timeDelta = time.Unix(tv.Sec, int64(tv.Usec)*1000).Sub(time.Now())
	dstSetSeed(42)
	a := make([]byte, 16)
	if _, err := unix.Getrandom(a, 0); err != nil {
		t.Fatalf("unix.Getrandom: %v", err)
	}
	dstSetSeed(42)
	b := make([]byte, 16)
	if _, err := unix.Getrandom(b, 0); err != nil {
		t.Fatalf("unix.Getrandom: %v", err)
	}
	v.random = a
	v.repeat = bytes.Equal(a, b)
	return v
}

// TestLeakScoreboard reports, for each host source, whether the overlay
// virtualises it or lets the host value through. The expected table is
// committed in leak_expected.txt; when a later phase virtualises another
// source, this test fails until the table is updated deliberately.
//
// Every virtualised row is probed in two declared nodes inside three fresh
// processes. The value for one node must be identical in all three processes,
// and the five values the plan declares per node must differ between the two
// nodes. A host value fails the first check (a pid or hostname changes per
// process), and a process-wide answer fails the second.
func TestLeakScoreboard(t *testing.T) {
	expected := leakTable(t)
	var procs []scoreboardProcess
	for i := 0; i < 3; i++ {
		// Vary the heap base inside the one seed: after #51 the base is
		// seed-derived, so three processes would otherwise allocate at the same
		// addresses and an address hash would look seed-stable. A virtual
		// identity is blind to the base; the struct row says so.
		out := mustChild(t, "TestChildLeakScoreboard", map[string]string{
			"OVERLAY_CHILD_LEAKSCORE": "1",
			"DSTSEED":                 "42",
			"DST_HEAPBASE":            strconv.Itoa(i + 1),
		}, 60*time.Second)
		procs = append(procs, parseScoreboard(t, out))
	}

	if err := checkScoreboardDrift(procs); err != nil {
		t.Fatal(err)
	}
	if err := checkScoreboardNodeSeparation(procs); err != nil {
		t.Fatal(err)
	}

	// map_hash_seed is the one process-level row: the overlay seeds the map
	// hash key from DSTSEED, so the three fresh processes must iterate one map
	// in the same order.
	mapOrders := map[string]bool{}
	ptrOrders := map[string]bool{}
	structOrders := map[string]bool{}
	for _, p := range procs {
		mapOrders[p.mapOrder] = true
		ptrOrders[p.ptrOrder] = true
		structOrders[p.structOrder] = true
		if p.ptrBad != "0" {
			t.Fatalf("pointer-keyed map lookups failed in one process (%s keys did not hash consistently): %v",
				p.ptrBad, p.details["pointer_map_order"])
		}
		if p.structBad != "0" {
			t.Fatalf("struct-key map lookups failed in one process (%s keys did not hash consistently): %v",
				p.structBad, p.details["pointer_struct_key_order"])
		}
	}
	mapLeaks := len(mapOrders) > 1
	ptrLeaks := len(ptrOrders) > 1
	structLeaks := len(structOrders) > 1

	// Every child must agree on every verdict, and the table must match.
	for name, want := range expected {
		first := ""
		for i, p := range procs {
			got := p.verdicts[name]
			switch {
			case got == "" && name == "map_hash_seed":
				got = verdict(mapLeaks)
			case got == "" && name == "pointer_map_order":
				got = verdict(ptrLeaks)
			case got == "" && name == "pointer_struct_key_order":
				got = verdict(structLeaks)
			}
			if got == "" {
				t.Fatalf("process %d reported no verdict for %s:\n%s", i+1, name, p.details[name])
			}
			if i == 0 {
				first = got
			} else if got != first {
				t.Fatalf("%s verdict differs across processes: %q vs %q", name, first, got)
			}
		}
		if first != want {
			t.Fatalf("%s verdict = %q, want %q (%s); details: %v",
				name, first, want, leakReason(name), procs[0].details[name])
		}
	}
	if len(expected) != len(scoreboardSources) {
		t.Fatalf("leak_expected.txt has %d rows, want %d", len(expected), len(scoreboardSources))
	}

	table := renderLeakTable(expected)
	path := "leak_expected.txt"
	if os.Getenv("UPDATE_LEAK_SCOREBOARD") == "1" {
		if err := os.WriteFile(path, []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run UPDATE_LEAK_SCOREBOARD=1 go test -run TestLeakScoreboard .): %v", path, err)
	}
	if string(want) != table {
		t.Fatalf("leak scoreboard changed:\n--- expected ---\n%s--- observed ---\n%s", want, table)
	}
}

// leakTable reads the committed verdicts. A row is "source verdict" plus an
// optional free-text reason.
func leakTable(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("leak_expected.txt")
	if err != nil {
		t.Fatalf("read leak_expected.txt: %v", err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("leak_expected.txt line %q has no verdict", line)
		}
		if _, ok := out[fields[0]]; ok {
			t.Fatalf("leak_expected.txt names %s twice", fields[0])
		}
		out[fields[0]] = fields[1]
	}
	return out
}

// renderLeakTable renders the committed file. Reasons live beside the sources
// in this file, so an update cannot drop one accidentally.
func renderLeakTable(verdicts map[string]string) string {
	var b strings.Builder
	for _, src := range scoreboardSources {
		line := src.name + " " + verdicts[src.name]
		if src.reason != "" {
			line += " " + src.reason
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func leakReason(name string) string {
	for _, src := range scoreboardSources {
		if src.name == name {
			return src.reason
		}
	}
	return ""
}

func parseScoreboard(t *testing.T, out string) scoreboardProcess {
	t.Helper()
	p := scoreboardProcess{nodes: map[uint32]map[string]string{}, verdicts: map[string]string{}, details: map[string]string{}}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "NODE":
			var index uint64
			values := map[string]string{}
			for _, f := range fields[1:] {
				k, v, ok := strings.Cut(f, "=")
				if !ok {
					continue
				}
				if k == "index" {
					var err error
					index, err = strconv.ParseUint(v, 10, 32)
					if err != nil {
						t.Fatalf("bad NODE index %q: %v", v, err)
					}
				} else {
					values[k] = v
				}
			}
			p.nodes[uint32(index)] = values
		case "VERDICT":
			if len(fields) != 3 {
				t.Fatalf("bad VERDICT line %q", line)
			}
			p.verdicts[fields[1]] = fields[2]
		case "XSYS":
			for _, f := range fields[1:] {
				k, v, ok := strings.Cut(f, "=")
				if ok {
					p.details["x_sys_unix_direct"] += k + "=" + v + " "
				}
			}
		case "MAPORDER":
			if len(fields) != 2 {
				t.Fatalf("bad MAPORDER line %q", line)
			}
			p.mapOrder = fields[1]
		case "PTRORDER":
			if len(fields) != 2 {
				t.Fatalf("bad PTRORDER line %q", line)
			}
			p.ptrOrder = fields[1]
		case "PTRORDERBAD":
			if len(fields) != 2 {
				t.Fatalf("bad PTRORDERBAD line %q", line)
			}
			p.ptrBad = fields[1]
		case "STRUCTORDER":
			if len(fields) != 2 {
				t.Fatalf("bad STRUCTORDER line %q", line)
			}
			p.structOrder = fields[1]
		case "STRUCTORDERBAD":
			if len(fields) != 2 {
				t.Fatalf("bad STRUCTORDERBAD line %q", line)
			}
			p.structBad = fields[1]
		}
	}
	if len(p.nodes) != len(scoreboardNodes) {
		t.Fatalf("child reported %d nodes, want %d:\n%s", len(p.nodes), len(scoreboardNodes), out)
	}
	if p.mapOrder == "" {
		t.Fatalf("child reported no MAPORDER:\n%s", out)
	}
	if p.ptrOrder == "" || p.ptrBad == "" {
		t.Fatalf("child reported no PTRORDER/PTRORDERBAD:\n%s", out)
	}
	if p.structOrder == "" || p.structBad == "" {
		t.Fatalf("child reported no STRUCTORDER/STRUCTORDERBAD:\n%s", out)
	}
	return p
}

// checkScoreboardDrift fails when one node's value differs between any two of
// the fresh processes.
func checkScoreboardDrift(procs []scoreboardProcess) error {
	if len(procs) == 0 {
		return fmt.Errorf("no scoreboard processes")
	}
	for _, n := range scoreboardNodes {
		for _, key := range scoreboardPerNodeKeys {
			want := procs[0].nodes[n.index][key]
			for i := 1; i < len(procs); i++ {
				got := procs[i].nodes[n.index][key]
				if got != want {
					return fmt.Errorf("node %s (%d) %s = %q in process 1, %q in process %d: a virtualised value must not follow the process",
						n.name, n.index, key, want, got, i+1)
				}
			}
		}
	}
	return nil
}

// checkScoreboardNodeSeparation fails when a value the plan declares per node
// is the same on both nodes.
func checkScoreboardNodeSeparation(procs []scoreboardProcess) error {
	for i, p := range procs {
		for _, key := range scoreboardNodeKeys {
			a := p.nodes[scoreboardNodeA][key]
			b := p.nodes[scoreboardNodeB][key]
			if a == b {
				return fmt.Errorf("process %d: nodes %s and %s share %s = %q: the plan declares it per node",
					i+1, scoreboardNodes[0].name, scoreboardNodes[1].name, key, a)
			}
		}
	}
	return nil
}

// TestLeakScoreboardRejectsDrift is the failing control for the per-node
// comparison: a changed value in one process, or two nodes with the same
// per-node value, must fail.
func TestLeakScoreboardRejectsDrift(t *testing.T) {
	base := func() scoreboardProcess {
		p := scoreboardProcess{nodes: map[uint32]map[string]string{}, verdicts: map[string]string{}}
		for i, n := range scoreboardNodes {
			p.nodes[n.index] = map[string]string{}
			for _, key := range scoreboardPerNodeKeys {
				p.nodes[n.index][key] = fmt.Sprintf("value-%d-%s", i, key)
			}
			p.nodes[n.index]["pid"] = strconv.Itoa(1001 + i)
			p.nodes[n.index]["hostname"] = n.name
			p.nodes[n.index]["uname"] = n.name
			p.nodes[n.index]["env"] = "SCORE_ROLE=" + n.envValue
			p.nodes[n.index]["random"] = fmt.Sprintf("rand-%d", i)
		}
		return p
	}
	good := []scoreboardProcess{base(), base(), base()}
	if err := checkScoreboardDrift(good); err != nil {
		t.Fatalf("identical processes rejected: %v", err)
	}
	if err := checkScoreboardNodeSeparation(good); err != nil {
		t.Fatalf("distinct nodes rejected: %v", err)
	}

	drift := []scoreboardProcess{base(), base(), base()}
	drift[1].nodes[scoreboardNodeA]["pid"] = "1002"
	if err := checkScoreboardDrift(drift); err == nil {
		t.Fatal("a value that changed between processes was accepted")
	}

	same := []scoreboardProcess{base(), base(), base()}
	same[0].nodes[scoreboardNodeB]["hostname"] = same[0].nodes[scoreboardNodeA]["hostname"]
	if err := checkScoreboardNodeSeparation(same); err == nil {
		t.Fatal("the same hostname on two nodes was accepted")
	}
}
