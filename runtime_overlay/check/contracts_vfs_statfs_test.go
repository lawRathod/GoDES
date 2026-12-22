//go:build dstseed

package overlaycheck

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"

	"golang.org/x/sys/unix"

	"github.com/lawRathod/GoDES/vfs"
)

const (
	recipeSyscallStatfs = "hooks/syscall/zsyscall_linux_amd64.hook:57"
	recipeXSysStatfs    = "modulehooks/x-sys@v0.47.0/unix/zsyscall_linux_amd64.hook:54"
)

// TestContractVFSLogicalStatfs proves a disk made with vfs.NewAtLogical is seen at its logical
// name, which never exists on the host, and that statfs(2) on a path under it answers with the
// mount's fixed file system through both package syscall and x/sys. Without the statfs recipes
// the call reaches the host and the logical name fails with ENOENT; with the os recipes omitted
// the write never reaches the mount.
func TestContractVFSLogicalStatfs(t *testing.T) {
	declareContract(t, recipeSyscallStatfs, recipeXSysStatfs, "hooks/os/file.hook:16")
	base := filepath.Join(t.TempDir(), "disk")
	prefix := "/tmp/godes-contract-disk-"
	synctest.Test(t, func(t *testing.T) {
		d := vfs.NewAtLogical(base, prefix)
		defer d.Close()
		ip, err := vfs.Install(d, func(i uint32) string { return vfsNodeNames[i] })
		if err != nil {
			t.Fatalf("install: %v", err)
		}
		defer ip.Uninstall()
		m, err := d.Mount("vfs-a")
		mustOK(t, err)
		prev := dstNodeSet(vfsNodeA)
		defer dstNodeSet(prev)

		if want := prefix + "vfs-a"; m.Dir() != want {
			t.Fatalf("Dir() = %q, want the logical name %q", m.Dir(), want)
		}
		var host syscall.Stat_t
		if err := syscall.Stat(m.Dir(), &host); !errors.Is(err, syscall.ENOENT) {
			t.Fatalf("raw stat of the logical name = %v, want ENOENT: the name exists on the host", err)
		}
		if _, err := os.Stat(filepath.Join(base, "vfs-a")); err != nil {
			t.Fatalf("host mirror missing: %v", err)
		}
		p := filepath.Join(m.Dir(), "data")
		mustOK(t, os.WriteFile(p, make([]byte, 3*4096), 0o600))
		if got := readMount(t, m, "data"); len(got) != 3*4096 {
			t.Fatalf("mount holds %d bytes, want %d: the write did not reach the mount", len(got), 3*4096)
		}

		var st syscall.Statfs_t
		mustOK(t, syscall.Statfs(p, &st))
		const blocks = (128 << 30) / 4096
		if st.Type != 0xef53 || st.Bsize != 4096 || st.Blocks != blocks || st.Frsize != 4096 || st.Namelen != 255 {
			t.Fatalf("syscall.Statfs = %+v, want the mount's fixed ext4 file system of %d 4096-byte blocks", st, blocks)
		}
		if st.Bfree != blocks-3 || st.Bavail != st.Bfree {
			t.Fatalf("free blocks %d (avail %d), want %d: the mount's 3-block file is not counted", st.Bfree, st.Bavail, blocks-3)
		}
		if st.Files != 8<<20 || st.Ffree != 8<<20-2 {
			t.Fatalf("inodes %d free %d, want %d free %d (the root and one file)", st.Files, st.Ffree, 8<<20, 8<<20-2)
		}

		var ux unix.Statfs_t
		mustOK(t, unix.Statfs(m.Dir(), &ux))
		if ux.Type != st.Type || ux.Blocks != st.Blocks || ux.Bfree != st.Bfree || ux.Files != st.Files {
			t.Fatalf("unix.Statfs = %+v, want the same answer as syscall.Statfs %+v", ux, st)
		}
		if err := syscall.Statfs(filepath.Join(m.Dir(), "missing"), &st); !errors.Is(err, syscall.ENOENT) {
			t.Fatalf("statfs of a missing path under the mount = %v, want ENOENT", err)
		}
		var hostfs syscall.Statfs_t
		mustOK(t, syscall.Statfs(base, &hostfs))
		if hostfs.Blocks == blocks && hostfs.Type == 0xef53 && hostfs.Files == 8<<20 {
			t.Fatalf("statfs of a host path answered with the mount's file system")
		}
	})
}
