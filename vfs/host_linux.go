//go:build linux

package vfs

import (
	"os"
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
