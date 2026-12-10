package fake

import "time"

// Link is one event's two ends: the transport's endpoint labels, which are
// what a policy has always seen, plus the simulated nodes the endpoints
// belong to. Either node may be empty when the endpoint has no label, which
// is the unlabelled harness or a hand-built connection.
type Link struct {
	Src, Dst string
	From, To string
}

// LinkPolicy is implemented by a policy that judges an event by the simulated
// nodes its endpoints belong to. A policy that does not implement it sees only
// the labels, exactly as before; FakeConn and FakeDialer call these methods
// only when the policy has them.
type LinkPolicy interface {
	LatencyLink(l Link, payload []byte) time.Duration
	ShouldDropLink(l Link, payload []byte) bool
	ShouldDuplicateLink(l Link, payload []byte) bool
	ShouldFailLink(l Link, payload []byte) bool
}

// BlackholePolicy is implemented by a policy that can make a connect attempt
// vanish: the SYN is dropped, so the dial waits for its context rather than
// being refused. It is the dial half of a directed partition.
type BlackholePolicy interface {
	ShouldBlackhole(l Link, payload []byte) bool
}

// ResettingPolicy is implemented by a policy that resets established
// connections at scheduled instants. NextReset reports the next instant for
// the link, as a delay from now; Reset records the instant that has arrived
// and reports whether it takes this route.
type ResettingPolicy interface {
	NextReset(l Link) (time.Duration, bool)
	Reset(l Link) bool
}

// BandwidthPolicy is implemented by a policy that paces a link's bytes.
// LinkRate returns the rate in bytes per second, or 0 for no limit, and
// records the message the window paced.
type BandwidthPolicy interface {
	LinkRate(l Link) uint64
}

// setNode names this endpoint without arming a reset. The dialer uses it to
// name both ends before either arms, so a route sees its peer's name.
func (c *FakeConn) setNode(node string) {
	c.mu.Lock()
	c.node = node
	c.mu.Unlock()
}

// nodeName is this endpoint's simulated node. It is safe to call while a dial
// is still naming the connection.
func (c *FakeConn) nodeName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.node
}

// linkFor is the route of an event written on c: the sender's endpoint node
// and its peer's. Both are captured when the connection is made, so a
// delivery pump (which may run on another goroutine) cannot change the route.
func (c *FakeConn) linkFor() Link {
	to := ""
	if c.peer != nil {
		to = c.peer.nodeName()
	}
	return Link{Src: c.localAddr.String(), Dst: c.remoteAddr.String(), From: c.nodeName(), To: to}
}
