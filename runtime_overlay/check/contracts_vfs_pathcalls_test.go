//go:build dstseed

package overlaycheck

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/lawRathod/GoDES/vfs"
)

const (
	recipeSyscallAccess   = "hooks/syscall/syscall_linux.hook:18"
	recipeSyscallChmod    = "hooks/syscall/syscall_linux.hook:24"
	recipeSyscallChown    = "hooks/syscall/syscall_linux.hook:30"
	recipeSyscallLink     = "hooks/syscall/syscall_linux.hook:36"
	recipeSyscallSymlink  = "hooks/syscall/syscall_linux.hook:42"
	recipeSyscallLchown   = "hooks/syscall/syscall_linux_amd64.hook:17"
	recipeSyscallChdir    = "hooks/syscall/zsyscall_linux_amd64.hook:64"
	recipeSyscallTruncate = "hooks/syscall/zsyscall_linux_amd64.hook:77"
)

// TestContractVFSPathCalls proves the path calls package os reaches through package syscall
// answer on a mount named by its logical path, which does not exist on the host. Access, chmod
// and truncate act on the mount; chown, lchown, link, symlink and chdir are refused with EPERM
// and counted; readlink reports EINVAL, since the mount keeps no links. Without any one of the
// syscall recipes, that call reaches the host and fails with ENOENT on the logical name.
func TestContractVFSPathCalls(t *testing.T) {
	declareContract(t, recipeSyscallAccess, recipeSyscallChmod, recipeSyscallChown, recipeSyscallLink,
		recipeSyscallSymlink, recipeSyscallLchown, recipeSyscallChdir, recipeSyscallTruncate,
		"hooks/os/file_unix.hook:12")
	base := filepath.Join(t.TempDir(), "disk")
	host := filepath.Join(t.TempDir(), "host")
	mustOK(t, os.WriteFile(host, nil, 0o600))
	synctest.Test(t, func(t *testing.T) {
		d := vfs.NewAtLogical(base, "/tmp/godes-contract-paths-")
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

		p := filepath.Join(m.Dir(), "data")
		mustOK(t, os.WriteFile(p, []byte("0123456789"), 0o600))

		// access: the owner bits of the mount's own mode.
		if err := syscall.Access(p, 4|2); err != nil {
			t.Fatalf("access(rw) of a 0600 file on the mount = %v, want nil", err)
		}
		if err := syscall.Access(p, 1); !errors.Is(err, syscall.EACCES) {
			t.Fatalf("access(x) of a 0600 file = %v, want EACCES", err)
		}
		if err := syscall.Access(filepath.Join(m.Dir(), "missing"), 0); !errors.Is(err, syscall.ENOENT) {
			t.Fatalf("access of a missing name = %v, want ENOENT", err)
		}

		// chmod: the mode is the mount's, and access follows it.
		mustOK(t, os.Chmod(p, 0o755))
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o755 {
			t.Fatalf("stat after chmod 0755 = %v, %v; want mode 0755", fi, err)
		}
		mustOK(t, syscall.Access(p, 1))
		if fi, err := m.Stat("data"); err != nil || fi.Mode.Perm() != 0o755 {
			t.Fatalf("mount's mode after chmod = %v, %v; want 0755", fi.Mode, err)
		}

		// truncate by path cuts the mount's file.
		mustOK(t, os.Truncate(p, 4))
		if got := readMount(t, m, "data"); string(got) != "0123" {
			t.Fatalf("mount holds %q after truncate to 4, want %q", got, "0123")
		}
		if err := os.Truncate(m.Dir(), 0); !errors.Is(err, syscall.EISDIR) {
			t.Fatalf("truncate of the mount root = %v, want EISDIR", err)
		}

		// readlink: no name on a mount is a link.
		if _, err := os.Readlink(p); !errors.Is(err, syscall.EINVAL) {
			t.Fatalf("readlink of a file on the mount = %v, want EINVAL", err)
		}

		// The refused calls: EPERM, not the host's ENOENT, and counted by name.
		refused := []struct {
			name string
			err  error
		}{
			{"chown", os.Chown(p, 0, 0)},
			{"lchown", os.Lchown(p, 0, 0)},
			{"link", os.Link(p, filepath.Join(m.Dir(), "hard"))},
			{"symlink", os.Symlink("data", filepath.Join(m.Dir(), "soft"))},
			{"chdir", os.Chdir(m.Dir())},
		}
		for _, c := range refused {
			if !errors.Is(c.err, syscall.EPERM) {
				t.Fatalf("%s on the mount = %v, want EPERM", c.name, c.err)
			}
		}
		got := ip.Refused()
		for _, c := range refused {
			if got[c.name] != 1 {
				t.Fatalf("Refused() = %v, want one %s", got, c.name)
			}
		}
		if _, err := m.Stat("hard"); err == nil {
			t.Fatalf("a refused link created a name on the mount")
		}

		// A link between a host path and the mount crosses devices.
		if err := os.Link(host, filepath.Join(m.Dir(), "x")); !errors.Is(err, syscall.EXDEV) {
			t.Fatalf("link from a host path into the mount = %v, want EXDEV", err)
		}
	})
}
