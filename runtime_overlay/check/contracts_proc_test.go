//go:build dstseed

package overlaycheck

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

// TestContractProcUnknownCounted proves an unsupported /proc path is ENOENT
// and is counted, rather than falling through to the host. The self view's
// unknown suffixes, a non-pid top-level path, a foreign pid and /proc itself
// all take the same denial path.
func TestContractProcUnknownCounted(t *testing.T) {
	declareContract(t, recipeProcOpen, recipeProcStat)
	dstNodeSeamReset()
	t.Cleanup(dstNodeSeamReset)

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		for _, name := range []string{"maps", "fd/9999"} {
			path := "/proc/self/" + name
			if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.ReadFile(%s) = %v, want ENOENT", path, err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.Stat(%s) = %v, want ENOENT", path, err)
			}
		}
		for _, path := range []string{"/proc/net/tcp", "/proc/sys/kernel/hostname", "/proc/uptime", "/proc"} {
			if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.ReadFile(%s) = %v, want ENOENT", path, err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.Stat(%s) = %v, want ENOENT", path, err)
			}
		}
		// A library can readlink /proc/self (package os's Readlink is routed
		// only for the synthetic view) and then open the host pid's numeric
		// entry. That must be ENOENT too, never a host read.
		for _, path := range []string{"/proc/999999/stat", "/proc/999999/status"} {
			if _, err := os.ReadFile(path); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("os.ReadFile(%s) = %v, want ENOENT", path, err)
			}
		}
		denied := w.ip.ProcDenied()
		for _, want := range []string{"self/maps", "self/fd/<n>", "net/tcp", "sys/kernel/hostname", "uptime", ".", "pid/stat", "pid/status"} {
			if denied[want] == 0 {
				t.Fatalf("ProcDenied() = %v, want a count for %s", denied, want)
			}
		}
	})
}

// TestContractProcExeIdentity proves a node's executable is a stable logical
// path and that os.Executable, os.Readlink("/proc/self/exe") and a stat of the
// path (and of /proc/self/exe itself) agree. The harness has its own default
// path, and the path follows the node's simulated pid when read by pid.
func TestContractProcExeIdentity(t *testing.T) {
	declareContract(t, recipeProcStat, recipeProcLstat, "hooks/os/file_unix.hook:12")
	dstNodeSeamReset()
	dstNodeDeclare(vfsNodeA, "vfs-a")
	dstNodeDeclare(vfsNodeB, "vfs-b")
	t.Cleanup(dstNodeSeamReset)

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		for _, c := range []struct {
			node uint32
			want string
		}{
			{0, "/usr/local/bin/godes"},
			{vfsNodeA, "/usr/local/bin/vfs-a"},
			{vfsNodeB, "/usr/local/bin/vfs-b"},
		} {
			dstNodeSet(c.node)
			exe, err := os.Executable()
			if err != nil {
				t.Fatalf("node %d os.Executable: %v", c.node, err)
			}
			if exe != c.want {
				t.Fatalf("node %d os.Executable = %q, want %q", c.node, exe, c.want)
			}
			target, err := os.Readlink("/proc/self/exe")
			if err != nil {
				t.Fatalf("node %d readlink /proc/self/exe: %v", c.node, err)
			}
			if target != c.want {
				t.Fatalf("node %d readlink /proc/self/exe = %q, want %q", c.node, target, c.want)
			}
			fi, err := os.Stat(c.want)
			if err != nil {
				t.Fatalf("node %d stat %s: %v", c.node, c.want, err)
			}
			if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0555 {
				t.Fatalf("node %d stat %s = mode %v, want a regular 0555 file", c.node, c.want, fi.Mode())
			}
			viaProc, err := os.Stat("/proc/self/exe")
			if err != nil {
				t.Fatalf("node %d stat /proc/self/exe: %v", c.node, err)
			}
			if viaProc.Mode() != fi.Mode() || viaProc.Size() != fi.Size() || inode(viaProc) != inode(fi) {
				t.Fatalf("node %d stat /proc/self/exe = %v/%d ino %d, stat %s = %v/%d ino %d",
					c.node, viaProc.Mode(), viaProc.Size(), inode(viaProc), c.want, fi.Mode(), fi.Size(), inode(fi))
			}
			li, err := os.Lstat("/proc/self/exe")
			if err != nil {
				t.Fatalf("node %d lstat /proc/self/exe: %v", c.node, err)
			}
			if li.Mode()&fs.ModeSymlink == 0 {
				t.Fatalf("node %d lstat /proc/self/exe = mode %v, want a symlink", c.node, li.Mode())
			}
			if c.node == 0 {
				continue
			}
			// The nodes above declare no pid override, so the default is 1000+index.
			pid := 1000 + int(c.node)
			byPid, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
			if err != nil {
				t.Fatalf("node %d readlink /proc/%d/exe: %v", c.node, pid, err)
			}
			if byPid != c.want {
				t.Fatalf("node %d readlink /proc/%d/exe = %q, want %q", c.node, pid, byPid, c.want)
			}
		}
	})
}

// inode returns a FileInfo's inode, which is the value a stat comparison must
// share.
func inode(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// TestContractProcCPUInfoMemInfo proves /proc/cpuinfo has one processor block
// per declared NumCPU and /proc/meminfo reports the declared MemBytes. The
// values differ per node, so a reader cannot be seeing the host's files.
func TestContractProcCPUInfoMemInfo(t *testing.T) {
	declareContract(t, recipeProcOpen, recipeProcStat)
	dstNodeSeamReset()
	dstNodeDeclare(vfsNodeA, "vfs-a")
	dstNodeDeclare(vfsNodeB, "vfs-b")
	t.Cleanup(dstNodeSeamReset)

	type spec struct {
		node  uint32
		ncpu  int32
		mem   int64
		cpu   string
		total int64
	}
	specs := []spec{
		{vfsNodeA, 3, 2 << 30, "", 0},
		{vfsNodeB, 5, 6 << 30, "", 0},
	}
	for i := range specs {
		// The name is registered above; this replaces the identity fields the
		// node reports, including the memory the /proc view reads.
		dstNodeIdentitySet(specs[i].node, "vfs-"+strconv.Itoa(i), "godes", "godes", "/home/godes",
			"UTC", 1000, 1000, specs[i].ncpu, specs[i].mem, 0)
	}

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		for i := range specs {
			s := &specs[i]
			dstNodeSet(s.node)
			cpu, err := os.ReadFile("/proc/cpuinfo")
			if err != nil {
				t.Fatalf("node %d /proc/cpuinfo: %v", s.node, err)
			}
			if !strings.Contains(string(cpu), "model name\t: GoDES virtual CPU") {
				t.Fatalf("node %d /proc/cpuinfo is not the synthetic file:\n%s", s.node, cpu)
			}
			blocks := 0
			for _, line := range strings.Split(string(cpu), "\n") {
				if strings.HasPrefix(line, "processor\t:") {
					blocks++
				}
			}
			if blocks != int(s.ncpu) {
				t.Fatalf("node %d /proc/cpuinfo has %d processor blocks, want %d", s.node, blocks, s.ncpu)
			}
			mem, err := os.ReadFile("/proc/meminfo")
			if err != nil {
				t.Fatalf("node %d /proc/meminfo: %v", s.node, err)
			}
			total := memTotal(t, mem)
			if want := s.mem / 1024; total != want {
				t.Fatalf("node %d /proc/meminfo MemTotal = %d kB, want %d kB", s.node, total, want)
			}
			s.cpu = string(cpu)
			s.total = total
			for _, name := range []string{"/proc/cpuinfo", "/proc/meminfo"} {
				fi, err := os.Stat(name)
				if err != nil {
					t.Fatalf("node %d stat %s: %v", s.node, name, err)
				}
				if !fi.Mode().IsRegular() || fi.Size() == 0 {
					t.Fatalf("node %d %s stat = mode %v size %d, want a non-empty regular file", s.node, name, fi.Mode(), fi.Size())
				}
				if d := fi.ModTime().Sub(time.Now()); d < -time.Minute || d > time.Minute {
					t.Fatalf("node %d %s mtime = %v, want the bubble clock", s.node, name, fi.ModTime())
				}
			}
		}
		if specs[0].cpu == specs[1].cpu || specs[0].total == specs[1].total {
			t.Fatalf("the two nodes report the same /proc files; the view is not per node")
		}
	})
}

// diskstatsLine splits one /proc/diskstats body into its single line's fields.
func diskstatsLine(t *testing.T, body []byte) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("/proc/diskstats has %d lines, want 1:\n%s", len(lines), body)
	}
	fields := strings.Fields(lines[0])
	if len(fields) != 20 {
		t.Fatalf("/proc/diskstats line has %d fields, want 20:\n%s", len(fields), lines[0])
	}
	return fields
}

// TestContractProcDiskStats proves /proc/diskstats is synthesized from the
// calling node's mount: open, stat and pread answer, a mount gets one line in
// the kernel format whose major:minor matches the st_dev a stat of a path on
// the mount reports, the counters follow the mount's writes and flushes, and a
// node with no mount gets an empty file.
func TestContractProcDiskStats(t *testing.T) {
	declareContract(t, recipeProcOpen, recipeProcStat)
	dstNodeSeamReset()
	dstNodeDeclare(vfsNodeA, "vfs-a")
	dstNodeDeclare(vfsNodeB, "vfs-b")
	t.Cleanup(dstNodeSeamReset)

	withVFS(t, func(t *testing.T, w *vfsWorld) {
		// The unlabelled harness has no mount: /proc/diskstats is empty.
		dstNodeSet(0)
		empty, err := os.ReadFile("/proc/diskstats")
		if err != nil {
			t.Fatalf("unmounted node /proc/diskstats: %v", err)
		}
		if len(empty) != 0 {
			t.Fatalf("unmounted node /proc/diskstats = %q, want empty", empty)
		}
		efi, err := os.Stat("/proc/diskstats")
		if err != nil {
			t.Fatalf("unmounted node stat /proc/diskstats: %v", err)
		}
		if !efi.Mode().IsRegular() || efi.Size() != 0 {
			t.Fatalf("unmounted node /proc/diskstats stat = mode %v size %d, want an empty regular file", efi.Mode(), efi.Size())
		}

		// Node A writes and syncs one file on its mount.
		dstNodeSet(vfsNodeA)
		p := filepath.Join(w.a.Dir(), "data")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatalf("create on mounted disk: %v", err)
		}
		if _, err := f.WriteString("hello"); err != nil {
			t.Fatalf("write on mounted disk: %v", err)
		}
		if err := f.Sync(); err != nil {
			t.Fatalf("sync on mounted disk: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close on mounted disk: %v", err)
		}

		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat mounted file: %v", err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatalf("stat mounted file has %T, want *syscall.Stat_t", fi.Sys())
		}
		wantMajor, wantMinor := unix.Major(st.Dev), unix.Minor(st.Dev)

		content, err := os.ReadFile("/proc/diskstats")
		if err != nil {
			t.Fatalf("node A /proc/diskstats: %v", err)
		}
		fields := diskstatsLine(t, content)
		if fields[0] != strconv.FormatUint(uint64(wantMajor), 10) || fields[1] != strconv.FormatUint(uint64(wantMinor), 10) {
			t.Fatalf("node A /proc/diskstats device = %s:%s, want stat st_dev %d:%d:\n%s",
				fields[0], fields[1], wantMajor, wantMinor, content)
		}
		if fields[2] == "" {
			t.Fatalf("node A /proc/diskstats has no device name:\n%s", content)
		}
		for _, c := range []struct {
			idx  int
			name string
			want string
		}{
			{7, "writes completed", "1"},
			{9, "sectors written", "1"},
			{18, "flushes completed", "1"},
		} {
			if fields[c.idx] != c.want {
				t.Fatalf("node A /proc/diskstats %s = %s, want %s:\n%s", c.name, fields[c.idx], c.want, content)
			}
		}

		pfi, err := os.Stat("/proc/diskstats")
		if err != nil {
			t.Fatalf("node A stat /proc/diskstats: %v", err)
		}
		if !pfi.Mode().IsRegular() || pfi.Size() != int64(len(content)) {
			t.Fatalf("node A stat /proc/diskstats = mode %v size %d, want a regular file of %d bytes",
				pfi.Mode(), pfi.Size(), len(content))
		}
		if d := pfi.ModTime().Sub(time.Now()); d < -time.Minute || d > time.Minute {
			t.Fatalf("node A stat /proc/diskstats mtime = %v, want the bubble clock", pfi.ModTime())
		}

		// A pread at offset 0 returns the same bytes and io.EOF past the end,
		// as the disk monitor's growing-buffer read expects.
		rf, err := os.Open("/proc/diskstats")
		if err != nil {
			t.Fatalf("open /proc/diskstats for pread: %v", err)
		}
		defer rf.Close()
		buf := make([]byte, len(content)+1)
		n, rerr := rf.ReadAt(buf, 0)
		if n != len(content) || !errors.Is(rerr, io.EOF) {
			t.Fatalf("ReadAt(/proc/diskstats) = %d, %v; want %d, io.EOF", n, rerr, len(content))
		}
		if string(buf[:n]) != string(content) {
			t.Fatalf("pread /proc/diskstats = %q, want %q", buf[:n], content)
		}

		// Node B has its own mount, device number and zeroed counters.
		dstNodeSet(vfsNodeB)
		bfi, err := os.Stat(w.b.Dir())
		if err != nil {
			t.Fatalf("stat node B mount: %v", err)
		}
		bst, ok := bfi.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatalf("stat node B mount has %T, want *syscall.Stat_t", bfi.Sys())
		}
		bMajor, bMinor := unix.Major(bst.Dev), unix.Minor(bst.Dev)
		bcontent, err := os.ReadFile("/proc/diskstats")
		if err != nil {
			t.Fatalf("node B /proc/diskstats: %v", err)
		}
		bfields := diskstatsLine(t, bcontent)
		if bfields[0] != strconv.FormatUint(uint64(bMajor), 10) || bfields[1] != strconv.FormatUint(uint64(bMinor), 10) {
			t.Fatalf("node B /proc/diskstats device = %s:%s, want stat st_dev %d:%d:\n%s",
				bfields[0], bfields[1], bMajor, bMinor, bcontent)
		}
		for _, idx := range []int{7, 9, 18} {
			if bfields[idx] != "0" {
				t.Fatalf("node B /proc/diskstats field %d = %s, want 0 (node A's writes must not leak):\n%s",
					idx, bfields[idx], bcontent)
			}
		}

		if denied := w.ip.ProcDenied(); denied["diskstats"] != 0 {
			t.Fatalf("ProcDenied() = %v, want diskstats not denied", denied)
		}
	})
}

// memTotal parses MemTotal from a /proc/meminfo body, in kB.
func memTotal(t *testing.T, b []byte) int64 {
	t.Helper()
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			t.Fatalf("MemTotal line has no value: %q", line)
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			t.Fatalf("MemTotal value %q: %v", fields[0], err)
		}
		return n
	}
	t.Fatalf("/proc/meminfo has no MemTotal line:\n%s", b)
	return 0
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
