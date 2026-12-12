package runtime

import _ "unsafe" // for go:linkname

// ---- the simulated disk's interposition point ----
//
// Package os, internal/poll and syscall call the two entry points below from their hooks. Both
// are the exact identity while no handler is registered: a run that declared no mount routes
// nothing. The handler is package vfs's Interposer, registered through internal/seam.
//
// A path operation is offered to the handler only from inside a synctest bubble, so package
// initialisation and the harness outside the bubble keep stock behaviour. A descriptor operation
// is offered only for a descriptor the handler opened and marked; every other descriptor (sockets,
// pipes, host files, the vfs's own kernel objects) costs one table load.

// dstVFSMaxFD bounds the mark table. The handler refuses to hand out a descriptor past it.
const dstVFSMaxFD = 1 << 16

var (
	dstVFSHandler    func(op, node uint32, fd int, name, name2 string, flag int, perm uint32, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error)
	dstVFSProcDir    func(fd int) ([]string, bool)
	dstVFSReadlinkFn func(node uint32, name string) (target string, handled bool, err error)
	dstVFSMarks      [dstVFSMaxFD]uint8
)

// dstVFSRegister installs the handler. nil removes it and clears every mark, so a descriptor
// left open by one run is a plain descriptor in the next.
//
//go:linkname dstVFSRegister
func dstVFSRegister(fn func(op, node uint32, fd int, name, name2 string, flag int, perm uint32, a int64, p []byte) (int, int64, uint32, int64, uint64, bool, error)) {
	dstVFSHandler = fn
	if fn == nil {
		dstVFSProcDir = nil
		dstVFSReadlinkFn = nil
		for i := range dstVFSMarks {
			dstVFSMarks[i] = 0
		}
	}
}

// dstVFSReadlinkRegister installs the readlink handler. nil removes it.
//
//go:linkname dstVFSReadlinkRegister
func dstVFSReadlinkRegister(fn func(node uint32, name string) (target string, handled bool, err error)) {
	dstVFSReadlinkFn = fn
}

// dstVFSProcDirRegister installs the listing reader for a marked synthetic /proc directory.
//
//go:linkname dstVFSProcDirRegister
func dstVFSProcDirRegister(fn func(fd int) ([]string, bool)) {
	dstVFSProcDir = fn
}

// dstVFSProcDirNames returns the entries of a marked synthetic /proc directory. A descriptor
// that is not one of the handler's directory descriptors reports false and takes the stock path.
//
//go:linkname dstVFSProcDirNames
func dstVFSProcDirNames(fd int) ([]string, bool) {
	fn := dstVFSProcDir
	if fn == nil || !dstInBubble() {
		return nil, false
	}
	return fn(fd)
}

// dstVFSFdMark marks fd as routed, or clears the mark. It reports false for a descriptor past
// the table.
//
//go:linkname dstVFSFdMark
func dstVFSFdMark(fd int, on bool) bool {
	if fd < 0 || fd >= dstVFSMaxFD {
		return false
	}
	if on {
		dstVFSMarks[fd] = 1
	} else {
		dstVFSMarks[fd] = 0
	}
	return true
}

// dstVFSPath offers a package os path operation to the handler.
//
//go:linkname dstVFSPath
func dstVFSPath(op uint32, name, name2 string, flag int, perm uint32, a int64) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	fn := dstVFSHandler
	if fn == nil || !dstInBubble() {
		return -1, 0, 0, 0, 0, false, nil
	}
	return fn(op, dstNodeGet(), -1, name, name2, flag, perm, a, nil)
}

// dstVFSReadlink offers a readlink to the handler. Only a path operation inside a bubble, like
// dstVFSPath; a handler that does not own the link reports false and the stock syscall runs.
//
//go:linkname dstVFSReadlink
func dstVFSReadlink(name string) (target string, handled bool, err error) {
	fn := dstVFSReadlinkFn
	if fn == nil || !dstInBubble() {
		return "", false, nil
	}
	return fn(dstNodeGet(), name)
}

// dstVFSFd offers a descriptor operation to the handler when fd is marked.
//
//go:linkname dstVFSFd
func dstVFSFd(op uint32, fd int, a int64, p []byte) (r int, size int64, mode uint32, mtime int64, ino uint64, handled bool, err error) {
	fn := dstVFSHandler
	if fn == nil || fd < 0 || fd >= dstVFSMaxFD || dstVFSMarks[fd] == 0 {
		return -1, 0, 0, 0, 0, false, nil
	}
	return fn(op, dstNodeGet(), fd, "", "", 0, 0, a, p)
}
