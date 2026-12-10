package seam

import "time"

// WedgeKind is why a run was captured as wedged.
type WedgeKind uint8

const (
	// WedgeDeadlock is synctest's verdict that every goroutine in the bubble
	// is durably blocked with no timer left to advance the clock.
	WedgeDeadlock WedgeKind = 1
	// WedgeBudget is the runner's wall budget expiring while the bubble was
	// still live: a livelock, or a wait no simulated event will end.
	WedgeBudget WedgeKind = 2
	// WedgeDeadlockMainExited is the deadlock variant where the bubble's main
	// goroutine exited and blocked goroutines remain.
	WedgeDeadlockMainExited WedgeKind = 3
)

func (k WedgeKind) String() string {
	switch k {
	case WedgeDeadlock, WedgeDeadlockMainExited:
		return "deadlock"
	case WedgeBudget:
		return "budget"
	default:
		return "unknown"
	}
}

// The numeric status codes a WedgeRow carries. They mirror the runtime's
// wedge table; StatusName renders them.
const (
	WedgeWaiting  uint8 = 1
	WedgeRunnable uint8 = 2
	WedgeRunning  uint8 = 3
	WedgeSyscall  uint8 = 4
)

// WedgeRow is one goroutine in a captured wedge block. Reason and Status are
// the runtime's numeric codes; use WedgeReason and WedgeStatusName to render
// them, or the fields the runner writes for you.
type WedgeRow struct {
	Goroutine uint64
	// Node is the goroutine's simulated node index; 0 is the unlabelled
	// harness.
	Node   uint32
	Reason uint8
	Status uint8
	// Blocked is how long the goroutine had been waiting in virtual time when
	// the block was captured; it is 0 for a goroutine that was running or
	// runnable at that instant.
	Blocked time.Duration
	// BlockedAt is when the current wait began, relative to the bubble's
	// start.
	BlockedAt time.Duration
	// SpawnPC is the go statement that created the goroutine; BlockPC is the
	// gopark caller that parked it (runtime.chanrecv, runtime.selectgo,
	// runtime.semacquire1, ...).
	SpawnPC uintptr
	BlockPC uintptr
}

// WedgeCapture is one captured wedge block: why it happened, the bubble's
// virtual time at capture, and every goroutine the identity table could name.
type WedgeCapture struct {
	Kind WedgeKind
	// Now is the bubble's virtual time (since the bubble opened) when the
	// capture was taken.
	Now  time.Duration
	Rows []WedgeRow
	// Overflow counts goroutines in the bubble that did not fit the capture
	// table, so a block never silently claims completeness.
	Overflow uint32
}

// WedgeAtDeadlock returns the block captured at a synctest deadlock, if this
// run has hit one since the last WedgeReset.
func WedgeAtDeadlock() (WedgeCapture, bool) { return wedgeAtDeadlock() }

// WedgeLive captures the currently active bubble from outside it. The runner
// calls it when its wall budget expires with the bubble still live.
func WedgeLive() (WedgeCapture, bool) { return wedgeLive() }

// WedgeReset forgets the live table and any captured deadlock block. The
// runner calls it before each arm, so one run's wedge cannot be read as the
// next one's.
func WedgeReset() { wedgeReset() }

// WedgeReason renders a runtime wait reason, for example "sync.Mutex.Lock" or
// "chan receive (durable)".
func WedgeReason(reason uint8) string { return wedgeReason(uint32(reason)) }

// WedgeStatusName renders a captured status: "waiting", "runnable" or
// "running".
func WedgeStatusName(status uint8) string { return wedgeStatusName(uint32(status)) }
