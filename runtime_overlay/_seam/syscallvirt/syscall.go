//go:build linux && amd64

// Package syscall's half of the determinism seam: the one raw-syscall funnel
// (RawSyscall6, which Syscall, Syscall6 and RawSyscall all reach), the
// per-node identity those traps answer with, and the per-node environment.
//
// Added to GOROOT's syscall package by runtime_overlay/mkpatch.py. Every
// entry point here is push-linknamed so the GoDES seam can pull it without
// syscall importing the checkout.
package syscall

import (
	"sort"
	"sync"
	"unsafe"
)

// ---- runtime linknames ----------------------------------------------------

//go:linkname dstSeamActive runtime.dstActive
//go:nosplit
func dstSeamActive() bool

//go:linkname dstInBubble runtime.dstInBubbleProbe
//go:nosplit
func dstInBubble() bool

//go:linkname dstBubbleNanos runtime.dstBubbleNanos
//go:nosplit
func dstBubbleNanos() (int64, bool)

//go:linkname dstNodeGet runtime.dstNodeGet
//go:nosplit
func dstNodeGet() uint32

//go:linkname dstFillRandNode runtime.dstFillRandNode
//go:nosplit
func dstFillRandNode(b []byte) bool

// dstCPUSyscall charges one syscall to the calling goroutine's node in the
// runtime's CPU ledger. Every in-bubble call that reaches the funnel or a
// wrapper branch is charged, virtualised or not: the model prices the call,
// not whether the kernel was entered. The funnel reports address-space
// bookkeeping apart and does not call this.
//
//go:linkname dstCPUSyscall runtime.dstCPUSyscallCharge
//go:nosplit
func dstCPUSyscall()

// ---- per-node identity ----------------------------------------------------

const (
	dstNodeCap     = 1024
	dstNodeNameLen = 65
	// dstUnameSysname etc. are the fixed fields of every node's uname. Only
	// the nodename varies between nodes; a run's host never does.
	dstUnameSysname    = "Linux"
	dstUnameRelease    = "6.1.0-godes"
	dstUnameVersion    = "#1 SMP godes"
	dstUnameMachine    = "x86_64"
	dstUnameDomainname = "(none)"
)

type dstNodeIdentity struct {
	pid, ppid, tid, uid, euid, gid, egid int64
	nodename                             [dstNodeNameLen]byte
}

var (
	dstNodeMu  sync.Mutex
	dstNodeIDs [dstNodeCap]dstNodeIdentity
	dstNodeEnv [dstNodeCap]map[string]string
)

// dstNodeDeclare records a node's name. Index 0 is the unlabelled harness and
// has no registered name.
//
// dstNodeValuesAt is the read side of the identity table, pull-linknamed by
// internal/seam for the synthetic /proc view. It reports the same defaults the
// raw-syscall layer uses, so /proc/self/status and getpid(2) agree.
//
//go:linkname dstNodeValuesAt
func dstNodeValuesAt(index uint32) (pid, ppid, tid, uid, euid, gid, egid int, name string, ok bool) {
	if index >= dstNodeCap {
		return 0, 0, 0, 0, 0, 0, 0, "", false
	}
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	id := &dstNodeIDs[index]
	name = dstNodeNameString(id)
	pid = dstNodeDefaultPID(index, id)
	ppid = dstNodeDefaultFixed(id.ppid)
	tid = dstNodeDefaultFixed(id.tid)
	uid = dstNodeDefaultFixed(id.uid)
	euid = dstNodeDefaultFixed(id.euid)
	if id.euid == 0 {
		euid = uid
	}
	gid = dstNodeDefaultFixed(id.gid)
	egid = dstNodeDefaultFixed(id.egid)
	if id.egid == 0 {
		egid = gid
	}
	return pid, ppid, tid, uid, euid, gid, egid, name, true
}

func dstNodeDefaultPID(index uint32, id *dstNodeIdentity) int {
	if id.pid != 0 {
		return int(id.pid)
	}
	return 1000 + int(index)
}

func dstNodeDefaultFixed(v int64) int {
	if v != 0 {
		return int(v)
	}
	return 1000
}

func dstNodeNameString(id *dstNodeIdentity) string {
	b := make([]byte, 0, dstNodeNameLen)
	for _, c := range id.nodename {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}

//go:linkname dstNodeDeclare
func dstNodeDeclare(index uint32, name string) {
	if index >= dstNodeCap {
		return
	}
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	id := &dstNodeIDs[index]
	for i := range id.nodename {
		id.nodename[i] = 0
	}
	copy(id.nodename[:dstNodeNameLen-1], name)
}

// dstNodeValues stores a node's identity overrides. Zero means "use the
// default", so pid defaults to 1000+index and every other field to 1000.
//
//go:linkname dstNodeValues
func dstNodeValues(index uint32, pid, ppid, tid, uid, euid, gid, egid int) {
	if index >= dstNodeCap {
		return
	}
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	id := &dstNodeIDs[index]
	id.pid, id.ppid, id.tid = int64(pid), int64(ppid), int64(tid)
	id.uid, id.euid, id.gid, id.egid = int64(uid), int64(euid), int64(gid), int64(egid)
}

//go:linkname dstNodeEnvSet
func dstNodeEnvSet(index uint32, key, value string) {
	if index >= dstNodeCap || key == "" {
		return
	}
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	m := dstNodeEnv[index]
	if m == nil {
		m = make(map[string]string)
		dstNodeEnv[index] = m
	}
	m[key] = value
}

//go:linkname dstNodeEnvReset
func dstNodeEnvReset(index uint32) {
	if index >= dstNodeCap {
		return
	}
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	dstNodeEnv[index] = nil
}

// dstNodeReset empties the identity and environment tables. The runner calls
// it when it resets the node table at the start of a run.
//
//go:linkname dstNodeReset
func dstNodeReset() {
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	for i := range dstNodeIDs {
		dstNodeIDs[i] = dstNodeIdentity{}
		dstNodeEnv[i] = nil
	}
}

// ---- per-node environment -------------------------------------------------

// dstGetenv is the bubble branch of Getenv. handled is false outside a bubble
// or with the seam off, so the stock host lookup runs.
func dstGetenv(key string) (value string, found, handled bool) {
	if key == "" || !dstSeamActive() || !dstInBubble() {
		return "", false, false
	}
	index := dstNodeGet()
	dstNodeMu.Lock()
	defer dstNodeMu.Unlock()
	if index < dstNodeCap {
		if m := dstNodeEnv[index]; m != nil {
			v, ok := m[key]
			return v, ok, true
		}
	}
	return "", false, true
}

// dstSetenv is the bubble branch of Setenv. It validates exactly as the stock
// function does and never reaches runtimeSetenv.
func dstSetenv(key, value string) (Errno, bool) {
	if !dstSeamActive() || !dstInBubble() {
		return 0, false
	}
	if len(key) == 0 {
		return EINVAL, true
	}
	for i := 0; i < len(key); i++ {
		if key[i] == '=' || key[i] == 0 {
			return EINVAL, true
		}
	}
	for i := 0; i < len(value); i++ {
		if value[i] == 0 {
			return EINVAL, true
		}
	}
	index := dstNodeGet()
	if index < dstNodeCap {
		dstNodeMu.Lock()
		m := dstNodeEnv[index]
		if m == nil {
			m = make(map[string]string)
			dstNodeEnv[index] = m
		}
		m[key] = value
		dstNodeMu.Unlock()
	}
	return 0, true
}

// dstUnsetenv is the bubble branch of Unsetenv.
func dstUnsetenv(key string) bool {
	if !dstSeamActive() || !dstInBubble() {
		return false
	}
	index := dstNodeGet()
	if index < dstNodeCap {
		dstNodeMu.Lock()
		delete(dstNodeEnv[index], key)
		dstNodeMu.Unlock()
	}
	return true
}

// dstEnviron is the bubble branch of Environ. Variables are sorted, so two
// runs of one node produce the same slice whatever order they were declared in.
func dstEnviron() ([]string, bool) {
	if !dstSeamActive() || !dstInBubble() {
		return nil, false
	}
	index := dstNodeGet()
	dstNodeMu.Lock()
	var m map[string]string
	if index < dstNodeCap {
		m = dstNodeEnv[index]
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	dstNodeMu.Unlock()
	sort.Strings(out)
	return out, true
}

// dstClearenv is the bubble branch of Clearenv: it empties this node's
// environment instead of the process's.
func dstClearenv() bool {
	if !dstSeamActive() || !dstInBubble() {
		return false
	}
	index := dstNodeGet()
	if index < dstNodeCap {
		dstNodeMu.Lock()
		dstNodeEnv[index] = nil
		dstNodeMu.Unlock()
	}
	return true
}

// ---- uname and identity values -------------------------------------------

//go:nosplit
func dstNodeNameBytes(buf []int8, index uint32) {
	for i := range buf {
		buf[i] = 0
	}
	if index < dstNodeCap {
		src := dstNodeIDs[index].nodename[:]
		for i := 0; i < len(src) && src[i] != 0 && i < len(buf); i++ {
			buf[i] = int8(src[i])
		}
		if src[0] != 0 {
			return
		}
	}
	// An unregistered index still gets a stable, readable name.
	n := 0
	for _, c := range "node-" {
		if n < len(buf) {
			buf[n] = int8(c)
			n++
		}
	}
	var digits [10]byte
	d := 0
	for v := index; ; v /= 10 {
		digits[d] = byte('0' + v%10)
		d++
		if v < 10 {
			break
		}
	}
	for i := d - 1; i >= 0 && n < len(buf); i-- {
		buf[n] = int8(digits[i])
		n++
	}
}

//go:nosplit
func dstNodeCString(buf []int8, s string) {
	for i := range buf {
		buf[i] = 0
	}
	for i := 0; i < len(s) && i < len(buf); i++ {
		buf[i] = int8(s[i])
	}
}

//go:nosplit
func dstFillUname(buf *Utsname, index uint32) {
	dstNodeCString(buf.Sysname[:], dstUnameSysname)
	dstNodeNameBytes(buf.Nodename[:], index)
	dstNodeCString(buf.Release[:], dstUnameRelease)
	dstNodeCString(buf.Version[:], dstUnameVersion)
	dstNodeCString(buf.Machine[:], dstUnameMachine)
	dstNodeCString(buf.Domainname[:], dstUnameDomainname)
}

//go:nosplit
func dstNodePID(index uint32) uintptr {
	if index < dstNodeCap && dstNodeIDs[index].pid != 0 {
		return uintptr(dstNodeIDs[index].pid)
	}
	return uintptr(1000 + index)
}

//go:nosplit
func dstNodeFixed(index uint32, field uint8) uintptr {
	if index < dstNodeCap {
		id := &dstNodeIDs[index]
		var v int64
		switch field {
		case 1:
			v = id.ppid
		case 2:
			v = id.tid
		case 3:
			v = id.uid
		case 4:
			v = id.euid
		case 5:
			v = id.gid
		case 6:
			v = id.egid
		}
		if v != 0 {
			return uintptr(v)
		}
	}
	return 1000
}

//go:nosplit
func dstNodeValue(trap uintptr, index uint32) (uintptr, bool) {
	switch trap {
	case SYS_GETPID:
		return dstNodePID(index), true
	case SYS_GETPPID:
		return dstNodeFixed(index, 1), true
	case SYS_GETTID:
		return dstNodeFixed(index, 2), true
	case SYS_GETUID:
		return dstNodeFixed(index, 3), true
	case SYS_GETEUID:
		return dstNodeFixed(index, 4), true
	case SYS_GETGID:
		return dstNodeFixed(index, 5), true
	case SYS_GETEGID:
		return dstNodeFixed(index, 6), true
	}
	return 0, false
}

// dstVirtualID is the generated wrappers' branch. Getpid, Getppid, Gettid and
// the uid/gid family call rawSyscallNoError, an assembly entry point that
// bypasses RawSyscall6 entirely, so each wrapper asks here first.
func dstVirtualID(trap uintptr) (uintptr, bool) {
	if !dstSeamActive() || !dstInBubble() {
		return 0, false
	}
	v, ok := dstNodeValue(trap, dstNodeGet())
	if ok {
		dstCPUSyscall()
		dstSyscallVirtual++
	}
	return v, ok
}

// ---- the funnel -----------------------------------------------------------

const (
	dstErrnoFault  = uintptr(14) // EFAULT
	dstNrGetrandom = 318         // SYS_GETRANDOM; package syscall does not export it
)

// dstSyscallIsAddressSpace reports whether trap manages the process's address
// space. These traps are the host's bookkeeping, not the system under test's
// effects: an allocator maps a page and unmaps the unaligned slivers its own
// layout created, so how many traps it makes follows the address the kernel
// returned (ASLR), not a decision the run made. The count is reported apart
// from the unvirtualised syscalls and is never charged to a node's CPU.
//
//go:nosplit
func dstSyscallIsAddressSpace(trap uintptr) bool {
	switch trap {
	case SYS_MMAP, SYS_MUNMAP, SYS_MREMAP, SYS_MPROTECT, SYS_MADVISE, SYS_MINCORE,
		SYS_MLOCK, SYS_MUNLOCK, SYS_MLOCKALL, SYS_MUNLOCKALL,
		SYS_REMAP_FILE_PAGES, SYS_MIGRATE_PAGES:
		return true
	}
	return false
}

// dstSyscallHook is the single virtualisation funnel. It runs before the trap
// for every raw syscall on linux/amd64: Syscall and Syscall6 delegate to
// RawSyscall6, and RawSyscall does too. a1..a3 are the first three arguments;
// getresuid/getresgid need three pointers.
//
// It returns handled=false for a syscall it does not virtualise, after
// counting it by number; the stock trap then runs. Address-space management is
// counted apart and is not charged. It never allocates, parks or takes a lock:
// RawSyscall6 is nosplit.
//
//go:nosplit
//go:norace
func dstSyscallHook(trap, a1, a2, a3 uintptr) (r1, r2, errno uintptr, handled bool) {
	if !dstSeamActive() || !dstInBubble() {
		return 0, 0, 0, false
	}
	if dstSyscallIsAddressSpace(trap) {
		dstSyscallAddressSpace++
		return 0, 0, 0, false
	}
	dstCPUSyscall()
	index := dstNodeGet()
	switch trap {
	case SYS_CLOCK_GETTIME:
		if a2 == 0 {
			return 0, 0, dstErrnoFault, true
		}
		now, _ := dstBubbleNanos()
		ts := (*Timespec)(unsafe.Pointer(a2))
		ts.Sec = now / 1e9
		ts.Nsec = now % 1e9
		dstSyscallVirtual++
		return 0, 0, 0, true
	case SYS_GETTIMEOFDAY:
		if a1 == 0 {
			return 0, 0, dstErrnoFault, true
		}
		now, _ := dstBubbleNanos()
		tv := (*Timeval)(unsafe.Pointer(a1))
		tv.Sec = now / 1e9
		tv.Usec = (now % 1e9) / 1e3
		dstSyscallVirtual++
		return 0, 0, 0, true
	case SYS_TIME:
		now, _ := dstBubbleNanos()
		sec := now / 1e9
		if a1 != 0 {
			*(*Time_t)(unsafe.Pointer(a1)) = Time_t(sec)
		}
		dstSyscallVirtual++
		return uintptr(sec), 0, 0, true
	case dstNrGetrandom:
		if a2 == 0 {
			return 0, 0, 0, true
		}
		if a1 == 0 {
			return 0, 0, dstErrnoFault, true
		}
		buf := unsafe.Slice((*byte)(unsafe.Pointer(a1)), int(a2))
		if !dstFillRandNode(buf) {
			return 0, 0, 0, false
		}
		dstSyscallVirtual++
		return a2, 0, 0, true
	case SYS_UNAME:
		if a1 == 0 {
			return 0, 0, dstErrnoFault, true
		}
		dstFillUname((*Utsname)(unsafe.Pointer(a1)), index)
		dstSyscallVirtual++
		return 0, 0, 0, true
	case SYS_GETPID, SYS_GETPPID, SYS_GETTID, SYS_GETUID, SYS_GETEUID, SYS_GETGID, SYS_GETEGID:
		if v, ok := dstNodeValue(trap, index); ok {
			dstSyscallVirtual++
			return v, 0, 0, true
		}
	case SYS_GETRESUID:
		if a1 == 0 || a2 == 0 || a3 == 0 {
			return 0, 0, dstErrnoFault, true
		}
		ruid, euid := dstNodeFixed(index, 3), dstNodeFixed(index, 4)
		*(*int32)(unsafe.Pointer(a1)) = int32(ruid)
		*(*int32)(unsafe.Pointer(a2)) = int32(euid)
		*(*int32)(unsafe.Pointer(a3)) = int32(ruid)
		dstSyscallVirtual++
		return 0, 0, 0, true
	case SYS_GETRESGID:
		if a1 == 0 || a2 == 0 || a3 == 0 {
			return 0, 0, dstErrnoFault, true
		}
		rgid, egid := dstNodeFixed(index, 5), dstNodeFixed(index, 6)
		*(*int32)(unsafe.Pointer(a1)) = int32(rgid)
		*(*int32)(unsafe.Pointer(a2)) = int32(egid)
		*(*int32)(unsafe.Pointer(a3)) = int32(rgid)
		dstSyscallVirtual++
		return 0, 0, 0, true
	}
	dstSyscallCount(trap)
	return 0, 0, 0, false
}

// dstVirtualGettimeofday is the wrapper hook. On linux/amd64 syscall and
// golang.org/x/sys/unix reach gettimeofday through assembly, not RawSyscall6,
// so the Go wrapper needs its own branch.
func dstVirtualGettimeofday(tv *Timeval) bool {
	if tv == nil || !dstSeamActive() || !dstInBubble() {
		return false
	}
	now, ok := dstBubbleNanos()
	if !ok {
		return false
	}
	tv.Sec = now / 1e9
	tv.Usec = (now % 1e9) / 1e3
	dstCPUSyscall()
	dstSyscallVirtual++
	return true
}

// dstVirtualTime is the wrapper hook for syscall.Time.
func dstVirtualTime(t *Time_t) (Time_t, bool) {
	if !dstSeamActive() || !dstInBubble() {
		return 0, false
	}
	now, ok := dstBubbleNanos()
	if !ok {
		return 0, false
	}
	sec := Time_t(now / 1e9)
	if t != nil {
		*t = sec
	}
	dstCPUSyscall()
	dstSyscallVirtual++
	return sec, true
}

// ---- unknown-syscall report ----------------------------------------------

const dstSyscallCap = 1024

type dstSyscallEntry struct {
	nr    uintptr
	count uint64
}

var (
	dstSyscallTable        [dstSyscallCap]dstSyscallEntry
	dstSyscallUsed         uint32
	dstSyscallVirtual      uint64
	dstSyscallUnknown      uint64
	dstSyscallOver         uint64
	dstSyscallAddressSpace uint64
)

//go:nosplit
//go:norace
func dstSyscallCount(nr uintptr) {
	dstSyscallUnknown++
	i := uint32(nr*2654435761) % dstSyscallCap
	for p := uint32(0); p < 64; p++ {
		e := &dstSyscallTable[(i+p)%dstSyscallCap]
		if e.count == 0 {
			e.nr, e.count = nr, 1
			dstSyscallUsed++
			return
		}
		if e.nr == nr {
			e.count++
			return
		}
	}
	dstSyscallOver++
}

//go:linkname dstSyscallSnapshot
func dstSyscallSnapshot() (virtualised, unknown, overflow uint64) {
	return dstSyscallVirtual, dstSyscallUnknown, dstSyscallOver
}

//go:linkname dstSyscallAddressSpaceCount
func dstSyscallAddressSpaceCount() uint64 { return dstSyscallAddressSpace }

//go:linkname dstSyscallTableAt
func dstSyscallTableAt(i uint32) (nr uintptr, count uint64) {
	if i >= dstSyscallCap {
		return 0, 0
	}
	return dstSyscallTable[i].nr, dstSyscallTable[i].count
}

//go:linkname dstSyscallTableCap
func dstSyscallTableCap() uint32 { return dstSyscallCap }

//go:linkname dstSyscallReset
func dstSyscallReset() {
	for i := range dstSyscallTable {
		dstSyscallTable[i] = dstSyscallEntry{}
	}
	dstSyscallUsed = 0
	dstSyscallVirtual, dstSyscallUnknown, dstSyscallOver = 0, 0, 0
	dstSyscallAddressSpace = 0
}
