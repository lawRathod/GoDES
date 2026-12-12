//go:build !dstseam && !dstseed

package seam

// RegisterVFS reports false on a build with no vfs seam.
func RegisterVFS(fn VFSHandler) bool { return false }

// RegisterVFSProcDir reports false on a build with no vfs seam.
func RegisterVFSProcDir(fn VFSProcDirHandler) bool { return false }

// MarkVFSFD reports false on a build with no vfs seam.
func MarkVFSFD(fd int, on bool) bool { return false }

// RegisterVFSReadlink reports false on a build with no vfs seam.
func RegisterVFSReadlink(fn VFSReadlinkHandler) bool { return false }
