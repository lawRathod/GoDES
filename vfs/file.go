package vfs

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"sort"
	"syscall"
)

// sectorSize is the granularity at which a snapshot-mode Sync finds dirty extents.
const sectorSize = 512

// inode is one file's kernel object and the journal that keeps its durable image.
type inode struct {
	ino     uint64 // internal identity; never enters the digest
	f       *os.File
	durSize int64 // size at the last sync (journaled mode)
	undo    []undoRec
	perm    fs.FileMode
	// mtime is the clock reading of the last write, truncate or Chtimes; durMtime is mtime as
	// of the last sync, which is what a crash restores. Neither enters the digest.
	mtime, durMtime int64

	// snapshot mode: a raw handle writes behind the package's back, so the durable image is
	// kept whole instead of as an undo log.
	snapshot bool
	img      []byte
}

// undoRec holds the bytes [off, off+len(old)) had at the last sync. Records are sorted by off
// and do not overlap.
type undoRec struct {
	off int64
	old []byte
}

// The inode's own I/O uses raw syscalls on its descriptor (host_linux.go), never os.File
// methods: those cross internal/poll, whose hooks charge the bytes, apply machine.io faults and
// consult the file-cost model, none of which a journal read or a crash restore should see.

func (n *inode) size() (int64, error) { return fdSize(n.fd()) }

func (n *inode) fd() int { return int(n.f.Fd()) }

func (n *inode) readAll() ([]byte, error) {
	size, err := n.size()
	if err != nil {
		return nil, err
	}
	b := make([]byte, size)
	if err := fdReadAt(n.fd(), b, 0); err != nil {
		return nil, err
	}
	return b, nil
}

func (n *inode) durableSize() int64 {
	if n.snapshot {
		return int64(len(n.img))
	}
	return n.durSize
}

// durableImage is the content a crash would leave.
func (n *inode) durableImage() ([]byte, error) {
	if n.snapshot {
		return bytes.Clone(n.img), nil
	}
	b, err := n.readAll()
	if err != nil {
		return nil, err
	}
	b = resize(b, n.durSize)
	for _, r := range n.undo {
		copy(b[r.off:], r.old)
	}
	return b, nil
}

// resize truncates or zero-extends b to size.
func resize(b []byte, size int64) []byte {
	if int64(len(b)) >= size {
		return b[:size]
	}
	return append(b, make([]byte, size-int64(len(b)))...)
}

// toSnapshot switches the inode to snapshot journaling, materialising its durable image.
func (n *inode) toSnapshot() error {
	if n.snapshot {
		return nil
	}
	img, err := n.durableImage()
	if err != nil {
		return err
	}
	n.snapshot, n.img, n.undo = true, img, nil
	return nil
}

// journal records the bytes of [off, end) not yet journaled this epoch, below the synced size.
// The first write to a range in an epoch wins: a later write's old bytes are not the durable
// ones.
func (n *inode) journal(off, end int64) error {
	if n.snapshot {
		return nil
	}
	end = min(end, n.durSize)
	if off >= end {
		return nil
	}
	var gaps [][2]int64
	cur := off
	for _, r := range n.undo {
		rEnd := r.off + int64(len(r.old))
		if rEnd <= cur {
			continue
		}
		if r.off >= end {
			break
		}
		if r.off > cur {
			gaps = append(gaps, [2]int64{cur, r.off})
		}
		cur = rEnd
		if cur >= end {
			break
		}
	}
	if cur < end {
		gaps = append(gaps, [2]int64{cur, end})
	}
	for _, g := range gaps {
		old := make([]byte, g[1]-g[0])
		if err := fdReadAt(n.fd(), old, g[0]); err != nil {
			return err
		}
		n.undo = append(n.undo, undoRec{off: g[0], old: old})
	}
	sort.Slice(n.undo, func(i, j int) bool { return n.undo[i].off < n.undo[j].off })
	return nil
}

// truncate journals the removed tail of a shrink, then truncates.
func (n *inode) truncate(size int64) error {
	cur, err := n.size()
	if err != nil {
		return err
	}
	if size < cur {
		if err := n.journal(size, cur); err != nil {
			return err
		}
	}
	return fdTruncate(n.fd(), size)
}

// sync commits the live image. In snapshot mode each dirty extent is offered to tear.
func (n *inode) sync(p string, tear func(string, int64, int) int) error {
	n.durMtime = n.mtime
	if !n.snapshot {
		size, err := n.size()
		if err != nil {
			return err
		}
		n.durSize, n.undo = size, nil
		return nil
	}
	cur, err := n.readAll()
	if err != nil {
		return err
	}
	img := resize(n.img, int64(len(cur)))
	for off := 0; off < len(cur); {
		if bytes.Equal(sector(cur, off), sector(img, off)) {
			off += sectorSize
			continue
		}
		end := off + sectorSize
		for end < len(cur) && !bytes.Equal(sector(cur, end), sector(img, end)) {
			end += sectorSize
		}
		end = min(end, len(cur))
		keep := end - off
		if tear != nil {
			if k := tear(p, int64(off), keep); k >= 0 && k < keep {
				keep = k
			}
		}
		copy(img[off:off+keep], cur[off:off+keep])
		off = end
	}
	n.img = img
	return nil
}

func sector(b []byte, off int) []byte {
	return b[off:min(off+sectorSize, len(b))]
}

// File is a journaled handle: WriteAt, Write and Truncate record the undo log before they
// reach the kernel object, and Sync commits it.
type File struct {
	m      *Mount
	n      *inode
	f      *os.File
	gen    uint64
	append bool
	acc    int
}

// live checks the handle under the mount lock.
func (f *File) live() error {
	if f.gen != f.m.gen {
		return ErrCrashed
	}
	return f.m.up()
}

// Name is the file's logical path at open.
func (f *File) Name() string { return f.f.Name() }

// OS returns a raw *os.File on the same bytes, for mmap and other calls the wrapper does not
// carry. Writes through it bypass the undo log, so the inode switches to snapshot journaling.
// The caller closes it.
func (f *File) OS() (*os.File, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.live(); err != nil {
		return nil, err
	}
	if err := f.n.toSnapshot(); err != nil {
		return nil, err
	}
	return reopen(f.n.f, f.acc, f.f.Name())
}

// WriteAt journals, then writes b at off. A torn write applies only a prefix and still returns
// len(b) (see [Faults]).
func (f *File) WriteAt(b []byte, off int64) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return f.writeAt(b, off)
}

func (f *File) writeAt(b []byte, off int64) (int, error) {
	if err := f.live(); err != nil {
		return 0, err
	}
	if f.m.faults.NoSpace != nil && f.m.faults.NoSpace(f.f.Name()) {
		return 0, &fs.PathError{Op: "write", Path: f.f.Name(), Err: syscall.ENOSPC}
	}
	if err := f.n.journal(off, off+int64(len(b))); err != nil {
		return 0, err
	}
	keep := len(b)
	if t := f.m.faults.Tear; t != nil && !f.n.snapshot {
		if k := t(f.f.Name(), off, len(b)); k >= 0 && k < keep {
			keep = k
		}
	}
	f.n.mtime = now()
	if _, err := f.f.WriteAt(b[:keep], off); err != nil {
		return 0, err
	}
	f.m.noteWrite(keep)
	return len(b), nil
}

// Write writes b at the handle's offset (the end of the file for O_APPEND) and advances it.
func (f *File) Write(b []byte) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	var off int64
	var err error
	if f.append {
		off, err = f.n.size()
	} else {
		off, err = f.f.Seek(0, io.SeekCurrent)
	}
	if err != nil {
		return 0, err
	}
	n, err := f.writeAt(b, off)
	if err != nil {
		return n, err
	}
	_, err = f.f.Seek(off+int64(n), io.SeekStart)
	return n, err
}

// Truncate journals the removed tail of a shrink, then changes the size.
func (f *File) Truncate(size int64) error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.live(); err != nil {
		return err
	}
	f.n.mtime = now()
	return f.n.truncate(size)
}

// Sync commits the file's data to its durable image, unless a LoseSync hook drops it.
func (f *File) Sync() error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.live(); err != nil {
		return err
	}
	return f.m.syncInode(f.n, f.f.Name())
}

// ReadAt reads the live bytes at off.
func (f *File) ReadAt(b []byte, off int64) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.live(); err != nil {
		return 0, err
	}
	return f.f.ReadAt(b, off)
}

// Read reads the live bytes at the handle's offset.
func (f *File) Read(b []byte) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.live(); err != nil {
		return 0, err
	}
	return f.f.Read(b)
}

// Seek sets the handle's offset.
func (f *File) Seek(off int64, whence int) (int64, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.live(); err != nil {
		return 0, err
	}
	return f.f.Seek(off, whence)
}

// Close closes the handle. A stale handle closes without error.
func (f *File) Close() error { return f.f.Close() }
