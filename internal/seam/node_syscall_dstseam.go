//go:build dstseam || dstseed

package seam

import (
	"strings"
	_ "unsafe" // for go:linkname
)

// Package syscall's node identity and environment, added by the overlay. The
// functions are push-linknamed on the syscall side (zz_seam_syscall.go), so a
// pull linkname from here is the sanctioned direction.

//go:linkname dstNodeDeclare syscall.dstNodeDeclare
func dstNodeDeclare(index uint32, name string)

//go:linkname dstNodeValues syscall.dstNodeValues
func dstNodeValues(index uint32, pid, ppid, tid, uid, euid, gid, egid int)

//go:linkname dstNodeEnvSet syscall.dstNodeEnvSet
func dstNodeEnvSet(index uint32, key, value string)

//go:linkname dstNodeEnvReset syscall.dstNodeEnvReset
func dstNodeEnvReset(index uint32)

//go:linkname dstNodeReset syscall.dstNodeReset
func dstNodeReset()

//go:linkname dstNodeValuesAt syscall.dstNodeValuesAt
func dstNodeValuesAt(index uint32) (pid, ppid, tid, uid, euid, gid, egid int, name string, ok bool)

// syscallNodeValues is the synthetic /proc view's identity read.
func syscallNodeValues(index uint32) (pid, ppid, tid, uid, euid, gid, egid int, name string, ok bool) {
	return dstNodeValuesAt(index)
}

func installNodeName(index uint32, name string) {
	dstNodeDeclare(index, name)
}

func installNodeConfig(index uint32, name string, cfg NodeConfig) {
	dstNodeDeclare(index, name)
	dstNodeValues(index, cfg.PID, cfg.PPID, cfg.TID, cfg.UID, cfg.EUID, cfg.GID, cfg.EGID)
	dstNodeEnvReset(index)
	for _, kv := range cfg.Env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			dstNodeEnvSet(index, kv[:i], kv[i+1:])
		}
	}
}

func resetNodeSyscall() { dstNodeReset() }
