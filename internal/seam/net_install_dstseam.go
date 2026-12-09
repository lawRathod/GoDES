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

// InstallNet registers the two runtime net hooks and reports whether this build
// has a seam to install them on.
func InstallNet(
	dial func(ctx context.Context, network, address string) (net.Conn, error, bool),
	listen func(ctx context.Context, network, address string) (net.Listener, error, bool),
) bool {
	dstNetRegister(dial, listen)
	return true
}
