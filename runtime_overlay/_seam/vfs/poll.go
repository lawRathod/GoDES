package poll

import (
	"syscall"
	_ "unsafe" // for go:linkname
)

// internal/poll's half of the simulated disk (runtime/zz_seam_vfs.go): the descriptor
// operations package os reaches through an FD. The operation codes match package vfs's.
const (
	dstVFSOpWrite    uint32 = 16
	dstVFSOpPwrite   uint32 = 17
	dstVFSOpTruncate uint32 = 18
	dstVFSOpFstat    uint32 = 20
	dstVFSOpClose    uint32 = 21
)

//go:linkname dstVFSFd runtime.dstVFSFd
func dstVFSFd(op uint32, fd int, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error)

// dstVFSWrite journals a write before it reaches the kernel object. handled is true only when
// the handler wrote itself (a torn write) or failed; otherwise the stock write runs.
func dstVFSWrite(op uint32, fd int, off int64, p []byte) (int, bool, error) {
	n, _, _, _, _, ok, err := dstVFSFd(op, fd, off, p)
	return n, ok, err
}

// dstVFSTruncate journals a shrinking truncate and applies it.
func dstVFSTruncate(fd int, size int64) (bool, error) {
	_, _, _, _, _, ok, err := dstVFSFd(dstVFSOpTruncate, fd, size, nil)
	return ok, err
}

// dstVFSFstat fills s with the mount's view of fd: virtual size, mode and modification time.
func dstVFSFstat(fd int, s *syscall.Stat_t) (bool, error) {
	_, size, mode, mtime, ino, ok, err := dstVFSFd(dstVFSOpFstat, fd, 0, nil)
	if !ok || err != nil {
		return ok, err
	}
	// mode is an io/fs FileMode: ModeDir is bit 31, the permission bits are the low nine.
	kind := uint32(syscall.S_IFREG)
	if mode&(1<<31) != 0 {
		kind = syscall.S_IFDIR
	}
	ts := syscall.NsecToTimespec(mtime)
	*s = syscall.Stat_t{Ino: ino, Nlink: 1, Mode: kind | mode&0o777, Size: size,
		Blksize: 4096, Blocks: (size + 511) / 512, Atim: ts, Mtim: ts, Ctim: ts}
	return true, nil
}

// dstVFSClose forgets fd before it is closed, so its number is not routed when it is reused.
func dstVFSClose(fd int) { _, _, _, _, _, _, _ = dstVFSFd(dstVFSOpClose, fd, 0, nil) }
