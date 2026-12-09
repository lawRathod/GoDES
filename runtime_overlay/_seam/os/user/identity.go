package user

import (
	"strconv"
	_ "unsafe" // for go:linkname
)

// dstNodeUserFields is the fixed user of the calling goroutine's simulated
// node. It reports ok=false outside a synctest bubble, where the host's
// passwd database is the right answer.
//
//go:linkname dstNodeUserFields runtime.dstNodeUser
func dstNodeUserFields() (username, name, home string, uid, gid uint32, ok bool)

// dstNodeUser builds the User Current returns inside a bubble. Current is the
// one entry point both the cgo and pure-Go lookups pass through, so hooking it
// covers both without a platform-specific recipe.
func dstNodeUser() (*User, bool) {
	username, name, home, uid, gid, ok := dstNodeUserFields()
	if !ok {
		return nil, false
	}
	return &User{
		Uid:      strconv.FormatUint(uint64(uid), 10),
		Gid:      strconv.FormatUint(uint64(gid), 10),
		Username: username,
		Name:     name,
		HomeDir:  home,
	}, true
}
