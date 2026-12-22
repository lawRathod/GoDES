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

// dstVFSOpStatfs is statfs(2) on a path. The handler answers for a path under a mount, so a
// system that sizes itself from its disk sees the mount's fixed file system instead of the
// host's, and a mount named by a logical path that does not exist on the host still answers.
const dstVFSOpStatfs uint32 = 9

//go:linkname dstVFSPath runtime.dstVFSPath
func dstVFSPath(op uint32, name, name2 string, flag int, perm uint32, a int64) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error)

// dstVFSStatfs is Statfs's routed branch. The handler returns the total inodes in r, the total
// bytes in size, the used bytes in mtime, the used inodes in ino and the file system magic in
// mode; the block size is fixed at 4096.
func dstVFSStatfs(path string, buf *Statfs_t) (bool, error) {
	files, total, magic, used, inodes, ok, err := dstVFSPath(dstVFSOpStatfs, path, "", 0, 0, 0)
	if !ok || err != nil {
		return ok, err
	}
	const bsize = 4096
	free := uint64(0)
	if total > used {
		free = uint64(total-used) / bsize
	}
	ffree := uint64(0)
	if uint64(files) > inodes {
		ffree = uint64(files) - inodes
	}
	*buf = Statfs_t{Type: int64(magic), Bsize: bsize, Blocks: uint64(total) / bsize, Bfree: free,
		Bavail: free, Files: uint64(files), Ffree: ffree, Namelen: 255, Frsize: bsize}
	return true, nil
}
