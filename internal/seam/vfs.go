package seam

// VFSHandler is the function the runtime overlay calls for a routed file operation (package vfs
// supplies it; see vfs.Interposer). op names the operation, node is the calling goroutine's node
// index, fd the descriptor of a descriptor operation, name and name2 the paths of a path
// operation, flag and perm an open's arguments, a an offset, a size or a time, and p a write's
// bytes. handled=false sends the call down its stock path; otherwise r (a new descriptor, or a
// byte count), the stat fields and err are the call's result.
type VFSHandler = func(op, node uint32, fd int, name, name2 string, flag int, perm uint32, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error)

// VFSProcDirHandler returns the names in a synthetic /proc directory descriptor. It reports
// false when fd was not opened by the handler as such a directory, so package os takes its
// stock readdir path.
type VFSProcDirHandler = func(fd int) ([]string, bool)

// VFSReadlinkHandler returns the target of a simulated symbolic link. handled=false sends the
// call down its stock path (a path outside /proc, or a descriptor the handler does not own, so a
// library that readlinks /proc/self/fd for a socket still sees the host's answer).
type VFSReadlinkHandler = func(node uint32, name string) (target string, handled bool, err error)
