//go:build !dstseam && !dstnet

package seam

import (
	"context"
	"net"
)

// InstallNet reports false on a stock build: neither tag is set, so this
// toolchain's net package has no seam to install onto.
func InstallNet(
	dial func(ctx context.Context, network, address string) (net.Conn, error, bool),
	listen func(ctx context.Context, network, address string) (net.Listener, error, bool),
) bool {
	return false
}
