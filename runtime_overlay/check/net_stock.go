//go:build !dstseed

package overlaycheck

import (
	"context"
	"net"
)

// Stock toolchain: there is no net seam, so the program side cannot register anything and the routing test skips itself.
const netSeamPresent = false

func netSeamRegister(
	dial func(ctx context.Context, network, address string) (net.Conn, error, bool),
	listen func(ctx context.Context, network, address string) (net.Listener, error, bool),
) {
}
