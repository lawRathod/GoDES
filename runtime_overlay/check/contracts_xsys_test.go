//go:build dstseed

package overlaycheck

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// x/sys's direct entry points. The identity wrappers call RawSyscallNoError,
// an x/sys assembly entry that never reaches package syscall's funnel; the
// clock wrappers call x/sys's own gettimeofday assembly, which reaches the
// runtime VDSO (or a bare SYSCALL) below the package syscall Go wrappers. The
// recipes replace those paths with calls to package syscall's virtualised
// functions, or with Syscall so the RawSyscall6 funnel sees them. Getrandom is
// caught in GOROOT: runtime.vgetrandom reports the vDSO unsupported in a
// bubble, so x/sys's own fallback calls the funnel.
const (
	recipeXSysGetegid       = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:10"
	recipeXSysGeteuid       = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:21"
	recipeXSysGetgid        = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:32"
	recipeXSysGetuid        = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:43"
	recipeXSysGetpid        = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:11"
	recipeXSysGetppid       = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:22"
	recipeXSysGettid        = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:33"
	recipeXSysGetresuid     = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:44"
	recipeXSysGetresgid     = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux.hook:55"
	recipeXSysGettimeofday  = "modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:11"
	recipeXSysTime          = "modulehooks/x-sys@v0.47.0/unix/syscall_linux_amd64.hook:24"
	recipeRuntimeVgetrandom = "hooks/runtime/vgetrandom_linux.hook:12"
)

// TestContractXSysIdentity proves the RawSyscallNoError wrappers answer with
// the node table's pid/ppid/tid and uid/gid family, including the saved ids
// getresuid/getresgid return.
func TestContractXSysIdentity(t *testing.T) {
	declareContract(t, recipeXSysGetpid, recipeXSysGetppid, recipeXSysGettid,
		recipeXSysGetuid, recipeXSysGeteuid, recipeXSysGetgid, recipeXSysGetegid,
		recipeXSysGetresuid, recipeXSysGetresgid)
	setupSyscallNodesIdentity()

	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct {
			node                     uint32
			pid, ppid, tid           int
			uid, euid, gid, egid     int
			resUID, resEUID, resSUID int
			resGID, resEGID, resSGID int
		}{
			{1, 4242, 4243, 4244, 4245, 4246, 4247, 4248, 4245, 4246, 4245, 4247, 4248, 4247},
			{2, 5252, 5253, 5254, 5255, 5256, 5257, 5258, 5255, 5256, 5255, 5257, 5258, 5257},
		} {
			dstNodeSet(c.node)
			if got := unix.Getpid(); got != c.pid {
				t.Fatalf("node %d unix.Getpid = %d, want %d", c.node, got, c.pid)
			}
			if got := unix.Getppid(); got != c.ppid {
				t.Fatalf("node %d unix.Getppid = %d, want %d", c.node, got, c.ppid)
			}
			if got := unix.Gettid(); got != c.tid {
				t.Fatalf("node %d unix.Gettid = %d, want %d", c.node, got, c.tid)
			}
			if got := unix.Getuid(); got != c.uid {
				t.Fatalf("node %d unix.Getuid = %d, want %d", c.node, got, c.uid)
			}
			if got := unix.Geteuid(); got != c.euid {
				t.Fatalf("node %d unix.Geteuid = %d, want %d", c.node, got, c.euid)
			}
			if got := unix.Getgid(); got != c.gid {
				t.Fatalf("node %d unix.Getgid = %d, want %d", c.node, got, c.gid)
			}
			if got := unix.Getegid(); got != c.egid {
				t.Fatalf("node %d unix.Getegid = %d, want %d", c.node, got, c.egid)
			}
			if ruid, euid, suid := unix.Getresuid(); ruid != c.resUID || euid != c.resEUID || suid != c.resSUID {
				t.Fatalf("node %d unix.Getresuid = %d,%d,%d, want %d,%d,%d",
					c.node, ruid, euid, suid, c.resUID, c.resEUID, c.resSUID)
			}
			if rgid, egid, sgid := unix.Getresgid(); rgid != c.resGID || egid != c.resEGID || sgid != c.resSGID {
				t.Fatalf("node %d unix.Getresgid = %d,%d,%d, want %d,%d,%d",
					c.node, rgid, egid, sgid, c.resGID, c.resEGID, c.resSGID)
			}
		}
	})
}

// TestContractXSysClock proves the asm gettimeofday wrappers answer with the
// bubble clock: the value is now, and a virtual sleep moves it by exactly the
// sleep. A host wall clock would be decades away and would not move with the
// bubble.
func TestContractXSysClock(t *testing.T) {
	declareContract(t, recipeXSysGettimeofday, recipeXSysTime)
	setupSyscallNodes(t)

	synctest.Test(t, func(t *testing.T) {
		dstNodeSet(1)
		var first unix.Timeval
		if err := unix.Gettimeofday(&first); err != nil {
			t.Fatalf("unix.Gettimeofday: %v", err)
		}
		now := time.Now()
		got := time.Unix(first.Sec, int64(first.Usec)*1000)
		if d := got.Sub(now); d < -time.Second || d > time.Second {
			t.Fatalf("unix.Gettimeofday = %v, time.Now = %v: the wrapper is not the bubble clock", got, now)
		}
		time.Sleep(2 * time.Second)
		var second unix.Timeval
		if err := unix.Gettimeofday(&second); err != nil {
			t.Fatalf("unix.Gettimeofday after sleep: %v", err)
		}
		if d := time.Unix(second.Sec, int64(second.Usec)*1000).Sub(got); d != 2*time.Second {
			t.Fatalf("a virtual 2s moved unix.Gettimeofday by %v, want 2s", d)
		}
		var sec unix.Time_t
		tt, err := unix.Time(&sec)
		if err != nil {
			t.Fatalf("unix.Time: %v", err)
		}
		if int64(tt) != second.Sec || int64(sec) != second.Sec || int64(tt) != time.Now().Unix() {
			t.Fatalf("unix.Time = %d (ptr %d), want bubble second %d", tt, sec, time.Now().Unix())
		}
	})
}

// TestContractXSysGetrandom proves the vDSO path is disabled in a bubble: two
// calls after resetting the seed to the same value return the same bytes (a
// host getrandom does not), and the two nodes' bytes differ (the stream is
// seeded with the node).
func TestContractXSysGetrandom(t *testing.T) {
	declareContract(t, recipeRuntimeVgetrandom)
	setupSyscallNodes(t)

	synctest.Test(t, func(t *testing.T) {
		before := dstVgetrandomBlocks()
		draw := func(node uint32) []byte {
			dstNodeSet(node)
			dstSetSeed(42)
			b := make([]byte, 32)
			if n, err := unix.Getrandom(b, 0); err != nil || n != len(b) {
				t.Fatalf("node %d unix.Getrandom: n=%d err=%v", node, n, err)
			}
			return b
		}
		a1 := draw(1)
		a2 := draw(1)
		b1 := draw(2)
		// The seeded bytes above prove the fallback worked on a host whose
		// VDSO supports getrandom. On a host whose VDSO does not, the stock
		// path is already unsupported, so only the refusal count shows the
		// hook is present.
		if got := dstVgetrandomBlocks() - before; got != 3 {
			t.Fatalf("runtime.vgetrandom refused the vDSO path %d time(s) for 3 unix.Getrandom calls: the bubble hook is missing", got)
		}
		if !bytes.Equal(a1, a2) {
			t.Fatalf("two node-1 unix.Getrandom calls with seed 42 differ: %x vs %x", a1, a2)
		}
		if bytes.Equal(a1, b1) {
			t.Fatalf("nodes 1 and 2 drew the same unix.Getrandom bytes: %x", a1)
		}
	})
}
