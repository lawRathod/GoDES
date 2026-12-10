//go:build dstseam

package etcd

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lawRathod/GoDES/vfs"
)

// bbolt on the simulated disk, through the overlay's interposer. bbolt opens its file with
// os.OpenFile, writes pages with pwrite and syncs with syscall.Fdatasync, exactly as it does on a
// host disk: nothing here reports a sync to the mount by hand. Expectations come from bbolt's
// documented commit protocol (tx.go: write the dirty pages, fdatasync, write the meta page into
// slot txid%2, fdatasync) and its recovery rule (db.go: of the two meta pages, use the highest
// txid that passes Validate, which checks magic, version and checksum).
//
// The file needs the overlay: run it with
//
//	go tool godes bench etcd -- -run '^TestBolt'

const boltPath = "member/snap/db"

var boltBucket = []byte("kv")

// boltNode is one node's disk with the interposer installed and bbolt open on it.
type boltNode struct {
	d  *vfs.Disk
	m  *vfs.Mount
	db *bolt.DB
}

// withBolt runs fn in a bubble on node n1 with a fresh database on its mount: k1 committed by
// bbolt's own fdatasync, and its directories committed by fsyncing them through os.
func withBolt(t *testing.T, fn func(t *testing.T, n *boltNode)) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "disk")
	synctest.Test(t, func(t *testing.T) {
		d := vfs.NewAt(base)
		defer d.Close()
		ip, err := vfs.Install(d, func(uint32) string { return "n1" })
		if err != nil {
			t.Fatalf("vfs.Install: %v", err)
		}
		defer ip.Uninstall()
		m, err := d.Mount("n1")
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(m.Dir(), filepath.Dir(boltPath))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		n := &boltNode{d: d, m: m}
		n.open(t)
		put(t, n.db, "k1")
		for _, p := range []string{m.Dir(), filepath.Dir(dir), dir} {
			syncDir(t, p)
		}
		fn(t, n)
		_ = n.db.Close()
	})
}

func syncDir(t *testing.T, dir string) {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		t.Fatalf("fsync %s: %v", dir, err)
	}
}

func (n *boltNode) open(t *testing.T) {
	t.Helper()
	db, err := bolt.Open(filepath.Join(n.m.Dir(), boltPath), 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatalf("bolt.Open: %v", err)
	}
	n.db = db
}

// crashAndReopen cuts power with the database still open (bbolt's Close writes nothing, so
// closing the stale handle afterwards only releases its mapping and descriptor), restarts the
// node, clears the faults and reopens the database.
func (n *boltNode) crashAndReopen(t *testing.T) {
	t.Helper()
	if err := n.d.Crash("n1"); err != nil {
		t.Fatal(err)
	}
	_ = n.db.Close()
	if err := n.d.Restart("n1"); err != nil {
		t.Fatal(err)
	}
	n.m.SetFaults(vfs.Faults{})
	n.open(t)
}

// put commits key in one transaction and returns its txid.
func put(t *testing.T, db *bolt.DB, key string) uint64 {
	t.Helper()
	var id int
	err := db.Update(func(tx *bolt.Tx) error {
		id = tx.ID()
		b, err := tx.CreateBucketIfNotExists(boltBucket)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), []byte("v-"+key))
	})
	if err != nil {
		t.Fatalf("Update %s: %v", key, err)
	}
	return uint64(id)
}

// present reports which keys the database holds, after checking its consistency.
func present(t *testing.T, db *bolt.DB, keys ...string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	err := db.View(func(tx *bolt.Tx) error {
		for err := range tx.Check() {
			return err
		}
		b := tx.Bucket(boltBucket)
		if b == nil {
			return errors.New("bucket missing")
		}
		for _, k := range keys {
			got[k] = b.Get([]byte(k)) != nil
		}
		return nil
	})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	return got
}

func currentTxid(t *testing.T, db *bolt.DB) uint64 {
	t.Helper()
	var id int
	if err := db.View(func(tx *bolt.Tx) error { id = tx.ID(); return nil }); err != nil {
		t.Fatal(err)
	}
	return uint64(id)
}

// A transaction whose fdatasyncs are lost is gone after a crash; the one before it survives and
// the database stays writable. The control loses nothing and keeps k2.
func TestBoltLostSyncDropsTheTransaction(t *testing.T) {
	for _, lose := range []bool{true, false} {
		withBolt(t, func(t *testing.T, n *boltNode) {
			n.m.SetFaults(vfs.Faults{LoseSync: func(p string) bool { return lose && p == boltPath }})
			put(t, n.db, "k2")
			n.crashAndReopen(t)
			got := present(t, n.db, "k1", "k2")
			if !got["k1"] || got["k2"] == lose {
				t.Fatalf("lose=%v: after crash k1=%v k2=%v, want k1=true k2=%v", lose, got["k1"], got["k2"], !lose)
			}
			put(t, n.db, "k3")
			if got := present(t, n.db, "k3"); !got["k3"] {
				t.Fatalf("lose=%v: k3 not written after recovery", lose)
			}
		})
	}
}

// A torn meta-page write: the data pages commit, but only the meta page's prefix through txid
// reaches the disk, so its checksum is stale. bbolt's own fdatasync commits the torn page; after
// a crash bbolt rejects that meta page, opens on the other (one txid older), and the transaction
// is lost.
func TestBoltTornMetaPageFallsBackToTheOlderMeta(t *testing.T) {
	withBolt(t, func(t *testing.T, n *boltNode) {
		pageSize := int64(n.db.Info().PageSize)
		k2txid := currentTxid(t, n.db) + 1
		slot := int64(k2txid%2) * pageSize
		// Page header (16 bytes) then meta: magic, version, pageSize, flags (4 each), root bucket
		// (16), freelist, pgid, txid (8 each), checksum (8). Keep through txid, drop the checksum.
		const pageHeader, txidEnd = 16, 16 + 56
		torn := false
		n.m.SetFaults(vfs.Faults{Tear: func(p string, off int64, size int) int {
			if p == boltPath && off == slot {
				torn = true
				return txidEnd
			}
			return -1
		}})
		if got := put(t, n.db, "k2"); got != k2txid {
			t.Fatalf("k2 committed as txid %d, want %d", got, k2txid)
		}
		if !torn {
			t.Fatalf("no write reached meta slot %d", slot)
		}

		if err := n.d.Crash("n1"); err != nil {
			t.Fatal(err)
		}
		_ = n.db.Close()
		if err := n.d.Restart("n1"); err != nil {
			t.Fatal(err)
		}
		n.m.SetFaults(vfs.Faults{})
		// The durable meta slot holds the new txid with the old checksum: the tear landed.
		f, err := os.Open(filepath.Join(n.m.Dir(), boltPath))
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 8)
		if _, err := f.ReadAt(buf, slot+pageHeader+48); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if got := binary.LittleEndian.Uint64(buf); got != k2txid {
			t.Fatalf("torn meta slot txid %d, want %d", got, k2txid)
		}

		n.open(t)
		if got := currentTxid(t, n.db); got != k2txid-1 {
			t.Fatalf("opened on txid %d, want the older meta's %d", got, k2txid-1)
		}
		got := present(t, n.db, "k1", "k2")
		if !got["k1"] || got["k2"] {
			t.Fatalf("after torn meta k1=%v k2=%v, want k1=true k2=false", got["k1"], got["k2"])
		}
		put(t, n.db, "k3")
		if got := present(t, n.db, "k3"); !got["k3"] {
			t.Fatal("k3 not written after recovery")
		}
	})
}
