//go:build dstseam

package etcd

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/vfs"
)

// fsyncDropSeed finds a seed whose first fsync decision misses and whose second is taken. bbolt
// commits with two fdatasync calls (dirty pages, then the meta page); dropping the second one
// leaves the whole transaction uncommitted, which is the single lost fsync this test needs.
func fsyncDropSeed(t *testing.T) uint64 {
	t.Helper()
	f := faults.Fault{Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 500, Count: 1}
	for seed := uint64(0); seed < 10000; seed++ {
		s, err := faults.New(seed, 0, f)
		if err != nil {
			t.Fatal(err)
		}
		view := s.At(faults.SiteDisk)
		if _, hit := view.HitKind(0, "fsync", faults.Drop); hit {
			continue
		}
		if _, hit := view.HitKind(0, "fsync", faults.Drop); hit {
			return seed
		}
	}
	t.Fatal("no seed in 10000 drops the second of two fsync decisions at rate 500")
	return 0
}

// TestBoltFsyncDropIsReachedAndFired proves a vfs.disk drop reaches bbolt's own fdatasync: one
// seeded decision is taken, the transaction it guarded is lost at the crash, and the database
// reopens on the previous committed state.
func TestBoltFsyncDropIsReachedAndFired(t *testing.T) {
	withBolt(t, func(t *testing.T, n *boltNode) {
		seed := fsyncDropSeed(t)
		s, err := faults.New(seed, 0, faults.Fault{
			Site: faults.SiteDisk, Kind: faults.Drop, Key: "fsync", Rate: 500, Count: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		fa, err := vfs.ScheduleFaults(s, func() time.Duration { return time.Since(start) })
		if err != nil {
			t.Fatal(err)
		}
		n.m.SetFaults(fa)

		put(t, n.db, "k2")
		cov := s.Coverage()
		if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
			t.Fatalf("coverage after bbolt's commit: %+v, want one reached, one firing", cov)
		}

		n.crashAndReopen(t)
		got := present(t, n.db, "k1", "k2")
		if !got["k1"] || got["k2"] {
			t.Fatalf("after a dropped commit fsync k1=%v k2=%v, want k1=true k2=false", got["k1"], got["k2"])
		}
		put(t, n.db, "k3")
		if got := present(t, n.db, "k1", "k3"); !got["k1"] || !got["k3"] {
			t.Fatalf("after recovery k1=%v k3=%v, want both", got["k1"], got["k3"])
		}
		t.Logf("bbolt fsync drop: seed=%d reached=1 fired=1; k2 lost, k1 kept, k3 committed", seed)
	})
}
