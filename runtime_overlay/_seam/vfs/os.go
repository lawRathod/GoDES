package os

import (
	"internal/filepathlite"
	"math"
	"syscall"
	"time"
	_ "unsafe" // for go:linkname
)

// Package os's half of the simulated disk (runtime/zz_seam_vfs.go). The operation codes match
// package vfs's.
const (
	dstVFSOpOpen      uint32 = 1
	dstVFSOpStat      uint32 = 2
	dstVFSOpLstat     uint32 = 3
	dstVFSOpMkdir     uint32 = 4
	dstVFSOpRemove    uint32 = 5
	dstVFSOpRemoveAll uint32 = 6
	dstVFSOpRename    uint32 = 7
	dstVFSOpChtimes   uint32 = 8
)

//go:linkname dstVFSPath runtime.dstVFSPath
func dstVFSPath(op uint32, name, name2 string, flag int, perm uint32, a int64) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error)

//go:linkname dstVFSProcDirNames runtime.dstVFSProcDirNames
func dstVFSProcDirNames(fd int) ([]string, bool)

// dstVFSOpenFile is OpenFile's routed branch: the handler opens the file on the node's mount and
// returns a descriptor on its kernel object, which becomes an ordinary *File named as the caller
// named it.
func dstVFSOpenFile(name string, flag int, perm FileMode) (*File, bool, error) {
	fd, _, _, _, _, ok, err := dstVFSPath(dstVFSOpOpen, name, "", flag, uint32(perm.Perm()), 0)
	if !ok {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, &PathError{Op: "open", Path: name, Err: err}
	}
	f := newFile(fd, name, kindNoPoll, false)
	f.appendMode = flag&O_APPEND != 0
	return f, true, nil
}

// dstVFSStat is Stat's and Lstat's routed branch: the size, mode and modification time are the
// mount's, and the mirror's symlinks never show.
func dstVFSStat(name string, lstat bool) (FileInfo, bool, error) {
	op, opName := dstVFSOpStat, "stat"
	if lstat {
		op, opName = dstVFSOpLstat, "lstat"
	}
	_, size, mode, mtime, ino, ok, err := dstVFSPath(op, name, "", 0, 0, 0)
	if !ok {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, &PathError{Op: opName, Path: name, Err: err}
	}
	st := &fileStat{name: filepathlite.Base(name), size: size, mode: FileMode(mode), modTime: time.Unix(0, mtime)}
	kind := uint32(syscall.S_IFREG)
	if FileMode(mode).IsDir() {
		kind = syscall.S_IFDIR
	}
	ts := syscall.NsecToTimespec(mtime)
	st.sys = syscall.Stat_t{Ino: ino, Nlink: 1, Mode: kind | uint32(FileMode(mode).Perm()), Size: size,
		Blksize: 4096, Blocks: (size + 511) / 512, Atim: ts, Mtim: ts, Ctim: ts}
	return st, true, nil
}

// dstVFSOp is the routed branch of Mkdir, Remove, RemoveAll and Rename. The caller wraps err.
func dstVFSOp(op uint32, name, name2 string, perm FileMode) (bool, error) {
	_, _, _, _, _, ok, err := dstVFSPath(op, name, name2, 0, uint32(perm.Perm()), 0)
	return ok, err
}

// dstVFSChtimes is Chtimes's routed branch. A zero mtime is passed as math.MinInt64, "leave it".
func dstVFSChtimes(name string, mtime time.Time) (bool, error) {
	a := int64(math.MinInt64)
	if !mtime.IsZero() {
		a = mtime.UnixNano()
	}
	_, _, _, _, _, ok, err := dstVFSPath(dstVFSOpChtimes, name, "", 0, 0, a)
	return ok, err
}

//go:linkname dstVFSReadlinkPath runtime.dstVFSReadlink
func dstVFSReadlinkPath(name string) (target string, handled bool, err error)

// dstVFSReadlink is readlink's routed branch: a simulated link answers from the interposer, and
// any other path keeps the stock syscall. A handler error is wrapped like os.readlink's own.
func dstVFSReadlink(name string) (string, bool, error) {
	target, ok, err := dstVFSReadlinkPath(name)
	if !ok {
		return "", false, nil
	}
	if err != nil {
		return "", true, &PathError{Op: "readlink", Path: name, Err: err}
	}
	return target, true, nil
}
