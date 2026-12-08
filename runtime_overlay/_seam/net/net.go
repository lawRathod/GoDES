package net

import (
	"context"
	"sync"
	"sync/atomic"
	_ "unsafe" // for go:linkname
)

var (
	// dstNetMu guards the registered hooks: installation can race a dial from
	// another goroutine (a test harness installs while the program is running),
	// and the hook pointers are read on every dial.
	dstNetMu     sync.RWMutex
	dstNetDial   func(ctx context.Context, network, address string) (Conn, error, bool)
	dstNetListen func(ctx context.Context, network, address string) (Listener, error, bool)
)

// dstInHook is the re-entrancy guard, PER GOROUTINE (see dstInHookEnter).
const dstInHookCap = 64

var (
	// dstInHookMu guards dstInHookSlots. The guard is per goroutine, but the
	// claim table is shared: concurrent dials in different goroutines must not
	// read and write the same slots without synchronisation (the race detector
	// caught exactly that).
	dstInHookMu    sync.Mutex
	dstInHookSlots [dstInHookCap]uint64
)

//go:linkname dstGoid runtime.dstGoid
func dstGoid() uint64

// dstInHookEnter reports whether THIS goroutine may run the hook, and records it if so.
func dstInHookEnter() bool {
	dstInHookMu.Lock()
	defer dstInHookMu.Unlock()
	g := dstGoid()
	for i := 0; i < dstInHookCap; i++ {
		if dstInHookSlots[i] == g {
			return false
		}
	}
	for i := 0; i < dstInHookCap; i++ {
		if dstInHookSlots[i] == 0 {
			dstInHookSlots[i] = g
			return true
		}
	}
	return false
}

// dstNetSkips counts the calls that were NOT simulated because this goroutine was already inside the hook (a hook implementation that itself dials, e.g.
// It is atomic because different goroutines re-enter their own guards concurrently.
var dstNetSkips atomic.Uint64

//go:linkname dstNetSkipCount
//go:noinline
func dstNetSkipCount() uint64 { return dstNetSkips.Load() }

func dstInHookLeave() {
	dstInHookMu.Lock()
	defer dstInHookMu.Unlock()
	g := dstGoid()
	for i := 0; i < dstInHookCap; i++ {
		if dstInHookSlots[i] == g {
			dstInHookSlots[i] = 0
			return
		}
	}
}

//go:linkname dstNetRegister
func dstNetRegister(
	dial func(ctx context.Context, network, address string) (Conn, error, bool),
	listen func(ctx context.Context, network, address string) (Listener, error, bool),
) {
	dstNetMu.Lock()
	dstNetDial, dstNetListen = dial, listen
	dstNetMu.Unlock()
}

// dstNetDialHook is the site-side entry for a dial.
func dstNetDialHook(ctx context.Context, network, address string) (Conn, error, bool) {
	dstNetMu.RLock()
	fn := dstNetDial
	dstNetMu.RUnlock()
	if fn == nil {
		return nil, nil, false
	}
	if !dstInHookEnter() {
		dstNetSkips.Add(1)
		return nil, nil, false
	}
	c, err, ok := fn(ctx, network, address)
	dstInHookLeave()
	return c, err, ok
}

// dstNetListenHook is the site-side entry for a listen, with the same contract
// and the same cost constraints as dstNetDialHook.
func dstNetListenHook(ctx context.Context, network, address string) (Listener, error, bool) {
	dstNetMu.RLock()
	fn := dstNetListen
	dstNetMu.RUnlock()
	if fn == nil {
		return nil, nil, false
	}
	if !dstInHookEnter() {
		dstNetSkips.Add(1)
		return nil, nil, false
	}
	l, err, ok := fn(ctx, network, address)
	dstInHookLeave()
	return l, err, ok
}
