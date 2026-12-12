package seam

// The goroutine ledger's GoDES half. The runtime counts, per simulated node on
// the timeline's 100 ms grid, how many goroutines are runnable, how many are
// blocked by reason, and how many timers fired. Everything is counted where a
// goroutine already changes status or a timer already fires, so reading it
// after the bubble adds no goroutine, timer or scheduling decision.

// WaitKind is one reason a goroutine is blocked. A simulated transport waits on
// a channel, so it marks its socket waits explicitly; otherwise the runtime's
// own wait reason decides.
type WaitKind uint8

const (
	WaitChan WaitKind = iota
	WaitSelect
	WaitMutex
	WaitNet
	WaitTimer
	WaitOther
	WaitKinds
)

func (k WaitKind) String() string {
	switch k {
	case WaitChan:
		return "chan"
	case WaitSelect:
		return "select"
	case WaitMutex:
		return "mutex"
	case WaitNet:
		return "net"
	case WaitTimer:
		return "timer"
	case WaitOther:
		return "other"
	}
	return "unknown"
}

// SchedNode is one node's goroutine evidence. The slices are one value per
// 100 ms bucket from the bubble's start; a bucket with no event carries the
// previous value, so a reader sees the state at every grid step.
type SchedNode struct {
	Index uint32
	// LastBucket is the index of the last bucket with evidence. The slices are
	// LastBucket+1 long.
	LastBucket int
	// Runnable is the number of the node's goroutines in _Grunnable.
	Runnable []uint32
	// Wait is the number blocked in each category.
	Wait [][WaitKinds]uint32
	// Timers is the number of timers that fired in the bucket, counted on the
	// node that armed them.
	Timers []uint32
}

// SchedLedger is the runtime's goroutine ledger as one read, after the bubble.
type SchedLedger struct {
	Buckets  int
	BucketNs int64
	// Nodes holds only nodes with evidence, in index order.
	Nodes []SchedNode
	// Folded is evidence from a node index past the runtime's fixed table,
	// which is carried on index 0 too.
	Folded uint64
}

// MarkWait sets the calling goroutine's explicit wait category. It must be
// cleared with ClearWait once the wait ends. Outside a bubble, in a stock build,
// or with an unknown kind it does nothing.
func MarkWait(k WaitKind) {
	if k < WaitKinds {
		markWait(k)
	}
}

// ClearWait clears the calling goroutine's explicit wait category.
func ClearWait() { markWait(WaitKinds) }

// GoroutineSnapshot reads the goroutine ledger. False means this build carries
// no runtime seam.
func GoroutineSnapshot() (SchedLedger, bool) { return goroutineSnapshot() }
