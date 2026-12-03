package net

import (
	"context"
	_ "unsafe" // for go:linkname
)

var (
	dstNetDial   func(ctx context.Context, network, address string) (Conn, error, bool)
	dstNetListen func(ctx context.Context, network, address string) (Listener, error, bool)
)

// dstInHook is the re-entrancy guard, PER GOROUTINE (see dstInHookEnter).
const dstInHookCap = 64

var dstInHookSlots [dstInHookCap]uint64

//go:linkname dstGoid runtime.dstGoid
func dstGoid() uint64

// dstInHookEnter reports whether THIS goroutine may run the hook, and records it if so.
func dstInHookEnter() bool {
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
var dstNetSkips uint64

//go:linkname dstNetSkipCount
//go:noinline
func dstNetSkipCount() uint64 { return dstNetSkips }

func dstInHookLeave() {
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
	dstNetDial, dstNetListen = dial, listen
}

// dstNetDialHook is the site-side entry for a dial.
func dstNetDialHook(ctx context.Context, network, address string) (Conn, error, bool) {
	if dstNetDial == nil {
		return nil, nil, false
	}
	if !dstInHookEnter() {
		dstNetSkips++
		return nil, nil, false
	}
	c, err, ok := dstNetDial(ctx, network, address)
	dstInHookLeave()
	return c, err, ok
}

// dstNetListenHook is the site-side entry for a listen, with the same contract
// and the same cost constraints as dstNetDialHook.
func dstNetListenHook(ctx context.Context, network, address string) (Listener, error, bool) {
	if dstNetListen == nil {
		return nil, nil, false
	}
	if !dstInHookEnter() {
		dstNetSkips++
		return nil, nil, false
	}
	l, err, ok := dstNetListen(ctx, network, address)
	dstInHookLeave()
	return l, err, ok
}
