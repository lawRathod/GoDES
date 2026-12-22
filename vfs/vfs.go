// Package vfs is a per-node simulated disk with a durability boundary.
//
// A [Disk] holds one [Mount] per node name. Each mount has its own inode table, a live
// namespace and a durable namespace, and a fresh scratch directory on the host that mirrors the
// live names (each directory is a host directory and each file a symlink to its kernel object,
// so a host path open reaches the same bytes). File bytes live in memfd objects (an O_TMPFILE in
// the scratch directory when memfd_create fails), so mmap, pread, pwrite, ftruncate and fstat
// work on a real kernel object.
//
// # Namespace
//
// The namespace is a tree of directories. Each directory keeps its live entries and its durable
// entries, so a renamed directory carries its own committed names with it. [Mount.Mkdir] creates
// a directory; [Mount.Open] and [Mount.OpenFile] create missing parents implicitly, as committed
// directories, so a caller of the direct API can ignore directories as before. Every file and
// directory has a modification time: the clock reading of its last write, truncate, entry change
// or [Mount.Chtimes]. Inside a synctest bubble that clock is the bubble's.
//
// # Durability
//
// Writes change the live image at once. What survives [Disk.Crash] is the durable image:
//
//   - file data is committed by a file sync ([File.Sync] or [Mount.Sync]);
//   - names are committed by a directory sync ([Mount.SyncDir]): a create, mkdir, rename or
//     unlink that no SyncDir of its parent committed is rolled back by a crash;
//   - a name survives a crash only when every directory above it is reachable through
//     committed names; an inode survives only when such a name refers to it, and then holds
//     its durable image (empty when its data was never synced).
//
// Two journaling modes keep the durable image:
//
//   - journaled: writes through a [File] wrapper record an undo log first. For each inode the
//     log holds, per byte range below the size at the last sync, the bytes that range held at
//     the last sync (the first write to a range in an epoch wins), and a shrinking truncate
//     records the removed tail. A crash truncates to the synced size and replays the log.
//     Descriptors that package os opened through an installed [Interposer] are journaled the
//     same way: the overlay hooks report each write, pwrite and ftruncate before it happens.
//   - snapshot: a raw *os.File from [Mount.OpenFile] or [File.OS] writes straight to the kernel
//     object, out of the package's sight. The inode then keeps a copy of its durable image;
//     Sync compares the live bytes with it and commits the difference, and a crash restores it.
//
// # Interposition
//
// [Install] routes a bubble's calls on paths under a node's mount root ([Mount.Dir]) to that
// node's mount (see [Interposer]): open, stat, mkdir, rename, remove, chtimes, chmod, truncate,
// access, readlink and statfs, and fsync, fdatasync, write, pwrite, ftruncate and fstatfs on the
// descriptors it opened; chown, lchown, link, symlink and chdir there are refused with EPERM and
// counted. The same interposer answers
// `/proc/self/*` (and `/proc/<the node's simulated pid>/*`), `/proc/cpuinfo`, `/proc/meminfo`
// and `/proc/diskstats` from a small synthetic view built from the node's identity, its open VFS
// descriptors and its mounted disk; every other path under /proc is ENOENT and is counted.
// Without an interposer the caller reports each fsync of a raw handle with [Mount.Sync].
//
// # Faults
//
// [Faults] holds explicit hooks: a lost sync (success returned, nothing committed), a torn
// write (only a prefix takes effect, the full count is returned), and a write refused with
// ENOSPC. [ScheduleFaults] adapts a fault schedule's vfs.disk site to them, so a bench
// declares disk faults in the same vocabulary as every other fault.
//
// # Digest
//
// [Disk.Digest] is a SHA-256 over every mount's names in sorted order, with each file's live and
// durable size and content hash and each directory's presence. Host scratch paths, descriptors,
// inode numbers, modification times and addresses never enter it, so the same operations give
// the same digest in every process.
package vfs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrCrashed is returned by a mount between [Disk.Crash] and [Disk.Restart], and by a handle
// opened before the crash.
var ErrCrashed = errors.New("vfs: node crashed")

// Faults are explicit fault hooks for one mount. A nil hook injects nothing. A hook's path is
// the logical path: the name a file was opened with, or the name passed to Sync or SyncDir.
type Faults struct {
	// LoseSync reports whether the sync of path (a file) is lost: the call returns nil and
	// commits nothing.
	LoseSync func(path string) bool
	// FailSync reports whether the sync of path (a file) fails with EIO. Unlike LostSync the
	// caller sees the failure; nothing is committed.
	FailSync func(path string) bool
	// LoseDirSync is LoseSync for a directory sync: the call returns nil and commits none of
	// the directory's entries.
	LoseDirSync func(path string) bool
	// NoSpace reports whether a write to path is refused with ENOSPC before any byte reaches
	// the live image.
	NoSpace func(path string) bool
	// Tear returns how many leading bytes of a write of n bytes at off to path take effect; a
	// value outside [0, n) means all of them. It is consulted for each write on a journaled
	// handle (the prefix reaches the live file) and for each dirty extent, a run of changed
	// 512-byte sectors, that Sync finds on a snapshot-mode inode (the prefix reaches the
	// durable image). The caller is told the whole write succeeded: a short count is a legal
	// result a caller retries (os.File.WriteAt already loops on one), so it would model
	// nothing; the fault is the silent tear that only a crash or a checksum reveals.
	Tear func(path string, off int64, n int) int
}

// Disk is the set of mounts of one simulation, one per node.
type Disk struct {
	mu     sync.Mutex
	mounts map[string]*Mount
	base   string // NewAt's directory; "" puts each mount in its own os.MkdirTemp directory
	// prefix is NewAtLogical's logical name prefix; "" names each mount by its host directory.
	prefix string
}

// New returns an empty disk whose mounts live in fresh os.MkdirTemp directories.
func New() *Disk { return &Disk{mounts: map[string]*Mount{}} }

// NewAt returns an empty disk whose mounts live at base/<node>. base must not exist yet; the
// disk creates it with the first mount and Close removes it. The directories are made with raw
// syscalls and named by the node alone, so creating a mount inside a bubble draws nothing from
// the seeded stream (os.MkdirTemp would).
func NewAt(base string) *Disk { return &Disk{mounts: map[string]*Mount{}, base: base} }

// NewAtLogical is NewAt with a logical name for each mount: node's mount is seen at prefix+node
// (for example "/tmp/godes-disk-" gives "/tmp/godes-disk-n1"), while its mirror stays at
// base/<node> on the host. [Mount.Dir] and the [Interposer] use the logical name, so a system that
// records its data directory writes the same bytes in every process; base, which must be unique
// on the host, never reaches it. The logical name is never created on the host: a raw syscall on
// it that the interposer does not answer gets ENOENT.
func NewAtLogical(base, prefix string) *Disk {
	return &Disk{mounts: map[string]*Mount{}, base: base, prefix: prefix}
}

// Mount returns node's mount, creating it and its scratch directory on first use.
func (d *Disk) Mount(node string) (*Mount, error) {
	if m, err := d.Lookup(node); err == nil {
		return m, nil
	}
	// The scratch directory is made without the disk lock: inside a bubble with an Interposer
	// installed, MkdirTemp's mkdir reaches the interposer, which reads the mount list.
	dir, err := d.scratchDir(node)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if m := d.mounts[node]; m != nil {
		_ = hostRemoveAll(dir)
		return m, nil
	}
	at := dir
	if d.prefix != "" {
		at = d.prefix + node
	}
	m := &Mount{
		node:    node,
		scratch: dir,
		at:      at,
		inodes:  map[uint64]*inode{},
		dirs:    map[uint64]*dirNode{},
	}
	m.root = m.newDir(0o700)
	d.mounts[node] = m
	return m, nil
}

func (d *Disk) scratchDir(node string) (string, error) {
	if d.base == "" {
		return os.MkdirTemp("", "godes-vfs-")
	}
	if node == "" || node == "." || node == ".." || strings.ContainsAny(node, `/\`) || strings.ContainsRune(node, 0) {
		return "", fmt.Errorf("vfs: node name %q cannot name a directory", node)
	}
	if err := syscall.Mkdir(d.base, 0o700); err != nil && err != syscall.EEXIST {
		return "", &fs.PathError{Op: "mkdir", Path: d.base, Err: err}
	}
	dir := filepath.Join(d.base, node)
	return dir, hostMkdir(dir)
}

// Lookup returns node's mount without creating it.
func (d *Disk) Lookup(node string) (*Mount, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.mounts[node]
	if m == nil {
		return nil, fmt.Errorf("vfs: no mount for node %q", node)
	}
	return m, nil
}

// list is the mounts in node order.
func (d *Disk) list() []*Mount {
	d.mu.Lock()
	mounts := make([]*Mount, 0, len(d.mounts))
	for _, m := range d.mounts {
		mounts = append(mounts, m)
	}
	d.mu.Unlock()
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].node < mounts[j].node })
	return mounts
}

// Crash cuts node's power: every inode rolls back to its durable image, names and inodes not
// reachable through committed names are dropped, and uncommitted creates, renames and unlinks
// are undone. Handles opened before the crash are stale: File wrappers return ErrCrashed, and
// raw *os.File handles keep the old kernel objects, which no longer belong to the mount, so
// callers must close them. The mount refuses operations until Restart.
func (d *Disk) Crash(node string) error {
	m, err := d.Lookup(node)
	if err != nil {
		return err
	}
	m.MarkCrashed()
	return m.crash()
}

// MarkCrashed freezes node's live image at this instant without rolling it back. It is
// lock-free and may be called from inside a [Faults] hook, which already holds the mount:
// after it returns every operation on the mount fails with ErrCrashed, so no later write or
// sync can become durable. The durable image is restored by [Disk.Rollback]; [Disk.Crash] is
// the two together.
func (d *Disk) MarkCrashed(node string) error {
	m, err := d.Lookup(node)
	if err != nil {
		return err
	}
	m.MarkCrashed()
	return nil
}

// Rollback rolls node's live namespace and file images back to their durable image. It waits
// for any operation already inside the mount to finish, then discards everything that operation
// wrote, so a crash taken while a write was in flight cannot leak that write into the durable
// state. [Disk.Crash] marks and rolls back in one call; the split exists for a crash that must
// happen at a fault hook's exact instant and only then be unwound.
func (d *Disk) Rollback(node string) error {
	m, err := d.Lookup(node)
	if err != nil {
		return err
	}
	return m.crash()
}

// Freeze is the crash primitive a running server can be stopped under: its later writes and
// directory changes still succeed, but no later sync commits anything, so the captured image is
// the only durable state. [Disk.Restore] puts the captured image back and leaves the mount down
// until [Disk.Restart]. It never hands the server an I/O error it would turn into a process
// exit, while the durability boundary is still the instant of the freeze.
func (d *Disk) Freeze(node string) (*Snapshot, error) {
	m, err := d.Lookup(node)
	if err != nil {
		return nil, err
	}
	return m.freeze()
}

// FreezeLive captures node's LIVE image at this instant and makes every later
// sync commit nothing. It is the process-crash boundary: the operating system
// keeps a crashed process's unsynced writes in its page cache, so they are
// still there when the process starts again, while anything the stop callback
// writes after the capture is discarded by [Disk.Restore].
func (d *Disk) FreezeLive(node string) (*Snapshot, error) {
	m, err := d.Lookup(node)
	if err != nil {
		return nil, err
	}
	return m.freezeLive()
}

// Restore replaces node's mount with a frozen durable image and leaves it down. Every handle
// from before the freeze is stale; [Disk.Restart] makes the image live again.
func (d *Disk) Restore(node string, s *Snapshot) error {
	m, err := d.Lookup(node)
	if err != nil {
		return err
	}
	return m.restore(s)
}

// Restart brings node back: the durable image is the new baseline, so its live and durable
// images are equal and the next epoch starts empty.
func (d *Disk) Restart(node string) error {
	m, err := d.Lookup(node)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.crashed.Store(false)
	m.frozen.Store(false)
	m.down = false
	return nil
}

// Close closes every mount and removes its scratch directory.
func (d *Disk) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var errs []error
	for _, m := range d.mounts {
		errs = append(errs, m.close())
	}
	d.mounts = map[string]*Mount{}
	if d.base != "" {
		errs = append(errs, hostRemoveAll(d.base))
	}
	return errors.Join(errs...)
}

// Digest is the SHA-256, in hex, of every mount's state: for each mount in node order and each
// name in its live or durable namespace in path order, the live and the durable entry: a file's
// size and content hash, a directory's presence, or its absence.
func (d *Disk) Digest() (string, error) {
	h := sha256.New()
	for _, m := range d.list() {
		if err := m.digest(h); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Mount is one node's file system.
type Mount struct {
	mu      sync.Mutex
	node    string
	scratch string
	// at is the mount's root as the bubble names it: the scratch directory, or the disk's
	// logical name for it (NewAtLogical).
	at     string
	faults Faults
	// crashed is the instant a crash was marked. It is atomic because a [Faults] hook may
	// mark the mount while it already holds mu. down is the same fact after Rollback, when
	// the durable image has been restored and the mount is still refusing operations.
	crashed atomic.Bool
	// frozen is the crash instant while the process is still being stopped: syncs return
	// success but commit nothing, so a graceful shutdown cannot flush a post-crash write into
	// the durable image. The frozen snapshot itself is taken under mu by Disk.Freeze.
	frozen atomic.Bool
	down   bool
	gen    uint64 // bumped by every crash; handles from an older gen are stale
	nextID uint64 // inode and directory numbers share one counter
	inodes map[uint64]*inode
	dirs   map[uint64]*dirNode
	root   uint64
	// syncHook observes durability barriers: every Sync and SyncDir attempt,
	// including one a lost-sync fault or a frozen crash discards. It runs
	// under mu and must not call back into the mount.
	syncHook func(dir bool)
	// Block-device counters for the synthetic /proc/diskstats: completed writes,
	// bytes written and completed flushes (file and directory syncs). They are
	// atomic so the proc view can read them without taking mu.
	statWrites  atomic.Uint64
	statBytes   atomic.Uint64
	statFlushes atomic.Uint64
}

// Snapshot is the durable image of one mount at the instant it was frozen: names, file bytes,
// permissions and mtimes, with no host paths, descriptors or inode numbers. It is opaque to the
// caller and is restored by [Disk.Restore].
type Snapshot struct {
	node  string
	root  uint64
	dirs  map[uint64]dirSnapshot
	files map[uint64]fileSnapshot
}

type dirSnapshot struct {
	perm  fs.FileMode
	mtime int64
	dur   map[string]dirent
}

type fileSnapshot struct {
	ino   uint64
	perm  fs.FileMode
	mtime int64
	data  []byte
}

// dirNode is one directory: its live entries and the entries its last SyncDir committed.
type dirNode struct {
	id    uint64
	perm  fs.FileMode
	mtime int64
	live  map[string]dirent
	dur   map[string]dirent
}

// dirent is one name: a file's inode number or a directory's number.
type dirent struct {
	dir bool
	id  uint64
}

// Node is the mount's node name.
func (m *Mount) Node() string { return m.node }

// Dir is the mount's root as a system under test names it, and an installed [Interposer]
// routes the bubble's os calls on paths under it to this mount. It is the host scratch directory
// that mirrors the live names, unless the disk was made with [NewAtLogical]; nothing derived from
// the scratch directory enters the digest.
func (m *Mount) Dir() string { return m.at }

// SetFaults installs the mount's fault hooks.
func (m *Mount) SetFaults(f Faults) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.faults = f
}

// statfsBlock is the block size statfs reports; usage rounds to it.
const statfsBlock = 4096

// usage is the mount's live footprint for statfs, as ext4 allocates it: each file's bytes
// rounded up to whole blocks, one block per directory, and its file and directory count.
func (m *Mount) usage() (bytes int64, files uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.inodes {
		if sz, err := n.size(); err == nil {
			bytes += (sz + statfsBlock - 1) / statfsBlock * statfsBlock
		}
	}
	bytes += int64(len(m.dirs)) * statfsBlock
	return bytes, uint64(len(m.inodes) + len(m.dirs))
}

// noteWrite records one completed write of n bytes for /proc/diskstats.
func (m *Mount) noteWrite(n int) {
	if n <= 0 {
		return
	}
	m.statWrites.Add(1)
	m.statBytes.Add(uint64(n))
}

// noteFlush records one completed file or directory sync for /proc/diskstats.
func (m *Mount) noteFlush() { m.statFlushes.Add(1) }

// mountDiskStats is the mount's synthetic block-device counter set.
type mountDiskStats struct {
	writes         uint64
	sectorsWritten uint64
	flushes        uint64
}

// diskStats returns the mount's counters for /proc/diskstats. The kernel counts
// 512-byte sectors, so a partial sector rounds up.
func (m *Mount) diskStats() mountDiskStats {
	bytes := m.statBytes.Load()
	return mountDiskStats{
		writes:         m.statWrites.Load(),
		sectorsWritten: (bytes + 511) / 512,
		flushes:        m.statFlushes.Load(),
	}
}

// now is the clock a modification time reads: inside a synctest bubble, the bubble's.
func now() int64 { return time.Now().UnixNano() }

func (m *Mount) newDir(perm fs.FileMode) uint64 {
	m.nextID++
	m.dirs[m.nextID] = &dirNode{
		id:    m.nextID,
		perm:  perm & fs.ModePerm,
		mtime: now(),
		live:  map[string]dirent{},
		dur:   map[string]dirent{},
	}
	return m.nextID
}

// clean maps a name to its logical path: slash separated, relative to the mount root. The root
// itself is refused.
func clean(name string) (string, error) {
	p := cleanDir(name)
	if p == "." {
		return "", &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return p, nil
}

// cleanDir is clean for a name that may be the root, which is ".".
func cleanDir(name string) string {
	p := strings.TrimPrefix(path.Clean("/"+name), "/")
	if p == "" {
		return "."
	}
	return p
}

func split(p string) []string {
	if p == "." {
		return nil
	}
	return strings.Split(p, "/")
}

func (m *Mount) host(p string) string { return filepath.Join(m.scratch, filepath.FromSlash(p)) }

func (m *Mount) up() error {
	if m.crashed.Load() || m.down {
		return ErrCrashed
	}
	return nil
}

// MarkCrashed freezes this mount at the current instant. It takes no lock, so a fault hook
// that already holds the mount may call it; after it returns every operation reports
// [ErrCrashed] until a later [Disk.Rollback] and [Disk.Restart].
func (m *Mount) MarkCrashed() { m.crashed.Store(true) }

// lookup resolves logical path p ("." is the root) in the live or the durable namespace.
func (m *Mount) lookup(p string, durable bool) (dirent, error) {
	cur := dirent{dir: true, id: m.root}
	for _, c := range split(p) {
		if !cur.dir {
			return dirent{}, syscall.ENOTDIR
		}
		names := m.dirs[cur.id].live
		if durable {
			names = m.dirs[cur.id].dur
		}
		e, ok := names[c]
		if !ok {
			return dirent{}, syscall.ENOENT
		}
		cur = e
	}
	return cur, nil
}

// parent resolves p's parent directory in the live namespace and returns it with p's last
// element.
func (m *Mount) parent(p string) (*dirNode, string, error) {
	e, err := m.lookup(path.Dir(p), false)
	if err != nil {
		return nil, "", err
	}
	if !e.dir {
		return nil, "", syscall.ENOTDIR
	}
	return m.dirs[e.id], path.Base(p), nil
}

// implicitParents creates p's missing ancestors for the direct API, whose directories are
// implicit: each one is committed at once, so it is in both namespaces.
func (m *Mount) implicitParents(p string) error {
	cur := m.dirs[m.root]
	at := "."
	for _, c := range split(path.Dir(p)) {
		at = path.Join(at, c)
		if e, ok := cur.live[c]; ok {
			if !e.dir {
				return syscall.ENOTDIR
			}
			cur = m.dirs[e.id]
			continue
		}
		id := m.newDir(0o700)
		cur.live[c] = dirent{dir: true, id: id}
		cur.dur[c] = dirent{dir: true, id: id}
		if err := hostMkdir(m.host(at)); err != nil {
			return err
		}
		cur = m.dirs[id]
	}
	return nil
}

// lookupOrCreate resolves name for an open with flag, creating the inode on O_CREATE. implicit
// creates missing parent directories (the direct API); without it a missing parent is ENOENT,
// as open(2) reports. It returns the inode and its logical path.
func (m *Mount) lookupOrCreate(name string, flag int, perm fs.FileMode, implicit bool) (*inode, string, error) {
	p, err := clean(name)
	if err != nil {
		return nil, "", err
	}
	if err := m.up(); err != nil {
		return nil, "", err
	}
	e, err := m.lookup(p, false)
	if err == nil {
		if e.dir {
			return nil, "", &fs.PathError{Op: "open", Path: p, Err: syscall.EISDIR}
		}
		if flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL {
			return nil, "", &fs.PathError{Op: "open", Path: p, Err: syscall.EEXIST}
		}
		n := m.inodes[e.id]
		if flag&os.O_TRUNC != 0 {
			if err := n.truncate(0); err != nil {
				return nil, "", err
			}
			n.mtime = now()
		}
		return n, p, nil
	}
	if !errors.Is(err, syscall.ENOENT) || flag&os.O_CREATE == 0 {
		return nil, "", &fs.PathError{Op: "open", Path: p, Err: err}
	}
	if implicit {
		if err := m.implicitParents(p); err != nil {
			return nil, "", &fs.PathError{Op: "open", Path: p, Err: err}
		}
	}
	dir, base, err := m.parent(p)
	if err != nil {
		return nil, "", &fs.PathError{Op: "open", Path: p, Err: err}
	}
	kf, err := newKernelFile(m.scratch)
	if err != nil {
		return nil, "", err
	}
	m.nextID++
	n := &inode{ino: m.nextID, f: kf, perm: perm & fs.ModePerm, mtime: now()}
	m.inodes[n.ino] = n
	dir.live[base] = dirent{id: n.ino}
	dir.mtime = n.mtime
	if err := hostSymlink(procPath(n.f), m.host(p)); err != nil {
		return nil, "", err
	}
	return n, p, nil
}

// OpenFile opens name as a raw *os.File, with os.OpenFile's flags (O_CREATE, O_EXCL, O_TRUNC,
// O_APPEND and the access mode). Writes through it bypass the package, so the inode switches to
// snapshot journaling and the caller reports each fsync with Sync. Its signature matches bbolt's
// Options.OpenFile.
func (m *Mount) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, p, err := m.lookupOrCreate(name, flag, perm, true)
	if err != nil {
		return nil, err
	}
	if err := n.toSnapshot(); err != nil {
		return nil, err
	}
	return reopen(n.f, flag&(os.O_RDONLY|os.O_WRONLY|os.O_RDWR|os.O_APPEND), p)
}

// Open opens name as a journaled [File], with os.OpenFile's flags (perm is not taken: files
// are created 0600).
func (m *Mount) Open(name string, flag int) (*File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, p, err := m.lookupOrCreate(name, flag, 0o600, true)
	if err != nil {
		return nil, err
	}
	acc := flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR)
	osf, err := reopen(n.f, acc, p)
	if err != nil {
		return nil, err
	}
	return &File{m: m, n: n, f: osf, gen: m.gen, append: flag&os.O_APPEND != 0, acc: acc}, nil
}

// Mkdir creates the directory name. Like mkdir(2) its parent must exist, and the new name is
// durable only once SyncDir commits the parent.
func (m *Mount) Mkdir(name string, perm fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := clean(name)
	if err != nil {
		return err
	}
	if err := m.up(); err != nil {
		return err
	}
	if _, err := m.lookup(p, false); err == nil {
		return &fs.PathError{Op: "mkdir", Path: p, Err: syscall.EEXIST}
	}
	dir, base, err := m.parent(p)
	if err != nil {
		return &fs.PathError{Op: "mkdir", Path: p, Err: err}
	}
	id := m.newDir(perm)
	dir.live[base] = dirent{dir: true, id: id}
	dir.mtime = m.dirs[id].mtime
	return hostMkdir(m.host(p))
}

// OnSync installs an observer for durability barriers. It is told about every Sync (dir false)
// and SyncDir (dir true) attempt, including one a fault or a frozen crash discards, and runs
// under the mount's lock.
func (m *Mount) OnSync(fn func(dir bool)) {
	m.mu.Lock()
	m.syncHook = fn
	m.mu.Unlock()
}

// Sync commits name's data to its durable image, as fsync on a handle to it would. It is how a
// raw handle's owner reports an fsync the package cannot see.
func (m *Mount) Sync(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.syncHook != nil {
		m.syncHook(false)
	}
	p, err := clean(name)
	if err != nil {
		return err
	}
	if err := m.up(); err != nil {
		return err
	}
	e, err := m.lookup(p, false)
	if err == nil && e.dir {
		err = syscall.EISDIR
	}
	if err != nil {
		return &fs.PathError{Op: "sync", Path: p, Err: err}
	}
	return m.syncInode(m.inodes[e.id], p)
}

func (m *Mount) syncInode(n *inode, p string) error {
	if m.frozen.Load() {
		m.noteFlush()
		return nil // the crash instant is already frozen: success, no commit
	}
	if m.faults.FailSync != nil && m.faults.FailSync(p) {
		return &fs.PathError{Op: "sync", Path: p, Err: syscall.EIO}
	}
	if m.faults.LoseSync != nil && m.faults.LoseSync(p) {
		m.noteFlush()
		return nil
	}
	if err := n.sync(p, m.faults.Tear); err != nil {
		return err
	}
	m.noteFlush()
	return nil
}

// SyncDir commits the names directly inside dir ("." or "" is the root): each create, mkdir,
// rename and unlink there since the last SyncDir of dir becomes durable.
func (m *Mount) SyncDir(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.syncHook != nil {
		m.syncHook(true)
	}
	if err := m.up(); err != nil {
		return err
	}
	return m.syncDir(cleanDir(dir))
}

func (m *Mount) syncDir(d string) error {
	if m.frozen.Load() {
		m.noteFlush()
		return nil // the crash instant is already frozen: success, no commit
	}
	if m.faults.LoseDirSync != nil && m.faults.LoseDirSync(d) {
		m.noteFlush()
		return nil
	}
	e, err := m.lookup(d, false)
	if err == nil && !e.dir {
		err = syscall.ENOTDIR
	}
	if err != nil {
		return &fs.PathError{Op: "syncdir", Path: d, Err: err}
	}
	dn := m.dirs[e.id]
	dn.dur = maps.Clone(dn.live)
	m.noteFlush()
	return nil
}

// Rename moves oldname to newname, replacing newname if it exists, with rename(2)'s rules: a
// directory replaces only an empty directory, a file only a file, and a directory cannot move
// below itself. Moving a directory moves everything in it. Like rename(2) it is durable only
// once SyncDir commits both parents. A missing parent of newname is created implicitly.
func (m *Mount) Rename(oldname, newname string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rename(oldname, newname, true)
}

func (m *Mount) rename(oldname, newname string, implicit bool) error {
	op, err := clean(oldname)
	if err != nil {
		return err
	}
	np, err := clean(newname)
	if err != nil {
		return err
	}
	if err := m.up(); err != nil {
		return err
	}
	fail := func(err error) error { return &os.LinkError{Op: "rename", Old: op, New: np, Err: err} }
	oe, err := m.lookup(op, false)
	if err != nil {
		return fail(err)
	}
	if op == np {
		return nil
	}
	if oe.dir && strings.HasPrefix(np+"/", op+"/") {
		return fail(syscall.EINVAL)
	}
	if implicit {
		if err := m.implicitParents(np); err != nil {
			return fail(err)
		}
	}
	od, ob, err := m.parent(op)
	if err != nil {
		return fail(err)
	}
	nd, nb, err := m.parent(np)
	if err != nil {
		return fail(err)
	}
	if ne, err := m.lookup(np, false); err == nil {
		switch {
		case oe.dir && !ne.dir:
			return fail(syscall.ENOTDIR)
		case !oe.dir && ne.dir:
			return fail(syscall.EISDIR)
		case oe.dir && len(m.dirs[ne.id].live) > 0:
			return fail(syscall.ENOTEMPTY)
		}
	}
	delete(od.live, ob)
	nd.live[nb] = oe
	t := now()
	od.mtime, nd.mtime = t, t
	return hostRename(m.host(op), m.host(np))
}

// Remove unlinks name, a file or an empty directory. Open handles keep the inode; it is durable
// as unlinked only once SyncDir commits its parent.
func (m *Mount) Remove(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := clean(name)
	if err != nil {
		return err
	}
	if err := m.up(); err != nil {
		return err
	}
	e, err := m.lookup(p, false)
	if err != nil {
		return &fs.PathError{Op: "remove", Path: p, Err: err}
	}
	if e.dir && len(m.dirs[e.id].live) > 0 {
		return &fs.PathError{Op: "remove", Path: p, Err: syscall.ENOTEMPTY}
	}
	dir, base, _ := m.parent(p)
	delete(dir.live, base)
	dir.mtime = now()
	if e.dir {
		return hostRmdir(m.host(p))
	}
	return hostUnlink(m.host(p))
}

// RemoveAll removes name and, for a directory, everything below it, as os.RemoveAll does. A
// missing name is not an error; the root is emptied rather than removed. Like Remove it is
// durable only once SyncDir commits the parent.
func (m *Mount) RemoveAll(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return err
	}
	p := cleanDir(name)
	if p == "." {
		root := m.dirs[m.root]
		for c := range root.live {
			delete(root.live, c)
			if err := hostRemoveAll(m.host(c)); err != nil {
				return err
			}
		}
		root.mtime = now()
		return nil
	}
	if _, err := m.lookup(p, false); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil
		}
		return &fs.PathError{Op: "removeall", Path: p, Err: err}
	}
	dir, base, _ := m.parent(p)
	delete(dir.live, base)
	dir.mtime = now()
	return hostRemoveAll(m.host(p))
}

// Chtimes sets name's modification time. A zero mtime leaves it unchanged, as os.Chtimes does;
// access times are not kept.
func (m *Mount) Chtimes(name string, mtime time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return err
	}
	p := cleanDir(name)
	e, err := m.lookup(p, false)
	if err != nil {
		return &fs.PathError{Op: "chtimes", Path: p, Err: err}
	}
	if mtime.IsZero() {
		return nil
	}
	if e.dir {
		m.dirs[e.id].mtime = mtime.UnixNano()
	} else {
		m.inodes[e.id].mtime = mtime.UnixNano()
	}
	return nil
}

// Chmod sets name's permission bits; the setuid, setgid and sticky bits are not kept. Like an
// mtime, the bits are metadata a crash keeps as they were last set.
func (m *Mount) Chmod(name string, mode fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return err
	}
	p := cleanDir(name)
	e, err := m.lookup(p, false)
	if err != nil {
		return &fs.PathError{Op: "chmod", Path: p, Err: err}
	}
	if e.dir {
		m.dirs[e.id].perm = mode & fs.ModePerm
	} else {
		m.inodes[e.id].perm = mode & fs.ModePerm
	}
	return nil
}

// Truncate sets name's size, as os.Truncate does: a shrink is journaled like a descriptor's
// Truncate, so a crash before the next sync restores the cut bytes.
func (m *Mount) Truncate(name string, size int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return err
	}
	p := cleanDir(name)
	e, err := m.lookup(p, false)
	switch {
	case err != nil:
		return &fs.PathError{Op: "truncate", Path: p, Err: err}
	case e.dir:
		return &fs.PathError{Op: "truncate", Path: p, Err: syscall.EISDIR}
	case size < 0:
		return &fs.PathError{Op: "truncate", Path: p, Err: syscall.EINVAL}
	}
	n := m.inodes[e.id]
	n.mtime = now()
	return n.truncate(size)
}

// FileInfo is the virtual view of one file or directory.
type FileInfo struct {
	Path        string      // logical path
	Size        int64       // live size; 0 for a directory
	DurableSize int64       // size of the durable image; 0 for a directory
	Dir         bool        // a directory
	Mode        fs.FileMode // permission bits, plus fs.ModeDir for a directory
	ModTime     time.Time   // the clock reading of the last change
	ino         uint64
}

// Stat reports name's virtual size, durable size, mode and modification time. "." is the root.
func (m *Mount) Stat(name string) (FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return FileInfo{}, err
	}
	return m.stat(cleanDir(name))
}

func (m *Mount) stat(p string) (FileInfo, error) {
	e, err := m.lookup(p, false)
	if err != nil {
		return FileInfo{}, &fs.PathError{Op: "stat", Path: p, Err: err}
	}
	if e.dir {
		d := m.dirs[e.id]
		return FileInfo{Path: p, Dir: true, Mode: fs.ModeDir | d.perm, ModTime: time.Unix(0, d.mtime), ino: d.id}, nil
	}
	return m.statInode(p, m.inodes[e.id])
}

func (m *Mount) statInode(p string, n *inode) (FileInfo, error) {
	size, err := n.size()
	if err != nil {
		return FileInfo{}, err
	}
	return FileInfo{Path: p, Size: size, DurableSize: n.durableSize(), Mode: n.perm,
		ModTime: time.Unix(0, n.mtime), ino: n.ino}, nil
}

// tree is every name reachable from the root through one namespace, by logical path. A
// directory reached twice (committed names from different epochs can form a loop) is walked
// once.
func (m *Mount) tree(durable bool) map[string]dirent {
	out := map[string]dirent{}
	seen := map[uint64]bool{}
	var walk func(id uint64, at string)
	walk = func(id uint64, at string) {
		if seen[id] {
			return
		}
		seen[id] = true
		names := m.dirs[id].live
		if durable {
			names = m.dirs[id].dur
		}
		for c, e := range names {
			p := path.Join(at, c)
			out[p] = e
			if e.dir {
				walk(e.id, p)
			}
		}
	}
	walk(m.root, ".")
	return out
}

// freeze captures the durable image and makes every later sync a no-op. The caller holds no
// mount lock; a write already inside the mount finishes first, so the captured image is exactly
// the durable state at the instant the freeze returned.
func (m *Mount) freeze() (*Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &Snapshot{node: m.node, root: m.root, dirs: map[uint64]dirSnapshot{}, files: map[uint64]fileSnapshot{}}
	root, ok := m.dirs[m.root]
	if !ok {
		return nil, errors.New("vfs: mount has no root directory")
	}
	s.dirs[m.root] = dirSnapshot{perm: root.perm, mtime: root.mtime, dur: maps.Clone(root.dur)}
	for _, e := range m.tree(true) {
		if e.dir {
			d := m.dirs[e.id]
			if d == nil {
				continue
			}
			s.dirs[e.id] = dirSnapshot{perm: d.perm, mtime: d.mtime, dur: maps.Clone(d.dur)}
			continue
		}
		n := m.inodes[e.id]
		if n == nil {
			continue
		}
		img, err := n.durableImage()
		if err != nil {
			return nil, err
		}
		s.files[e.id] = fileSnapshot{ino: e.id, perm: n.perm, mtime: n.durMtime, data: img}
	}
	m.frozen.Store(true)
	return s, nil
}

// freezeLive captures the live namespace and live file bytes, then freezes the mount so a
// stop callback's later syncs cannot commit. It is freeze for a process crash, where the OS page
// cache survives and the last writes are the ones that come back.
func (m *Mount) freezeLive() (*Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &Snapshot{node: m.node, root: m.root, dirs: map[uint64]dirSnapshot{}, files: map[uint64]fileSnapshot{}}
	root, ok := m.dirs[m.root]
	if !ok {
		return nil, errors.New("vfs: mount has no root directory")
	}
	s.dirs[m.root] = dirSnapshot{perm: root.perm, mtime: root.mtime, dur: maps.Clone(root.live)}
	for _, e := range m.tree(false) {
		if e.dir {
			d := m.dirs[e.id]
			if d == nil {
				continue
			}
			s.dirs[e.id] = dirSnapshot{perm: d.perm, mtime: d.mtime, dur: maps.Clone(d.live)}
			continue
		}
		n := m.inodes[e.id]
		if n == nil {
			continue
		}
		img, err := n.readAll()
		if err != nil {
			return nil, err
		}
		s.files[e.id] = fileSnapshot{ino: e.id, perm: n.perm, mtime: n.mtime, data: img}
	}
	m.frozen.Store(true)
	return s, nil
}

// restore replaces this mount with a frozen image on fresh kernel objects and leaves it down.
func (m *Mount) restore(s *Snapshot) error {
	if s == nil {
		return errors.New("vfs: nil snapshot")
	}
	if s.node != m.node {
		return fmt.Errorf("vfs: snapshot of node %q cannot restore node %q", s.node, m.node)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, n := range m.inodes {
		errs = append(errs, n.f.Close())
	}
	m.inodes = map[uint64]*inode{}
	m.dirs = map[uint64]*dirNode{}
	m.root = s.root
	for id, d := range s.dirs {
		m.dirs[id] = &dirNode{id: id, perm: d.perm, mtime: d.mtime, live: maps.Clone(d.dur), dur: maps.Clone(d.dur)}
	}
	for id, f := range s.files {
		kf, err := newKernelFile(m.scratch)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		if len(f.data) > 0 {
			if err := fdWriteAt(int(kf.Fd()), f.data, 0); err != nil {
				_ = kf.Close()
				return errors.Join(append(errs, err)...)
			}
		}
		m.inodes[id] = &inode{ino: id, f: kf, durSize: int64(len(f.data)), perm: f.perm, mtime: f.mtime, durMtime: f.mtime}
	}
	m.gen++
	m.down = true
	m.crashed.Store(true)
	m.frozen.Store(false)
	errs = append(errs, m.rebuildMirror())
	return errors.Join(errs...)
}

// crash rolls the mount back to its durable namespace and images on fresh kernel objects.
func (m *Mount) crash() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.crashed.Store(true)
	m.frozen.Store(false)
	m.gen++
	m.down = true
	keepDirs := map[uint64]bool{m.root: true}
	images := map[uint64][]byte{}
	for _, e := range m.tree(true) {
		if e.dir {
			keepDirs[e.id] = true
			continue
		}
		if _, ok := images[e.id]; ok {
			continue
		}
		img, err := m.inodes[e.id].durableImage()
		if err != nil {
			return err
		}
		images[e.id] = img
	}
	var errs []error
	mtimes := map[uint64]int64{}
	perms := map[uint64]fs.FileMode{}
	for ino, n := range m.inodes {
		mtimes[ino], perms[ino] = n.durMtime, n.perm
		errs = append(errs, n.f.Close())
	}
	m.inodes = map[uint64]*inode{}
	for ino, img := range images {
		kf, err := newKernelFile(m.scratch)
		if err != nil {
			return err
		}
		if err := fdWriteAt(int(kf.Fd()), img, 0); err != nil {
			return err
		}
		m.inodes[ino] = &inode{ino: ino, f: kf, durSize: int64(len(img)), perm: perms[ino],
			mtime: mtimes[ino], durMtime: mtimes[ino]}
	}
	for id, d := range m.dirs {
		if !keepDirs[id] {
			delete(m.dirs, id)
			continue
		}
		d.live = maps.Clone(d.dur)
	}
	errs = append(errs, m.rebuildMirror())
	return errors.Join(errs...)
}

func (m *Mount) close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.crashed.Store(true)
	var errs []error
	for _, n := range m.inodes {
		errs = append(errs, n.f.Close())
	}
	m.inodes = map[uint64]*inode{}
	m.down = true
	m.gen++
	errs = append(errs, hostRemoveAll(m.scratch))
	return errors.Join(errs...)
}

func (m *Mount) digest(h interface{ Write([]byte) (int, error) }) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	live, dur := m.tree(false), m.tree(true)
	names := make([]string, 0, len(live)+len(dur))
	for p := range live {
		names = append(names, p)
	}
	for p := range dur {
		if _, ok := live[p]; !ok {
			names = append(names, p)
		}
	}
	sort.Strings(names)
	for _, p := range names {
		l, err := m.entryDigest(live, p, false)
		if err != nil {
			return err
		}
		d, err := m.entryDigest(dur, p, true)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(h, "%q %q %s %s\n", m.node, p, l, d); err != nil {
			return err
		}
	}
	return nil
}

// entryDigest is one namespace's view of p: "dir", "<size> <sha256>" for a file's live or
// durable bytes, or "-1 -" when p is absent there.
func (m *Mount) entryDigest(names map[string]dirent, p string, durable bool) (string, error) {
	e, ok := names[p]
	switch {
	case !ok:
		return "-1 -", nil
	case e.dir:
		return "dir", nil
	}
	var b []byte
	var err error
	if durable {
		b, err = m.inodes[e.id].durableImage()
	} else {
		b, err = m.inodes[e.id].readAll()
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d %s", len(b), sum(b)), nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// rebuildMirror makes the scratch directory mirror the live namespace again after a crash:
// directories as host directories, files as symlinks to their kernel objects through /proc.
// O_TMPFILE inodes have no name, so the directory holds only the mirror.
func (m *Mount) rebuildMirror() error {
	if err := hostClearDir(m.scratch); err != nil {
		return err
	}
	live := m.tree(false)
	names := make([]string, 0, len(live))
	for p := range live {
		names = append(names, p)
	}
	sort.Strings(names) // a parent sorts before its children
	for _, p := range names {
		e := live[p]
		var err error
		if e.dir {
			err = hostMkdir(m.host(p))
		} else {
			err = hostSymlink(procPath(m.inodes[e.id].f), m.host(p))
		}
		if err != nil {
			return err
		}
	}
	return nil
}
