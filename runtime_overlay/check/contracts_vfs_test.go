//go:build dstseed

package overlaycheck

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/vfs"
)

// The simulated disk's contracts. Each one runs in a bubble with a vfs.Interposer installed and
// uses only package os and syscall calls on paths under a node's mount, then checks the result
// through the mount's own API or a crash: with a recipe omitted, the call reaches the host
// mirror instead and the mount never learns of it.

const (
	vfsNodeA uint32 = 1
	vfsNodeB uint32 = 2
)

var vfsNodeNames = map[uint32]string{vfsNodeA: "vfs-a", vfsNodeB: "vfs-b"}

// vfsWorld is one bubble's disk: two mounts and the installed interposer.
type vfsWorld struct {
	disk *vfs.Disk
	ip   *vfs.Interposer
	a, b *vfs.Mount
}

// withVFS runs fn in a bubble on node A with both mounts installed. The disk lives under a
// directory made before the bubble, so creating it draws nothing.
func withVFS(t *testing.T, fn func(t *testing.T, w *vfsWorld)) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "disk")
	synctest.Test(t, func(t *testing.T) {
		d := vfs.NewAt(base)
		defer d.Close()
		ip, err := vfs.Install(d, func(i uint32) string { return vfsNodeNames[i] })
		if err != nil {
			t.Fatalf("install: %v", err)
		}
		defer ip.Uninstall()
		w := &vfsWorld{disk: d, ip: ip}
		if w.a, err = d.Mount("vfs-a"); err != nil {
			t.Fatal(err)
		}
		if w.b, err = d.Mount("vfs-b"); err != nil {
			t.Fatal(err)
		}
		prev := dstNodeSet(vfsNodeA)
		defer dstNodeSet(prev)
		fn(t, w)
	})
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// syncDir fsyncs a directory through os, as a store commits a create or rename.
func syncDir(t *testing.T, dir string) {
	t.Helper()
	d, err := os.Open(dir)
	mustOK(t, err)
	defer d.Close()
	mustOK(t, d.Sync())
}

// crash cuts node A's power and brings it back.
func (w *vfsWorld) crash(t *testing.T) {
	t.Helper()
	mustOK(t, w.disk.Crash(w.a.Node()))
	mustOK(t, w.disk.Restart(w.a.Node()))
}

// durable writes content to rel on node A through os and commits both the data and the name.
func (w *vfsWorld) durable(t *testing.T, rel, content string) string {
	t.Helper()
	p := filepath.Join(w.a.Dir(), rel)
	f, err := os.Create(p)
	mustOK(t, err)
	_, err = f.WriteString(content)
	mustOK(t, err)
	mustOK(t, f.Sync())
	mustOK(t, f.Close())
	syncDir(t, filepath.Dir(p))
	return p
}

// readMount reads rel through the mount's own API; nil when it does not exist.
func readMount(t *testing.T, m *vfs.Mount, rel string) []byte {
	t.Helper()
	f, err := m.Open(rel, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	mustOK(t, err)
	defer f.Close()
	st, err := m.Stat(rel)
	mustOK(t, err)
	b := make([]byte, st.Size)
	if st.Size > 0 {
		if _, err := f.ReadAt(b, 0); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// TestContractVFSOpen proves OpenFile routes a mounted path: the bytes land in the node's mount,
// not in a host file (the host path is the mirror's symlink and no regular file exists anywhere
// under the disk's directory); two nodes writing the same relative path hold different bytes; and
// a path under no mount bypasses to the host and is counted.
func TestContractVFSOpen(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13")
	hostDir := t.TempDir()
	hostPath := filepath.Join(hostDir, "data")
	if err := os.WriteFile(hostPath, []byte("host sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		pa := filepath.Join(w.a.Dir(), "data")
		mustOK(t, os.WriteFile(pa, []byte("secret-a"), 0o600))
		dstNodeSet(vfsNodeB)
		pb := filepath.Join(w.b.Dir(), "data")
		mustOK(t, os.WriteFile(pb, []byte("secret-b"), 0o600))
		gotB, err := os.ReadFile(pb)
		mustOK(t, err)
		dstNodeSet(vfsNodeA)
		gotA, err := os.ReadFile(pa)
		mustOK(t, err)
		if string(gotA) != "secret-a" || string(gotB) != "secret-b" {
			t.Fatalf("same relative path read %q on a and %q on b, want each node's own bytes", gotA, gotB)
		}
		if got := readMount(t, w.a, "data"); string(got) != "secret-a" {
			t.Fatalf("mount a holds %q, want secret-a: the write did not reach the node's mount", got)
		}
		if got := readMount(t, w.b, "data"); string(got) != "secret-b" {
			t.Fatalf("mount b holds %q, want secret-b", got)
		}
		var st syscall.Stat_t
		mustOK(t, syscall.Lstat(pa, &st))
		if st.Mode&syscall.S_IFMT != syscall.S_IFLNK {
			t.Fatalf("host path %s is mode %o, want the mirror's symlink: the bytes were written to a host file", pa, st.Mode)
		}
		var regular []string
		_ = filepath.WalkDir(filepath.Dir(w.a.Dir()), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				regular = append(regular, p)
			}
			return nil
		})
		if len(regular) != 0 {
			t.Fatalf("regular host files under the disk: %v; a mounted write must not be a host file", regular)
		}
		if got, err := os.ReadFile(hostPath); err != nil || string(got) != "host sentinel" {
			t.Fatalf("host file outside the scratch tree = %q, %v; a mounted write reached it", got, err)
		}

		before := w.ip.BypassTotal()
		hp := filepath.Join(hostDir, "host.txt")
		mustOK(t, os.WriteFile(hp, []byte("host"), 0o600))
		if got := w.ip.Bypass()["open"]; w.ip.BypassTotal() != before+1 || got == 0 {
			t.Fatalf("an unmounted open moved bypass %d -> %d (open=%d), want +1", before, w.ip.BypassTotal(), got)
		}
		mustOK(t, syscall.Lstat(hp, &st))
		if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Size != 4 {
			t.Fatalf("unmounted path is mode %o size %d, want a 4-byte host file", st.Mode, st.Size)
		}
	})
}

// TestContractVFSOtherNode proves the node's mount is enforced: a goroutine on node B cannot
// open or stat node A's files, and the error names both nodes.
func TestContractVFSOtherNode(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/os/stat.hook:5")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "owned", "a's bytes")
		dstNodeSet(vfsNodeB)
		f, err := os.Open(p)
		if err == nil {
			f.Close()
			t.Fatal("node b opened node a's file")
		}
		if !errors.Is(err, vfs.ErrOtherNode) || !strings.Contains(err.Error(), `"vfs-a"`) || !strings.Contains(err.Error(), `"vfs-b"`) {
			t.Fatalf("open of another node's file: %v, want a vfs.ErrOtherNode naming both nodes", err)
		}
		if _, err := os.Stat(p); !errors.Is(err, vfs.ErrOtherNode) {
			t.Fatalf("stat of another node's file: %v, want vfs.ErrOtherNode", err)
		}
	})
}

// TestContractVFSFsync proves fsync and fdatasync commit through plain os and syscall calls: data
// synced before a crash survives it, and data written after the last sync does not.
func TestContractVFSFsync(t *testing.T) {
	declareContract(t, "hooks/syscall/zsyscall_linux_amd64.hook:50")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "f", "synced")
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
		mustOK(t, err)
		_, err = f.WriteString("+lost")
		mustOK(t, err)
		mustOK(t, f.Close())
		w.crash(t)
		if got, _ := os.ReadFile(p); string(got) != "synced" {
			t.Fatalf("after crash %q, want synced: fsync did not commit, or unsynced bytes survived", got)
		}
	})
}

// TestContractVFSFdatasync is the same through syscall.Fdatasync, the call etcd's WAL and bbolt
// make on a raw descriptor.
func TestContractVFSFdatasync(t *testing.T) {
	declareContract(t, "hooks/syscall/zsyscall_linux_amd64.hook:43")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := filepath.Join(w.a.Dir(), "wal")
		f, err := os.Create(p)
		mustOK(t, err)
		_, err = f.WriteString("record")
		mustOK(t, err)
		mustOK(t, syscall.Fdatasync(int(f.Fd())))
		mustOK(t, f.Close())
		syncDir(t, w.a.Dir())
		w.crash(t)
		if got, _ := os.ReadFile(p); string(got) != "record" {
			t.Fatalf("after crash %q, want record: fdatasync did not commit", got)
		}
	})
}

// TestContractVFSDirSync proves a directory fsync commits its entries: a create whose parent was
// never synced is gone after a crash, and one whose parent was is kept.
func TestContractVFSDirSync(t *testing.T) {
	declareContract(t, "hooks/syscall/zsyscall_linux_amd64.hook:50", "hooks/os/file.hook:17")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		dir := filepath.Join(w.a.Dir(), "member", "wal")
		mustOK(t, os.MkdirAll(dir, 0o700))
		syncDir(t, w.a.Dir())
		syncDir(t, filepath.Dir(dir))
		kept := filepath.Join(dir, "kept")
		lost := filepath.Join(w.a.Dir(), "lost")
		for _, p := range []string{kept, lost} {
			f, err := os.Create(p)
			mustOK(t, err)
			mustOK(t, f.Sync())
			mustOK(t, f.Close())
		}
		syncDir(t, dir)
		w.crash(t)
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("a create under a synced directory was lost: %v", err)
		}
		if _, err := os.Stat(lost); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a create whose directory was never synced survived: %v", err)
		}
	})
}

// TestContractVFSMkdir proves Mkdir (and MkdirAll through it) creates the directory on the
// mount.
func TestContractVFSMkdir(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:17")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		mustOK(t, os.MkdirAll(filepath.Join(w.a.Dir(), "a", "b"), 0o750))
		st, err := w.a.Stat("a/b")
		if err != nil || !st.Dir || st.Mode.Perm() != 0o750 {
			t.Fatalf("mount stat a/b = %+v, %v; want a 0750 directory", st, err)
		}
		if err := os.Mkdir(filepath.Join(w.a.Dir(), "a"), 0o700); !errors.Is(err, fs.ErrExist) {
			t.Fatalf("mkdir of an existing directory: %v, want ErrExist", err)
		}
	})
}

// TestContractVFSRename proves Rename moves the name on the mount, and the move is durable only
// after the directory is synced.
func TestContractVFSRename(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:24")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		w.durable(t, "final", "v1")
		tmp := w.durable(t, "tmp", "v2")
		final := filepath.Join(w.a.Dir(), "final")
		mustOK(t, os.Rename(tmp, final))
		if got := readMount(t, w.a, "final"); string(got) != "v2" {
			t.Fatalf("mount final = %q after rename, want v2", got)
		}
		if got := readMount(t, w.a, "tmp"); got != nil {
			t.Fatalf("mount still has tmp = %q after rename", got)
		}
		w.crash(t)
		if got := readMount(t, w.a, "final"); string(got) != "v1" {
			t.Fatalf("an unsynced rename survived a crash: final = %q", got)
		}
	})
}

// TestContractVFSRemove proves Remove unlinks on the mount.
func TestContractVFSRemove(t *testing.T) {
	declareContract(t, "hooks/os/file_unix.hook:5")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "f", "x")
		mustOK(t, os.Remove(p))
		if _, err := w.a.Stat("f"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("mount stat after os.Remove: %v, want ErrNotExist", err)
		}
	})
}

// TestContractVFSRemoveAll proves RemoveAll removes a tree on the mount.
func TestContractVFSRemoveAll(t *testing.T) {
	declareContract(t, "hooks/os/path.hook:5")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		mustOK(t, os.MkdirAll(filepath.Join(w.a.Dir(), "tree", "sub"), 0o700))
		w.durable(t, "tree/sub/f", "x")
		mustOK(t, os.RemoveAll(filepath.Join(w.a.Dir(), "tree")))
		if _, err := w.a.Stat("tree"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("mount stat after os.RemoveAll: %v, want ErrNotExist", err)
		}
	})
}

// TestContractVFSWriteJournal proves os.File.Write is journaled: an overwrite of synced bytes
// that is never synced is undone by a crash.
func TestContractVFSWriteJournal(t *testing.T) {
	declareContract(t, "hooks/internal/poll/fd_unix.hook:13")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "f", "AAAA")
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		mustOK(t, err)
		_, err = f.Write([]byte("BB"))
		mustOK(t, err)
		mustOK(t, f.Close())
		w.crash(t)
		if got := readMount(t, w.a, "f"); string(got) != "AAAA" {
			t.Fatalf("after crash %q, want AAAA: the write was not journaled", got)
		}
	})
}

// TestContractVFSPwriteJournal is the same for os.File.WriteAt.
func TestContractVFSPwriteJournal(t *testing.T) {
	declareContract(t, "hooks/internal/poll/fd_unix.hook:17")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "f", "AAAA")
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		mustOK(t, err)
		_, err = f.WriteAt([]byte("BB"), 2)
		mustOK(t, err)
		mustOK(t, f.Close())
		w.crash(t)
		if got := readMount(t, w.a, "f"); string(got) != "AAAA" {
			t.Fatalf("after crash %q, want AAAA: the pwrite was not journaled", got)
		}
	})
}

// TestContractVFSTruncateJournal proves os.File.Truncate journals the removed tail.
func TestContractVFSTruncateJournal(t *testing.T) {
	declareContract(t, "hooks/internal/poll/fd_posix.hook:4")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "f", "ABCDEF")
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		mustOK(t, err)
		mustOK(t, f.Truncate(2))
		mustOK(t, f.Truncate(6))
		mustOK(t, f.Close())
		w.crash(t)
		if got := readMount(t, w.a, "f"); string(got) != "ABCDEF" {
			t.Fatalf("after crash %q, want ABCDEF: the truncate was not journaled", got)
		}
	})
}

// TestContractVFSClose proves closing a routed file forgets its descriptor: the next file that
// gets the same number is a plain host file, and its writes and stat never reach the mount.
func TestContractVFSClose(t *testing.T) {
	declareContract(t, "hooks/internal/poll/fd_unix.hook:25")
	hostDir := t.TempDir()
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		p := w.durable(t, "f", "mount")
		f, err := os.Open(p)
		mustOK(t, err)
		fd := f.Fd()
		mustOK(t, f.Close())
		h, err := os.Create(filepath.Join(hostDir, "reuse"))
		mustOK(t, err)
		defer h.Close()
		if h.Fd() != fd {
			t.Fatalf("precondition: the host file got descriptor %d, not the closed %d", h.Fd(), fd)
		}
		_, err = h.WriteString("host bytes")
		mustOK(t, err)
		st, err := h.Stat()
		mustOK(t, err)
		if st.Size() != 10 {
			t.Fatalf("host file stats size %d, want 10: its descriptor is still routed to the mount", st.Size())
		}
	})
}

// vfsStatLine is what one child reports: each node's view of a file it wrote at a known bubble
// time, through Stat, Lstat and (*File).Stat, and after Chtimes.
func vfsStatLine(t *testing.T, w *vfsWorld) string {
	var b strings.Builder
	for _, node := range []uint32{vfsNodeA, vfsNodeB} {
		dstNodeSet(node)
		m := w.a
		if node == vfsNodeB {
			m = w.b
		}
		time.Sleep(time.Duration(node) * time.Hour)
		p := filepath.Join(m.Dir(), "member", "data")
		mustOK(t, os.MkdirAll(filepath.Dir(p), 0o700))
		f, err := os.Create(p)
		mustOK(t, err)
		wrote := time.Now()
		_, err = f.Write(bytes.Repeat([]byte{byte('0' + node)}, 100*int(node)))
		mustOK(t, err)
		fst, err := f.Stat()
		mustOK(t, err)
		mustOK(t, f.Close())
		st, err := os.Stat(p)
		mustOK(t, err)
		lst, err := os.Lstat(p)
		mustOK(t, err)
		set := time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC)
		mustOK(t, os.Chtimes(p, time.Time{}, set))
		ct, err := os.Stat(p)
		mustOK(t, err)
		if !st.ModTime().Equal(wrote) || !fst.ModTime().Equal(wrote) || !lst.ModTime().Equal(wrote) {
			t.Fatalf("node %d: mtimes stat=%v fstat=%v lstat=%v, want the bubble time of the write %v",
				node, st.ModTime(), fst.ModTime(), lst.ModTime(), wrote)
		}
		if !lst.Mode().IsRegular() {
			t.Fatalf("node %d: lstat mode %v, want a regular file (the mirror's symlink showed)", node, lst.Mode())
		}
		if !ct.ModTime().Equal(set) {
			t.Fatalf("node %d: mtime after chtimes %v, want %v", node, ct.ModTime(), set)
		}
		fmt.Fprintf(&b, "VFSSTAT node=%d size=%d fsize=%d lsize=%d mode=%v mtime=%d fmtime=%d lmtime=%d chtimes=%d\n",
			node, st.Size(), fst.Size(), lst.Size(), lst.Mode(), st.ModTime().UnixNano(),
			fst.ModTime().UnixNano(), lst.ModTime().UnixNano(), ct.ModTime().UnixNano())
	}
	return b.String()
}

// TestChildVFSStat is the child half of TestContractVFSStatAcrossProcesses.
func TestChildVFSStat(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_VFSSTAT") != "1" {
		t.Skip("child probe")
	}
	withVFS(t, func(t *testing.T, w *vfsWorld) { fmt.Print(vfsStatLine(t, w)) })
}

// TestContractVFSStatAcrossProcesses proves Stat, Lstat, (*File).Stat and Chtimes answer from the
// mount: each node's size and mtime are the virtual ones (the bubble time of the write), and
// three fresh processes report identical values.
func TestContractVFSStatAcrossProcesses(t *testing.T) {
	declareContract(t, "hooks/os/stat.hook:5", "hooks/os/stat.hook:9", "hooks/internal/poll/fd_unix.hook:21", "hooks/os/file_posix.hook:5")
	var first string
	for i := 0; i < 3; i++ {
		out := mustChild(t, "TestChildVFSStat", map[string]string{"OVERLAY_CHILD_VFSSTAT": "1", "DSTSEED": "42"}, 60*time.Second)
		var lines []string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "VFSSTAT ") {
				lines = append(lines, l)
			}
		}
		if len(lines) != 2 {
			t.Fatalf("child %d reported %d VFSSTAT lines, want 2:\n%s", i+1, len(lines), out)
		}
		got := strings.Join(lines, "\n")
		if i == 0 {
			first = got
		} else if got != first {
			t.Fatalf("stat differs across processes:\n%s\nvs\n%s", first, got)
		}
	}
	if !strings.Contains(first, "size=100 fsize=100 lsize=100") || !strings.Contains(first, "size=200 fsize=200 lsize=200") {
		t.Fatalf("virtual sizes missing:\n%s", first)
	}
}
