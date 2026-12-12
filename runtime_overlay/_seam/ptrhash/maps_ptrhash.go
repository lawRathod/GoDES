package maps

import (
	"internal/abi"
	"unsafe"
)

//go:linkname dstPtrHash runtime.dstPtrHash
func dstPtrHash(p, seed uintptr) (uintptr, bool)

// dstPtrTypeHash hashes a value through the virtual identity of every pointer
// its type contains, or reports false when the seam is off or the type has no
// pointer field.
//
//go:linkname dstPtrTypeHash runtime.dstPtrTypeHash
func dstPtrTypeHash(t *abi.Type, p unsafe.Pointer, h uintptr) (uintptr, bool)

//go:linkname dstTypeHasPtr runtime.dstTypeHasPtr
func dstTypeHasPtr(t *abi.Type) bool

// dstPtrKind reports whether a key kind holds a machine pointer. Such a key is
// hashed by its address in the stock runtime; every one of them is routed
// through the virtual identity instead.
func dstPtrKind(k abi.Kind) bool {
	switch k {
	case abi.Pointer, abi.UnsafePointer, abi.Chan, abi.Map, abi.Func:
		return true
	}
	return false
}

// dstMapHashKey hashes a map key through the type's hasher, except that a
// pointer key is hashed by its virtual identity so the hash does not follow
// the address. Every map path (generic, fast64 and fast64ptr) calls this, so
// a lookup and an assignment agree on the key's hash.
func dstMapHashKey(typ *abi.MapType, key unsafe.Pointer, seed uintptr) uintptr {
	if dstPtrKind(typ.Key.Kind()) {
		if h, ok := dstPtrHash(uintptr(*(*unsafe.Pointer)(key)), seed); ok {
			return h
		}
	}
	if h, ok := dstPtrTypeHash(typ.Key, key, seed); ok {
		return h
	}
	return typ.Hasher(key, seed)
}

// dstMapHash64 hashes an eight-byte map key. A pointer key is hashed by the
// virtual identity the seam assigns it, not by its address; an eight-byte
// struct whose fields include a pointer is the same word (a pointer field in
// an eight-byte struct is at offset 0 and fills it), and every other key keeps
// the runtime's hash.
func dstMapHash64(typ *abi.MapType, key uint64, seed uintptr) uintptr {
	if dstPtrKind(typ.Key.Kind()) {
		if h, ok := dstPtrHash(uintptr(key), seed); ok {
			return h
		}
	}
	if dstTypeHasPtr(typ.Key) {
		if h, ok := dstPtrHash(uintptr(key), seed); ok {
			return h
		}
	}
	if memHashAESImplemented && UseAeshash {
		return memHash64AES(key, seed)
	}
	return memHash64Fallback(key, seed)
}
