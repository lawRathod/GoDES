//go:build dstseed

package overlaycheck

import (
	"fmt"
	"math"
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

// ptrStructKey is a struct key whose bytes include a pointer. The compiler
// hashes such a type with one memhash over the whole value, so the order
// follows the address unless the seam rehashes the pointer field by its
// virtual identity.
type ptrStructKey struct {
	p *ptrMapObj
	n uint32
}

// ptrFastKey is the eight-byte shape: the compiler's fast64 assign path sees
// one pointer word and hashes it without calling the type's hasher.
type ptrFastKey struct{ p *ptrMapObj }

// ptrStructMixedKey is a pointer, a string, a float, an empty interface and an
// integer. Only the pointer and the interface's dynamic pointer are address
// dependent; the string must still hash by content and -0 must equal +0.
type ptrStructMixedKey struct {
	p *ptrMapObj
	s string
	f float64
	e any
	n int
}

// ptrStructNestedKey is a nested struct carrying an array of pointers.
type ptrStructNestedKey struct {
	inner struct {
		a [4]*ptrMapObj
		n uint32
	}
	s string
}

// ptrStructArrayKey is an array of pointers under a struct key.
type ptrStructArrayKey struct {
	a [8]*ptrMapObj
	n uint32
}

// ptrStructIfaceKey has no direct pointer field: its only address-dependent
// part is the dynamic value stored in the interface. The struct's hasher
// reaches it through the interface's typehash, which must follow the dynamic
// pointer's virtual identity rather than the interface's data word.
type ptrStructIfaceKey struct{ e any }

// ptrStructMapOrder builds maps whose keys are structs containing pointers in
// several shapes: a plain pointer field (both the 16-byte generic path and the
// eight-byte fast64 path), a nested struct with an array of pointers, a mixed
// pointer/string/float/interface key, and the same structs as interface keys
// (the typehash path). Every map grows past its small form, and the mixed map
// stores a -0.0 key and looks it up as +0.0. The digest is iteration order
// (values only, never addresses); bad counts any lookup that did not find the
// value it inserted.
func ptrStructMapOrder(size int) (string, int) {
	objs := make([]*ptrMapObj, size)
	for i := range objs {
		objs[i] = &ptrMapObj{index: i}
	}
	bad := 0
	var b strings.Builder

	// The generic 16-byte struct path: insert, grow, delete and re-insert.
	m := make(map[ptrStructKey]int)
	keys := make([]ptrStructKey, size)
	for i := range keys {
		keys[i] = ptrStructKey{p: objs[i], n: uint32(i)}
		m[keys[i]] = i
	}
	for i, k := range keys {
		if v, ok := m[k]; !ok || v != i {
			bad++
		}
	}
	for i := 0; i < size; i += 3 {
		delete(m, keys[i])
	}
	for i := 0; i < size; i += 2 {
		m[keys[i]] = size + i
	}
	for i, k := range keys {
		v, ok := m[k]
		switch {
		case i%2 == 0:
			if !ok || v != size+i {
				bad++
			}
		case i%3 == 0:
			if ok {
				bad++
			}
		case !ok || v != i:
			bad++
		}
	}
	for _, v := range m {
		fmt.Fprintf(&b, "g%d,", v)
	}
	b.WriteByte('|')

	// The eight-byte fast64 path: a struct whose only field is a pointer.
	fm := make(map[ptrFastKey]int)
	for i, o := range objs {
		fm[ptrFastKey{p: o}] = i
	}
	for i, o := range objs {
		if v, ok := fm[ptrFastKey{p: o}]; !ok || v != i {
			bad++
		}
	}
	for _, v := range fm {
		fmt.Fprintf(&b, "f%d,", v)
	}
	b.WriteByte('|')

	// A nested struct with an array of pointers.
	nm := make(map[ptrStructNestedKey]int)
	nk := make([]ptrStructNestedKey, size)
	for i := range nk {
		nk[i].s = "n"
		nk[i].inner.n = uint32(i)
		for j := range nk[i].inner.a {
			nk[i].inner.a[j] = objs[(i+j)%size]
		}
		nm[nk[i]] = i
	}
	for i := range nk {
		if v, ok := nm[nk[i]]; !ok || v != i {
			bad++
		}
	}
	for _, v := range nm {
		fmt.Fprintf(&b, "n%d,", v)
	}
	b.WriteByte('|')

	// An array of pointers directly under a struct key.
	am := make(map[ptrStructArrayKey]int)
	for i := 0; i < size; i++ {
		k := ptrStructArrayKey{n: uint32(i)}
		for j := range k.a {
			k.a[j] = objs[(i+j)%size]
		}
		am[k] = i
	}
	for i := 0; i < size; i++ {
		k := ptrStructArrayKey{n: uint32(i)}
		for j := range k.a {
			k.a[j] = objs[(i+j)%size]
		}
		if v, ok := am[k]; !ok || v != i {
			bad++
		}
	}
	for _, v := range am {
		fmt.Fprintf(&b, "a%d,", v)
	}
	b.WriteByte('|')

	// Mixed fields: the pointer and the interface's dynamic pointer take the
	// identity path; the string is hashed by content; -0.0 and +0.0 are one
	// key, as equality says.
	mm := make(map[ptrStructMixedKey]int)
	for i := 0; i < size; i++ {
		mm[ptrStructMixedKey{p: objs[i], s: strings.Repeat("s", i%5), f: float64(i), e: any(objs[(i+1)%size]), n: i}] = i
	}
	for i := 0; i < size; i++ {
		k := ptrStructMixedKey{p: objs[i], s: string([]byte(strings.Repeat("s", i%5))), f: float64(i), e: any(objs[(i+1)%size]), n: i}
		if v, ok := mm[k]; !ok || v != i {
			bad++
		}
	}
	z := ptrStructMixedKey{p: objs[0], s: "z", f: 0, e: "v", n: -1}
	neg := z
	neg.f = math.Copysign(0, -1)
	mm[z] = 90
	if v, ok := mm[neg]; !ok || v != 90 {
		bad++
	}
	mm[neg] = 91
	if v, ok := mm[z]; !ok || v != 91 {
		bad++
	}
	for _, v := range mm {
		fmt.Fprintf(&b, "m%d,", v)
	}
	b.WriteByte('|')

	// An interface-only struct key: no direct pointer field, so the dynamic
	// pointer inside the interface is the only address-dependent word.
	em := make(map[ptrStructIfaceKey]int)
	for i := 0; i < size; i++ {
		em[ptrStructIfaceKey{e: any(objs[i])}] = i
	}
	for i := 0; i < size; i++ {
		if v, ok := em[ptrStructIfaceKey{e: any(objs[i])}]; !ok || v != i {
			bad++
		}
	}
	for _, v := range em {
		fmt.Fprintf(&b, "e%d,", v)
	}
	b.WriteByte('|')

	// The same struct as an interface key: nilinterhash calls typehash, which
	// is the other entry point into the identity hash.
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
	for _, v := range im {
		fmt.Fprintf(&b, "i%d,", v)
	}
	b.WriteByte('|')

	// An array dynamic type holding pointers takes typehash's array branch.
	imap := make(map[any]int)
	for i := 0; i < size; i++ {
		imap[any([2]*ptrMapObj{objs[i], objs[(i+1)%size]})] = i
	}
	for i := 0; i < size; i++ {
		if v, ok := imap[any([2]*ptrMapObj{objs[i], objs[(i+1)%size]})]; !ok || v != i {
			bad++
		}
	}
	for _, v := range imap {
		fmt.Fprintf(&b, "t%d,", v)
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
	sorder, sbad := ptrStructMapOrder(256)
	fmt.Printf("PTRSTRUCT %s\n", sorder)
	fmt.Printf("PTRSTRUCTBAD %d\n", sbad)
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
			if bad := field(t, out, "PTRSTRUCTBAD"); bad != "0" {
				t.Fatalf("seed %s process %d: %s struct keys did not hash consistently across insert, lookup, grow and delete\n%s",
					seed, proc, bad, out)
			}
			perSeed[seed] = append(perSeed[seed], field(t, out, "PTRMAP")+":"+field(t, out, "PTRSTRUCT"))
		}
	}
	if err := compareProbe("ptrmap", seeds, perSeed, true); err != nil {
		t.Error(err)
	}

	// The heap base is seed-derived, so same-seed equality across processes no
	// longer tells virtual-identity hashing apart from address hashing: the
	// addresses are the same too. Ask the same seed for two heap bases. An
	// identity hash is blind to the base, so the order must agree; a hash over
	// the address moves with it. The struct probe takes the same path: its
	// pointer-bearing keys must ignore the base too, or the compiler's memhash
	// over the pointer bytes is still deciding the order.
	byBase := map[string]string{}
	byBaseStruct := map[string]string{}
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
		if bad := field(t, out, "PTRSTRUCTBAD"); bad != "0" {
			t.Fatalf("DST_HEAPBASE=%s: %s struct keys did not hash consistently across insert, lookup, grow and delete\n%s", base, bad, out)
		}
		byBase[base] = field(t, out, "PTRMAP")
		byBaseStruct[base] = field(t, out, "PTRSTRUCT")
	}
	if byBase["1"] != byBase["2"] {
		t.Fatalf("the same seed at two heap bases iterated the pointer maps differently: the order follows addresses, not virtual identity")
	}
	if byBaseStruct["1"] != byBaseStruct["2"] {
		t.Fatalf("the same seed at two heap bases iterated the struct maps differently: the pointer bytes still decide the order")
	}
}
