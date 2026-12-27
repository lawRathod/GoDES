package vfs

import (
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/lawRathod/GoDES/internal/seam"
)

// The synthetic /proc view. A bubble's os.OpenFile, os.Stat, os.Lstat and os.Readlink calls on
// /proc/self/* (and /proc/<the calling node's simulated pid>/*) answer from the node's identity
// and the interposer's open VFS descriptors. /proc/cpuinfo and /proc/meminfo answer from the
// node's declared NumCPU and MemBytes, and /proc/diskstats from the disks mounted on the calling
// node. Every other path under /proc is ENOENT and counted in the record, so a service cannot
// read the host's /proc through package os. Reads the runtime makes directly (auxv, cgroup,
// mountinfo) never enter package os and keep running on the host.
//
// The set is deliberately small: status, stat and cmdline are files; exe is a symlink to the
// node's stable executable path, /usr/local/bin/<node>; fd is a directory whose entries are the
// node's open VFS descriptors. A node's executable path is synthesized as a regular 0555 file
// (empty, but stat-able) so os.Executable, Readlink("/proc/self/exe") and Stat of the target
// agree. Anything else, including /proc itself and every entry under /proc/sys or /proc/net, is
// denied and counted.

// procView says which part of the synthetic view a path belongs to.
type procView uint8

const (
	procNone   procView = iota // not under /proc; the host path is unchanged
	procSelf                   // /proc/self or /proc/<own simulated pid>
	procGlobal                 // /proc/cpuinfo, /proc/meminfo or /proc/diskstats
	procDenied                 // under /proc, but not synthesized
)

// procFD is a descriptor the interposer opened for a synthetic /proc file or
// directory. kind names a directory ("root" or "fd"); it is empty for a file.
// The listing is served in memory by the os readdir hook, so it has no host
// directory and costs no host syscalls.
type procFD struct {
	node  uint32
	kind  string
	size  int64
	mode  fs.FileMode
	mtime int64
	ino   uint64
}

// procPath resolves abs to the synthetic view: a self-view suffix ("status",
// "fd", "fd/3"), a global file ("cpuinfo", "meminfo", "diskstats"), a denied
// path with its normalized record key, or none. own is expressed by the view,
// so a foreign numeric pid is procDenied just like /proc/net.
func (ip *Interposer) procPath(node uint32, abs string) (suffix string, view procView, key string) {
	switch {
	case abs == "/proc":
		return "", procDenied, "."
	case abs == "/proc/self":
		return "", procSelf, ""
	case strings.HasPrefix(abs, "/proc/self/"):
		return strings.TrimPrefix(abs, "/proc/self/"), procSelf, ""
	}
	rest, found := strings.CutPrefix(abs, "/proc/")
	if !found {
		return "", procNone, ""
	}
	seg, tail, hasTail := strings.Cut(rest, "/")
	if pid, err := strconv.Atoi(seg); err == nil && pid > 0 {
		want, _, _, _, _, _, _, _, ok := seam.NodeSyscallValues(node)
		if ok && pid == want {
			if !hasTail {
				return "", procSelf, ""
			}
			return tail, procSelf, ""
		}
		if hasTail {
			return tail, procDenied, "pid/" + tail
		}
		return "", procDenied, "pid"
	}
	if !hasTail && (seg == "cpuinfo" || seg == "meminfo" || seg == "diskstats") {
		return seg, procGlobal, ""
	}
	return rest, procDenied, rest
}

// procOp answers one open, stat or lstat on the self view.
func (ip *Interposer) procOp(node uint32, op uint32, suffix string, flag int, perm uint32) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	r = -1
	if op == opOpen {
		if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
			return r, 0, 0, 0, 0, true, syscall.EACCES
		}
		switch suffix {
		case "", "fd":
			fd, err := openProcContent(nil)
			if err != nil {
				return r, 0, 0, 0, 0, true, err
			}
			if err := ip.trackProc(fd, procDirInfo(node, suffix)); err != nil {
				return r, 0, 0, 0, 0, true, err
			}
			return fd, 0, 0, 0, 0, true, nil
		case "exe":
			return ip.openExe(node, flag, perm)
		}
		if _, ok := procFDNumber(suffix); ok {
			ip.countProcDenied("self/" + suffix)
			return r, 0, 0, 0, 0, true, syscall.ENOENT
		}
		content, info, ok := ip.procContent(node, suffix)
		if !ok {
			ip.countProcDenied("self/" + suffix)
			return r, 0, 0, 0, 0, true, syscall.ENOENT
		}
		fd, err := openProcContent(content)
		if err != nil {
			return r, 0, 0, 0, 0, true, err
		}
		if err := ip.trackProc(fd, info); err != nil {
			return r, 0, 0, 0, 0, true, err
		}
		return fd, 0, 0, 0, 0, true, nil
	}
	// stat and lstat
	switch suffix {
	case "", "fd":
		info := procDirInfo(node, suffix)
		return r, info.size, uint32(info.mode), info.mtime, info.ino, true, nil
	case "exe":
		if op == opLstat {
			target := ip.exePath(node)
			return r, int64(len(target)), uint32(fs.ModeSymlink | 0777), now(), procIno("exe:" + target), true, nil
		}
		info := exeInfo(node, ip.exePath(node))
		return r, info.size, uint32(info.mode), info.mtime, info.ino, true, nil
	}
	if fd, ok := procFDNumber(suffix); ok {
		if info, ok := ip.procFDInfo(node, fd); ok {
			return r, info.size, uint32(info.mode), info.mtime, info.ino, true, nil
		}
		ip.countProcDenied("self/" + suffix)
		return r, 0, 0, 0, 0, true, syscall.ENOENT
	}
	if _, info, ok := ip.procContent(node, suffix); ok {
		return r, info.size, uint32(info.mode), info.mtime, info.ino, true, nil
	}
	ip.countProcDenied("self/" + suffix)
	return r, 0, 0, 0, 0, true, syscall.ENOENT
}

// procGlobalOp answers an open, stat or lstat on /proc/cpuinfo, /proc/meminfo
// or /proc/diskstats.
func (ip *Interposer) procGlobalOp(node uint32, op uint32, suffix string, flag int, perm uint32) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	content, info, ok := ip.procGlobalContent(node, suffix)
	if !ok {
		ip.countProcDenied(suffix)
		return -1, 0, 0, 0, 0, true, syscall.ENOENT
	}
	if op != opOpen {
		return -1, info.size, uint32(info.mode), info.mtime, info.ino, true, nil
	}
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		return -1, 0, 0, 0, 0, true, syscall.EACCES
	}
	fd, err := openProcContent(content)
	if err != nil {
		return -1, 0, 0, 0, 0, true, err
	}
	if err := ip.trackProc(fd, info); err != nil {
		return -1, 0, 0, 0, 0, true, err
	}
	return fd, 0, 0, 0, 0, true, nil
}

// exePath is the stable logical executable path of a node:
//
//	/usr/local/bin/godes              the unlabelled harness
//	/usr/local/bin/<sanitized name>  a named node
//
// A node name already made of [A-Za-z0-9._-] is used as is. Any other byte
// becomes '_', and a name that had to change (or is empty, "." or "..") gets
// the node index appended, so two node names that sanitize alike still name
// distinct paths. The rule is documented here and in AGENTS.md because a
// recorded path is part of a run's identity.
func (ip *Interposer) exePath(node uint32) string {
	name := ip.nodeName(node)
	return exePathFor(name, node)
}

func exePathFor(name string, node uint32) string {
	base := name
	var b strings.Builder
	changed := false
	for i := 0; i < len(base); i++ {
		c := base[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('_')
		changed = true
	}
	base = b.String()
	if name == "" {
		return "/usr/local/bin/godes"
	}
	if base == "" || base == "." || base == ".." {
		base = "godes"
		changed = true
	}
	// A node actually named "godes" must not collide with the harness path.
	if base == "godes" {
		changed = true
	}
	if changed {
		base += "-" + strconv.FormatUint(uint64(node), 10)
	}
	return "/usr/local/bin/" + base
}

// exeInfo is the stat of a node's virtual executable: a regular 0555 file. Its
// size is zero because the overlay does not carry a binary image; the identity
// that matters is the path, and a stat of it must agree with os.Executable and
// Readlink("/proc/self/exe").
func exeInfo(node uint32, target string) *procFD {
	return &procFD{size: 0, mode: 0555, mtime: now(), ino: procIno("exe:" + target)}
}

// openExe opens a node's virtual executable for reading as an empty regular
// file. A write is refused, like a root-owned installed binary.
func (ip *Interposer) openExe(node uint32, flag int, perm uint32) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		return -1, 0, 0, 0, 0, true, syscall.EACCES
	}
	info := exeInfo(node, ip.exePath(node))
	fd, err := openProcContent(nil)
	if err != nil {
		return -1, 0, 0, 0, 0, true, err
	}
	if err := ip.trackProc(fd, info); err != nil {
		return -1, 0, 0, 0, 0, true, err
	}
	return fd, 0, 0, 0, 0, true, nil
}

// exeOp answers an open, stat or lstat on the node's virtual executable path.
func (ip *Interposer) exeOp(node uint32, op uint32, flag int, perm uint32) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	switch op {
	case opOpen:
		return ip.openExe(node, flag, perm)
	case opStat, opLstat:
		info := exeInfo(node, ip.exePath(node))
		return -1, info.size, uint32(info.mode), info.mtime, info.ino, true, nil
	}
	return -1, 0, 0, 0, 0, true, syscall.EACCES
}

// procContent builds one synthetic file. The identity values are the ones the
// raw-syscall layer answers for node, so /proc/self/status agrees with getpid
// and getuid. Unknown suffixes return ok=false.
func (ip *Interposer) procContent(node uint32, suffix string) ([]byte, *procFD, bool) {
	pid, ppid, _, uid, euid, gid, egid, name, ok := seam.NodeSyscallValues(node)
	if !ok {
		return nil, nil, false
	}
	var content []byte
	switch suffix {
	case "status":
		content = []byte(fmt.Sprintf(`Name:	godes
Umask:	0022
State:	R (running)
Tgid:	%d
Ngid:	0
Pid:	%d
PPid:	%d
TracerPid:	0
Uid:	%d	%d	%d	%d
Gid:	%d	%d	%d	%d
FDSize:	%d
Groups:	
NStgid:	%d
NSpid:	%d
NSpgid:	%d
NSsid:	%d
VmPeak:	   0 kB
VmSize:	   0 kB
VmLck:	   0 kB
VmPin:	   0 kB
VmHWM:	   0 kB
VmRSS:	   0 kB
RssAnon:	   0 kB
RssFile:	   0 kB
RssShmem:	   0 kB
VmData:	   0 kB
VmStk:	   0 kB
VmExe:	   0 kB
VmLib:	   0 kB
VmPTE:	   0 kB
VmSwap:	   0 kB
`,
			pid, pid, ppid, uid, euid, uid, uid, gid, egid, gid, gid,
			ip.openFDCount(node), pid, pid, pid, pid))
	case "stat":
		// The first fields of /proc/self/stat: pid, comm, state, ppid, pgrp,
		// session, tty_nr, tpgid. The rest are zeros, which is all a reader
		// gets from a simulated process.
		content = []byte(fmt.Sprintf("%d (godes) R %d 0 0 0 0 0 0 0 0 0 0 0 0 0 0 20 0 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", pid, ppid))
	case "cmdline":
		content = []byte("godes\x00")
		if name != "" {
			content = append(content, []byte(name+"\x00")...)
		}
	case "maps", "mounts", "mountinfo", "cgroup", "environ", "auxv", "mem":
		return nil, nil, false
	default:
		return nil, nil, false
	}
	info := &procFD{size: int64(len(content)), mode: 0444, mtime: now(), ino: procIno(suffix)}
	return content, info, true
}

// procGlobalContent builds /proc/cpuinfo and /proc/meminfo from the node's
// declared identity, and /proc/diskstats from its mounted disks. The CPU blocks
// are numbered 0..NumCPU-1; MemTotal is MemBytes rounded down to whole kB, and
// the other memory lines are fixed fractions of it, so the content is stable
// for a node and differs between nodes that declare different values.
func (ip *Interposer) procGlobalContent(node uint32, suffix string) ([]byte, *procFD, bool) {
	var content []byte
	switch suffix {
	case "cpuinfo":
		ncpu, ok := seam.NodeNumCPU()
		if !ok {
			return nil, nil, false
		}
		content = cpuinfoContent(ncpu)
	case "meminfo":
		mem, ok := seam.NodeMemoryBytes()
		if !ok {
			return nil, nil, false
		}
		content = meminfoContent(mem)
	case "diskstats":
		content = ip.diskstatsContent(node)
	default:
		return nil, nil, false
	}
	info := &procFD{size: int64(len(content)), mode: 0444, mtime: now(), ino: procIno(suffix)}
	return content, info, true
}

// procDiskDev is the device number a routed os.Stat reports for a path on a
// mounted disk: the overlay synthesizes syscall.Stat_t without a Dev field, so
// st_dev is zero. /proc/diskstats encodes the same major:minor so a reader that
// maps its store directory by st_dev finds the disk's line.
const procDiskDev uint64 = 0

// procDevMajorMinor splits a Linux device number into its major and minor
// components, matching glibc's dev_t encoding (linux/kdev_t.h).
func procDevMajorMinor(dev uint64) (major, minor uint32) {
	major = uint32((dev & 0x00000000000fff00) >> 8)
	major |= uint32((dev & 0xfffff00000000000) >> 32)
	minor = uint32(dev & 0x00000000000000ff)
	minor |= uint32((dev & 0x00000ffffff00000) >> 12)
	return major, minor
}

// diskstatsContent is /proc/diskstats for the calling node: one kernel-format
// line per disk mounted on it, or an empty file when it has no mount. The
// device major:minor matches the synthetic stat's st_dev, and the counters come
// from the mount's own write and flush counts; the rest are zero.
func (ip *Interposer) diskstatsContent(node uint32) []byte {
	if ip.d == nil {
		return nil
	}
	name := ip.nodeName(node)
	m, err := ip.d.Lookup(name)
	if err != nil {
		return nil
	}
	major, minor := procDevMajorMinor(procDiskDev)
	st := m.diskStats()
	return []byte(fmt.Sprintf("%d %d %s %d %d %d %d %d %d %d %d %d %d %d %d %d %d %d %d %d\n",
		major, minor, diskstatsName(name),
		0, 0, 0, 0, // reads completed, merged, sectors, ms reading
		st.writes, 0, st.sectorsWritten, 0, // writes completed, merged, sectors, ms writing
		0, 0, 0, // I/Os in progress, ms doing I/O, weighted ms
		0, 0, 0, 0, // discards completed, merged, sectors, ms discarding
		st.flushes, 0)) // flushes completed, ms flushing
}

// diskstatsName makes a node name safe as the kernel's device-name field: it
// never contains whitespace, and an empty or dot name falls back to "godes".
func diskstatsName(name string) string {
	if name == "" || name == "." || name == ".." {
		return "godes"
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "godes"
	}
	return b.String()
}

func cpuinfoContent(n int) []byte {
	if n < 1 {
		n = 1
	}
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `processor	: %d
vendor_id	: GoDES
cpu family	: 6
model		: 1
model name	: GoDES virtual CPU
stepping	: 1
microcode	: 0x1
cpu MHz		: 2500.000
cache size	: 8192 KB
physical id	: 0
siblings	: %d
core id		: %d
cpu cores	: %d
apicid		: %d
initial apicid	: %d
fpu		: yes
fpu_exception	: yes
cpuid level	: 13
wp		: yes
flags		: fpu vme de pse tsc msr pae mce cx8 apic sep mtrr pge mca cmov pat pse36 clflush mmx fxsr sse sse2 ss ht syscall nx lm
bugs		:
bogomips	: 5000.00
clflush size	: 64
cache_alignment	: 64
address sizes	: 39 bits physical, 48 bits virtual
power management:

`, i, n, i, n, i, i)
	}
	return []byte(b.String())
}

func meminfoContent(mem int64) []byte {
	total := mem / 1024
	if total < 1 {
		total = 1
	}
	free := total - total/4
	avail := total - total/8
	buffers := total / 64
	cached := total / 8
	active := total / 16
	inactive := total / 32
	return []byte(fmt.Sprintf(`MemTotal:       %d kB
MemFree:        %d kB
MemAvailable:   %d kB
Buffers:        %d kB
Cached:         %d kB
SwapCached:     0 kB
Active:         %d kB
Inactive:       %d kB
Active(anon):   0 kB
Inactive(anon): 0 kB
Active(file):   %d kB
Inactive(file): %d kB
Unevictable:    0 kB
Mlocked:        0 kB
SwapTotal:      0 kB
SwapFree:       0 kB
Zswap:          0 kB
Dirty:          0 kB
Writeback:      0 kB
AnonPages:      0 kB
Mapped:         0 kB
Shmem:          0 kB
KReclaimable:   0 kB
Slab:           0 kB
SReclaimable:   0 kB
SUnreclaim:     0 kB
KernelStack:    0 kB
PageTables:     0 kB
NFS_Unstable:   0 kB
Bounce:         0 kB
WritebackTmp:   0 kB
CommitLimit:    %d kB
Committed_AS:   0 kB
VmallocTotal:   0 kB
VmallocUsed:    0 kB
VmallocChunk:   0 kB
Percpu:         0 kB
HardwareCorrupted: 0 kB
AnonHugePages:  0 kB
ShmemHugePages: 0 kB
ShmemPmdMapped: 0 kB
FileHugePages:  0 kB
FilePmdMapped:  0 kB
CmaTotal:       0 kB
CmaFree:        0 kB
HugePages_Total: 0
HugePages_Free:  0
HugePages_Rsvd:  0
HugePages_Surp:  0
Hugepagesize:   2048 kB
Hugetlb:        0 kB
DirectMap4k:    0 kB
DirectMap2M:    0 kB
`, total, free, avail, buffers, cached, active, inactive, active, inactive, total))
}

// procDirInfo is the stat of /proc/self or /proc/self/fd. kind records which
// listing the descriptor serves; the os readdir hook asks the interposer for it.
func procDirInfo(node uint32, suffix string) *procFD {
	kind := suffix
	if kind == "" {
		kind = "root"
	}
	return &procFD{node: node, kind: kind, mode: fs.ModeDir | 0555, mtime: now(), ino: procIno(suffix)}
}

// procFDInfo is the stat of /proc/self/fd/<n>: a symlink to the descriptor's
// logical name, or absent when the descriptor is not one of this node's open
// VFS files.
func (ip *Interposer) procFDInfo(node uint32, fd int) (*procFD, bool) {
	target, ok := ip.procFDLink(node, fd)
	if !ok {
		return nil, false
	}
	mt := now()
	ip.mu.Lock()
	h := ip.fds[fd]
	ip.mu.Unlock()
	if h != nil && h.m != nil {
		if fi, err := h.m.Stat(h.path); err == nil {
			mt = fi.ModTime.UnixNano()
		}
	}
	return &procFD{size: int64(len(target)), mode: fs.ModeSymlink | 0777, mtime: mt, ino: procIno("fd/" + strconv.Itoa(fd))}, true
}

// procFDLink is the readlink target of /proc/self/fd/<n> for a descriptor the
// interposer opened on this node's mount: "vfs:<node>/<logical path>".
func (ip *Interposer) procFDLink(node uint32, fd int) (string, bool) {
	ip.mu.Lock()
	h := ip.fds[fd]
	ip.mu.Unlock()
	if h == nil || h.proc != nil || h.m == nil || h.m.node != ip.nodeName(node) {
		return "", false
	}
	return "vfs:" + h.m.node + "/" + h.path, true
}

// procDirEntries returns the names in one listing: the root of the synthetic
// view or its fd directory.
func (ip *Interposer) procDirEntries(node uint32, suffix string) []string {
	if suffix != "fd" {
		return []string{"status", "stat", "cmdline", "exe", "fd"}
	}
	nodeName := ip.nodeName(node)
	ip.mu.Lock()
	fds := make([]int, 0, len(ip.fds))
	for fd, h := range ip.fds {
		if h.proc == nil && h.m != nil && h.m.node == nodeName {
			fds = append(fds, fd)
		}
	}
	ip.mu.Unlock()
	sort.Ints(fds)
	names := make([]string, 0, len(fds))
	for _, fd := range fds {
		names = append(names, strconv.Itoa(fd))
	}
	return names
}

// procDirNames serves the os readdir hook for a synthetic directory. It reports
// false for every other descriptor, so a host directory keeps its stock path.
func (ip *Interposer) procDirNames(fd int) ([]string, bool) {
	ip.mu.Lock()
	h := ip.fds[fd]
	ip.mu.Unlock()
	if h == nil || h.proc == nil || h.proc.kind == "" {
		return nil, false
	}
	suffix := h.proc.kind
	if suffix == "root" {
		suffix = ""
	}
	return ip.procDirEntries(h.proc.node, suffix), true
}

// openFDCount is the number of descriptors the interposer will list for the
// node; the status FDSize line uses it as a stable size hint. It counts the
// node's files only, so one node's status does not reveal another's activity.
func (ip *Interposer) openFDCount(node uint32) int {
	nodeName := ip.nodeName(node)
	ip.mu.Lock()
	defer ip.mu.Unlock()
	n := 0
	for _, h := range ip.fds {
		if h.proc == nil && h.m != nil && h.m.node == nodeName {
			n++
		}
	}
	return n
}

func (ip *Interposer) trackProc(fd int, info *procFD) error {
	if !seam.MarkVFSFD(fd, true) {
		_ = syscall.Close(fd)
		return syscall.EMFILE
	}
	ip.mu.Lock()
	ip.fds[fd] = &hookFD{proc: info}
	ip.mu.Unlock()
	return nil
}

func (ip *Interposer) countProcDenied(key string) {
	if key == "" {
		key = "self"
	}
	for _, prefix := range []string{"self/fd/", "pid/fd/"} {
		if strings.HasPrefix(key, prefix) {
			key = prefix[:len(prefix)-1] + "/<n>"
			break
		}
	}
	ip.mu.Lock()
	if len(ip.procDenied) >= 64 {
		key = "other"
	}
	ip.procDenied[key]++
	ip.mu.Unlock()
}

// ProcDenied is the number of /proc paths the synthetic view refused, by
// normalized path below /proc. The record carries it so a run states what the
// system tried to read: "self/exe" for the old denial, "pid/fd/<n>" for another
// simulated pid, "sys/kernel/hostname" for a top-level path.
func (ip *Interposer) ProcDenied() map[string]uint64 {
	ip.mu.Lock()
	defer ip.mu.Unlock()
	out := make(map[string]uint64, len(ip.procDenied))
	for k, v := range ip.procDenied {
		out[k] = v
	}
	return out
}

func procFDNumber(suffix string) (int, bool) {
	rest, ok := strings.CutPrefix(suffix, "fd/")
	if !ok || rest == "" {
		return 0, false
	}
	fd, err := strconv.Atoi(rest)
	if err != nil || fd < 0 {
		return 0, false
	}
	return fd, true
}

func procIno(key string) uint64 {
	h := fnv.New64a()
	_, _ = io.WriteString(h, "proc:"+key)
	return 1<<32 | h.Sum64()&0xffffffff
}

// openProcContent puts the synthetic bytes in a nameless kernel object, so
// reads, seeks and fstat work as on a normal file. The object never touches a
// host file system and its name is never exposed. The descriptor is returned
// bare: package os wraps it in the caller's file, which alone may close it.
func openProcContent(content []byte) (int, error) {
	fd, _, err := newKernelFD(os.TempDir())
	if err != nil {
		return -1, err
	}
	// pwrite leaves the offset at 0, where a read starts.
	if err := fdWriteAt(fd, content, 0); err != nil {
		_ = syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}
