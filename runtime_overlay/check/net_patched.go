//go:build dstseed

package overlaycheck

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

const netSeamPresent = true

func netSeamRegister(
	dial func(ctx context.Context, network, address string) (net.Conn, error, bool),
	listen func(ctx context.Context, network, address string) (net.Listener, error, bool),
) {
	dstNetRegister(dial, listen)
}
