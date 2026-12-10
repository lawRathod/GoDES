package runner

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/faults"
)

// TestCoverageCountsVFSFaults: the disk plane has its own row in the record, and its faults are
// not misreported as transport faults or as faults with no plane.
func TestCoverageCountsVFSFaults(t *testing.T) {
	s, err := faults.New(1, 0,
		faults.Fault{Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 1000},
		faults.Fault{Site: faults.SiteDisk, Kind: faults.Torn, Key: "write", Rate: 1000},
		faults.Fault{Site: faults.SiteDisk, Kind: faults.NoSpace, Key: "write", Rate: 1000},
	)
	if err != nil {
		t.Fatal(err)
	}
	view := s.At(faults.SiteDisk)
	if _, ok := view.HitKind(0, "fsync", faults.Drop); !ok {
		t.Fatal("the drop did not fire")
	}
	if _, ok := view.HitKind(0, "write", faults.NoSpace); !ok {
		t.Fatal("enospc did not fire")
	}
	if _, ok := view.HitKind(0, "write", faults.Torn); !ok {
		t.Fatal("the tear did not fire")
	}

	f, line := coverageOf(s, false) // no net plane: a disk fault must not be "no_plane"
	if f.VFS == nil {
		t.Fatalf("no vfs plane in %+v", f)
	}
	if f.VFS.Declared != 3 || f.VFS.Reached != 3 || f.VFS.Fired != 3 {
		t.Fatalf("vfs plane = %+v, want 3/3/3", *f.VFS)
	}
	if f.Declared != 3 || f.Reached != 3 || f.Fired != 3 {
		t.Fatalf("totals = %d/%d/%d, want 3/3/3", f.Declared, f.Reached, f.Fired)
	}
	if f.Transport.Declared != 0 || len(f.NoPlane) != 0 || len(f.Unreached) != 0 {
		t.Fatalf("disk faults leaked into another plane: transport=%+v no_plane=%v unreached=%v",
			f.Transport, f.NoPlane, f.Unreached)
	}
	if !strings.Contains(line, "vfs=3/3/3") {
		t.Fatalf("report line %q does not name the vfs plane", line)
	}
}

// TestDiskFaultsNeedAMount: the names are the schedule's, and an unrealisable disk mechanism is
// refused before a world is built.
func TestDiskFaultsNeedAMount(t *testing.T) {
	s, err := faults.New(1, 0, faults.Fault{Site: faults.SiteDisk, Kind: faults.Torn, Key: "write", Rate: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got := vfsFaultsOf(s); len(got) != 1 || got[0] != "vfs.disk/torn" {
		t.Fatalf("vfsFaultsOf = %v, want [vfs.disk/torn]", got)
	}
	if err := validateDiskFaults(s); err != nil {
		t.Fatalf("a valid disk fault was refused: %v", err)
	}
	bad, err := faults.New(1, 0, faults.Fault{Site: faults.SiteDisk, Kind: faults.Fail, Key: "write", Rate: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateDiskFaults(bad); err == nil {
		t.Fatal("a disk fail was accepted; the VFS has no generic error mechanism")
	}
}
