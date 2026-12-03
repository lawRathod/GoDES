//go:build dstseam

package etcd

import (
	"golang.org/x/sys/unix"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lawRathod/GoDES/core"
	seamexp "github.com/lawRathod/GoDES/export/seam"
	"github.com/lawRathod/GoDES/net/seam"
	"github.com/lawRathod/GoDES/spotlight/runner"
)

func TestFdatasyncChargeParksAsIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(1, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("sim: %v", err)
		}
		reg, ok := seam.Install(sim, seam.Config{
			// 20 ms per fsync: the slow disk, on the call bbolt actually makes.
			FileCost: runner.FixedFileCost{Fsync: 20},
		})
		if !ok {
			t.Skip("no seam in this build")
		}
		defer reg.SetFileCost(nil)

		if !seamexp.SeamFileCostArmed() {
			t.Fatalf("the runtime does not hold the cost model (SetFileCost registered=%v)", reg.SetFileCost(runner.FixedFileCost{Fsync: 20}))
		}
		path := filepath.Join(t.TempDir(), "charge.db")
		db, err := bolt.Open(path, 0o600, nil)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		defer func() { _ = db.Close() }()

		t.Logf("armed=%v", seamexp.SeamFileCostArmed())
		t.Logf("db: nosync=%v nofreelistsync=%v", db.NoSync, db.NoFreelistSync)
		// A direct fsync on the same fd: proves the hook is live in THIS bubble on THIS goroutine.
		io0, trap0 := seamexp.SeamIORead(), seamexp.SeamTrapRead()
		fd, err := unix.Open(db.Path(), unix.O_RDONLY, 0)
		if err != nil {
			t.Fatalf("open fd: %v", err)
		}
		_ = unix.Fsync(fd)
		_ = unix.Close(fd)
		t.Logf("direct fsync: io %d->%d trap %d->%d charge seen/miss=%v", io0, seamexp.SeamIORead(), trap0, seamexp.SeamTrapRead(), func() [2]uint64 { a, b := seam.FileCostProbe(); return [2]uint64{a, b} }())
		// Open syncs the meta page itself, so reset the account after it: the charge under test is the
		// one the COMMIT makes while holding bbolt's write lock.
		reg.ResetFileIO()
		// One commit: bbolt's Update takes the write lock, writes, and fdatasyncs inside it.
		start := time.Now()
		if err := db.Update(func(tx *bolt.Tx) error {
			b, err := tx.CreateBucketIfNotExists([]byte("charge"))
			if err != nil {
				return err
			}
			return b.Put([]byte("k"), make([]byte, 4096))
		}); err != nil {
			t.Fatalf("update: %v", err)
		}
		elapsed := time.Since(start)
		if elapsed < 20*time.Millisecond {
			t.Fatalf("commit took %v of virtual time, want at least the 20ms charge: the charge did "+
				"not reach bbolt's fdatasync (or it was not charged). durability counter=%d, io account=%+v",
				elapsed, seamexp.SeamIORead(), reg.FileIOStats())
		}
		stats := reg.FileIOStats()
		if stats.Fsync.Calls == 0 {
			t.Fatalf("no fsync was charged: %+v", stats)
		}
		t.Logf("charged %d fsync(s) for %d ms while bbolt held its write lock; commit took %v of virtual time",
			stats.Fsync.Calls, stats.Fsync.ChargedMs, elapsed)
	})
}
