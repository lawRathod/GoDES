package syscall

import _ "unsafe" // for go:linkname

// Package syscall's half of the simulated disk (runtime/zz_seam_vfs.go): fsync and fdatasync.
// etcd's WAL and bbolt call syscall.Fdatasync directly and os.File.Sync reaches syscall.Fsync, so
// the durability barrier is hooked here, below both.
const dstVFSOpSync uint32 = 19

//go:linkname dstVFSFd runtime.dstVFSFd
func dstVFSFd(op uint32, fd int, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error)

// dstVFSSync commits a routed descriptor's file, or its directory's entries, in the mount.
func dstVFSSync(fd int) (bool, error) {
	_, _, _, _, _, ok, err := dstVFSFd(dstVFSOpSync, fd, 0, nil)
	return ok, err
}
