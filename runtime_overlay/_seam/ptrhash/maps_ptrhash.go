package maps

import (
	"internal/abi"
	"unsafe"
)

//go:linkname dstPtrHash runtime.dstPtrHash
func dstPtrHash(p, seed uintptr) (uintptr, bool)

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
	return typ.Hasher(key, seed)
}

// dstMapHash64 hashes an eight-byte map key. A pointer key is hashed by the
// virtual identity the seam assigns it, not by its address; every other key
// keeps the runtime's hash.
func dstMapHash64(typ *abi.MapType, key uint64, seed uintptr) uintptr {
	if dstPtrKind(typ.Key.Kind()) {
		if h, ok := dstPtrHash(uintptr(key), seed); ok {
			return h
		}
	}
	if memHashAESImplemented && UseAeshash {
		return memHash64AES(key, seed)
	}
	return memHash64Fallback(key, seed)
}
