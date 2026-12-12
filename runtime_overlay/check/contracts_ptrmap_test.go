//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// pointer-keyed maps are the one map shape the process-wide hash key cannot
// make reproducible: the key's hash follows the object's address, and the
// allocator places the same object differently in each process. The probe
// below builds such maps (and the interface-keyed shape context cancellation
// uses), then reports the iteration order as the sequence of values, which is
// address-free. Every child must produce the same sequence.
//
// The content checks are the failing control for the per-site recipes: if a
// grow, a delete or a lookup hashes a key by its address while the insert
// hashed it by its virtual identity, the key is not found and the count is
// wrong even when the iteration order happens to agree.

type ptrMapObj struct{ index int }

// ptrMapOrder builds two maps keyed by freshly allocated objects, grows,
// deletes from and clears them, checks every expected presence, and returns a
// digest of the iteration order (values only, never addresses) plus the number
// of wrong lookups.
func ptrMapOrder(size int) (string, int) {
	keys := make([]*ptrMapObj, size)
	for i := range keys {
		keys[i] = &ptrMapObj{index: i}
	}
	bad := 0

	// No size hint: the map starts as the eight-slot small form, then grows
	// into a table and splits, so every rehash path sees the pointer keys.
	m := make(map[*ptrMapObj]int)
	for i, k := range keys {
		m[k] = i
	}
	for i, k := range keys {
		if v, ok := m[k]; !ok || v != i {
			bad++
		}
	}
	// Tombstones, a re-insert and a grow: every moved key must hash to the
	// same place it did when it was inserted.
	for i := 0; i < size; i += 3 {
		delete(m, keys[i])
	}
	for i := 0; i < size; i += 2 {
		m[keys[i]] = size + i
	}
	for i := 0; i < size; i++ {
		v, ok := m[keys[i]]
		want := i
		if i%2 == 0 {
			want = size + i
		}
		deleted := i%3 == 0 && i%2 != 0
		switch {
		case deleted:
			if ok {
				bad++
			}
		case !ok || v != want:
			bad++
		}
	}
	var b strings.Builder
	for _, v := range m {
		fmt.Fprintf(&b, "%d,", v)
	}
	b.WriteByte('|')
	for i := 0; i < size; i += 5 {
		m[keys[i]] = -i
	}
	for _, v := range m {
		fmt.Fprintf(&b, "%d,", v)
	}
	b.WriteByte('|')

	// Clear resets the map's hash seed; the refill after it must still find
	// the keys it inserts.
	cleared := make(map[*ptrMapObj]int)
	for i, k := range keys {
		cleared[k] = i
	}
	clear(cleared)
	for i := size / 2; i < size; i++ {
		cleared[keys[i]] = i
	}
	for i := 0; i < size; i++ {
		v, ok := cleared[keys[i]]
		if i < size/2 {
			if ok {
				bad++
			}
			continue
		}
		if !ok || v != i {
			bad++
		}
	}
	for _, v := range cleared {
		fmt.Fprintf(&b, "c%d,", v)
	}

	// A small pointer-keyed map grown entirely through reflection exercises
	// the generic assign path's small-to-table growth, which rehashes every
	// moved key.
	small := make(map[*ptrMapObj]int)
	rs := reflect.ValueOf(small)
	for i := 0; i < 64; i++ {
		rs.SetMapIndex(reflect.ValueOf(keys[i]), reflect.ValueOf(i))
	}
	for i := 0; i < 64; i++ {
		if v := rs.MapIndex(reflect.ValueOf(keys[i])); !v.IsValid() || v.Int() != int64(i) {
			bad++
		}
	}
	for _, v := range small {
		fmt.Fprintf(&b, "s%d,", v)
	}

	// Reflection goes through the generic runtime map entry points (a
	// pointer key is not specialized there), so this exercises the same
	// hash from the other side.
	rv := reflect.ValueOf(m)
	for i := 0; i < size; i += 38 {
		k := reflect.ValueOf(keys[i])
		if !rv.MapIndex(k).IsValid() {
			bad++
			continue
		}
		rv.SetMapIndex(k, reflect.ValueOf(-i))
		if v := rv.MapIndex(k); !v.IsValid() || v.Int() != int64(-i) {
			bad++
		}
		rv.SetMapIndex(k, reflect.Value{})
		if rv.MapIndex(k).IsValid() {
			bad++
		}
		m[keys[i]] = i
	}

	// The interface shape: an interface key holding a pointer uses the
	// dynamic type's hasher, so it takes a different path to the same
	// address-free hash.
	im := make(map[any]int)
	for i, k := range keys {
		im[any(k)] = i
	}
	for i, k := range keys {
		if v, ok := im[any(k)]; !ok || v != i {
			bad++
		}
	}
	for i := 0; i < size; i += 4 {
		delete(im, any(keys[i]))
	}
	for i := 1; i < size; i += 4 {
		im[any(keys[i])] = size + i
	}
	for i := 0; i < size; i++ {
		v, ok := im[any(keys[i])]
		want := i
		if i%4 == 1 {
			want = size + i
		}
		deleted := i%4 == 0
		switch {
		case deleted:
			if ok {
				bad++
			}
		case !ok || v != want:
			bad++
		}
	}
	b.WriteByte('|')
	for _, v := range im {
		fmt.Fprintf(&b, "i%d,", v)
	}

	// The other pointer-sized key kinds take the same fast64 hash and the
	// same interface path.
	chans := make([]chan int, 32)
	for i := range chans {
		chans[i] = make(chan int, 1)
	}
	cm := make(map[chan int]int)
	for i, c := range chans {
		cm[c] = i
	}
	for i, c := range chans {
		if v, ok := cm[c]; !ok || v != i {
			bad++
		}
	}
	for _, v := range cm {
		fmt.Fprintf(&b, "h%d,", v)
	}
	up := make(map[unsafe.Pointer]int)
	for i := 0; i < 32; i++ {
		up[unsafe.Pointer(keys[i])] = i
	}
	for i := 0; i < 32; i++ {
		if v, ok := up[unsafe.Pointer(keys[i])]; !ok || v != i {
			bad++
		}
	}
	for _, v := range up {
		fmt.Fprintf(&b, "u%d,", v)
	}
	return digest(b.String()), bad
}

// ptrStructKey is the shape the overlay does not cover yet: a struct key whose
// bytes include a pointer. The compiler-generated hasher hashes those bytes,
// so the order still follows the address. Phase 6 owns the fix.
type ptrStructKey struct {
	p *ptrMapObj
	n uint32
}

// ptrStructMapOrder returns the iteration order of a struct-keyed map and the
// number of failed lookups. It is the leak scoreboard's witness for
// pointer_struct_key_order; the lookups must succeed even while the order
// leaks.
func ptrStructMapOrder(size int) (string, int) {
	m := make(map[ptrStructKey]int)
	keys := make([]ptrStructKey, size)
	for i := range keys {
		keys[i] = ptrStructKey{p: &ptrMapObj{index: i}, n: uint32(i)}
		m[keys[i]] = i
	}
	bad := 0
	for i, k := range keys {
		v, ok := m[k]
		if !ok || v != i {
			bad++
		}
	}
	var b strings.Builder
	for _, v := range m {
		fmt.Fprintf(&b, "s%d,", v)
	}
	return digest(b.String()), bad
}

// TestChildPointerMapOrder is the child half of the cross-process contract.
func TestChildPointerMapOrder(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_PTRMAP") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	dstSetSeed(dstSeedValue())
	order, bad := ptrMapOrder(2048)
	fmt.Printf("PTRMAP %s\n", order)
	fmt.Printf("PTRMAPBAD %d\n", bad)
}

// TestContractPointerMapHashCrossProcess proves that a map keyed by a pointer
// iterates in the same order in every process for one seed. The keys are
// fresh allocations, so on an unpatched runtime their addresses and therefore
// their hashes differ between processes; a seed-only map hash key cannot fix
// that. The three new recipe groups (generic access, the fast64 paths and the
// interface/typehash path) all route a pointer key through one virtual identity.
func TestContractPointerMapHashCrossProcess(t *testing.T) {
	declareContract(t,
		"hooks/internal/runtime/maps/map.hook:2",
		"hooks/internal/runtime/maps/map.hook:4",
		"hooks/internal/runtime/maps/runtime.hook:2",
		"hooks/internal/runtime/maps/runtime_fast64.hook:2",
		"hooks/internal/runtime/maps/runtime_fast64.hook:10",
		"hooks/internal/runtime/maps/table.hook:2",
		"hooks/internal/runtime/maps/table.hook:4",
		"hooks/runtime/alg.hook:2",
	)

	seeds := []string{"42", "7", "1234"}
	perSeed := map[string][]string{}
	for _, seed := range seeds {
		for proc := 0; proc < 5; proc++ {
			out := mustChild(t, "TestChildPointerMapOrder", map[string]string{
				"OVERLAY_CHILD_PTRMAP": "1",
				"DSTSEED":              seed,
				"GOMAXPROCS":           "1",
				"GODEBUG":              "asyncpreemptoff=1",
			}, 120*time.Second)
			if bad := field(t, out, "PTRMAPBAD"); bad != "0" {
				t.Fatalf("seed %s process %d: %s keys did not hash consistently across insert, lookup, grow and delete\n%s",
					seed, proc, bad, out)
			}
			perSeed[seed] = append(perSeed[seed], field(t, out, "PTRMAP"))
		}
	}
	if err := compareProbe("ptrmap", seeds, perSeed, true); err != nil {
		t.Error(err)
	}

	// The heap base is seed-derived, so same-seed equality across processes no
	// longer tells virtual-identity hashing apart from address hashing: the
	// addresses are the same too. Ask the same seed for two heap bases. An
	// identity hash is blind to the base, so the order must agree; a hash over
	// the address moves with it.
	byBase := map[string]string{}
	for _, base := range []string{"1", "2"} {
		out := mustChild(t, "TestChildPointerMapOrder", map[string]string{
			"OVERLAY_CHILD_PTRMAP": "1",
			"DSTSEED":              "42",
			"DST_HEAPBASE":         base,
			"GOMAXPROCS":           "1",
			"GODEBUG":              "asyncpreemptoff=1",
		}, 120*time.Second)
		if bad := field(t, out, "PTRMAPBAD"); bad != "0" {
			t.Fatalf("DST_HEAPBASE=%s: %s keys did not hash consistently across insert, lookup, grow and delete\n%s", base, bad, out)
		}
		byBase[base] = field(t, out, "PTRMAP")
	}
	if byBase["1"] != byBase["2"] {
		t.Fatalf("the same seed at two heap bases iterated the pointer maps differently: the order follows addresses, not virtual identity")
	}
}
