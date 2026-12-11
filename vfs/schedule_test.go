package vfs

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

func diskSchedule(t *testing.T, fs ...faults.Fault) *faults.Schedule {
	t.Helper()
	s, err := faults.New(7, 0, fs...)
	if err != nil {
		t.Fatalf("faults.New: %v", err)
	}
	return s
}

// TestScheduleFaultsLostSync: the first fsync returns success without committing; the next one
// commits the backlog, and the schedule's own coverage says the fault fired once.
func TestScheduleFaultsLostSync(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "old")
	s := diskSchedule(t, faults.Fault{Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 1000, Count: 1})
	fa, err := ScheduleFaults(s, nil)
	must(t, err)
	m.SetFaults(fa)
	writeAt(t, f, "new", 0)
	must(t, f.Sync()) // lost: nil, nothing committed
	expect(t, crashRestart(t, d, m, "f"), "old")
	cov := s.Coverage()
	if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
		t.Fatalf("coverage after a dropped fsync: %+v, want reached with one firing", cov)
	}

	// After the count is spent the next sync commits: the drop is one event, not a dead disk.
	f = durableFile(t, m, "g", "old")
	writeAt(t, f, "new", 0)
	must(t, f.Sync())
	expect(t, crashRestart(t, d, m, "g"), "new")
}

// TestScheduleFaultsTornWrite: one write applies its first half and still reports the full
// count; the next write is whole.
func TestScheduleFaultsTornWrite(t *testing.T) {
	_, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "")
	s := diskSchedule(t, faults.Fault{Site: faults.SiteDisk, Kind: faults.Torn, Key: "write", Rate: 1000, Count: 1})
	fa, err := ScheduleFaults(s, nil)
	must(t, err)
	m.SetFaults(fa)
	n, err := f.Write([]byte("ABCDEFGH"))
	must(t, err)
	if n != 8 {
		t.Fatalf("torn write returned %d, want the full 8", n)
	}
	expect(t, content(t, m, "f"), "ABCD")
	if _, err := f.WriteAt([]byte("12345678"), 0); err != nil {
		t.Fatal(err)
	}
	expect(t, content(t, m, "f"), "12345678")
	cov := s.Coverage()
	if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
		t.Fatalf("coverage after a torn write: %+v, want reached with one firing", cov)
	}
}

// TestScheduleFaultsNoSpace: one write is refused with ENOSPC before any byte lands; the next
// write succeeds.
func TestScheduleFaultsNoSpace(t *testing.T) {
	_, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "keep")
	s := diskSchedule(t, faults.Fault{Site: faults.SiteDisk, Kind: faults.NoSpace, Key: "write", Rate: 1000, Count: 1})
	fa, err := ScheduleFaults(s, nil)
	must(t, err)
	m.SetFaults(fa)
	n, err := f.WriteAt([]byte("x"), 4)
	if n != 0 || !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write under enospc = %d, %v; want 0, ENOSPC", n, err)
	}
	expect(t, content(t, m, "f"), "keep")
	if _, err := f.WriteAt([]byte("y"), 4); err != nil {
		t.Fatalf("write after the count was spent: %v", err)
	}
	expect(t, content(t, m, "f"), "keepy")
	cov := s.Coverage()
	if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
		t.Fatalf("coverage after enospc: %+v, want reached with one firing", cov)
	}
}

// TestScheduleFaultsFailSync: one fsync returns EIO and commits nothing; the
// next one commits the backlog.
func TestScheduleFaultsFailSync(t *testing.T) {
	d, m := newMount(t, "n1")
	f := durableFile(t, m, "f", "old")
	s := diskSchedule(t, faults.Fault{Site: faults.SiteDisk, Kind: faults.Fail, Key: "fsync", Rate: 1000, Count: 1})
	fa, err := ScheduleFaults(s, nil)
	must(t, err)
	m.SetFaults(fa)
	writeAt(t, f, "new", 0)
	if err := f.Sync(); !errors.Is(err, syscall.EIO) {
		t.Fatalf("fsync under a fail fault = %v, want EIO", err)
	}
	expect(t, crashRestart(t, d, m, "f"), "old")

	f = durableFile(t, m, "g", "old")
	writeAt(t, f, "new", 0)
	must(t, f.Sync())
	expect(t, crashRestart(t, d, m, "g"), "new")
	cov := s.Coverage()
	if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
		t.Fatalf("coverage after a failed fsync: %+v, want reached with one firing", cov)
	}
}

// TestScheduleFaultsRefusesUnknownMechanism: a fault the disk cannot realise fails loudly at
// installation, rather than being armed and inert.
func TestScheduleFaultsRefusesUnknownMechanism(t *testing.T) {
	for _, f := range []faults.Fault{
		{Site: faults.SiteDisk, Kind: faults.Fail, Key: "write", Rate: 1000},
		{Site: faults.SiteDisk, Kind: faults.Fail, Key: "syncdir", Rate: 1000},
		{Site: faults.SiteDisk, Kind: faults.Drop, Key: "write", Rate: 1000},
		{Site: faults.SiteDisk, Kind: faults.Torn, Key: "fsync", Rate: 1000},
		{Site: faults.SiteDisk, Kind: faults.NoSpace, Key: "read", Rate: 1000},
	} {
		if _, err := ScheduleFaults(diskSchedule(t, f), nil); err == nil {
			t.Errorf("%s at %s (key %q) was accepted", f.Kind, f.Site, f.Key)
		}
	}
	if fa, err := ScheduleFaults(nil, nil); err != nil || fa.LoseSync != nil || fa.FailSync != nil || fa.Tear != nil || fa.NoSpace != nil {
		t.Fatalf("nil schedule: %+v, %v; want no hooks", fa, err)
	}
}

// TestScheduleFaultsWindowUsesTheClock: a window is resolved on the clock the caller supplies,
// not on a separate one.
func TestScheduleFaultsWindowUsesTheClock(t *testing.T) {
	s := diskSchedule(t, faults.Fault{
		Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 1000,
		Start: 10 * time.Millisecond, End: 20 * time.Millisecond,
	})
	now := 0 * time.Millisecond
	fa, err := ScheduleFaults(s, func() time.Duration { return now })
	must(t, err)
	if fa.LoseSync("f") {
		t.Fatal("a window that has not opened dropped a sync")
	}
	now = 15 * time.Millisecond
	if !fa.LoseSync("f") {
		t.Fatal("an open window did not drop a sync")
	}
	now = 25 * time.Millisecond
	if fa.LoseSync("f") {
		t.Fatal("a closed window dropped a sync")
	}
}

// TestScheduleFaultsLostDirSync: a drop keyed syncdir loses a directory's entry changes while a
// file's own sync still commits its data.
func TestScheduleFaultsLostDirSync(t *testing.T) {
	d, m := newMount(t, "n1")
	durableFile(t, m, "f", "x")
	s := diskSchedule(t, faults.Fault{Site: faults.SiteDisk, Kind: faults.Drop, Key: "syncdir", Rate: 1000, Count: 1})
	fa, err := ScheduleFaults(s, nil)
	must(t, err)
	m.SetFaults(fa)
	durableFile(t, m, "g", "y") // the directory sync is lost
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	if got := content(t, m, "g"); got != nil {
		t.Fatalf("a create survived a lost directory sync as %q", got)
	}
	if got := content(t, m, "f"); string(got) != "x" {
		t.Fatalf("the committed file f = %q after a lost directory sync, want x", got)
	}
	cov := s.Coverage()
	if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
		t.Fatalf("coverage after a lost directory sync: %+v", cov)
	}
}
