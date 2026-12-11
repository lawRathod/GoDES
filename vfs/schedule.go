package vfs

import (
	"fmt"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

// ScheduleFaults adapts the schedule's vfs.disk site to a mount's hooks. It is
// the untargeted form: a disk fault that names a node is left to the mount that
// node owns, through ScheduleFaultsFor.
func ScheduleFaults(s *faults.Schedule, now func() time.Duration) (Faults, error) {
	return ScheduleFaultsFor(s, "", now)
}

// ScheduleFaultsFor is ScheduleFaults for one node's mount. A fault that names
// another node is not this mount's, so the same schedule can be installed on
// every mount and each one sees only its own disk faults. now reports the run's
// virtual time; nil reads a clock that starts when this call is made, which is
// the same clock a profile with no window needs.
//
// The mechanisms are the three disk shapes the generic fault planes cannot express:
//
//   - drop on fsync (key "fsync") loses a file's sync: the call returns nil and commits nothing;
//   - fail on fsync (key "fsync") makes a file's sync return EIO and commit nothing;
//   - drop on syncdir (key "syncdir") loses a directory's entry changes the same way;
//   - torn on write (key "write") applies the first half of the write (integer division) and
//     still reports the whole write as written;
//   - enospc on write (key "write") refuses the write with ENOSPC before any byte reaches the
//     live image.
//
// A fault with an empty key matches every operation at the site. Windows and anchors resolve
// through the same Sampler every other plane uses, so armed/reached/fired are the schedule's.
func ScheduleFaultsFor(s *faults.Schedule, node string, now func() time.Duration) (Faults, error) {
	if s == nil {
		return Faults{}, nil
	}
	if err := ValidateFaults(s); err != nil {
		return Faults{}, err
	}
	declared := 0
	for _, f := range s.Faults() {
		if f.Site != faults.SiteDisk || !targets(f, node) {
			continue
		}
		declared++
	}
	if declared == 0 {
		return Faults{}, nil
	}
	if now == nil {
		start := time.Now()
		now = func() time.Duration { return time.Since(start) }
	}
	view := s.At(faults.SiteDisk)
	return Faults{
		LoseSync: func(string) bool {
			_, ok := view.HitKindFrom(now(), "fsync", faults.Drop, node, "")
			return ok
		},
		FailSync: func(string) bool {
			_, ok := view.HitKindFrom(now(), "fsync", faults.Fail, node, "")
			return ok
		},
		LoseDirSync: func(string) bool {
			_, ok := view.HitKindFrom(now(), "syncdir", faults.Drop, node, "")
			return ok
		},
		NoSpace: func(string) bool {
			_, ok := view.HitKindFrom(now(), "write", faults.NoSpace, node, "")
			return ok
		},
		Tear: func(_ string, _ int64, n int) int {
			if n <= 0 {
				return n
			}
			if _, ok := view.HitKindFrom(now(), "write", faults.Torn, node, ""); !ok {
				return n
			}
			// A torn write loses its suffix: the first half takes effect, the rest never
			// reaches the kernel object. The caller is still told the whole write happened.
			return n / 2
		},
	}, nil
}

// targets reports whether f acts on node: an untargeted fault acts everywhere,
// a targeted one only on its node.
func targets(f faults.Fault, node string) bool { return f.Node == "" || f.Node == node }

// ValidateFaults refuses a disk fault the VFS cannot realise, across every
// target. It needs no mount, so a run fails before its world is built.
func ValidateFaults(s *faults.Schedule) error {
	if s == nil {
		return nil
	}
	for _, f := range s.Faults() {
		if f.Site != faults.SiteDisk {
			continue
		}
		if err := diskMechanism(f); err != nil {
			return err
		}
	}
	return nil
}

// diskMechanism reports whether f is one of the disk shapes, with a key the site names.
func diskMechanism(f faults.Fault) error {
	switch f.Kind {
	case faults.Drop:
		if f.Key == "" || f.Key == "fsync" || f.Key == "syncdir" {
			return nil
		}
	case faults.Fail:
		if f.Key == "" || f.Key == "fsync" {
			return nil
		}
	case faults.Torn, faults.NoSpace:
		if f.Key == "" || f.Key == "write" {
			return nil
		}
	}
	return fmt.Errorf("vfs: %s at %s (key %q) is not a disk mechanism: disk faults are drop on "+
		"fsync or syncdir, fail on fsync, torn on write, and enospc on write", f.Kind, f.Site, f.Key)
}
