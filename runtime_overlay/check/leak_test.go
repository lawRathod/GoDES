//go:build dstseed

package overlaycheck

import (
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
)

// hostFacts is what the host reports outside any bubble, captured before the
// scoreboard looks for the same facts from inside one.
type hostFacts struct {
	pid      int
	hostname string
	uid      int
	gid      int
	ncpu     int
	local    string
	mtime    time.Time
	uname    syscall.Utsname
}

// sysGetrandom is SYS_GETRANDOM on linux/amd64. The overlay's syscall recipes
// are zsyscall_linux_amd64, so the scoreboard runs on that target; package
// syscall does not export the number for amd64.
const sysGetrandom = 318

// scoreboardNode is the declared node the identity rows probe. It is outside
// the 1..2 range the contracts use, so a contract's identity cannot satisfy a
// scoreboard row by accident.
const scoreboardNode uint32 = 200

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

// TestLeakScoreboard reports, for each host source, whether the overlay
// virtualises it or lets the host value through. The expected table is
// committed in leak_expected.txt; when a later phase virtualises another
// source, this test fails until the table is updated deliberately.
//
// The verdict is behavioural, not a value: a source is "leak" when the inside
// observation equals the host observation (or raw clock time does not follow a
// virtual hour), and "virtualised" when it differs. The identity rows declare a
// node whose hostname, CPU count and zone cannot be host values, so equality
// with the declaration is proof the hook ran rather than a coincidence on a
// host that happens to report the same default.
func TestLeakScoreboard(t *testing.T) {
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
	hostPid, err := procPid()
	if err != nil {
		t.Fatalf("/proc/self before bubble: %v", err)
	}
	host := hostFacts{
		pid:      os.Getpid(),
		hostname: hostname,
		uid:      os.Getuid(),
		gid:      os.Getgid(),
		ncpu:     runtime.NumCPU(),
		local:    time.Local.String(),
		mtime:    fi.ModTime(),
		uname:    uname,
	}

	// Declare a node whose identity cannot be a host value: the hostname
	// carries this process's pid, the CPU count is one more than the host's, and
	// the zone is a fixed +7h offset. A row is virtualised only when the value
	// inside the bubble is exactly this declaration.
	declaredHostname := fmt.Sprintf("godes-scoreboard-%d", host.pid)
	declaredNCPU := host.ncpu + 1
	dstNodeIdentitySet(scoreboardNode, declaredHostname, "godes-scoreboard", "godes-scoreboard",
		"/home/godes-scoreboard", "SIMST", 4000, 4000, int32(declaredNCPU), 7*3600)
	// The syscall layer has its own identity row: uname's nodename and the
	// uid/gid traps must agree with the identity os.Hostname and os/user report.
	dstNodeDeclare(scoreboardNode, declaredHostname)
	dstNodeValues(scoreboardNode, 0, 0, 0, 43210, 43210, 43210, 43210)
	defer dstNodeValues(scoreboardNode, 0, 0, 0, 0, 0, 0, 0)

	// Map order used to leak the process hash key: Go seeds hashkey and
	// aeskeysched from bootstrapRand at startup. The overlay now derives both
	// from DSTSEED before maps.AlgInit, so fresh processes at one seed agree.
	mapOrders := map[string]bool{}
	for i := 0; i < 3; i++ {
		out := mustChild(t, "TestChildLeakMapOrder", map[string]string{
			"OVERLAY_CHILD_LEAKMAP": "1",
			"DSTSEED":               "42",
		}, 30*time.Second)
		mapOrders[field(t, out, "MAPORDER")] = true
	}
	mapLeaks := len(mapOrders) > 1

	verdicts := map[string]string{}
	details := map[string]string{}

	// Node 0 is the unlabelled harness. Give it identities that cannot be
	// mistaken for the host's: in particular the sandbox's uid is often 1000,
	// which is also the default, and a verdict of "equals the host" would
	// then call a virtualised uid a leak.
	dstNodeValues(0, 43210, 0, 0, 43210, 43210, 43210, 43210)
	defer dstNodeValues(0, 0, 0, 0, 0, 0, 0, 0)
	const envKey = "DST_LEAK_ENV"
	hostEnv := fmt.Sprintf("host-%d", os.Getpid())
	if err := os.Setenv(envKey, hostEnv); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv(envKey)

	synctest.Test(t, func(t *testing.T) {
		// Raw clock: one virtual hour must not be visible to clock_gettime
		// unless the syscall itself is virtualised.
		before, err := readRawClock()
		if err != nil {
			t.Fatalf("raw clock before: %v", err)
		}
		time.Sleep(time.Hour)
		after, err := readRawClock()
		if err != nil {
			t.Fatalf("raw clock after: %v", err)
		}
		rawDelta := time.Duration(after.Sec-before.Sec)*time.Second + time.Duration(after.Nsec-before.Nsec)
		verdicts["raw_clock_gettime"], details["raw_clock_gettime"] = verdict(rawDelta < 30*time.Minute, "delta="+rawDelta.String())

		// Raw getrandom: reseeding to the same seed must reproduce a
		// virtualised stream; host entropy does not.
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
		verdicts["raw_getrandom"], details["raw_getrandom"] = verdict(string(a) != string(b), fmt.Sprintf("same_seed_equal=%v", string(a) == string(b)))

		var inUname syscall.Utsname
		if err := syscall.Uname(&inUname); err != nil {
			t.Fatalf("uname in bubble: %v", err)
		}
		verdicts["uname"], details["uname"] = verdict(inUname == host.uname, "release="+cstrI8(inUname.Release[:]))

		verdicts["getpid"], details["getpid"] = verdict(os.Getpid() == host.pid, fmt.Sprintf("pid=%d", os.Getpid()))
		prevNode := dstNodeSet(scoreboardNode)
		name, err := os.Hostname()
		if err != nil {
			t.Fatalf("hostname in bubble: %v", err)
		}
		verdicts["hostname"], details["hostname"] = verdict(name != declaredHostname,
			fmt.Sprintf("hostname=%s host=%s", name, host.hostname))
		verdicts["uid_gid"], details["uid_gid"] = verdict(os.Getuid() == host.uid && os.Getgid() == host.gid,
			fmt.Sprintf("uid=%d gid=%d", os.Getuid(), os.Getgid()))
		verdicts["num_cpu"], details["num_cpu"] = verdict(runtime.NumCPU() != declaredNCPU,
			fmt.Sprintf("ncpu=%d host=%d", runtime.NumCPU(), host.ncpu))
		zoneName, zoneOffset := time.Now().In(time.Local).Zone()
		verdicts["time_local"], details["time_local"] = verdict(time.Local.String() != "SIMST" || zoneOffset != 7*3600,
			fmt.Sprintf("local=%s zone=%s offset=%d host=%s", time.Local.String(), zoneName, zoneOffset, host.local))
		dstNodeSet(prevNode)

		inEnv := os.Getenv(envKey)
		envEntries := os.Environ()
		verdicts["environ"], details["environ"] = verdict(inEnv != "" || len(envEntries) != 0,
			fmt.Sprintf("host_visible=%v entries=%d", inEnv != "", len(envEntries)))

		inFI, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat in bubble: %v", err)
		}
		verdicts["file_mtime"], details["file_mtime"] = verdict(inFI.ModTime().Equal(host.mtime), "mtime="+inFI.ModTime().UTC().Format(time.RFC3339Nano))

		inPid, err := procPid()
		if err != nil {
			t.Fatalf("/proc/self in bubble: %v", err)
		}
		verdicts["proc_self"], details["proc_self"] = verdict(inPid == hostPid, fmt.Sprintf("pid=%d", inPid))
		verdicts["map_hash_seed"], details["map_hash_seed"] = verdict(mapLeaks, fmt.Sprintf("distinct_orders=%d/3", len(mapOrders)))
	})

	order := []string{
		"raw_clock_gettime", "raw_getrandom", "uname", "getpid", "hostname",
		"uid_gid", "num_cpu", "time_local", "environ", "file_mtime", "proc_self",
		"map_hash_seed",
	}
	var table strings.Builder
	for _, source := range order {
		fmt.Fprintf(&table, "%s %s\n", source, verdicts[source])
		t.Logf("%-18s %-10s %s", source, verdicts[source], details[source])
	}

	expectedPath := "leak_expected.txt"
	if os.Getenv("UPDATE_LEAK_SCOREBOARD") == "1" {
		if err := os.WriteFile(expectedPath, []byte(table.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(expectedPath)
	if err != nil {
		t.Fatalf("read %s (run UPDATE_LEAK_SCOREBOARD=1 go test -run TestLeakScoreboard .): %v", expectedPath, err)
	}
	if string(want) != table.String() {
		t.Fatalf("leak scoreboard changed:\n--- expected ---\n%s--- observed ---\n%s", want, table.String())
	}
}

// TestChildLeakMapOrder prints a fixed map's iteration order. The parent
// compares orders from fresh processes: the overlay seeds the map hash key
// from DSTSEED, so every process at one seed must agree.
func TestChildLeakMapOrder(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_LEAKMAP") != "1" {
		t.Skip("child probe")
	}
	dstSetSeed(42)
	m := map[int]int{}
	for i := 0; i < 32; i++ {
		m[i] = i
	}
	var out []byte
	for k := range m {
		out = append(out, byte(k))
	}
	fmt.Printf("MAPORDER %x\n", out)
}

func verdict(leaks bool, detail string) (string, string) {
	if leaks {
		return "leak", detail
	}
	return "virtualised", detail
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
