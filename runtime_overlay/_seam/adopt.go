package runtime

import "internal/runtime/atomic"

// dstAdopt gives a pre-bubble channel to the bubble that first touches it, so
// the operation is bubble-idle. An already-closed channel is left alone: it can
// never block, and a channel closed before any bubble exists (context's
// closedchan is the one every canceled context's Done returns) must stay usable
// from every bubble. Pinning it to the first bubble would make the second
// bubble's receive a cross-bubble fatal.
//
//go:nosplit
func dstAdopt(c *hchan) {
	if c.bubble == nil && atomic.Load(&c.closed) == 0 {
		c.bubble = getg().bubble
	}
}
