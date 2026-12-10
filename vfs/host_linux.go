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
	if !memfdDisabled && runtime.GOARCH == "amd64" {
		name, err := syscall.BytePtrFromString("godes-vfs")
		if err != nil {
			return nil, err
		}
		fd, _, errno := syscall.Syscall(sysMemfdCreate, uintptr(unsafe.Pointer(name)), mfdCloexec, 0)
		if errno == 0 {
			return os.NewFile(fd, "memfd:godes-vfs"), nil
		}
	}
	fd, err := syscall.Open(scratch, oTmpfile|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open O_TMPFILE", Path: scratch, Err: err}
	}
	return os.NewFile(uintptr(fd), "tmpfile:godes-vfs"), nil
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

func hostSymlink(target, p string) error {
	if err := syscall.Symlink(target, p); err != nil {
		return &os.LinkError{Op: "symlink", Old: target, New: p, Err: err}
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
	var st syscall.Stat_t
	if err := syscall.Lstat(p, &st); err != nil {
		if err == syscall.ENOENT {
			return nil
		}
		return &os.PathError{Op: "lstat", Path: p, Err: err}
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
		n, err := syscall.ReadDirent(fd, buf)
		if err != nil {
			_ = syscall.Close(fd)
			return &os.PathError{Op: "readdirent", Path: dir, Err: err}
		}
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
