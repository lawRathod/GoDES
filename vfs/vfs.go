// Package vfs is a per-node simulated disk with a durability boundary.
//
// A [Disk] holds one [Mount] per node name. Each mount has its own inode table, a live
// namespace and a durable namespace, and a fresh scratch directory on the host that mirrors the
// live names (each file is a symlink to its kernel object, so a host path open reaches the same
// bytes). File bytes live in memfd objects (an O_TMPFILE in the scratch directory when
// memfd_create fails), so mmap, pread, pwrite, ftruncate and fstat work on a real kernel object.
//
// # Durability
//
// Writes change the live image at once. What survives [Disk.Crash] is the durable image:
//
//   - file data is committed by a file sync ([File.Sync] or [Mount.Sync]);
//   - names are committed by a directory sync ([Mount.SyncDir]): a create, rename or unlink
//     that no SyncDir of its parent committed is rolled back by a crash;
//   - an inode survives a crash only when a durable name refers to it, and then holds its
//     durable image (empty when its data was never synced).
//
// Two journaling modes keep the durable image:
//
//   - journaled: writes through a [File] wrapper record an undo log first. For each inode the
//     log holds, per byte range below the size at the last sync, the bytes that range held at
//     the last sync (the first write to a range in an epoch wins), and a shrinking truncate
//     records the removed tail. A crash truncates to the synced size and replays the log.
//   - snapshot: a raw *os.File (from [Mount.OpenFile] or [File.OS]) writes straight to the
//     kernel object, out of the package's sight. The inode then keeps a copy of its durable
//     image; Sync compares the live bytes with it and commits the difference, and a crash
//     restores it. This is the mode for bbolt, which needs a concrete *os.File and calls
//     fdatasync on its descriptor, so the caller reports the sync with [Mount.Sync].
//
// Interposing on raw descriptors is a later phase; until then the writer tells the disk.
//
// # Faults
//
// [Faults] holds explicit hooks: a lost sync (success returned, nothing committed) and a torn
// write (only a prefix takes effect, the full count is returned).
//
// # Digest
//
// [Disk.Digest] is a SHA-256 over every mount's names in sorted order, with each name's live and
// durable size and content hash. Host scratch paths, descriptors, inode numbers and addresses
// never enter it, so the same operations give the same digest in every process.
package vfs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// ErrCrashed is returned by a mount between [Disk.Crash] and [Disk.Restart], and by a handle
// opened before the crash.
var ErrCrashed = errors.New("vfs: node crashed")

// Faults are explicit fault hooks for one mount. A nil hook injects nothing. A hook's path is
// the logical path: the name a [File] was opened with, or the name passed to Sync or SyncDir.
type Faults struct {
	// LoseSync reports whether the sync of path (a file for Sync, a directory for SyncDir) is
	// lost: the call returns nil and commits nothing.
	LoseSync func(path string) bool
	// Tear returns how many leading bytes of a write of n bytes at off to path take effect; a
	// value outside [0, n) means all of them. It is consulted for each WriteAt on a journaled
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
}

// New returns an empty disk.
func New() *Disk { return &Disk{mounts: map[string]*Mount{}} }

// Mount returns node's mount, creating it and its scratch directory on first use.
func (d *Disk) Mount(node string) (*Mount, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m := d.mounts[node]; m != nil {
		return m, nil
	}
	dir, err := os.MkdirTemp("", "godes-vfs-")
	if err != nil {
		return nil, err
	}
	m := &Mount{
		node:    node,
		scratch: dir,
		inodes:  map[uint64]*inode{},
		live:    map[string]uint64{},
		durable: map[string]uint64{},
	}
	d.mounts[node] = m
	return m, nil
}

func (d *Disk) mount(node string) (*Mount, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.mounts[node]
	if m == nil {
		return nil, fmt.Errorf("vfs: no mount for node %q", node)
	}
	return m, nil
}

// Crash cuts node's power: every inode rolls back to its durable image, inodes without a
// durable name are dropped, and uncommitted creates, renames and unlinks are undone. Handles
// opened before the crash are stale: File wrappers return ErrCrashed, and raw *os.File handles
// keep the old kernel objects, which no longer belong to the mount, so callers must close them.
// The mount refuses operations until Restart.
func (d *Disk) Crash(node string) error {
	m, err := d.mount(node)
	if err != nil {
		return err
	}
	return m.crash()
}

// Restart brings node back: the durable image is the new baseline, so its live and durable
// images are equal and the next epoch starts empty.
func (d *Disk) Restart(node string) error {
	m, err := d.mount(node)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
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
	return errors.Join(errs...)
}

// Digest is the SHA-256, in hex, of every mount's state: for each mount in node order and each
// name in its live or durable namespace in path order, the live size and content hash and the
// durable size and content hash (-1 and empty when the name is absent from that namespace).
func (d *Disk) Digest() (string, error) {
	d.mu.Lock()
	mounts := make([]*Mount, 0, len(d.mounts))
	for _, m := range d.mounts {
		mounts = append(mounts, m)
	}
	d.mu.Unlock()
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].node < mounts[j].node })
	h := sha256.New()
	for _, m := range mounts {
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
	faults  Faults
	down    bool
	gen     uint64 // bumped by every crash; handles from an older gen are stale
	nextIno uint64
	inodes  map[uint64]*inode
	live    map[string]uint64 // logical path -> inode
	durable map[string]uint64 // the namespace as of the last directory syncs
}

// Node is the mount's node name.
func (m *Mount) Node() string { return m.node }

// Dir is the host scratch directory that mirrors the live names. It is a host detail: nothing
// derived from it enters the digest.
func (m *Mount) Dir() string { return m.scratch }

// SetFaults installs the mount's fault hooks.
func (m *Mount) SetFaults(f Faults) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.faults = f
}

// clean maps a name to its logical path: slash separated, relative to the mount root.
func clean(name string) (string, error) {
	p := strings.TrimPrefix(path.Clean("/"+name), "/")
	if p == "" {
		return "", &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return p, nil
}

// cleanDir is clean for a directory, where the root is ".".
func cleanDir(name string) string {
	p := strings.TrimPrefix(path.Clean("/"+name), "/")
	if p == "" {
		return "."
	}
	return p
}

func (m *Mount) up() error {
	if m.down {
		return ErrCrashed
	}
	return nil
}

// lookupOrCreate resolves name for an open with flag, creating the inode on O_CREATE. It
// returns the inode and its logical path.
func (m *Mount) lookupOrCreate(name string, flag int) (*inode, string, error) {
	p, err := clean(name)
	if err != nil {
		return nil, "", err
	}
	if err := m.up(); err != nil {
		return nil, "", err
	}
	if ino, ok := m.live[p]; ok {
		if flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL {
			return nil, "", &fs.PathError{Op: "open", Path: p, Err: fs.ErrExist}
		}
		n := m.inodes[ino]
		if flag&os.O_TRUNC != 0 {
			if err := n.truncate(0); err != nil {
				return nil, "", err
			}
		}
		return n, p, nil
	}
	if flag&os.O_CREATE == 0 {
		return nil, "", &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	kf, err := newKernelFile(m.scratch)
	if err != nil {
		return nil, "", err
	}
	m.nextIno++
	n := &inode{ino: m.nextIno, f: kf}
	m.inodes[n.ino] = n
	m.live[p] = n.ino
	if err := m.mirrorLink(p, n); err != nil {
		return nil, "", err
	}
	return n, p, nil
}

// OpenFile opens name as a raw *os.File, with os.OpenFile's flags (O_CREATE, O_EXCL, O_TRUNC,
// O_APPEND and the access mode; perm is ignored). Writes through it bypass the package, so the
// inode switches to snapshot journaling and the caller reports each fsync with Sync. Its
// signature matches bbolt's Options.OpenFile.
func (m *Mount) OpenFile(name string, flag int, _ os.FileMode) (*os.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, p, err := m.lookupOrCreate(name, flag)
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
	n, p, err := m.lookupOrCreate(name, flag)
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

// Sync commits name's data to its durable image, as fsync on a handle to it would. It is how a
// raw handle's owner reports an fsync the package cannot see.
func (m *Mount) Sync(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := clean(name)
	if err != nil {
		return err
	}
	if err := m.up(); err != nil {
		return err
	}
	ino, ok := m.live[p]
	if !ok {
		return &fs.PathError{Op: "sync", Path: p, Err: fs.ErrNotExist}
	}
	return m.syncInode(m.inodes[ino], p)
}

func (m *Mount) syncInode(n *inode, p string) error {
	if m.faults.LoseSync != nil && m.faults.LoseSync(p) {
		return nil
	}
	return n.sync(p, m.faults.Tear)
}

// SyncDir commits the names directly inside dir ("." or "" is the root): each create, rename
// and unlink there since the last SyncDir of dir becomes durable.
func (m *Mount) SyncDir(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.up(); err != nil {
		return err
	}
	d := cleanDir(dir)
	if m.faults.LoseSync != nil && m.faults.LoseSync(d) {
		return nil
	}
	for p := range m.durable {
		if path.Dir(p) == d {
			if _, ok := m.live[p]; !ok {
				delete(m.durable, p)
			}
		}
	}
	for p, ino := range m.live {
		if path.Dir(p) == d {
			m.durable[p] = ino
		}
	}
	return nil
}

// Rename moves oldname to newname, replacing newname if it exists. Like rename(2) it is
// durable only once SyncDir commits both parents.
func (m *Mount) Rename(oldname, newname string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	ino, ok := m.live[op]
	if !ok {
		return &os.LinkError{Op: "rename", Old: op, New: np, Err: fs.ErrNotExist}
	}
	if op == np {
		return nil
	}
	delete(m.live, op)
	m.live[np] = ino
	return m.mirrorRename(op, np)
}

// Remove unlinks name. Open handles keep the inode; it is durable as unlinked only once SyncDir
// commits its parent.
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
	if _, ok := m.live[p]; !ok {
		return &fs.PathError{Op: "remove", Path: p, Err: fs.ErrNotExist}
	}
	delete(m.live, p)
	return os.Remove(filepath.Join(m.scratch, filepath.FromSlash(p)))
}

// FileInfo is the virtual view of one file.
type FileInfo struct {
	Path        string // logical path
	Size        int64  // live size
	DurableSize int64  // size of the durable image
}

// Stat reports name's virtual size and durable size.
func (m *Mount) Stat(name string) (FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := clean(name)
	if err != nil {
		return FileInfo{}, err
	}
	if err := m.up(); err != nil {
		return FileInfo{}, err
	}
	ino, ok := m.live[p]
	if !ok {
		return FileInfo{}, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
	}
	n := m.inodes[ino]
	size, err := n.size()
	if err != nil {
		return FileInfo{}, err
	}
	return FileInfo{Path: p, Size: size, DurableSize: n.durableSize()}, nil
}

// crash rolls the mount back to its durable namespace and images on fresh kernel objects.
func (m *Mount) crash() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen++
	m.down = true
	images := map[uint64][]byte{}
	for _, ino := range m.durable {
		if _, ok := images[ino]; ok {
			continue
		}
		img, err := m.inodes[ino].durableImage()
		if err != nil {
			return err
		}
		images[ino] = img
	}
	var errs []error
	for _, n := range m.inodes {
		errs = append(errs, n.f.Close())
	}
	m.inodes = map[uint64]*inode{}
	for ino, img := range images {
		kf, err := newKernelFile(m.scratch)
		if err != nil {
			return err
		}
		if _, err := kf.WriteAt(img, 0); err != nil {
			return err
		}
		m.inodes[ino] = &inode{ino: ino, f: kf, durSize: int64(len(img))}
	}
	m.live = map[string]uint64{}
	for p, ino := range m.durable {
		m.live[p] = ino
	}
	errs = append(errs, m.rebuildMirror())
	return errors.Join(errs...)
}

func (m *Mount) close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, n := range m.inodes {
		errs = append(errs, n.f.Close())
	}
	m.inodes = map[uint64]*inode{}
	m.down = true
	m.gen++
	errs = append(errs, os.RemoveAll(m.scratch))
	return errors.Join(errs...)
}

func (m *Mount) digest(h interface{ Write([]byte) (int, error) }) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := map[string]bool{}
	for p := range m.live {
		names[p] = true
	}
	for p := range m.durable {
		names[p] = true
	}
	sorted := make([]string, 0, len(names))
	for p := range names {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	for _, p := range sorted {
		liveSize, liveSum := int64(-1), ""
		if ino, ok := m.live[p]; ok {
			b, err := m.inodes[ino].readAll()
			if err != nil {
				return err
			}
			liveSize, liveSum = int64(len(b)), sum(b)
		}
		durSize, durSum := int64(-1), ""
		if ino, ok := m.durable[p]; ok {
			b, err := m.inodes[ino].durableImage()
			if err != nil {
				return err
			}
			durSize, durSum = int64(len(b)), sum(b)
		}
		if _, err := fmt.Fprintf(h, "%q %q %d %s %d %s\n", m.node, p, liveSize, liveSum, durSize, durSum); err != nil {
			return err
		}
	}
	return nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// The scratch directory mirrors the live namespace: one symlink per name to the inode's kernel
// object through /proc, so opening the host path reaches the live bytes.

func (m *Mount) mirrorLink(p string, n *inode) error {
	host := filepath.Join(m.scratch, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		return err
	}
	return os.Symlink(procPath(n.f), host)
}

func (m *Mount) mirrorRename(op, np string) error {
	src := filepath.Join(m.scratch, filepath.FromSlash(op))
	dst := filepath.Join(m.scratch, filepath.FromSlash(np))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

func (m *Mount) rebuildMirror() error {
	entries, err := os.ReadDir(m.scratch)
	if err != nil {
		return err
	}
	for _, e := range entries {
		// O_TMPFILE inodes have no name, so the directory holds only the mirror.
		if err := os.RemoveAll(filepath.Join(m.scratch, e.Name())); err != nil {
			return err
		}
	}
	for p, ino := range m.live {
		if err := m.mirrorLink(p, m.inodes[ino]); err != nil {
			return err
		}
	}
	return nil
}
