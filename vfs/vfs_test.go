package vfs

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func newMount(t *testing.T, node string) (*Disk, *Mount) {
	t.Helper()
	d := New()
	t.Cleanup(func() { _ = d.Close() })
	m, err := d.Mount(node)
	if err != nil {
		t.Fatal(err)
	}
	return d, m
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, m *Mount, name string) *File {
	t.Helper()
	f, err := m.Open(name, os.O_RDWR|os.O_CREATE)
	must(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func writeAt(t *testing.T, f *File, s string, off int64) {
	t.Helper()
	n, err := f.WriteAt([]byte(s), off)
	must(t, err)
	if n != len(s) {
		t.Fatalf("WriteAt(%q, %d) = %d", s, off, n)
	}
}

// crashRestart crashes and restarts node and returns name's bytes, or nil when it is gone.
func crashRestart(t *testing.T, d *Disk, m *Mount, name string) []byte {
	t.Helper()
	must(t, d.Crash(m.Node()))
	must(t, d.Restart(m.Node()))
	return content(t, m, name)
}

func content(t *testing.T, m *Mount, name string) []byte {
	t.Helper()
	f, err := m.Open(name, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	must(t, err)
	defer f.Close()
	st, err := m.Stat(name)
	must(t, err)
	b := make([]byte, st.Size)
	if _, err := f.ReadAt(b, 0); err != nil && st.Size > 0 {
		t.Fatal(err)
	}
	return b
}

func expect(t *testing.T, got []byte, want string) {
	t.Helper()
	if got == nil || string(got) != want {
		t.Fatalf("content = %q (nil=%v), want %q", got, got == nil, want)
	}
}

// durableFile creates name with content s, synced and with its name committed.
func durableFile(t *testing.T, m *Mount, name, s string) *File {
	t.Helper()
	f := create(t, m, name)
	writeAt(t, f, s, 0)
	must(t, f.Sync())
	must(t, m.SyncDir(filepath.Dir(name)))
	return f
}

// The first write to a range in an epoch keeps the durable bytes: a later, overlapping write at
// a different offset must not replace them with the first write's bytes.
func TestFirstWriteWinsWithAsymmetricOffsets(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "AAAAAA")
	writeAt(t, f, "BB", 1)   // [1,3)
	writeAt(t, f, "CCC", 2)  // [2,5): byte 2 already journaled with "A"
	writeAt(t, f, "DDDD", 4) // [4,8): crosses the synced size 6
	expect(t, content(t, m, "f"), "ABCCDDDD")
	st, err := m.Stat("f")
	must(t, err)
	if st.Size != 8 || st.DurableSize != 6 {
		t.Fatalf("stat = %+v, want size 8 durable 6", st)
	}
	expect(t, crashRestart(t, d, m, "f"), "AAAAAA")
}

// Overwrite, shrink below the overwrite, grow past the old size, write in the regrown tail: a
// crash returns exactly the synced bytes, including the overwritten range the shrink removed.
func TestOverwriteShrinkGrowRollsBack(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "0123456789")
	writeAt(t, f, "XY", 7)
	must(t, f.Truncate(4))
	must(t, f.Truncate(12))
	writeAt(t, f, "Z", 11)
	want := "0123" + string(make([]byte, 7)) + "Z"
	expect(t, content(t, m, "f"), want)
	expect(t, crashRestart(t, d, m, "f"), "0123456789")
}

// A sync in the middle commits the shrink; the rollback after it uses the new size.
func TestSyncAfterShrinkIsTheNewBaseline(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "0123456789")
	must(t, f.Truncate(3))
	must(t, f.Sync())
	writeAt(t, f, "abcdef", 1)
	expect(t, crashRestart(t, d, m, "f"), "012")
}

func TestUnsyncedDataIsLost(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "old")
	writeAt(t, f, "new!", 0)
	expect(t, crashRestart(t, d, m, "f"), "old")
}

// A file whose name was committed but whose data never was survives empty.
func TestNameWithoutDataSurvivesEmpty(t *testing.T) {
	d, m := newMount(t, "n1")
	f := create(t, m, "f")
	must(t, m.SyncDir("."))
	writeAt(t, f, "hello", 0)
	got := crashRestart(t, d, m, "f")
	if got == nil || len(got) != 0 {
		t.Fatalf("content = %q (nil=%v), want empty file", got, got == nil)
	}
}

// Data synced but a create no directory sync committed: the inode is dropped.
func TestCreateWithoutDirSyncIsDropped(t *testing.T) {
	d, m := newMount(t, "n1")
	f := create(t, m, "sub/f")
	writeAt(t, f, "data", 0)
	must(t, f.Sync())
	must(t, m.SyncDir(".")) // the wrong directory
	if got := crashRestart(t, d, m, "sub/f"); got != nil {
		t.Fatalf("sub/f survived as %q without a sync of sub", got)
	}
}

// The atomic-replace pattern without the final directory sync: the crash restores the old
// name and the old target.
func TestRenameWithoutDirSyncRollsBack(t *testing.T) {
	d, m := newMount(t, "n1")
	durableFile(t, m, "final", "v1")
	tmp := durableFile(t, m, "tmp", "v2")
	must(t, m.Rename("tmp", "final"))
	must(t, tmp.Sync())
	expect(t, content(t, m, "final"), "v2")
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	expect(t, content(t, m, "final"), "v1")
	expect(t, content(t, m, "tmp"), "v2")
}

// A truncate by path is journaled like a descriptor's: unsynced, the crash restores the cut
// bytes. A directory and a missing name are refused.
func TestTruncateByPathRollsBack(t *testing.T) {
	d, m := newMount(t, "n1")
	durableFile(t, m, "f", "0123456789")
	must(t, m.Truncate("f", 4))
	expect(t, content(t, m, "f"), "0123")
	if err := m.Truncate(".", 0); !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("Truncate of the root = %v, want EISDIR", err)
	}
	if err := m.Truncate("missing", 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Truncate of a missing name = %v, want not-exist", err)
	}
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	expect(t, content(t, m, "f"), "0123456789")
}

// The control: with the directory sync the rename is durable.
func TestRenameWithDirSyncIsDurable(t *testing.T) {
	d, m := newMount(t, "n1")
	durableFile(t, m, "final", "v1")
	durableFile(t, m, "tmp", "v2")
	must(t, m.Rename("tmp", "final"))
	must(t, m.SyncDir("."))
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	expect(t, content(t, m, "final"), "v2")
	if got := content(t, m, "tmp"); got != nil {
		t.Fatalf("tmp survived the committed rename as %q", got)
	}
}

func TestRemoveWithoutDirSyncRollsBack(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "keep")
	must(t, m.Remove("f"))
	writeAt(t, f, "gone", 0) // through the open handle, never synced
	if _, err := m.Stat("f"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat after Remove: %v", err)
	}
	expect(t, crashRestart(t, d, m, "f"), "keep")
	must(t, m.Remove("f"))
	must(t, m.SyncDir("."))
	if got := crashRestart(t, d, m, "f"); got != nil {
		t.Fatalf("f survived a committed unlink as %q", got)
	}
}

// Two nodes with the same relative path hold different bytes, and one node's crash leaves the
// other alone.
func TestMountsAreIndependent(t *testing.T) {
	d := New()
	t.Cleanup(func() { _ = d.Close() })
	m1, err := d.Mount("n1")
	must(t, err)
	m2, err := d.Mount("n2")
	must(t, err)
	if m1.Dir() == m2.Dir() {
		t.Fatal("two mounts share a scratch directory")
	}
	durableFile(t, m1, "data", "one")
	f2 := durableFile(t, m2, "data", "two")
	writeAt(t, f2, "TWO", 0)
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	expect(t, content(t, m1, "data"), "one")
	expect(t, content(t, m2, "data"), "TWO")
}

func TestLostSyncCommitsNothing(t *testing.T) {
	for _, lose := range []bool{false, true} {
		d, m := newMount(t, "n1")
		f := durableFile(t, m, "f", "old")
		m.SetFaults(Faults{LoseSync: func(p string) bool { return lose && p == "f" }})
		writeAt(t, f, "new", 0)
		must(t, f.Sync()) // returns success either way
		want := "new"
		if lose {
			want = "old"
		}
		expect(t, crashRestart(t, d, m, "f"), want)
	}
}

func TestLostDirSync(t *testing.T) {
	d, m := newMount(t, "n1")
	m.SetFaults(Faults{LoseDirSync: func(p string) bool { return p == "." }})
	durableFile(t, m, "f", "x")
	if got := crashRestart(t, d, m, "f"); got != nil {
		t.Fatalf("f survived a lost directory sync as %q", got)
	}
}

// A torn write applies only its prefix, reports the full count, and what was synced of it is
// what a crash leaves.
func TestTornWrite(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "aaaaaaaa")
	m.SetFaults(Faults{Tear: func(p string, off int64, n int) int {
		if p == "f" && off == 1 {
			return 3
		}
		return n
	}})
	n, err := f.WriteAt([]byte("bbbbbb"), 1)
	must(t, err)
	if n != 6 {
		t.Fatalf("torn WriteAt returned %d, want the full 6", n)
	}
	expect(t, content(t, m, "f"), "abbbaaaa")
	must(t, f.Sync())
	expect(t, crashRestart(t, d, m, "f"), "abbbaaaa")
}

// Raw handles: writes bypass the package; Sync snapshots, a crash restores the snapshot, and a
// tear applies to the dirty extent the sync commits.
func TestRawHandleSnapshot(t *testing.T) {
	d, m := newMount(t, "n1")
	raw, err := m.OpenFile("db", os.O_RDWR|os.O_CREATE, 0o600)
	must(t, err)
	if raw.Name() != "db" {
		t.Fatalf("raw handle named %q, want the logical path", raw.Name())
	}
	block := bytes.Repeat([]byte("a"), 2*sectorSize)
	_, err = raw.WriteAt(block, 0)
	must(t, err)
	must(t, m.Sync("db"))
	must(t, m.SyncDir("."))

	// Rewrite both sectors and append past a zero sector: two dirty extents. Tear the first so
	// only its first 10 bytes commit; the second commits whole.
	var extents [][2]int64
	m.SetFaults(Faults{Tear: func(p string, off int64, n int) int {
		extents = append(extents, [2]int64{off, int64(n)})
		if p == "db" && off == 0 {
			return 10
		}
		return -1
	}})
	_, err = raw.WriteAt(bytes.Repeat([]byte("b"), 2*sectorSize), 0)
	must(t, err)
	_, err = raw.WriteAt([]byte("tail"), 3*sectorSize)
	must(t, err)
	must(t, m.Sync("db"))
	if len(extents) != 2 || extents[0] != [2]int64{0, 2 * sectorSize} || extents[1] != [2]int64{3 * sectorSize, 4} {
		t.Fatalf("dirty extents %v, want [0 1024] [1536 4]", extents)
	}
	st, err := m.Stat("db")
	must(t, err)
	if st.DurableSize != 3*sectorSize+4 {
		t.Fatalf("durable size %d after sync, want %d", st.DurableSize, 3*sectorSize+4)
	}
	_, err = raw.WriteAt([]byte("unsynced"), 100)
	must(t, err)
	_ = raw.Close()
	want := string(bytes.Repeat([]byte("b"), 10)) + string(block[10:]) + string(make([]byte, sectorSize)) + "tail"
	expect(t, crashRestart(t, d, m, "db"), want)
}

// A wrapper that hands out its raw file switches the inode to snapshot mode: journaled writes
// before the switch still roll back.
func TestOSSwitchesToSnapshot(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "durable")
	writeAt(t, f, "XX", 0)
	raw, err := f.OS()
	must(t, err)
	_, err = raw.WriteAt([]byte("YY"), 5)
	must(t, err)
	_ = raw.Close()
	expect(t, content(t, m, "f"), "XXrabYY")
	expect(t, crashRestart(t, d, m, "f"), "durable")
}

func TestCrashedMountAndStaleHandles(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "x")
	must(t, d.Crash("n1"))
	if _, err := m.Open("f", os.O_RDONLY); !errors.Is(err, ErrCrashed) {
		t.Fatalf("Open on a crashed mount: %v", err)
	}
	must(t, d.Restart("n1"))
	if _, err := f.WriteAt([]byte("y"), 0); !errors.Is(err, ErrCrashed) {
		t.Fatalf("WriteAt on a pre-crash handle: %v", err)
	}
	st, err := m.Stat("f")
	must(t, err)
	if st.Size != st.DurableSize || st.Size != 1 {
		t.Fatalf("after restart stat = %+v, want size = durable = 1", st)
	}
}

// MarkCrashed freezes the mount at the instant a fault hook sees the lost sync; the uncommitted
// write that was in flight when the mark landed is discarded by the later Rollback, and a sync
// attempted between the two cannot make it durable.
func TestMarkCrashedThenRollbackDropsTheInFlightWrite(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "durable")
	writeAt(t, f, "inflight", 0)
	must(t, d.MarkCrashed("n1"))
	if err := f.Sync(); !errors.Is(err, ErrCrashed) {
		t.Fatalf("Sync after MarkCrashed = %v, want ErrCrashed", err)
	}
	must(t, d.Rollback("n1"))
	must(t, d.Restart("n1"))
	got := content(t, m, "f")
	expect(t, got, "durable")
}

// Freeze is the crash primitive a running server can be stopped under: its later writes and
// syncs report success but cannot change the captured image, so a graceful shutdown cannot make
// a post-crash write durable. Restore brings back exactly the frozen bytes.
func TestFreezeThenRestoreDropsPostCrashSyncs(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "durable")
	writeAt(t, f, "live", 0)
	snap, err := d.Freeze("n1")
	must(t, err)
	writeAt(t, f, "after", 0)
	must(t, f.Sync()) // success, no commit: the crash is already frozen
	writeAt(t, f, "more", 0)
	must(t, d.Restore("n1", snap))
	must(t, d.Restart("n1"))
	got := content(t, m, "f")
	expect(t, got, "durable")
}

func TestOpenFlags(t *testing.T) {
	_, m := newMount(t, "n1")
	if _, err := m.Open("f", os.O_RDWR); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("open without O_CREATE: %v", err)
	}
	f := durableFile(t, m, "f", "abc")
	if _, err := m.Open("f", os.O_RDWR|os.O_CREATE|os.O_EXCL); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("O_EXCL on an existing file: %v", err)
	}
	a, err := m.Open("/f", os.O_WRONLY|os.O_APPEND)
	must(t, err)
	defer a.Close()
	_, err = a.Write([]byte("de"))
	must(t, err)
	_, err = a.Write([]byte("f"))
	must(t, err)
	expect(t, content(t, m, "f"), "abcdef")
	_, err = f.Write([]byte("Z")) // f's own offset is still 0
	must(t, err)
	expect(t, content(t, m, "f"), "Zbcdef")
	tr, err := m.Open("f", os.O_RDWR|os.O_TRUNC)
	must(t, err)
	_ = tr.Close()
	expect(t, content(t, m, "f"), "")
}

// The scratch directory mirrors the live names, and opening a host path reaches the live
// bytes; Close removes it.
func TestScratchMirror(t *testing.T) {
	d := New()
	m, err := d.Mount("n1")
	must(t, err)
	f := create(t, m, "a/b")
	writeAt(t, f, "live", 0)
	host := filepath.Join(m.Dir(), "a", "b")
	got, err := os.ReadFile(host)
	must(t, err)
	if string(got) != "live" {
		t.Fatalf("host path reads %q, want live", got)
	}
	must(t, m.Rename("a/b", "c"))
	if _, err := os.Lstat(host); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("old host name after rename: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(m.Dir(), "c")); err != nil {
		t.Fatal(err)
	}
	must(t, d.Close())
	if _, err := os.Stat(m.Dir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir after Close: %v", err)
	}
}

// The O_TMPFILE fallback holds the same bytes and gives the same digest.
func TestTmpfileFallback(t *testing.T) {
	want := scenarioDigest(t)
	memfdDisabled = true
	defer func() { memfdDisabled = false }()
	if got := scenarioDigest(t); got != want {
		t.Fatalf("O_TMPFILE digest %s, memfd digest %s", got, want)
	}
}

// A synthetic /proc file's descriptor belongs to the *os.File package os wraps
// around it. A collection must not close it: a dropped wrapper's cleanup did,
// so the program's file read EBADF, and its later Close shut whatever kernel
// object had reused the number.
func TestProcContentSurvivesGC(t *testing.T) {
	fd, err := openProcContent([]byte("Name:\tm0\n"))
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "/proc/self/status")
	defer f.Close()
	for i := 0; i < 5; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond) // cleanups run after the cycle
	}
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read after GC: %v", err)
	}
	if string(got) != "Name:\tm0\n" {
		t.Fatalf("read %q after GC, want the synthetic content", got)
	}
}
