package machine

import (
	"fmt"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lawRathod/GoDES/faults"
	seam "github.com/lawRathod/GoDES/internal/seam"
)

const (
	ioRead uint32 = 1 + iota
	ioPread
	ioWrite
	ioPwrite
	ioFsync
)

// opname names an operation, and is used as the draw's key: two operations draw independently,
// and a declaration can narrow itself to one of them with Fault.Key ("write", "fsync", ...).
func opname(op uint32) string {
	switch op {
	case ioRead:
		return "read"
	case ioPread:
		return "pread"
	case ioWrite:
		return "write"
	case ioPwrite:
		return "pwrite"
	case ioFsync:
		return "fsync"
	default:
		return "op" + itoa(uint64(op))
	}
}

// itoa keeps this file's imports to errors, fmt and syscall.
func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// ioFaults realises the machine.io site: Delay as real waiting on the program's clock, Fail as a transient I/O error.
type ioFaults struct {
	view  faults.Sampler
	sleep func(time.Duration)
	// targeted is true when any io fault names a node. Only then does the
	// action pay for the seam's node lookup; an untargeted profile is unchanged.
	targeted bool
}

var (
	ioArmed   atomic.Uint64
	ioReached atomic.Uint64
	ioFired   atomic.Uint64
)

// ioArmedCount reports how many io faults the plane accepted, for Stats to fold into `armed`.
func ioArmedCount() uint64 { return ioArmed.Load() }

// ioEngagement reports this site's counters, for Stats to fold in.
func ioEngagement() (reached, fired uint64) { return ioReached.Load(), ioFired.Load() }

// action is the registered fault action: nil error means the operation proceeds untouched.
func (f *ioFaults) action(op uint32, _ int, now int64) error {
	if f == nil {
		return nil
	}
	at := time.Duration(now - seam.FaultBaseNanos())
	key := opname(op)
	node := ""
	if f.targeted {
		node = seam.NodeName()
	}
	// Magnitude first: a delay is what makes a dependency slow, and it composes with a failure
	// rather than replacing it.
	if m, ok := f.view.MagnitudeFrom(at, key, node, ""); ok {
		ioReached.Add(1)
		if delay := m.Offset; delay > 0 && f.sleep != nil {
			ioFired.Add(1)
			f.sleep(delay)
		}
	}
	if _, ok := f.view.HitFrom(at, key, node, ""); ok {
		ioReached.Add(1)
		ioFired.Add(1)
		return fmt.Errorf("machine: injected io failure on %s: %w", key, syscall.EIO)
	}
	return nil
}

// ioFaultsFor builds the I/O action for the machine.io faults in s, or nil when there are none.
func ioFaultsFor(s *faults.Schedule, opts Options) (*ioFaults, error) {
	var io []faults.Fault
	for _, f := range s.Faults() {
		if f.Site == faults.SiteIO {
			io = append(io, f)
		}
	}
	if len(io) == 0 {
		return nil, nil
	}
	for _, f := range io {
		switch f.Kind {
		case faults.Delay:
			if opts.Sleep == nil {
				return nil, fmt.Errorf("machine: a Delay at %s needs a way to wait; "+
					"pass Options.Sleep (the program's clock, so the wait is virtual)", f.Site)
			}
		case faults.Fail:
		default:
			return nil, fmt.Errorf("machine: %s at %s is not implemented yet (delay and fail "+
				"are); overload needs capacity accounting this plane does not have", f.Kind, f.Site)
		}
	}
	ioArmed.Store(uint64(len(io)))
	targeted := false
	for _, f := range io {
		if f.Node != "" {
			targeted = true
		}
	}
	if opts.Sleep == nil {
		// Only Fail faults: a nil sleep is fine, and checked above when a Delay needs one.
		return &ioFaults{view: s.At(faults.SiteIO), sleep: nil, targeted: targeted}, nil
	}
	return &ioFaults{view: s.At(faults.SiteIO), sleep: opts.Sleep, targeted: targeted}, nil
}

// Now is the machine plane's clock, measured since the runtime's T0, the instant it first saw the bubble.
func Now() time.Duration {
	return time.Duration(seam.FaultNowNanos() - seam.FaultBaseNanos())
}
