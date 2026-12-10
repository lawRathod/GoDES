//go:build dstseed

package overlaycheck

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/vfs"
)

// The simulated disk's fault contracts. Each one declares a fault through the same
// faults.Schedule every other plane uses, installs it on a mount with vfs.ScheduleFaults, and
// observes the effect through plain package os calls: the fault is silent to the caller and only
// a crash, an errno or the schedule's own coverage reveals it.

// setDiskFaults installs fs on node A's mount and returns the schedule they were drawn from.
func setDiskFaults(t *testing.T, w *vfsWorld, fs ...faults.Fault) *faults.Schedule {
	t.Helper()
	s, err := faults.New(1, 0, fs...)
	if err != nil {
		t.Fatalf("faults.New: %v", err)
	}
	fa, err := vfs.ScheduleFaults(s, nil)
	if err != nil {
		t.Fatalf("vfs.ScheduleFaults: %v", err)
	}
	w.a.SetFaults(fa)
	t.Cleanup(func() { w.a.SetFaults(vfs.Faults{}) })
	return s
}

// coverageOfOne checks one declared fault's engagement: armed by declaration, reached at the
// site, and fired the expected number of times.
func coverageOfOne(t *testing.T, s *faults.Schedule, fired uint64) {
	t.Helper()
	if got := len(s.Faults()); got != 1 {
		t.Fatalf("schedule declares %d faults, want 1 armed", got)
	}
	cov := s.Coverage()
	if len(cov) != 1 {
		t.Fatalf("coverage has %d rows, want 1", len(cov))
	}
	if !cov[0].Reached {
		t.Fatalf("%s/%s was armed and never reached", cov[0].Fault.Site, cov[0].Fault.Kind)
	}
	if cov[0].Fired != fired {
		t.Fatalf("%s/%s fired %d time(s), want %d", cov[0].Fault.Site, cov[0].Fault.Kind, cov[0].Fired, fired)
	}
}

// TestContractVFSDroppedFsync proves a drop on fsync is silent and loses only the unsynced data:
// a file synced before the fault survives the crash, the faulted file's data does not, and a
// file synced after the fault (its count spent) survives too.
func TestContractVFSDroppedFsync(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/internal/poll/fd_unix.hook:13", "hooks/syscall/zsyscall_linux_amd64.hook:50")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		control := w.durable(t, "control", "control")
		s := setDiskFaults(t, w, faults.Fault{Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 1000, Count: 1})

		// durable syncs the file (the fault drops it) and then the directory (a different
		// key, so the name is committed). The dropped sync must still return success.
		lost := w.durable(t, "lost", "lost")
		after := w.durable(t, "after", "after")

		w.crash(t)
		if got, err := os.ReadFile(control); err != nil || string(got) != "control" {
			t.Fatalf("control after crash = %q, %v; the crash lost a synced file", got, err)
		}
		if got, err := os.ReadFile(after); err != nil || string(got) != "after" {
			t.Fatalf("file synced after the fault = %q, %v; the count was not spent, or the next sync failed", got, err)
		}
		got, err := os.ReadFile(lost)
		if err != nil {
			t.Fatalf("the dropped file's name did not survive the committed directory: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("a dropped fsync's data survived the crash as %q, want nothing", got)
		}
		coverageOfOne(t, s, 1)
	})
}

// TestContractVFSTornWrite proves a torn write reports the full count and leaves exactly the
// prefix: an fsync after it commits the prefix, and a crash keeps that prefix and only it.
func TestContractVFSTornWrite(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/internal/poll/fd_unix.hook:13", "hooks/syscall/zsyscall_linux_amd64.hook:50")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		s := setDiskFaults(t, w, faults.Fault{Site: faults.SiteDisk, Kind: faults.Torn, Key: "write", Rate: 1000, Count: 1})
		p := filepath.Join(w.a.Dir(), "torn")
		f, err := os.Create(p)
		mustOK(t, err)
		const content = "ABCDEFGH"
		n, err := f.Write([]byte(content))
		mustOK(t, err)
		if n != len(content) {
			t.Fatalf("a torn write returned %d, want the full %d: the caller must not see the tear", n, len(content))
		}
		mustOK(t, f.Sync())
		mustOK(t, f.Close())
		syncDir(t, w.a.Dir())
		w.crash(t)
		got, err := os.ReadFile(p)
		mustOK(t, err)
		if want := content[:len(content)/2]; string(got) != want {
			t.Fatalf("after a torn write, fsync and crash the file is %q, want the prefix %q", got, want)
		}
		coverageOfOne(t, s, 1)
	})
}

// TestContractVFSENOSPC proves ENOSPC reaches an ordinary os.File.Write caller, writes nothing,
// and leaves the disk usable afterwards.
func TestContractVFSENOSPC(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/internal/poll/fd_unix.hook:13")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		s := setDiskFaults(t, w, faults.Fault{Site: faults.SiteDisk, Kind: faults.NoSpace, Key: "write", Rate: 1000, Count: 1})
		p := filepath.Join(w.a.Dir(), "full")
		f, err := os.Create(p)
		mustOK(t, err)
		n, err := f.Write([]byte("blocked"))
		if n != 0 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("write under enospc = %d, %v; want 0, ENOSPC", n, err)
		}
		st, err := f.Stat()
		if err != nil {
			t.Fatalf("stat after a refused write: %v", err)
		}
		if st.Size() != 0 {
			t.Fatalf("a refused write changed the file: size %d, want 0", st.Size())
		}
		n, err = f.Write([]byte("ok"))
		mustOK(t, err)
		if n != 2 {
			t.Fatalf("write after the count was spent = %d, want 2", n)
		}
		mustOK(t, f.Sync())
		mustOK(t, f.Close())
		syncDir(t, w.a.Dir())
		w.crash(t)
		if got, err := os.ReadFile(p); err != nil || string(got) != "ok" {
			t.Fatalf("after a refused write and a later one the file is %q, %v; want ok", got, err)
		}
		coverageOfOne(t, s, 1)
	})
}

// TestContractVFSDiskFaultAccount proves the disk plane's armed/reached/fired account across all
// three kinds: each is declared once, each is reached by its own operation, and each fires once.
// The first write is refused (enospc), the second is torn, and the sync is dropped.
func TestContractVFSDiskFaultAccount(t *testing.T) {
	declareContract(t, "hooks/os/file.hook:13", "hooks/internal/poll/fd_unix.hook:13", "hooks/syscall/zsyscall_linux_amd64.hook:50")
	withVFS(t, func(t *testing.T, w *vfsWorld) {
		s, err := faults.New(1, 0,
			faults.Fault{Site: faults.SiteDisk, Kind: faults.NoSpace, Key: "write", Rate: 1000, Count: 1},
			faults.Fault{Site: faults.SiteDisk, Kind: faults.Torn, Key: "write", Rate: 1000, Count: 1},
			faults.Fault{Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 1000, Count: 1},
		)
		if err != nil {
			t.Fatalf("faults.New: %v", err)
		}
		fa, err := vfs.ScheduleFaults(s, nil)
		mustOK(t, err)
		w.a.SetFaults(fa)
		t.Cleanup(func() { w.a.SetFaults(vfs.Faults{}) })

		p := filepath.Join(w.a.Dir(), "account")
		f, err := os.Create(p)
		mustOK(t, err)
		if n, err := f.Write([]byte("refused")); n != 0 || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("first write = %d, %v; want enospc", n, err)
		}
		if n, err := f.Write([]byte("ABCDEFGH")); err != nil || n != 8 {
			t.Fatalf("second write = %d, %v; want the full 8 with a torn prefix", n, err)
		}
		mustOK(t, f.Sync())
		mustOK(t, f.Close())
		syncDir(t, w.a.Dir())
		w.crash(t)

		if got, _ := os.ReadFile(p); len(got) != 0 {
			t.Fatalf("the torn prefix survived a dropped fsync as %q, want nothing", got)
		}
		cov := s.Coverage()
		if len(cov) != 3 {
			t.Fatalf("coverage has %d rows, want 3", len(cov))
		}
		for _, c := range cov {
			if !c.Reached {
				t.Errorf("%s/%s armed and never reached", c.Fault.Site, c.Fault.Kind)
			}
			if c.Fired != 1 {
				t.Errorf("%s/%s fired %d time(s), want 1", c.Fault.Site, c.Fault.Kind, c.Fired)
			}
		}
	})
}
