package vfs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lawRathod/GoDES/internal/seam"
)

// The operation codes the runtime overlay passes (runtime_overlay/_seam/vfs). Path operations
// come from package os, descriptor operations from internal/poll and syscall.
const (
	opOpen      uint32 = 1
	opStat      uint32 = 2
	opLstat     uint32 = 3
	opMkdir     uint32 = 4
	opRemove    uint32 = 5
	opRemoveAll uint32 = 6
	opRename    uint32 = 7
	opChtimes   uint32 = 8
	opStatfs    uint32 = 9  // syscall.Statfs and x/sys unix.Statfs
	opAccess    uint32 = 10 // perm is the access mode
	opChmod     uint32 = 11 // perm is the mode
	opTruncPath uint32 = 12 // syscall.Truncate (os.Truncate); a is the size
	opChdir     uint32 = 13
	opChown     uint32 = 14 // flag 1 is lchown
	opLink      uint32 = 15 // name is the old path, name2 the new; flag 1 is symlink

	opWrite    uint32 = 16 // a is the offset, or -1 for the descriptor's own
	opPwrite   uint32 = 17
	opTruncate uint32 = 18 // a is the size
	opSync     uint32 = 19 // fsync and fdatasync
	opFstat    uint32 = 20
	opClose    uint32 = 21
	opFstatfs  uint32 = 22 // syscall.Fstatfs and x/sys unix.Fstatfs
)

// chtimesOmit is the a value os.Chtimes passes for a zero mtime.
const chtimesOmit = math.MinInt64

var pathOpNames = map[uint32]string{
	opOpen: "open", opStat: "stat", opLstat: "lstat", opMkdir: "mkdir", opRemove: "remove",
	opRemoveAll: "removeall", opRename: "rename", opChtimes: "chtimes", opStatfs: "statfs",
	opAccess: "access", opChmod: "chmod", opTruncPath: "truncate", opChdir: "chdir",
	opChown: "chown", opLink: "link",
}

// refusedName is the record name of a call the mount refuses: chown and lchown, link and
// symlink, chdir.
func refusedName(op uint32, flag int) string {
	switch {
	case op == opChown && flag == 1:
		return "lchown"
	case op == opLink && flag == 1:
		return "symlink"
	}
	return pathOpNames[op]
}

// The file system a mount reports to statfs(2). The values are fixed, so a system that sizes
// itself from its disk (CockroachDB's ballast is 1% of the total, capped at 1 GiB) decides the
// same way on every host; free space and free inodes follow the mount's own contents.
const (
	statfsMagic = 0xef53 // EXT4_SUPER_MAGIC: the common Linux data disk
	statfsBytes = 128 << 30
	statfsFiles = 8 << 20
)

// ErrOtherNode is wrapped by the error a goroutine gets for a path under another node's mount.
var ErrOtherNode = errors.New("vfs: path is on another node's mount")

// ErrNoSeam is returned by [Install] in a build without the runtime overlay's vfs seam.
var ErrNoSeam = errors.New("vfs: this build has no vfs seam: run with the overlay and -tags dstseam")

// NodeError is the error for a path under another node's mount. It wraps [ErrOtherNode].
type NodeError struct {
	Path   string // the path as the caller named it
	Owner  string // the node whose mount holds it
	Caller string // the calling goroutine's node; "" is the unlabelled harness
}

func (e *NodeError) Error() string {
	caller := fmt.Sprintf("node %q", e.Caller)
	if e.Caller == "" {
		caller = "the unlabelled harness (no node)"
	}
	return fmt.Sprintf("vfs: %s is on node %q's mount; %s may not use another node's disk", e.Path, e.Owner, caller)
}

func (e *NodeError) Unwrap() error { return ErrOtherNode }

// Interposer routes the calls a bubble's goroutines make on paths under a node's mount root
// ([Mount.Dir]: the host scratch directory, or the logical name of a disk made with
// [NewAtLogical]) to that node's mount. The calling goroutine's node, which the runtime
// stamps on every goroutine a node started, must own the mount: a path under another node's
// mount fails with a [NodeError]. `/proc/self/*`, `/proc/<the node's simulated pid>/*`,
// `/proc/cpuinfo`, `/proc/meminfo` and `/proc/diskstats` answer from the synthetic view (see
// proc.go), even when the node mounted nothing; every other path under /proc is denied and
// counted, so the host's view cannot leak through package os. A path under no mount reaches the
// host unchanged and is counted as a bypass.
//
// Routed: os.OpenFile (and Open, Create, ReadFile, WriteFile, CreateTemp), os.Stat and Lstat,
// (*os.File).Stat, os.Mkdir (and MkdirAll, MkdirTemp), os.Remove, os.RemoveAll, os.Rename,
// os.Chtimes and os.Readlink (EINVAL on a mount, which keeps no links; the synthetic /proc
// links answer); syscall.Chmod, Truncate, Access and Statfs, which os.Chmod and os.Truncate
// reach, and x/sys unix.Statfs; on a descriptor it opened, syscall.Fsync and Fdatasync
// (os.File.Sync included) commit the file or the directory, os.File's Write, WriteAt and
// Truncate are journaled first, syscall.Fstatfs and unix.Fstatfs answer like Statfs, and Close
// forgets it. Refused with EPERM and counted ([Interposer.Refused]): syscall.Chown, Lchown,
// Link, Symlink and Chdir on a mount path, since the mount keeps no owners or links and the
// process's working directory cannot move to a name the host lacks. Not routed: reads (the
// descriptor reads the kernel object directly, and bbolt's mmap reads are neither charged nor
// faulted), writes that bypass internal/poll (raw syscall.Write, writev, copy_file_range, a
// writable mmap), the *at variants called directly, (*os.File).Chmod and Chown, and x/sys path
// calls other than Statfs. Directory entries read through a routed directory descriptor report
// files as symlinks, the scratch mirror's own type.
//
// Outside a bubble nothing is routed: a host path under a scratch directory reaches the live
// bytes through the mirror, and a logical name does not exist on the host.
type Interposer struct {
	d        *Disk
	nodeName func(uint32) string

	mu         sync.Mutex
	fds        map[int]*hookFD
	bypass     map[string]uint64
	refused    map[string]uint64
	procDenied map[string]uint64
}

// hookFD is a descriptor the interposer opened.
type hookFD struct {
	m      *Mount
	n      *inode // nil for a directory
	dirID  uint64 // the directory, for a directory descriptor
	path   string // logical path at open: the Faults hooks' path
	gen    uint64
	append bool
	proc   *procFD // a synthetic /proc descriptor; m and n are nil
	// sink receives the writes on a descriptor the process already held when [Interposer.Sink]
	// adopted it; m, n and proc are nil.
	sink func(node uint32, p []byte)
}

var active atomic.Pointer[Interposer]

// Install routes the bubble's os calls to d's mounts until Uninstall. nodeName maps the
// runtime's node index to a node name; nil uses the seam's node table (the names env.Node and
// runner.WithNode register). One interposer can be installed at a time. In a build without the
// overlay it returns ErrNoSeam.
func Install(d *Disk, nodeName func(index uint32) string) (*Interposer, error) {
	if nodeName == nil {
		nodeName = seam.NodeNameAt
	}
	ip := &Interposer{d: d, nodeName: nodeName, fds: map[int]*hookFD{}, bypass: map[string]uint64{}, refused: map[string]uint64{}, procDenied: map[string]uint64{}}
	if !active.CompareAndSwap(nil, ip) {
		return nil, errors.New("vfs: an interposer is already installed")
	}
	if !seam.RegisterVFS(ip.call) {
		active.Store(nil)
		return nil, ErrNoSeam
	}
	seam.RegisterVFSProcDir(ip.procDirNames)
	seam.RegisterVFSReadlink(ip.readlink)
	return ip, nil
}

// Uninstall stops routing. Descriptors it opened stay open, as plain descriptors on the kernel
// objects.
func (ip *Interposer) Uninstall() {
	if active.Load() != ip {
		return
	}
	seam.RegisterVFS(nil)
	seam.RegisterVFSProcDir(nil)
	seam.RegisterVFSReadlink(nil)
	ip.mu.Lock()
	ip.fds = map[int]*hookFD{}
	ip.mu.Unlock()
	active.Store(nil)
}

// Bypass is the number of routed calls, by operation name, whose path was under no mount.
func (ip *Interposer) Bypass() map[string]uint64 {
	ip.mu.Lock()
	defer ip.mu.Unlock()
	out := make(map[string]uint64, len(ip.bypass))
	for k, v := range ip.bypass {
		out[k] = v
	}
	return out
}

// BypassTotal is the sum of Bypass.
func (ip *Interposer) BypassTotal() uint64 {
	var n uint64
	for _, v := range ip.Bypass() {
		n += v
	}
	return n
}

// HookedPath names the file an installed interposer opened as fd: "vfs:<node>/<logical path>",
// as named at open. A file-cost model keys on it, since /proc/self/fd names the kernel object,
// not the file; the name carries no host path, so it is the same in every process.
func HookedPath(fd int) (string, bool) {
	ip := active.Load()
	if ip == nil {
		return "", false
	}
	ip.mu.Lock()
	h := ip.fds[fd]
	ip.mu.Unlock()
	if h == nil || h.proc != nil || h.m == nil {
		return "", false
	}
	return "vfs:" + h.m.node + "/" + h.path, true
}

// call is the handler the runtime overlay invokes. handled=false sends the call down its stock
// path. r is the new descriptor for open and the byte count for a write it performed itself.
func (ip *Interposer) call(op, node uint32, fd int, name, name2 string, flag int, perm uint32, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	r = -1
	if op >= opWrite {
		return ip.fdOp(op, node, fd, a, p)
	}
	if op == opOpen || op == opStat || op == opLstat {
		if abs, ok := ip.abs(name); ok {
			suffix, view, key := ip.procPath(node, abs)
			switch view {
			case procSelf:
				return ip.procOp(node, op, suffix, flag, perm)
			case procGlobal:
				return ip.procGlobalOp(node, op, suffix, flag, perm)
			case procDenied:
				ip.countProcDenied(key)
				return -1, 0, 0, 0, 0, true, syscall.ENOENT
			}
			if abs == ip.exePath(node) {
				return ip.exeOp(node, op, flag, perm)
			}
		}
	}
	if op == opLink {
		// A mount keeps no links: a hard link would need a second name for one inode in both
		// namespaces, and a symlink a third entry kind. The call is refused and counted rather
		// than left to the host, where the logical name does not exist. A symlink's old name is
		// its target text, not a path the call resolves.
		m2, _, err := ip.resolve(node, name2)
		if err != nil {
			return r, 0, 0, 0, 0, true, err
		}
		var m1 *Mount
		if flag != 1 {
			if m1, _, err = ip.resolve(node, name); err != nil {
				return r, 0, 0, 0, 0, true, err
			}
		}
		switch {
		case m1 == nil && m2 == nil:
			ip.countBypass(refusedName(op, flag))
			return r, 0, 0, 0, 0, false, nil
		case flag != 1 && m1 != m2:
			return r, 0, 0, 0, 0, true, syscall.EXDEV
		}
		ip.countRefused(refusedName(op, flag))
		return r, 0, 0, 0, 0, true, syscall.EPERM
	}
	m, lp, err := ip.resolve(node, name)
	if err != nil {
		return r, 0, 0, 0, 0, true, err
	}
	if op == opRename {
		m2, lp2, err := ip.resolve(node, name2)
		switch {
		case err != nil:
			return r, 0, 0, 0, 0, true, err
		case m == nil && m2 == nil:
			ip.countBypass(pathOpNames[op])
			return r, 0, 0, 0, 0, false, nil
		case m != m2:
			return r, 0, 0, 0, 0, true, syscall.EXDEV
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return r, 0, 0, 0, 0, true, bare(m.rename(lp, lp2, false))
	}
	if m == nil {
		ip.countBypass(refusedName(op, flag))
		return r, 0, 0, 0, 0, false, nil
	}
	switch op {
	case opStatfs:
		if _, err = m.Stat(lp); err != nil {
			return r, 0, 0, 0, 0, true, bare(err)
		}
		return statfsAnswer(m)
	case opAccess:
		var fi FileInfo
		if fi, err = m.Stat(lp); err == nil {
			// The node owns every file on its mount, so the owner bits decide.
			if want := fs.FileMode(perm & 7); (fi.Mode.Perm()>>6)&want != want {
				err = syscall.EACCES
			}
		}
	case opChmod:
		err = m.Chmod(lp, fs.FileMode(perm))
	case opTruncPath:
		err = m.Truncate(lp, a)
	case opChdir, opChown:
		// chdir would move the whole process's working directory to a name the host does not
		// have, and the mount keeps no owners.
		ip.countRefused(refusedName(op, flag))
		err = syscall.EPERM
	case opOpen:
		r, err = ip.open(m, lp, flag, fs.FileMode(perm))
	case opStat, opLstat:
		var fi FileInfo
		fi, err = m.Stat(lp)
		if err == nil {
			return r, fi.Size, uint32(fi.Mode), fi.ModTime.UnixNano(), fi.ino, true, nil
		}
	case opMkdir:
		if cleanDir(lp) == "." {
			err = syscall.EEXIST
		} else {
			err = m.Mkdir(lp, fs.FileMode(perm))
		}
	case opRemove:
		if cleanDir(lp) == "." {
			err = syscall.EBUSY
		} else {
			err = m.Remove(lp)
		}
	case opRemoveAll:
		err = m.RemoveAll(lp)
	case opChtimes:
		t := time.Time{}
		if a != chtimesOmit {
			t = time.Unix(0, a)
		}
		err = m.Chtimes(lp, t)
	}
	return r, 0, 0, 0, 0, true, bare(err)
}

func (ip *Interposer) countBypass(name string) {
	ip.mu.Lock()
	ip.bypass[name]++
	ip.mu.Unlock()
}

func (ip *Interposer) countRefused(name string) {
	ip.mu.Lock()
	ip.refused[name]++
	ip.mu.Unlock()
}

// Refused is the number of calls, by operation name, that a mount refused with EPERM because
// it does not model them: chown, lchown, link, symlink and chdir on a path under a mount.
func (ip *Interposer) Refused() map[string]uint64 {
	ip.mu.Lock()
	defer ip.mu.Unlock()
	return maps.Clone(ip.refused)
}

// statfsAnswer is statfs(2) for m in the overlay's encoding: r total inodes, size total bytes,
// mtime used bytes, ino used inodes, mode the file system magic.
func statfsAnswer(m *Mount) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	used, files := m.usage()
	return statfsFiles, statfsBytes, statfsMagic, used, files, true, nil
}

// bare strips the logical-path wrapper the mount puts on an error: the os hook wraps it again
// with the caller's own path.
func bare(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

// abs makes name absolute without consulting a mount.
// readlink answers the synthetic /proc links: a node's exe is its stable
// executable path, and /proc/self/fd/<n> names the descriptor's logical target.
// A descriptor the interposer does not own keeps the host's answer, so the net
// seam's own /proc/self/fd lookup for a socket still works. Every other link
// under /proc is denied and counted, like an open.
func (ip *Interposer) readlink(node uint32, name string) (string, bool, error) {
	abs, ok := ip.abs(name)
	if !ok {
		return "", false, nil
	}
	suffix, view, key := ip.procPath(node, abs)
	switch view {
	case procSelf:
		if suffix == "exe" {
			return ip.exePath(node), true, nil
		}
		if fd, ok := procFDNumber(suffix); ok {
			if target, ok := ip.procFDLink(node, fd); ok {
				return target, true, nil
			}
			return "", false, nil
		}
		ip.countProcDenied("self/" + suffix)
		return "", true, syscall.ENOENT
	case procDenied:
		ip.countProcDenied(key)
		return "", true, syscall.ENOENT
	}
	// A mount keeps no links, so readlink of any name on it is EINVAL, or the stat's error.
	m, lp, err := ip.resolve(node, name)
	switch {
	case err != nil:
		return "", true, err
	case m == nil:
		return "", false, nil
	}
	if _, err := m.Stat(lp); err != nil {
		return "", true, bare(err)
	}
	return "", true, syscall.EINVAL
}

func (ip *Interposer) abs(name string) (string, bool) {
	if filepath.IsAbs(name) {
		return filepath.Clean(name), true
	}
	wd, err := syscall.Getwd()
	if err != nil {
		return "", false
	}
	return filepath.Clean(filepath.Join(wd, name)), true
}

// resolve maps name to a mount and a logical path. A nil mount with a nil error is a path under
// no mount.
func (ip *Interposer) resolve(node uint32, name string) (*Mount, string, error) {
	abs, ok := ip.abs(name)
	if !ok {
		return nil, "", nil
	}
	for _, m := range ip.d.list() {
		var rel string
		switch {
		case abs == m.at:
			rel = "."
		case strings.HasPrefix(abs, m.at+string(filepath.Separator)):
			rel = filepath.ToSlash(abs[len(m.at)+1:])
		default:
			continue
		}
		if caller := ip.nodeName(node); caller != m.node {
			return nil, "", &NodeError{Path: name, Owner: m.node, Caller: caller}
		}
		return m, rel, nil
	}
	return nil, "", nil
}

// open opens a file or a directory for package os and tracks the descriptor.
func (ip *Interposer) open(m *Mount, lp string, flag int, perm fs.FileMode) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return -1, err
	}
	p := cleanDir(lp)
	if e, err := m.lookup(p, false); err == nil && e.dir {
		switch {
		case flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
			return -1, syscall.EEXIST
		case flag&(os.O_WRONLY|os.O_RDWR) != 0:
			return -1, syscall.EISDIR
		}
		fd, err := openHostDir(m.host(p))
		if err != nil {
			return -1, err
		}
		return fd, ip.track(fd, &hookFD{m: m, dirID: e.id, path: p, gen: m.gen})
	}
	n, p, err := m.lookupOrCreate(p, flag, perm, false)
	if err != nil {
		return -1, bare(err)
	}
	fd, err := reopenFD(n.f, flag&(os.O_RDONLY|os.O_WRONLY|os.O_RDWR|os.O_APPEND))
	if err != nil {
		return -1, err
	}
	return fd, ip.track(fd, &hookFD{m: m, n: n, path: p, gen: m.gen, append: flag&os.O_APPEND != 0})
}

func (ip *Interposer) track(fd int, h *hookFD) error {
	if !seam.MarkVFSFD(fd, true) {
		_ = syscall.Close(fd)
		return syscall.EMFILE // past the runtime's descriptor table
	}
	ip.mu.Lock()
	ip.fds[fd] = h
	ip.mu.Unlock()
	return nil
}

// Sink routes writes on fd, a descriptor the process already holds, to write instead of the
// kernel object: os.File's Write and WriteAt reach write with the calling goroutine's node
// index and report the whole buffer written. p is the caller's buffer, so write must copy what it keeps.
// Sync and Truncate succeed without effect; Stat and reads stay on the kernel object.
// Close forgets the descriptor. It returns ErrNoSeam when the descriptor cannot be marked (a stock build).
func (ip *Interposer) Sink(fd int, write func(node uint32, p []byte)) error {
	if fd < 0 {
		return fmt.Errorf("vfs: sink on invalid descriptor %d", fd)
	}
	if write == nil {
		return errors.New("vfs: sink with a nil write")
	}
	// The check and the mark share the lock so two adoptions of one descriptor cannot both
	// succeed, and a descriptor the interposer opened is never silently redirected.
	ip.mu.Lock()
	defer ip.mu.Unlock()
	if ip.fds[fd] != nil {
		return fmt.Errorf("vfs: descriptor %d is already routed", fd)
	}
	if !seam.MarkVFSFD(fd, true) {
		// Unlike track, the descriptor is the caller's, so it stays open.
		return ErrNoSeam
	}
	ip.fds[fd] = &hookFD{sink: write}
	return nil
}

// fdOp handles a call on a descriptor the runtime marked as one of ours. node is the calling
// goroutine's node index, which a sink descriptor passes on to its callback.
func (ip *Interposer) fdOp(op, node uint32, fd int, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	r = -1
	ip.mu.Lock()
	h := ip.fds[fd]
	if op == opClose {
		delete(ip.fds, fd)
		seam.MarkVFSFD(fd, false)
	}
	ip.mu.Unlock()
	if h == nil || op == opClose {
		return r, 0, 0, 0, 0, false, nil
	}
	if op == opFstatfs && h.m != nil {
		// The same fixed file system as statfs on the path. Pebble asks this of every file it
		// opens (sync_file_range is allowed on ext4 and XFS), and the descriptor's own kernel
		// object is a memfd, or a host file when memfd_create is unavailable.
		return statfsAnswer(h.m)
	}
	// A sink has no mount, so it is answered before h.m is used. Its writes never reach the
	// kernel object; a sync or truncate of a stream that was never written has nothing to do,
	// and a stat describes the kernel object truthfully, so it takes the stock path.
	if h.sink != nil {
		switch op {
		case opWrite, opPwrite:
			h.sink(node, p)
			return len(p), 0, 0, 0, 0, true, nil
		case opTruncate, opSync:
			return r, 0, 0, 0, 0, true, nil
		}
		return r, 0, 0, 0, 0, false, nil
	}
	if h.proc != nil {
		switch op {
		case opFstat:
			return r, h.proc.size, uint32(h.proc.mode), h.proc.mtime, h.proc.ino, true, nil
		case opWrite, opPwrite, opTruncate, opSync:
			return r, 0, 0, 0, 0, true, syscall.EBADF
		}
		return r, 0, 0, 0, 0, false, nil
	}
	m := h.m
	m.mu.Lock()
	defer m.mu.Unlock()
	// A descriptor from before a crash refers to a kernel object the mount no longer owns:
	// its writes and stats reach that object, and its syncs fail.
	stale := h.gen != m.gen || m.down || m.crashed.Load()
	if h.n == nil {
		d := m.dirs[h.dirID]
		switch {
		case op == opSync && (stale || d == nil):
			return r, 0, 0, 0, 0, true, syscall.EIO
		case op == opSync:
			if m.frozen.Load() {
				m.noteFlush()
				return r, 0, 0, 0, 0, true, nil
			}
			if m.faults.LoseDirSync == nil || !m.faults.LoseDirSync(h.path) {
				d.dur = maps.Clone(d.live)
			}
			m.noteFlush()
			return r, 0, 0, 0, 0, true, nil
		case op == opFstat && !stale && d != nil:
			return r, 0, uint32(fs.ModeDir | d.perm), d.mtime, d.id, true, nil
		}
		return r, 0, 0, 0, 0, false, nil
	}
	n := h.n
	switch op {
	case opWrite, opPwrite:
		if stale {
			return r, 0, 0, 0, 0, false, nil
		}
		if m.faults.NoSpace != nil && m.faults.NoSpace(h.path) {
			return r, 0, 0, 0, 0, true, syscall.ENOSPC
		}
		off := a
		if op == opWrite {
			if h.append {
				off, err = n.size()
			} else {
				off, err = fdSeek(fd, 0, io.SeekCurrent)
			}
			if err != nil {
				return r, 0, 0, 0, 0, true, err
			}
		}
		if err := n.journal(off, off+int64(len(p))); err != nil {
			return r, 0, 0, 0, 0, true, err
		}
		n.mtime = now()
		keep := len(p)
		if t := m.faults.Tear; t != nil && !n.snapshot {
			if k := t(h.path, off, len(p)); k >= 0 && k < keep {
				keep = k
			}
		}
		if keep == len(p) {
			m.noteWrite(len(p))
			return r, 0, 0, 0, 0, false, nil // the stock write runs, now journaled
		}
		if err := fdWriteAt(fd, p[:keep], off); err != nil {
			return r, 0, 0, 0, 0, true, err
		}
		if op == opWrite && !h.append {
			if _, err := fdSeek(fd, off+int64(len(p)), io.SeekStart); err != nil {
				return r, 0, 0, 0, 0, true, err
			}
		}
		m.noteWrite(keep)
		return len(p), 0, 0, 0, 0, true, nil
	case opTruncate:
		if stale {
			return r, 0, 0, 0, 0, false, nil
		}
		n.mtime = now()
		return r, 0, 0, 0, 0, true, n.truncate(a)
	case opSync:
		if stale {
			return r, 0, 0, 0, 0, true, syscall.EIO
		}
		return r, 0, 0, 0, 0, true, m.syncInode(n, h.path)
	case opFstat:
		if stale {
			return r, 0, 0, 0, 0, false, nil
		}
		fi, err := m.statInode(h.path, n)
		if err != nil {
			return r, 0, 0, 0, 0, true, err
		}
		return r, fi.Size, uint32(fi.Mode), fi.ModTime.UnixNano(), fi.ino, true, nil
	}
	return r, 0, 0, 0, 0, false, nil
}
