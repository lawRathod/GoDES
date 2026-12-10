package vfs

import (
	"fmt"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

// ScheduleFaults adapts the schedule's vfs.disk site to a mount's hooks. now reports the run's
// virtual time; nil reads a clock that starts when this call is made, which is the same clock a
// profile with no window needs. A declared fault the disk cannot realise is an error: a run must
// never report a dose it cannot inject.
//
// The mechanisms are the three disk shapes the generic fault planes cannot express:
//
//   - drop on fsync (key "fsync") loses a file's sync: the call returns nil and commits nothing;
//   - drop on syncdir (key "syncdir") loses a directory's entry changes the same way;
//   - torn on write (key "write") applies the first half of the write (integer division) and
//     still reports the whole write as written;
//   - enospc on write (key "write") refuses the write with ENOSPC before any byte reaches the
//     live image.
//
// A fault with an empty key matches every operation at the site. Windows and anchors resolve
// through the same Sampler every other plane uses, so armed/reached/fired are the schedule's.
func ScheduleFaults(s *faults.Schedule, now func() time.Duration) (Faults, error) {
	if s == nil {
		return Faults{}, nil
	}
	declared := 0
	for _, f := range s.Faults() {
		if f.Site != faults.SiteDisk {
			continue
		}
		if err := diskMechanism(f); err != nil {
			return Faults{}, err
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
			_, ok := view.HitKind(now(), "fsync", faults.Drop)
			return ok
		},
		LoseDirSync: func(string) bool {
			_, ok := view.HitKind(now(), "syncdir", faults.Drop)
			return ok
		},
		NoSpace: func(string) bool {
			_, ok := view.HitKind(now(), "write", faults.NoSpace)
			return ok
		},
		Tear: func(_ string, _ int64, n int) int {
			if n <= 0 {
				return n
			}
			if _, ok := view.HitKind(now(), "write", faults.Torn); !ok {
				return n
			}
			// A torn write loses its suffix: the first half takes effect, the rest never
			// reaches the kernel object. The caller is still told the whole write happened.
			return n / 2
		},
	}, nil
}

// diskMechanism reports whether f is one of the disk shapes, with a key the site names.
func diskMechanism(f faults.Fault) error {
	switch f.Kind {
	case faults.Drop:
		if f.Key == "" || f.Key == "fsync" || f.Key == "syncdir" {
			return nil
		}
	case faults.Torn, faults.NoSpace:
		if f.Key == "" || f.Key == "write" {
			return nil
		}
	}
	return fmt.Errorf("vfs: %s at %s (key %q) is not a disk mechanism: disk faults are drop on "+
		"fsync or syncdir, torn on write, and enospc on write", f.Kind, f.Site, f.Key)
}
