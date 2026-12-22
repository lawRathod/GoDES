package vfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A directory made with Mkdir is a name like any other: a crash drops it unless its parent was
// synced, and keeps it when it was.
func TestMkdirIsDurableOnlyAfterParentSync(t *testing.T) {
	d, m := newMount(t, "n1")
	must(t, m.Mkdir("lost", 0o700))
	must(t, m.Mkdir("kept", 0o750))
	if err := m.Mkdir("kept", 0o700); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second Mkdir: %v, want ErrExist", err)
	}
	if err := m.Mkdir("no/parent", 0o700); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Mkdir under a missing parent: %v, want ErrNotExist", err)
	}
	must(t, m.SyncDir("."))
	must(t, m.Mkdir("late", 0o700))
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	st, err := m.Stat("kept")
	if err != nil || !st.Dir || st.Mode != fs.ModeDir|0o750 {
		t.Fatalf("kept = %+v, %v; want a 0750 directory", st, err)
	}
	if _, err := m.Stat("late"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an unsynced mkdir survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.Dir(), "kept")); err != nil {
		t.Fatalf("the mirror lost the kept directory: %v", err)
	}
}

// Renaming a directory moves everything in it, and the move is undone by a crash unless the
// parents were synced.
func TestDirectoryRename(t *testing.T) {
	for _, commit := range []bool{false, true} {
		d, m := newMount(t, "n1")
		durableFile(t, m, "a/x", "data")
		must(t, m.Rename("a", "b"))
		expect(t, content(t, m, "b/x"), "data")
		if got := content(t, m, "a/x"); got != nil {
			t.Fatalf("a/x still readable after the rename: %q", got)
		}
		if commit {
			must(t, m.SyncDir("."))
		}
		must(t, d.Crash("n1"))
		must(t, d.Restart("n1"))
		keep, gone := "a/x", "b/x"
		if commit {
			keep, gone = gone, keep
		}
		expect(t, content(t, m, keep), "data")
		if got := content(t, m, gone); got != nil {
			t.Fatalf("commit=%v: %s survived as %q", commit, gone, got)
		}
	}
}

// rename(2)'s rules: a directory replaces only an empty directory, never a file, and cannot move
// below itself.
func TestRenameRules(t *testing.T) {
	_, m := newMount(t, "n1")
	durableFile(t, m, "d/f", "x")
	durableFile(t, m, "full/g", "y")
	durableFile(t, m, "file", "z")
	must(t, m.Mkdir("empty", 0o700))
	for _, c := range []struct {
		from, to string
		want     error
	}{
		{"d", "full", syscall.ENOTEMPTY},
		{"d", "file", syscall.ENOTDIR},
		{"file", "full", syscall.EISDIR},
		{"d", "d/sub", syscall.EINVAL},
	} {
		if err := m.Rename(c.from, c.to); !errors.Is(err, c.want) {
			t.Fatalf("Rename(%s, %s) = %v, want %v", c.from, c.to, err, c.want)
		}
	}
	must(t, m.Rename("d", "empty"))
	expect(t, content(t, m, "empty/f"), "x")
}

func TestRemoveDirectoryAndRemoveAll(t *testing.T) {
	_, m := newMount(t, "n1")
	durableFile(t, m, "t/s/f", "x")
	if err := m.Remove("t"); !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("Remove of a non-empty directory: %v, want ENOTEMPTY", err)
	}
	must(t, m.RemoveAll("t"))
	if _, err := m.Stat("t"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("t after RemoveAll: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(m.Dir(), "t")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the mirror kept t: %v", err)
	}
	must(t, m.RemoveAll("missing"))
}

// A file's mtime is the clock reading of its last write, truncate or Chtimes; a crash restores
// the mtime of its last sync.
func TestModTime(t *testing.T) {
	d, m := newMount(t, "n1")
	before := time.Now()
	f := durableFile(t, m, "f", "x")
	st, err := m.Stat("f")
	must(t, err)
	if st.ModTime.Before(before) {
		t.Fatalf("mtime %v is before the write at %v", st.ModTime, before)
	}
	synced := st.ModTime
	set := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	must(t, m.Chtimes("f", set))
	if st, _ := m.Stat("f"); !st.ModTime.Equal(set) {
		t.Fatalf("mtime after Chtimes %v, want %v", st.ModTime, set)
	}
	must(t, m.Chtimes("f", time.Time{}))
	if st, _ := m.Stat("f"); !st.ModTime.Equal(set) {
		t.Fatalf("a zero Chtimes moved the mtime to %v", st.ModTime)
	}
	writeAt(t, f, "y", 0)
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	if st, _ := m.Stat("f"); !st.ModTime.Equal(synced) {
		t.Fatalf("mtime after crash %v, want the synced %v", st.ModTime, synced)
	}
}

// NewAtLogical names each mount prefix+<node> while its mirror stays at base/<node>, so two
// disks on different host directories hand a system the same data directory.
func TestNewAtLogical(t *testing.T) {
	var dirs []string
	for i := 0; i < 2; i++ {
		base := filepath.Join(t.TempDir(), "disk")
		d := NewAtLogical(base, "/tmp/godes-test-disk-")
		m, err := d.Mount("n1")
		must(t, err)
		if fi, err := os.Stat(filepath.Join(base, "n1")); err != nil || !fi.IsDir() {
			t.Fatalf("host mirror base/n1: %v", err)
		}
		if _, err := os.Lstat(m.Dir()); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("logical name %s exists on the host: %v", m.Dir(), err)
		}
		// The logical root, a path below it, and names that only share its prefix.
		ip := &Interposer{d: d, nodeName: func(uint32) string { return "n1" }}
		for _, c := range []struct {
			path, rel string
			on        bool
		}{
			{m.Dir(), ".", true},
			{m.Dir() + "/", ".", true},
			{m.Dir() + "/a/b", "a/b", true},
			{m.Dir() + "/a/../c", "c", true},
			{m.Dir() + "0", "", false},
			{m.Dir() + "0/x", "", false},
			{m.Dir() + "/..", "", false},
			{"/tmp/godes-test-disk-n", "", false},
		} {
			got, rel, err := ip.resolve(0, c.path)
			if err != nil || (got != nil) != c.on || rel != c.rel {
				t.Fatalf("resolve(%q) = mount %v, %q, %v; want on=%v %q", c.path, got != nil, rel, err, c.on, c.rel)
			}
		}
		dirs = append(dirs, m.Dir())
		must(t, d.Close())
	}
	if dirs[0] != "/tmp/godes-test-disk-n1" || dirs[1] != dirs[0] {
		t.Fatalf("logical dirs %q, want /tmp/godes-test-disk-n1 for both disks", dirs)
	}
}

// NewAt places each mount at base/<node>, and Close removes base.
func TestNewAt(t *testing.T) {
	base := filepath.Join(t.TempDir(), "disk")
	d := NewAt(base)
	m, err := d.Mount("n1")
	must(t, err)
	if m.Dir() != filepath.Join(base, "n1") {
		t.Fatalf("mount dir %s, want %s", m.Dir(), filepath.Join(base, "n1"))
	}
	// A node name is a directory name: letters that happen to spell a NUL escape are valid.
	for _, name := range []string{"node0", "proxy-x"} {
		m, err := d.Mount(name)
		must(t, err)
		if want := filepath.Join(base, name); m.Dir() != want {
			t.Fatalf("Mount(%q) dir %s, want %s", name, m.Dir(), want)
		}
	}
	if _, err := d.Mount("../x"); err == nil {
		t.Fatal("a node name with a path separator was accepted")
	}
	if _, err := d.Mount("n\x00"); err == nil {
		t.Fatal("a node name with a NUL was accepted")
	}
	must(t, d.Close())
	if _, err := os.Stat(base); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("base after Close: %v", err)
	}
}

// A stock build has no seam to route through, so Install refuses rather than routing nothing.
func TestInstallWithoutSeam(t *testing.T) {
	ip, err := Install(New(), nil)
	if ip != nil {
		ip.Uninstall()
	}
	if !errors.Is(err, ErrNoSeam) {
		t.Fatalf("Install in a stock build: %v, want ErrNoSeam", err)
	}
}
