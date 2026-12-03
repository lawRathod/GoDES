package fake

import (
	"net"
	"strconv"
)

// FakeAddr implements net.Addr for the simulated transport.
type FakeAddr struct {
	addr string // endpoint identifier
}

// NewFakeAddr creates a FakeAddr with network "fake".
func NewFakeAddr(address string) FakeAddr {
	return FakeAddr{addr: address}
}

// Network returns "fake".
func (a FakeAddr) Network() string { return "fake" }

// String returns the address string.
func (a FakeAddr) String() string { return a.addr }

// AddrFor returns the net.Addr a simulated ENDPOINT reports for an address string.
func AddrFor(address string) net.Addr {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return NewFakeAddr(address)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return NewFakeAddr(address)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return NewFakeAddr(address)
	}
	return &net.TCPAddr{IP: ip, Port: p}
}
