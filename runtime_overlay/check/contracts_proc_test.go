//go:build dstseed

package overlaycheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The synthetic /proc view's contracts. Each test runs in a bubble with a
// vfs.Interposer and two mounted nodes, and reads through package os, the only
// path the overlay's open/stat hooks cover. The same recipes that route a
// mounted path (hooks/os/file.hook:16 and hooks/os/stat.hook:5,9) route these,
// so omitting one sends /proc/self back to the host.

const (
	recipeProcOpen         = "hooks/os/file.hook:16"
	recipeProcOpenDir      = "hooks/os/file.hook:34"
	recipeProcReaddirnames = "hooks/os/dir.hook:10"
	recipeProcReadDir      = "hooks/os/dir.hook:25"
	recipeProcStat         = "hooks/os/stat.hook:5"
	recipeProcLstat        = "hooks/os/stat.hook:9"
)

// procField returns the value of a "Name:\tvalue" line in /proc/self/status.
func procField(t *testing.T, b []byte, key string) string {
	t.Helper()
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, key+":"); ok {
			return strings.TrimSpace(rest)
		}
	}
	t.Fatalf("/proc/self/status has no %s line:\n%s", key, b)
	return ""
}

// TestContractProcSelfIdentity proves /proc/self/status and /proc/self/stat
// answer with the calling node's simulated pid/ppid, that /proc/<simulated
// pid>/status is the same view, and that the stats are regular files answered
// by the interposer (not the host's /proc).
func TestContractProcSelfIdentity(t *testing.T) {
	declareContract(t, recipeProcOpen, recipeProcStat, recipeProcLstat)
	dstNodeSeamReset()
	dstNodeDeclare(vfsNodeA, "vfs-a")
	dstNodeDeclare(vfsNodeB, "vfs-b")
	t.Cleanup(dstNodeSeamReset)

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		for _, c := range []struct {
			node uint32
			pid  int
			ppid int
		}{
			{vfsNodeA, 1000 + int(vfsNodeA), 1000},
			{vfsNodeB, 1000 + int(vfsNodeB), 1000},
		} {
			dstNodeSet(c.node)
			b, err := os.ReadFile("/proc/self/status")
			if err != nil {
				t.Fatalf("node %d /proc/self/status: %v", c.node, err)
			}
			if got := procField(t, b, "Pid"); got != strconv.Itoa(c.pid) {
				t.Fatalf("node %d /proc/self/status Pid = %s, want %d", c.node, got, c.pid)
			}
			if got := procField(t, b, "PPid"); got != strconv.Itoa(c.ppid) {
				t.Fatalf("node %d /proc/self/status PPid = %s, want %d", c.node, got, c.ppid)
			}
			if got := procField(t, b, "Uid"); !strings.HasPrefix(got, "1000\t") {
				t.Fatalf("node %d /proc/self/status Uid = %q, want uid 1000", c.node, got)
			}
			fi, err := os.Stat("/proc/self/status")
			if err != nil {
				t.Fatalf("node %d stat /proc/self/status: %v", c.node, err)
			}
			if !fi.Mode().IsRegular() || fi.Size() == 0 {
				t.Fatalf("node %d /proc/self/status stat = mode %v size %d, want a regular file", c.node, fi.Mode(), fi.Size())
			}
			if d := fi.ModTime().Sub(time.Now()); d < -time.Minute || d > time.Minute {
				t.Fatalf("node %d /proc/self/status mtime = %v, want the bubble clock: the stat hook is not routing", c.node, fi.ModTime())
			}
			li, err := os.Lstat("/proc/self/status")
			if err != nil {
				t.Fatalf("node %d lstat /proc/self/status: %v", c.node, err)
			}
			if d := li.ModTime().Sub(time.Now()); d < -time.Minute || d > time.Minute {
				t.Fatalf("node %d /proc/self/status lstat mtime = %v, want the bubble clock: the lstat hook is not routing", c.node, li.ModTime())
			}
			stat, err := os.ReadFile("/proc/self/stat")
			if err != nil {
				t.Fatalf("node %d /proc/self/stat: %v", c.node, err)
			}
			fields := strings.Fields(string(stat))
			if len(fields) < 2 || fields[0] != strconv.Itoa(c.pid) || fields[1] != "(godes)" {
				t.Fatalf("node %d /proc/self/stat starts %q, want pid %d and (godes)", c.node, stat, c.pid)
			}
			byPid, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", c.pid))
			if err != nil {
				t.Fatalf("node %d /proc/%d/status: %v", c.node, c.pid, err)
			}
			if string(byPid) != string(b) {
				t.Fatalf("node %d /proc/%d/status differs from /proc/self/status", c.node, c.pid)
			}
			cmdline, err := os.ReadFile("/proc/self/cmdline")
			if err != nil {
				t.Fatalf("node %d /proc/self/cmdline: %v", c.node, err)
			}
			if !strings.Contains(string(cmdline), "\x00") || !strings.Contains(string(cmdline), "vfs-a") && !strings.Contains(string(cmdline), "vfs-b") {
				t.Fatalf("node %d /proc/self/cmdline = %q, want NUL-separated argv with the node name", c.node, cmdline)
			}
		}
	})
}

// TestContractProcUnknownCounted proves an unsupported /proc/self path is
// ENOENT and is counted, rather than falling through to the host. exe is the
// important one: the host's /proc/self/exe is the real binary.
func TestContractProcUnknownCounted(t *testing.T) {
	declareContract(t, recipeProcOpen)
	dstNodeSeamReset()
	t.Cleanup(dstNodeSeamReset)

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		for _, name := range []string{"exe", "maps", "fd/9999"} {
			path := "/proc/self/" + name
			if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.ReadFile(%s) = %v, want ENOENT", path, err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.Stat(%s) = %v, want ENOENT", path, err)
			}
		}
		// A library can readlink /proc/self (package os's Readlink is not
		// hooked) and then open the host pid's numeric entry. That must be
		// ENOENT too, never a host read.
		for _, path := range []string{"/proc/999999/stat", "/proc/999999/status"} {
			if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.ReadFile(%s) = %v, want ENOENT", path, err)
			}
		}
		denied := w.ip.ProcDenied()
		for _, want := range []string{"self/exe", "self/maps", "self/fd/<n>", "pid/stat", "pid/status"} {
			if denied[want] == 0 {
				t.Fatalf("ProcDenied() = %v, want a count for %s", denied, want)
			}
		}
	})
}

// TestContractProcFDListing proves /proc/self/fd lists exactly the node's open
// VFS descriptors and forgets one when it closes.
func TestContractProcFDListing(t *testing.T) {
	declareContract(t, recipeProcOpen, recipeProcOpenDir, recipeProcReaddirnames, recipeProcReadDir)
	dstNodeSeamReset()
	t.Cleanup(dstNodeSeamReset)

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		dstNodeSet(vfsNodeA)
		open := func(name string) *os.File {
			f, err := os.Create(filepath.Join(w.a.Dir(), name))
			if err != nil {
				t.Fatalf("create %s: %v", name, err)
			}
			return f
		}
		one, two := open("one"), open("two")
		defer one.Close()
		defer two.Close()

		list := func() map[string]bool {
			entries, err := os.ReadDir("/proc/self/fd")
			if err != nil {
				t.Fatalf("read /proc/self/fd: %v", err)
			}
			names := map[string]bool{}
			for _, e := range entries {
				names[e.Name()] = true
			}
			// A metrics collector (etcd's FDUsage among them) opens the
			// directory and calls Readdirnames, not os.ReadDir. Both must
			// come from the same synthetic listing.
			f, err := os.Open("/proc/self/fd")
			if err != nil {
				t.Fatalf("open /proc/self/fd: %v", err)
			}
			raw, err := f.Readdirnames(-1)
			closeErr := f.Close()
			if err != nil {
				t.Fatalf("Readdirnames /proc/self/fd: %v", err)
			}
			if closeErr != nil {
				t.Fatalf("close /proc/self/fd: %v", closeErr)
			}
			if len(raw) != len(names) {
				t.Fatalf("Readdirnames /proc/self/fd = %v, os.ReadDir = %v", raw, names)
			}
			for _, name := range raw {
				if !names[name] {
					t.Fatalf("Readdirnames /proc/self/fd = %v, os.ReadDir = %v", raw, names)
				}
			}
			return names
		}
		// A descriptor opened with a raw syscall is not one of the node's VFS
		// files; the listing must not show it. The host's /proc/self/fd would.
		hostFD, err := syscall.Open(os.TempDir(), syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
		if err != nil {
			t.Fatalf("raw open for the host descriptor: %v", err)
		}
		defer syscall.Close(hostFD)

		names := list()
		if names[strconv.Itoa(hostFD)] {
			t.Fatalf("/proc/self/fd lists host descriptor %d: %v", hostFD, names)
		}
		for _, f := range []*os.File{one, two} {
			if !names[strconv.Itoa(int(f.Fd()))] {
				t.Fatalf("/proc/self/fd = %v, want fd %d", names, f.Fd())
			}
		}
		if err := two.Close(); err != nil {
			t.Fatal(err)
		}
		names = list()
		if names[strconv.Itoa(int(two.Fd()))] {
			t.Fatalf("/proc/self/fd still lists closed fd %d: %v", two.Fd(), names)
		}
		if !names[strconv.Itoa(int(one.Fd()))] {
			t.Fatalf("/proc/self/fd forgot open fd %d: %v", one.Fd(), names)
		}
	})
}
