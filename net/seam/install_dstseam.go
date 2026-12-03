//go:build dstseam || dstnet

package seam

import (
	"context"
	"net"
	_ "unsafe" // for go:linkname
)

//go:linkname dstNetRegister net.dstNetRegister
func dstNetRegister(
	dial func(ctx context.Context, network, address string) (net.Conn, error, bool),
	listen func(ctx context.Context, network, address string) (net.Listener, error, bool),
)

func install(
	dial func(ctx context.Context, network, address string) (net.Conn, error, bool),
	listen func(ctx context.Context, network, address string) (net.Listener, error, bool),
) bool {
	dstNetRegister(dial, listen)
	return true
}
