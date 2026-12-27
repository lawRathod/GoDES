//go:build linux

package vfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

// The frozen syscall package names neither on linux/amd64; both values are the kernel ABI
// (memfd_create is 319 on x86-64, other architectures take the O_TMPFILE path; O_TMPFILE is __O_TMPFILE|O_DIRECTORY on every Linux port).
const (
	_AT_FDCWD            = -0x64
	_AT_SYMLINK_NOFOLLOW = 0x100

	sysMemfdCreate = 319
	mfdCloexec     = 0x1
	oTmpfile       = 0x410000
)

// memfdDisabled forces the O_TMPFILE fallback; the fallback test sets it.
var memfdDisabled bool

// newKernelFile returns a fresh, nameless kernel file for one inode's bytes: a memfd, or an
// O_TMPFILE in the mount's scratch directory when memfd_create is unavailable. Either way
// mmap, pread, pwrite, ftruncate and fstat work on it as on any regular file.
func newKernelFile(scratch string) (*os.File, error) {
	fd, name, err := newKernelFD(scratch)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// newKernelFD is newKernelFile's bare descriptor, for one that package os will own. Wrapping
// it in an *os.File here and dropping the wrapper would let a GC cleanup close it behind the
// owner's back.
func newKernelFD(scratch string) (int, string, error) {
	if !memfdDisabled && runtime.GOARCH == "amd64" {
		name, err := syscall.BytePtrFromString("godes-vfs")
		if err != nil {
			return -1, "", err
		}
		fd, _, errno := syscall.Syscall(sysMemfdCreate, uintptr(unsafe.Pointer(name)), mfdCloexec, 0)
		if errno == 0 {
			return int(fd), "memfd:godes-vfs", nil
		}
	}
	fd, err := syscall.Open(scratch, oTmpfile|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return -1, "", &os.PathError{Op: "open O_TMPFILE", Path: scratch, Err: err}
	}
	return fd, "tmpfile:godes-vfs", nil
}

// reopen opens a new open file description on the same kernel object through /proc, so each
// handle has its own offset and access mode (a dup would share both). The handle is named by
// its logical path, never by a host path.
func reopen(owner *os.File, flag int, logical string) (*os.File, error) {
	fd, err := syscall.Open(procPath(owner), flag|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: logical, Err: err}
	}
	return os.NewFile(uintptr(fd), logical), nil
}

// procPath is the /proc link that reaches owner's kernel object.
func procPath(owner *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(owner.Fd()), 10)
}

// The scratch mirror is kept with raw syscalls, never package os: inside a bubble with an
// Interposer installed, an os call on a path under the scratch directory is routed back to the
// mount, whose lock the caller already holds.

func hostMkdir(p string) error {
	if err := syscall.Mkdir(p, 0o700); err != nil {
		return &os.PathError{Op: "mkdir", Path: p, Err: err}
	}
	return nil
}

// hostSymlink makes the trap itself: package syscall's Symlink is hooked, and a name under the
// scratch directory of a disk made with NewAt is a mount path it refuses. RawSyscall, like the
// inode I/O below: symlinkat on the scratch directory does not block.
func hostSymlink(target, p string) error {
	tp, err := syscall.BytePtrFromString(target)
	if err != nil {
		return &os.LinkError{Op: "symlink", Old: target, New: p, Err: err}
	}
	pp, err := syscall.BytePtrFromString(p)
	if err != nil {
		return &os.LinkError{Op: "symlink", Old: target, New: p, Err: err}
	}
	cwd := _AT_FDCWD
	_, _, e := syscall.RawSyscall(syscall.SYS_SYMLINKAT, uintptr(unsafe.Pointer(tp)), uintptr(cwd), uintptr(unsafe.Pointer(pp)))
	if e != 0 {
		return &os.LinkError{Op: "symlink", Old: target, New: p, Err: e}
	}
	return nil
}

func hostRename(from, to string) error {
	if err := syscall.Rename(from, to); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func hostUnlink(p string) error {
	if err := syscall.Unlink(p); err != nil {
		return &os.PathError{Op: "unlink", Path: p, Err: err}
	}
	return nil
}

func hostRmdir(p string) error {
	if err := syscall.Rmdir(p); err != nil {
		return &os.PathError{Op: "rmdir", Path: p, Err: err}
	}
	return nil
}

// hostRemoveAll removes p and everything below it; a missing p is not an error.
func hostRemoveAll(p string) error {
	pp, err := syscall.BytePtrFromString(p)
	if err != nil {
		return err
	}
	var st syscall.Stat_t
	cwd := _AT_FDCWD
	if _, _, e := syscall.RawSyscall6(syscall.SYS_NEWFSTATAT, uintptr(cwd), uintptr(unsafe.Pointer(pp)), uintptr(unsafe.Pointer(&st)), _AT_SYMLINK_NOFOLLOW, 0, 0); e != 0 {
		if e == syscall.ENOENT {
			return nil
		}
		return &os.PathError{Op: "lstat", Path: p, Err: e}
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return hostUnlink(p)
	}
	if err := hostClearDir(p); err != nil {
		return err
	}
	return hostRmdir(p)
}

// hostClearDir removes everything inside dir.
func hostClearDir(dir string) error {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: dir, Err: err}
	}
	var names []string
	buf := make([]byte, 8192)
	for {
		r, _, e := syscall.RawSyscall(syscall.SYS_GETDENTS64, uintptr(fd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if e != 0 {
			_ = syscall.Close(fd)
			return &os.PathError{Op: "getdents", Path: dir, Err: e}
		}
		n := int(r)
		if n <= 0 {
			break
		}
		_, _, names = syscall.ParseDirent(buf[:n], -1, names)
	}
	_ = syscall.Close(fd)
	for _, name := range names {
		if err := hostRemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// reopenFD is reopen for a descriptor package os will own: the interposer hands the number to
// the os hook, which wraps it in an *os.File named by the caller's path.
func reopenFD(owner *os.File, flag int) (int, error) {
	return syscall.Open(procPath(owner), flag|syscall.O_CLOEXEC, 0)
}

// openHostDir opens a mirrored directory for reading its entries and for fsync.
func openHostDir(p string) (int, error) {
	return syscall.Open(p, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
}

// The inode's own I/O uses RawSyscall, not syscall.Fstat, Pread or Pwrite. With the fault
// overlay, syscall.Syscall calls a hook before the trap that may grow (and so move) the goroutine
// stack after the caller has turned a pointer into a uintptr, so a stack-allocated Stat_t or
// buffer would be filled at its old address. RawSyscall carries no such hook, and these calls on
// a memfd never block.

func rawErr(op string, e syscall.Errno) error {
	return &os.PathError{Op: op, Path: "vfs", Err: e}
}

// fdSize is the size of the file behind fd.
func fdSize(fd int) (int64, error) {
	var st syscall.Stat_t
	if _, _, e := syscall.RawSyscall(syscall.SYS_FSTAT, uintptr(fd), uintptr(unsafe.Pointer(&st)), 0); e != 0 {
		return 0, rawErr("fstat", e)
	}
	return st.Size, nil
}

// fdReadAt fills b from off; bytes past the end of the file read as zero.
func fdReadAt(fd int, b []byte, off int64) error {
	for len(b) > 0 {
		n, _, e := syscall.RawSyscall6(syscall.SYS_PREAD64, uintptr(fd), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(off), 0, 0)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return rawErr("pread", e)
		}
		if n == 0 {
			clear(b)
			return nil
		}
		b, off = b[n:], off+int64(n)
	}
	return nil
}

// fdWriteAt writes all of b at off.
func fdWriteAt(fd int, b []byte, off int64) error {
	for len(b) > 0 {
		n, _, e := syscall.RawSyscall6(syscall.SYS_PWRITE64, uintptr(fd), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(off), 0, 0)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return rawErr("pwrite", e)
		}
		b, off = b[n:], off+int64(n)
	}
	return nil
}

func fdTruncate(fd int, size int64) error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_FTRUNCATE, uintptr(fd), uintptr(size), 0); e != 0 {
		return rawErr("ftruncate", e)
	}
	return nil
}

// fdSeek is lseek(2).
func fdSeek(fd int, off int64, whence int) (int64, error) {
	r, _, e := syscall.RawSyscall(syscall.SYS_LSEEK, uintptr(fd), uintptr(off), uintptr(whence))
	if e != 0 {
		return 0, rawErr("lseek", e)
	}
	return int64(r), nil
}
