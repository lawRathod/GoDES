package vfs

import (
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/lawRathod/GoDES/internal/seam"
)

// The synthetic /proc view. A bubble's os.OpenFile, os.Stat and os.Lstat on
// /proc/self/* (and /proc/<the calling node's simulated pid>/*) answer from
// the node's identity and the interposer's open VFS descriptors. Anything else
// under that prefix is ENOENT and counted in the record, so a service cannot
// read the host's /proc through package os. Reads the runtime makes directly
// (auxv, cgroup, mountinfo) never enter package os and keep running on the
// host.
//
// The set is deliberately small: status, stat and cmdline are files; fd is a
// directory whose entries are the node's open VFS descriptors. exe is not
// synthesized (it would be the host binary) and is counted as denied.

// procFD is a descriptor the interposer opened for a synthetic /proc file or
// directory. dir is the host directory behind an fd listing; it is removed when
// the descriptor closes.
type procFD struct {
	size  int64
	mode  fs.FileMode
	mtime int64
	ino   uint64
}

// procDirCache is one node's materialised listing. Opening /proc/self/fd
// repeatedly reuses the directory while the descriptor set is unchanged, so
// the host syscall count does not depend on how often a metrics collector
// reads it (and therefore does not vary between toolchains).
type procDirCache struct {
	dir string
	sig string
}

var procDirSeq atomic.Uint64

// procPath resolves abs to the /proc view suffix for node: "status", "fd",
// "fd/3", and so on. handled reports that the path is a /proc/self view or a
// numeric /proc/<pid> directory; own says whether it belongs to the calling
// node. All other numeric pids are denied: a library that readlinks
// /proc/self (package os's Readlink is not hooked) gets the host pid, and must
// not then read the host process's /proc entry. Non-numeric paths such as
// /proc/cpuinfo are left to the host.
func (ip *Interposer) procPath(node uint32, abs string) (suffix string, own, handled bool) {
	if abs == "/proc/self" {
		return "", true, true
	}
	if strings.HasPrefix(abs, "/proc/self/") {
		return strings.TrimPrefix(abs, "/proc/self/"), true, true
	}
	rest, found := strings.CutPrefix(abs, "/proc/")
	if !found {
		return "", false, false
	}
	seg, tail, hasTail := strings.Cut(rest, "/")
	pid, err := strconv.Atoi(seg)
	if err != nil || pid <= 0 {
		return "", false, false
	}
	want, _, _, _, _, _, _, _, ok := seam.NodeSyscallValues(node)
	if !ok || pid != want {
		return tail, false, true
	}
	if !hasTail {
		return "", true, true
	}
	return tail, true, true
}

// procOp answers one open, stat or lstat on the synthetic view.
func (ip *Interposer) procOp(node uint32, op uint32, suffix string, flag int, perm uint32) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	r = -1
	if op == opOpen {
		if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
			return r, 0, 0, 0, 0, true, syscall.EACCES
		}
		if suffix == "" || suffix == "fd" {
			fd, info, err := ip.openProcDir(node, suffix)
			if err != nil {
				return r, 0, 0, 0, 0, true, err
			}
			if err := ip.trackProc(fd, info); err != nil {
				return r, 0, 0, 0, 0, true, err
			}
			return fd, 0, 0, 0, 0, true, nil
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
	if suffix == "" || suffix == "fd" {
		info := procDirInfo(suffix)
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
		content = []byte(fmt.Sprintf("%d (godes) R %d 0 0 0 0 0 0 0 0 0 0 0 0 0 0 20 0 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", pid, ppid))
	case "cmdline":
		content = []byte("godes\x00")
		if name != "" {
			content = append(content, []byte(name+"\x00")...)
		}
	case "exe", "maps", "mounts", "mountinfo", "cgroup", "environ", "auxv", "mem":
		return nil, nil, false
	default:
		return nil, nil, false
	}
	info := &procFD{size: int64(len(content)), mode: 0444, mtime: now(), ino: procIno(suffix)}
	return content, info, true
}

// procDirInfo is the stat of /proc/self or /proc/self/fd.
func procDirInfo(suffix string) *procFD {
	return &procFD{mode: fs.ModeDir | 0555, mtime: now(), ino: procIno(suffix)}
}

// procFDInfo is the stat of /proc/self/fd/<n>: a symlink to the descriptor's
// logical name, or absent when the descriptor is not one of this node's open
// VFS files.
func (ip *Interposer) procFDInfo(node uint32, fd int) (*procFD, bool) {
	ip.mu.Lock()
	h := ip.fds[fd]
	ip.mu.Unlock()
	if h == nil || h.proc != nil || h.m == nil || h.m.node != ip.nodeName(node) {
		return nil, false
	}
	target := "vfs:" + h.m.node + "/" + h.path
	mt := now()
	if fi, err := h.m.Stat(h.path); err == nil {
		mt = fi.ModTime.UnixNano()
	}
	return &procFD{size: int64(len(target)), mode: fs.ModeSymlink | 0777, mtime: mt, ino: procIno("fd/" + strconv.Itoa(fd))}, true
}

// procDirEntries returns the signature and the symlinks of one listing, for
// the root of the synthetic view or its fd directory.
func (ip *Interposer) procDirEntries(node uint32, suffix string) (string, [][2]string) {
	if suffix != "fd" {
		return "root", [][2]string{
			{"status", "proc:status"},
			{"stat", "proc:stat"},
			{"cmdline", "proc:cmdline"},
			{"fd", "proc:fd"},
		}
	}
	nodeName := ip.nodeName(node)
	type openFD struct {
		fd   int
		path string
	}
	ip.mu.Lock()
	fds := make([]openFD, 0, len(ip.fds))
	for fd, h := range ip.fds {
		if h.proc == nil && h.m != nil && h.m.node == nodeName {
			fds = append(fds, openFD{fd, h.path})
		}
	}
	ip.mu.Unlock()
	sort.Slice(fds, func(i, j int) bool { return fds[i].fd < fds[j].fd })
	var sig strings.Builder
	entries := make([][2]string, 0, len(fds))
	for _, f := range fds {
		fmt.Fprintf(&sig, "%d:%s;", f.fd, f.path)
		entries = append(entries, [2]string{strconv.Itoa(f.fd), "vfs:" + nodeName + "/" + f.path})
	}
	return sig.String(), entries
}

// openProcDir materializes the directory listing for /proc/self ("") or
// /proc/self/fd. A guest directory must exist on the host for getdents; its
// entries are symlinks whose targets are the logical vfs names, so even a
// caller that follows one cannot read a host path. The directory is cached per
// node and suffix, and rebuilt only when the descriptor set changes; Uninstall
// removes the cache.
func (ip *Interposer) openProcDir(node uint32, suffix string) (int, *procFD, error) {
	sig, entries := ip.procDirEntries(node, suffix)
	ip.mu.Lock()
	if bySuffix := ip.procDirs[node]; bySuffix != nil {
		if cache := bySuffix[suffix]; cache != nil && cache.sig == sig {
			dir := cache.dir
			ip.mu.Unlock()
			fd, err := openHostDir(dir)
			if err != nil {
				return -1, nil, err
			}
			return fd, procDirInfo(suffix), nil
		}
	}
	ip.mu.Unlock()
	dir, err := makeProcDir()
	if err != nil {
		return -1, nil, err
	}
	for _, e := range entries {
		if err := syscall.Symlink(e[1], filepath.Join(dir, e[0])); err != nil {
			_ = hostRemoveAll(dir)
			return -1, nil, err
		}
	}
	fd, err := openHostDir(dir)
	if err != nil {
		_ = hostRemoveAll(dir)
		return -1, nil, err
	}
	ip.mu.Lock()
	bySuffix := ip.procDirs[node]
	if bySuffix == nil {
		bySuffix = map[string]*procDirCache{}
		ip.procDirs[node] = bySuffix
	}
	old := bySuffix[suffix]
	bySuffix[suffix] = &procDirCache{dir: dir, sig: sig}
	ip.mu.Unlock()
	if old != nil {
		_ = hostRemoveAll(old.dir)
	}
	return fd, procDirInfo(suffix), nil
}

// makeProcDir makes a fresh host directory for one listing. The name is never
// exposed: the descriptor is named /proc/self/fd by the caller. If a stale
// directory from another process has the same counter, try the next one.
func makeProcDir() (string, error) {
	base := os.TempDir()
	for i := 0; i < 256; i++ {
		dir := filepath.Join(base, "godes-proc-"+strconv.FormatUint(procDirSeq.Add(1), 10))
		err := syscall.Mkdir(dir, 0o700)
		if err == nil {
			return dir, nil
		}
		if err != syscall.EEXIST {
			return "", err
		}
	}
	return "", syscall.EEXIST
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

// ProcDenied is the number of unknown /proc/self paths by normalized suffix.
// The record carries it so a run states what the system tried to read.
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
// host file system and its name is never exposed.
func openProcContent(content []byte) (int, error) {
	f, err := newKernelFile(os.TempDir())
	if err != nil {
		return -1, err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return -1, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return -1, err
	}
	return int(f.Fd()), nil
}
