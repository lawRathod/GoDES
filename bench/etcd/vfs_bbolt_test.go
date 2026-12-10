package etcd

import (
	"encoding/binary"
	"errors"
	"os"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/lawRathod/GoDES/vfs"
)

// bbolt on the simulated disk. bbolt needs a concrete *os.File (it mmaps it and calls fdatasync
// on its descriptor), so the file comes from Mount.OpenFile and is journaled by snapshot; the
// test reports each committed transaction's fdatasyncs with Mount.Sync, as the 4B interposer
// will. Expectations come from bbolt's documented commit protocol (tx.go: write the dirty pages,
// fdatasync, write the meta page into slot txid%2, fdatasync) and its recovery rule (db.go: of
// the two meta pages, use the highest txid that passes Validate, which checks magic, version
// and checksum).

const boltPath = "member/snap/db"

var boltBucket = []byte("kv")

func openBolt(t *testing.T, m *vfs.Mount) *bolt.DB {
	t.Helper()
	db, err := bolt.Open(boltPath, 0o600, &bolt.Options{OpenFile: m.OpenFile, Timeout: time.Second})
	if err != nil {
		t.Fatalf("bolt.Open: %v", err)
	}
	return db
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

// newBoltNode opens a fresh database on node n1, commits k1 with its sync reported and its
// name committed, and returns the open database.
func newBoltNode(t *testing.T) (*vfs.Disk, *vfs.Mount, *bolt.DB) {
	t.Helper()
	d := vfs.New()
	t.Cleanup(func() { _ = d.Close() })
	m, err := d.Mount("n1")
	if err != nil {
		t.Fatal(err)
	}
	db := openBolt(t, m)
	put(t, db, "k1")
	if err := m.Sync(boltPath); err != nil {
		t.Fatal(err)
	}
	if err := m.SyncDir("member/snap"); err != nil {
		t.Fatal(err)
	}
	return d, m, db
}

// crashAndReopen cuts power with db still open (bbolt's Close writes nothing, so closing the
// stale handle afterwards only releases its mapping and descriptor), restarts the node and
// reopens the database.
func crashAndReopen(t *testing.T, d *vfs.Disk, m *vfs.Mount, db *bolt.DB) *bolt.DB {
	t.Helper()
	if err := d.Crash("n1"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if err := d.Restart("n1"); err != nil {
		t.Fatal(err)
	}
	m.SetFaults(vfs.Faults{})
	return openBolt(t, m)
}

// A transaction whose fdatasync is lost is gone after a crash; the one before it survives and
// the database stays writable. The control reports the same sync and keeps k2.
func TestBoltLostSyncDropsTheTransaction(t *testing.T) {
	for _, lose := range []bool{true, false} {
		d, m, db := newBoltNode(t)
		m.SetFaults(vfs.Faults{LoseSync: func(p string) bool { return lose && p == boltPath }})
		put(t, db, "k2")
		if err := m.Sync(boltPath); err != nil {
			t.Fatal(err)
		}
		db = crashAndReopen(t, d, m, db)
		got := present(t, db, "k1", "k2")
		if !got["k1"] || got["k2"] == lose {
			t.Fatalf("lose=%v: after crash k1=%v k2=%v, want k1=true k2=%v", lose, got["k1"], got["k2"], !lose)
		}
		put(t, db, "k3")
		if got := present(t, db, "k3"); !got["k3"] {
			t.Fatalf("lose=%v: k3 not written after recovery", lose)
		}
		_ = db.Close()
	}
}

// A torn meta-page write: the data pages commit, but only the meta page's prefix through txid
// reaches the disk, so its checksum is stale. bbolt rejects that meta page, opens on the other
// (one txid older), and the transaction is lost.
func TestBoltTornMetaPageFallsBackToTheOlderMeta(t *testing.T) {
	d, m, db := newBoltNode(t)
	pageSize := int64(db.Info().PageSize)
	k2txid := put(t, db, "k2")
	slot := int64(k2txid%2) * pageSize
	// Page header (16 bytes) then meta: magic, version, pageSize, flags (4 each), root bucket
	// (16), freelist, pgid, txid (8 each), checksum (8). Keep through txid, drop the checksum.
	const pageHeader, txidEnd = 16, 16 + 56
	torn := false
	m.SetFaults(vfs.Faults{Tear: func(p string, off int64, n int) int {
		if p == boltPath && off <= slot && slot < off+int64(n) {
			torn = true
			return int(slot-off) + txidEnd
		}
		return -1
	}})
	if err := m.Sync(boltPath); err != nil {
		t.Fatal(err)
	}
	if !torn {
		t.Fatalf("no dirty extent covered meta slot %d", slot)
	}

	if err := d.Crash("n1"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if err := d.Restart("n1"); err != nil {
		t.Fatal(err)
	}
	// The durable meta slot holds the new txid with the old checksum: the tear landed.
	f, err := m.Open(boltPath, os.O_RDONLY)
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

	m.SetFaults(vfs.Faults{})
	db = openBolt(t, m)
	defer db.Close()
	if got := currentTxid(t, db); got != k2txid-1 {
		t.Fatalf("opened on txid %d, want the older meta's %d", got, k2txid-1)
	}
	got := present(t, db, "k1", "k2")
	if !got["k1"] || got["k2"] {
		t.Fatalf("after torn meta k1=%v k2=%v, want k1=true k2=false", got["k1"], got["k2"])
	}
	put(t, db, "k3")
	if got := present(t, db, "k3"); !got["k3"] {
		t.Fatal("k3 not written after recovery")
	}
}
