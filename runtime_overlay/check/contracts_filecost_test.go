//go:build dstseed

package overlaycheck

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nseam "github.com/lawRathod/GoDES/net/seam"
	"github.com/lawRathod/GoDES/runner"
)

// recordingCost remembers every call the seam priced, so a contract can inspect the path the
// model was handed rather than inferring it from a charge.
type recordingCost struct {
	mu    sync.Mutex
	calls []nseam.FileCall
}

func (r *recordingCost) Cost(c nseam.FileCall, _ float64) time.Duration {
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
	return 0
}

func (r *recordingCost) Name() string { return "recording" }

func (r *recordingCost) seen(kind nseam.FileOp) []nseam.FileCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []nseam.FileCall
	for _, c := range r.calls {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

// TestContractFileCostKeysMountedPathsLogically proves the cost model is handed the VFS's
// logical mount-relative path for a mounted file, never a host path; an unmounted file keeps
// the /proc/self/fd resolution it has always had.
func TestContractFileCostKeysMountedPathsLogically(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/internal/poll/fd_unix.hook:13", "hooks/syscall/zsyscall_linux_amd64.hook:50")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		model := &recordingCost{}
		reg := nseam.Build(nseam.Config{})
		if !reg.SetFileCost(model) {
			t.Fatal("this build has no file-cost seam")
		}
		t.Cleanup(func() { reg.SetFileCost(nil) })

		p := filepath.Join(w.a.Dir(), "member", "wal", "0000000000000000")
		mustOK(t, os.MkdirAll(filepath.Dir(p), 0o700))
		f, err := os.Create(p)
		mustOK(t, err)
		_, err = f.WriteString("wal record")
		mustOK(t, err)
		mustOK(t, f.Sync())
		mustOK(t, f.Close())

		writes := model.seen(nseam.FileWrite)
		if len(writes) == 0 {
			t.Fatalf("the model saw no write: %+v", model.calls)
		}
		for _, c := range writes {
			if !strings.HasPrefix(c.Path, "vfs:vfs-a/") {
				t.Fatalf("mounted write was priced as %q, want the logical vfs:vfs-a/ member/wal/... path", c.Path)
			}
			if strings.Contains(c.Path, w.a.Dir()) {
				t.Fatalf("mounted write was priced by a host path: %q", c.Path)
			}
		}
		syncs := model.seen(nseam.FileFsync)
		if len(syncs) != 1 || syncs[0].Path != "vfs:vfs-a/member/wal/0000000000000000" {
			t.Fatalf("fsync calls = %+v, want one keyed on the logical path", syncs)
		}

		// The unmounted control keeps the host-path key: that is the documented fallback, and
		// the change is scoped to files on a mount.
		host, err := os.CreateTemp(t.TempDir(), "host-file")
		mustOK(t, err)
		_, err = host.WriteString("host")
		mustOK(t, err)
		mustOK(t, host.Sync())
		mustOK(t, host.Close())
		hostSyncs := model.seen(nseam.FileFsync)
		if len(hostSyncs) != 2 {
			t.Fatalf("fsync calls after the control = %d, want 2", len(hostSyncs))
		}
		if !strings.HasPrefix(hostSyncs[1].Path, os.TempDir()) && !strings.HasPrefix(hostSyncs[1].Path, "/tmp/") {
			t.Fatalf("unmounted fsync path = %q, want the /proc/self/fd host path", hostSyncs[1].Path)
		}
	})
}

// TestContractFileCostFsyncChargesVirtualTime proves a declared 20 ms fsync costs at least 20 ms
// of the bubble's virtual clock, so the cost model is charged on the run's time.
func TestContractFileCostFsyncChargesVirtualTime(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/internal/poll/fd_unix.hook:13", "hooks/syscall/zsyscall_linux_amd64.hook:50")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		reg := nseam.Build(nseam.Config{})
		if !reg.SetFileCost(runner.FixedFileCost{Fsync: 20 * time.Millisecond}) {
			t.Fatal("this build has no file-cost seam")
		}
		t.Cleanup(func() { reg.SetFileCost(nil) })

		p := filepath.Join(w.a.Dir(), "charge")
		f, err := os.Create(p)
		mustOK(t, err)
		_, err = f.WriteString("charge")
		mustOK(t, err)
		start := time.Now()
		mustOK(t, f.Sync())
		if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
			t.Fatalf("a declared 20ms fsync charged %v of virtual time, want at least 20ms", elapsed)
		}
		mustOK(t, f.Close())
	})
}
