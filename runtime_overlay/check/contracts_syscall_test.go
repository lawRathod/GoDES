//go:build dstseed

package overlaycheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/lawRathod/GoDES/runner"
)

// Recipe IDs, named here so every test's declaration is auditable in one
// place. The identity wrappers live in zsyscall_linux_amd64.go; the funnel and
// the clock wrappers live in the hand-written linux files.
const (
	recipeSyscallFunnel = "hooks/syscall/syscall_linux.hook:12"
	recipeGettimeofday  = "hooks/syscall/syscall_linux_amd64.hook:7"
	recipeTime          = "hooks/syscall/syscall_linux_amd64.hook:12"
	recipeGetpid        = "hooks/syscall/zsyscall_linux_amd64.hook:8"
	recipeGetppid       = "hooks/syscall/zsyscall_linux_amd64.hook:13"
	recipeGettid        = "hooks/syscall/zsyscall_linux_amd64.hook:18"
	recipeGetuid        = "hooks/syscall/zsyscall_linux_amd64.hook:23"
	recipeGeteuid       = "hooks/syscall/zsyscall_linux_amd64.hook:28"
	recipeGetgid        = "hooks/syscall/zsyscall_linux_amd64.hook:33"
	recipeGetegid       = "hooks/syscall/zsyscall_linux_amd64.hook:38"
	recipeEnvGetenv     = "hooks/syscall/env_unix.hook:11"
	recipeEnvSetenv     = "hooks/syscall/env_unix.hook:16"
	recipeEnvUnsetenv   = "hooks/syscall/env_unix.hook:24"
	recipeEnvEnviron    = "hooks/syscall/env_unix.hook:29"
	recipeEnvClearenv   = "hooks/syscall/env_unix.hook:34"
)

// setupSyscallNodes declares two nodes with distinct identities and
// environments. Every contract starts from this world and resets it after, so
// one test's overrides cannot decide another's result.
func setupSyscallNodes(t *testing.T) {
	t.Helper()
	dstSetSeed(42)
	dstNodeSeamReset()
	dstNodeDeclare(1, "n1")
	dstNodeDeclare(2, "n2")
	dstNodeEnvSet(1, "ROLE", "alpha")
	dstNodeEnvSet(2, "ROLE", "beta")
	t.Cleanup(func() {
		dstNodeSeamReset()
		dstSetSeed(42)
	})
}

func cstr(b []int8) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		out = append(out, byte(c))
	}
	return string(out)
}

func rawClock(t *testing.T, clockID uintptr) syscall.Timespec {
	t.Helper()
	var ts syscall.Timespec
	if _, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockID, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		t.Fatalf("clock_gettime(%d): %v", clockID, errno)
	}
	return ts
}

func rawRandom(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, _, errno := syscall.Syscall(318, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0); errno != 0 {
		t.Fatalf("getrandom: %v", errno)
	}
	return b
}

// TestContractSyscallClockGettime proves raw clock_gettime reads the bubble
// clock: the returned wall time is time.Now's, and an hour of virtual sleep
// moves it by an hour. The host clock does not move under a virtual sleep.
func TestContractSyscallClockGettime(t *testing.T) {
	declareContract(t, recipeSyscallFunnel)

	synctest.Test(t, func(t *testing.T) {
		before := time.Now()
		ts := rawClock(t, 0 /* CLOCK_REALTIME */)
		if got := time.Unix(ts.Sec, ts.Nsec).UnixNano(); got != before.UnixNano() {
			t.Fatalf("clock_gettime = %d, time.Now = %d: the trap is not the bubble clock", got, before.UnixNano())
		}
		time.Sleep(time.Hour)
		after := rawClock(t, 0)
		if got := time.Unix(after.Sec, after.Nsec).Sub(time.Unix(ts.Sec, ts.Nsec)); got != time.Hour {
			t.Fatalf("a virtual hour moved clock_gettime by %v, want 1h", got)
		}
		if mono := rawClock(t, 1 /* CLOCK_MONOTONIC */); mono.Sec == 0 && mono.Nsec == 0 {
			t.Fatalf("CLOCK_MONOTONIC returned the zero timespec")
		}
	})
}

// TestContractSyscallGettimeofday proves the wrapper that syscall and
// golang.org/x/sys/unix reach through assembly also answers with bubble time.
func TestContractSyscallGettimeofday(t *testing.T) {
	declareContract(t, recipeGettimeofday)

	synctest.Test(t, func(t *testing.T) {
		var tv syscall.Timeval
		if err := syscall.Gettimeofday(&tv); err != nil {
			t.Fatalf("gettimeofday: %v", err)
		}
		before := time.Now()
		if got := time.Unix(tv.Sec, tv.Usec*1000).UnixNano() / 1000; got != before.UnixNano()/1000 {
			t.Fatalf("gettimeofday = %dus, time.Now = %dus: the wrapper is not the bubble clock", got, before.UnixNano()/1000)
		}
		time.Sleep(2 * time.Second)
		var later syscall.Timeval
		if err := syscall.Gettimeofday(&later); err != nil {
			t.Fatalf("gettimeofday later: %v", err)
		}
		if got := time.Unix(later.Sec, later.Usec*1000).Sub(time.Unix(tv.Sec, tv.Usec*1000)); got != 2*time.Second {
			t.Fatalf("a virtual 2s moved gettimeofday by %v, want 2s", got)
		}
	})
}

// TestContractSyscallTime proves both the Time wrapper and the raw SYS_TIME
// trap (the funnel) return bubble seconds.
func TestContractSyscallTime(t *testing.T) {
	declareContract(t, recipeTime, recipeSyscallFunnel)

	synctest.Test(t, func(t *testing.T) {
		want := time.Now().Unix()
		var sec syscall.Time_t
		tt, err := syscall.Time(&sec)
		if err != nil {
			t.Fatalf("Time: %v", err)
		}
		if int64(tt) != want || int64(sec) != want {
			t.Fatalf("Time = %d (ptr %d), time.Now = %d: the wrapper is not the bubble clock", tt, sec, want)
		}
		var raw syscall.Time_t
		r1, _, errno := syscall.Syscall(syscall.SYS_TIME, uintptr(unsafe.Pointer(&raw)), 0, 0)
		if errno != 0 {
			t.Fatalf("SYS_TIME: %v", errno)
		}
		if int64(r1) != want || int64(raw) != want {
			t.Fatalf("SYS_TIME = %d (ptr %d), time.Now = %d: the funnel is not the bubble clock", r1, raw, want)
		}
		time.Sleep(3 * time.Second)
		if tt, _ := syscall.Time(nil); int64(tt) != want+3 {
			t.Fatalf("Time after a 3s virtual sleep = %d, want %d", tt, want+3)
		}
	})
}

// TestContractSyscallGetrandom proves getrandom is a pure function of
// (DSTSEED, node): reseeding reproduces bytes, and changing either the seed or
// the node changes them.
func TestContractSyscallGetrandom(t *testing.T) {
	declareContract(t, recipeSyscallFunnel)
	setupSyscallNodes(t)

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		dstSetSeed(42)
		a := rawRandom(t, 32)
		dstSetSeed(42)
		if b := rawRandom(t, 32); !bytes.Equal(a, b) {
			t.Fatalf("same seed and node produced different bytes: %x vs %x", a, b)
		}
		dstNodeSet(2)
		dstSetSeed(42)
		if c := rawRandom(t, 32); bytes.Equal(a, c) {
			t.Fatalf("nodes 1 and 2 produced the same bytes: %x", a)
		}
		dstNodeSet(1)
		dstSetSeed(7)
		if d := rawRandom(t, 32); bytes.Equal(a, d) {
			t.Fatalf("seeds 42 and 7 produced the same bytes: %x", a)
		}
		dstSetSeed(42)
		if e := rawRandom(t, 32); !bytes.Equal(a, e) {
			t.Fatalf("returning to seed 42 and node 1 changed the bytes: %x vs %x", a, e)
		}
	})
}

// TestContractSyscallUname proves uname answers per node: the nodename is the
// node's name, every other field is fixed, and the host's values never appear.
func TestContractSyscallUname(t *testing.T) {
	declareContract(t, recipeSyscallFunnel)
	setupSyscallNodes(t)

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		var one syscall.Utsname
		if err := syscall.Uname(&one); err != nil {
			t.Fatalf("uname node 1: %v", err)
		}
		dstNodeSet(2)
		var two syscall.Utsname
		if err := syscall.Uname(&two); err != nil {
			t.Fatalf("uname node 2: %v", err)
		}
		if got := cstr(one.Nodename[:]); got != "n1" {
			t.Fatalf("node 1 nodename = %q, want n1", got)
		}
		if got := cstr(two.Nodename[:]); got != "n2" {
			t.Fatalf("node 2 nodename = %q, want n2", got)
		}
		if one == two {
			t.Fatalf("two nodes got the same utsname: %+v", one)
		}
		if got := cstr(one.Release[:]); got != "6.1.0-godes" {
			t.Fatalf("release = %q, want the fixed 6.1.0-godes", got)
		}
		if got := cstr(one.Sysname[:]); got != "Linux" {
			t.Fatalf("sysname = %q, want Linux", got)
		}
		dstNodeSet(1)
		var again syscall.Utsname
		if err := syscall.Uname(&again); err != nil {
			t.Fatalf("uname node 1 again: %v", err)
		}
		if again != one {
			t.Fatalf("the same node got two different utsnames: %+v vs %+v", one, again)
		}
	})
}

// identityTest is the shape every single-id contract follows: two nodes with
// distinct overrides, the default for an override-free node, and stability on
// re-read.
func identityTest(t *testing.T, recipe string, get func() int, overrides [2]int, defaults [2]int) {
	t.Helper()
	declareContract(t, recipe)
	setupSyscallNodes(t)
	dstNodeValues(1, 0, 0, 0, 0, 0, 0, 0)
	dstNodeValues(2, 0, 0, 0, 0, 0, 0, 0)
	setID := func(node uint32, value int) {
		switch recipe {
		case recipeGetpid:
			dstNodeValues(node, value, 0, 0, 0, 0, 0, 0)
		case recipeGetppid:
			dstNodeValues(node, 0, value, 0, 0, 0, 0, 0)
		case recipeGettid:
			dstNodeValues(node, 0, 0, value, 0, 0, 0, 0)
		case recipeGetuid:
			dstNodeValues(node, 0, 0, 0, value, 0, 0, 0)
		case recipeGeteuid:
			dstNodeValues(node, 0, 0, 0, 0, value, 0, 0)
		case recipeGetgid:
			dstNodeValues(node, 0, 0, 0, 0, 0, value, 0)
		case recipeGetegid:
			dstNodeValues(node, 0, 0, 0, 0, 0, 0, value)
		}
	}
	setID(1, overrides[0])
	setID(2, overrides[1])

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		if got := get(); got != overrides[0] {
			t.Fatalf("node 1 = %d, want its override %d", got, overrides[0])
		}
		dstNodeSet(2)
		if got := get(); got != overrides[1] {
			t.Fatalf("node 2 = %d, want its override %d", got, overrides[1])
		}
		dstNodeSet(1)
		if got := get(); got != overrides[0] {
			t.Fatalf("node 1 re-read = %d, want %d", got, overrides[0])
		}
		setID(1, 0)
		if got := get(); got != defaults[0] {
			t.Fatalf("node 1 with no override = %d, want the default %d", got, defaults[0])
		}
		setID(1, overrides[0])
	})
}

func TestContractSyscallGetpid(t *testing.T) {
	identityTest(t, recipeGetpid, syscall.Getpid, [2]int{4242, 5252}, [2]int{1001, 0})
}

func TestContractSyscallGetppid(t *testing.T) {
	identityTest(t, recipeGetppid, syscall.Getppid, [2]int{6101, 6102}, [2]int{1000, 0})
}

func TestContractSyscallGettid(t *testing.T) {
	identityTest(t, recipeGettid, syscall.Gettid, [2]int{7101, 7102}, [2]int{1000, 0})
}

func TestContractSyscallGetuid(t *testing.T) {
	identityTest(t, recipeGetuid, syscall.Getuid, [2]int{8101, 8102}, [2]int{1000, 0})
}

func TestContractSyscallGeteuid(t *testing.T) {
	identityTest(t, recipeGeteuid, syscall.Geteuid, [2]int{8201, 8202}, [2]int{1000, 0})
}

func TestContractSyscallGetgid(t *testing.T) {
	identityTest(t, recipeGetgid, syscall.Getgid, [2]int{8301, 8302}, [2]int{1000, 0})
}

func TestContractSyscallGetegid(t *testing.T) {
	identityTest(t, recipeGetegid, syscall.Getegid, [2]int{8401, 8402}, [2]int{1000, 0})
}

// TestContractSyscallRawIdentity proves the funnel itself answers the identity
// traps, for callers that reach RawSyscall6 directly rather than through the
// generated wrappers.
func TestContractSyscallRawIdentity(t *testing.T) {
	declareContract(t, recipeSyscallFunnel)
	setupSyscallNodes(t)
	dstNodeValues(1, 9101, 9102, 9103, 9104, 9105, 9106, 9107)
	dstNodeValues(2, 9201, 9202, 9203, 9204, 9205, 9206, 9207)

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		for _, c := range []struct {
			name string
			trap uintptr
			want uintptr
		}{
			{"pid", syscall.SYS_GETPID, 9101},
			{"ppid", syscall.SYS_GETPPID, 9102},
			{"tid", syscall.SYS_GETTID, 9103},
			{"uid", syscall.SYS_GETUID, 9104},
			{"euid", syscall.SYS_GETEUID, 9105},
			{"gid", syscall.SYS_GETGID, 9106},
			{"egid", syscall.SYS_GETEGID, 9107},
		} {
			got, _, errno := syscall.RawSyscall(c.trap, 0, 0, 0)
			if errno != 0 {
				t.Fatalf("raw %s: %v", c.name, errno)
			}
			if got != c.want {
				t.Fatalf("raw %s = %d, want %d", c.name, got, c.want)
			}
		}
		dstNodeSet(2)
		if got, _, _ := syscall.Syscall(syscall.SYS_GETPID, 0, 0, 0); got != 9201 {
			t.Fatalf("Syscall pid on node 2 = %d, want 9201", got)
		}
	})
}

// TestContractSyscallEnvIsolation proves the environment is per node and never
// the host's: two nodes see different declarations, writes stay on their node,
// unset removes only there, and an inherited host variable is invisible.
func TestContractSyscallEnvIsolation(t *testing.T) {
	declareContract(t, recipeEnvGetenv, recipeEnvSetenv, recipeEnvUnsetenv, recipeEnvEnviron)
	setupSyscallNodes(t)

	const hostKey = "DST_LEAK_ENV"
	hostValue := fmt.Sprintf("host-%d", os.Getpid())
	if err := os.Setenv(hostKey, hostValue); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Unsetenv(hostKey) })

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		if got := os.Getenv("ROLE"); got != "alpha" {
			t.Fatalf("node 1 ROLE = %q, want alpha", got)
		}
		if got := os.Getenv(hostKey); got != "" {
			t.Fatalf("node 1 sees the host's %s = %q", hostKey, got)
		}
		if envs := os.Environ(); len(envs) != 1 || envs[0] != "ROLE=alpha" {
			t.Fatalf("node 1 Environ = %q, want only ROLE=alpha", envs)
		}
		if err := os.Setenv("EXTRA", "one"); err != nil {
			t.Fatalf("Setenv: %v", err)
		}
		if err := os.Setenv("ALPHA", "two"); err != nil {
			t.Fatalf("Setenv: %v", err)
		}
		if got := strings.Join(os.Environ(), ","); got != "ALPHA=two,EXTRA=one,ROLE=alpha" {
			t.Fatalf("Environ = %q, want sorted ALPHA=two,EXTRA=one,ROLE=alpha", got)
		}
		dstNodeSet(2)
		if got := os.Getenv("EXTRA"); got != "" {
			t.Fatalf("node 2 sees node 1's EXTRA = %q", got)
		}
		if got := os.Getenv("ROLE"); got != "beta" {
			t.Fatalf("node 2 ROLE = %q, want beta", got)
		}
		dstNodeSet(1)
		if err := os.Unsetenv("ROLE"); err != nil {
			t.Fatalf("Unsetenv: %v", err)
		}
		if _, ok := os.LookupEnv("ROLE"); ok {
			t.Fatalf("node 1 still has ROLE after Unsetenv")
		}
		dstNodeSet(2)
		if got := os.Getenv("ROLE"); got != "beta" {
			t.Fatalf("unsetting node 1's ROLE changed node 2's to %q", got)
		}
		if err := os.Setenv("", "x"); err == nil {
			t.Fatalf("Setenv accepted an empty key")
		}
		if err := os.Setenv("A=B", "x"); err == nil {
			t.Fatalf("Setenv accepted '=' in a key")
		}
	})
}

// TestContractSyscallIdentityCrossProcess proves the same node reports the same
// identity in three fresh processes, while two nodes differ within one. It is
// the cross-process half of the syscall contracts: a per-process pid or host
// uname cannot pass it.
func TestContractSyscallIdentityCrossProcess(t *testing.T) {
	declareContract(t, recipeSyscallFunnel, recipeGetpid, recipeGetppid, recipeGettid,
		recipeGetuid, recipeGeteuid, recipeGetgid, recipeGetegid, recipeEnvGetenv, recipeEnvEnviron)

	idents := func(out string) []string {
		var lines []string
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "IDENT ") {
				lines = append(lines, strings.TrimSpace(line))
			}
		}
		return lines
	}
	first := idents(mustChild(t, "TestChildSyscallIdentity", map[string]string{
		"OVERLAY_CHILD_SYSCALL": "1",
	}, 30*time.Second))
	if len(first) != 2 {
		t.Fatalf("child printed %d IDENT lines, want 2: %q", len(first), first)
	}
	for i := 0; i < 2; i++ {
		out := idents(mustChild(t, "TestChildSyscallIdentity", map[string]string{
			"OVERLAY_CHILD_SYSCALL": "1",
		}, 30*time.Second))
		if strings.Join(out, "\n") != strings.Join(first, "\n") {
			t.Fatalf("process %d reported a different identity:\n%s\nvs\n%s", i+2,
				strings.Join(first, "\n"), strings.Join(out, "\n"))
		}
	}
	if first[0] == first[1] {
		t.Fatalf("two nodes reported the same identity line: %s", first[0])
	}
}

func TestChildSyscallIdentity(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_SYSCALL") != "1" {
		t.Skip("child probe")
	}
	setupSyscallNodesIdentity()
	synctest.Test(t, func(t *testing.T) {
		for _, node := range []uint32{1, 2} {
			dstNodeSet(node)
			var u syscall.Utsname
			if err := syscall.Uname(&u); err != nil {
				t.Fatalf("uname: %v", err)
			}
			rnd := rawRandom(t, 16)
			fmt.Printf("IDENT node=%d pid=%d ppid=%d tid=%d uid=%d euid=%d gid=%d egid=%d name=%s env=%s rnd=%x\n",
				node, syscall.Getpid(), syscall.Getppid(), syscall.Gettid(), syscall.Getuid(),
				syscall.Geteuid(), syscall.Getgid(), syscall.Getegid(), cstr(u.Nodename[:]),
				strings.Join(os.Environ(), ","), rnd)
		}
	})
}

// setupSyscallNodesIdentity is setupSyscallNodes for a child process, where a
// testing.T cleanup runs after the bubble has reported and is not needed.
func setupSyscallNodesIdentity() {
	dstSetSeed(42)
	dstNodeSeamReset()
	dstNodeDeclare(1, "n1")
	dstNodeDeclare(2, "n2")
	dstNodeValues(1, 4242, 4243, 4244, 4245, 4246, 4247, 4248)
	dstNodeValues(2, 5252, 5253, 5254, 5255, 5256, 5257, 5258)
	dstNodeEnvSet(1, "ROLE", "alpha")
	dstNodeEnvSet(2, "ROLE", "beta")
}

// TestContractSyscallEnvClear proves Clearenv inside a bubble empties only the
// calling goroutine's node environment: another node keeps its variables and
// the host's environment survives the call.
func TestContractSyscallEnvClear(t *testing.T) {
	declareContract(t, recipeEnvClearenv)
	setupSyscallNodes(t)

	const hostKey = "DST_CLEAR_HOST"
	if err := os.Setenv(hostKey, "host"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv(hostKey)

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		if err := os.Setenv("A", "1"); err != nil {
			t.Fatalf("Setenv: %v", err)
		}
		os.Clearenv()
		if got := os.Getenv("A"); got != "" {
			t.Fatalf("node 1 still has A=%q after Clearenv", got)
		}
		if envs := os.Environ(); len(envs) != 0 {
			t.Fatalf("node 1 Environ after Clearenv = %q, want empty", envs)
		}
		if got := os.Getenv(hostKey); got != "" {
			t.Fatalf("node 1 sees the host's %s = %q", hostKey, got)
		}
		dstNodeSet(2)
		if got := os.Getenv("ROLE"); got != "beta" {
			t.Fatalf("Clearenv on node 1 changed node 2's ROLE to %q", got)
		}
	})
	if got := os.Getenv(hostKey); got != "host" {
		t.Fatalf("Clearenv inside a bubble cleared the host environment: %s=%q", hostKey, got)
	}
}

// TestContractSyscallStockOutsideBubble proves the funnel is bubble-only: a
// process that never enters a bubble still sees the host's clock, pid and
// environment. A missing bubble guard would answer with the 2000 epoch, 1000
// or an empty environment here.
func TestContractSyscallStockOutsideBubble(t *testing.T) {
	declareContract(t, recipeSyscallFunnel, recipeGetpid, recipeEnvGetenv)

	hostPid, err := procPid()
	if err != nil {
		t.Fatalf("host pid: %v", err)
	}
	if got := syscall.Getpid(); got != hostPid {
		t.Fatalf("outside a bubble Getpid = %d, want the host's %d", got, hostPid)
	}
	var ts syscall.Timespec
	if _, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, 0, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		t.Fatalf("clock_gettime outside a bubble: %v", errno)
	}
	hostNow := time.Now()
	if delta := time.Unix(ts.Sec, ts.Nsec).Sub(hostNow); delta < -time.Second || delta > time.Second {
		t.Fatalf("outside a bubble clock_gettime = %v, host time = %v: the funnel answered outside a bubble",
			time.Unix(ts.Sec, ts.Nsec), hostNow)
	}
	const hostKey = "DST_STOCK_ENV"
	if err := os.Setenv(hostKey, "host"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv(hostKey)
	if got := os.Getenv(hostKey); got != "host" {
		t.Fatalf("outside a bubble Getenv = %q, want the host value", got)
	}
}

// TestContractSyscallUnknownReport proves an unvirtualised trap lands in the
// record the runner writes, by running a real probe bench and reading its
// record.json. The probe calls getcwd, which the seam deliberately does not
// virtualise, and mmap/munmap, which it reports apart as host address-space
// bookkeeping: those must not appear among the system under test's unknown
// syscalls and must not be charged to its CPU.
func TestContractSyscallUnknownReport(t *testing.T) {
	declareContract(t, recipeSyscallFunnel)

	root := t.TempDir()
	t.Setenv("DST_RECORD", root)
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "syscallprobe",
		Seeds:  []int64{1},
		Budget: 20 * time.Second,
		Build: func(*testing.T, runner.Env) (*struct{}, error) {
			dstSetSeed(42)
			var buf [64]byte
			if _, _, errno := syscall.Syscall(syscall.SYS_GETCWD, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0); errno != 0 {
				return nil, errno
			}
			mem, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE,
				syscall.MAP_PRIVATE|syscall.MAP_ANON)
			if err != nil {
				return nil, err
			}
			if err := syscall.Munmap(mem); err != nil {
				return nil, err
			}
			return &struct{}{}, nil
		},
		Drive: func(*testing.T, *struct{}) error { return nil },
	})

	var path string
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && info.Name() == "record.json" {
			path = p
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if path == "" {
		t.Fatalf("probe left no record.json under %s", root)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Syscalls *struct {
			Unknown       uint64 `json:"unknown"`
			RuntimeMemory uint64 `json:"runtime_memory"`
			ByNumber      []struct {
				Number uintptr `json:"nr"`
				Count  uint64  `json:"count"`
			} `json:"by_number"`
		} `json:"syscalls"`
		CPU *struct {
			Unattributed struct {
				Syscalls uint64 `json:"syscalls"`
			} `json:"unattributed"`
		} `json:"cpu"`
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	if rec.Syscalls == nil {
		t.Fatalf("record has no syscalls report:\n%s", b)
	}
	if rec.Syscalls.Unknown == 0 {
		t.Fatalf("record says no unknown syscall, but the probe called getcwd:\n%s", b)
	}
	found := false
	for _, c := range rec.Syscalls.ByNumber {
		if c.Number == uintptr(syscall.SYS_GETCWD) && c.Count > 0 {
			found = true
		}
		if c.Number == uintptr(syscall.SYS_MMAP) || c.Number == uintptr(syscall.SYS_MUNMAP) {
			t.Errorf("record counts address-space syscall %d among the system under test's unknown syscalls: %+v",
				c.Number, rec.Syscalls.ByNumber)
		}
	}
	if !found {
		t.Fatalf("record's by_number has no SYS_GETCWD=%d: %+v", syscall.SYS_GETCWD, rec.Syscalls.ByNumber)
	}
	if rec.Syscalls.RuntimeMemory < 2 {
		t.Errorf("record's runtime_memory = %d, want the probe's mmap and munmap reported apart", rec.Syscalls.RuntimeMemory)
	}
	if rec.CPU == nil {
		t.Fatalf("record has no cpu ledger:\n%s", b)
	}
	if got := rec.CPU.Unattributed.Syscalls; got != 1 {
		t.Errorf("cpu.unattributed.syscalls = %d, want 1 (getcwd only): address-space bookkeeping must not be charged\n%s",
			got, b)
	}
}
