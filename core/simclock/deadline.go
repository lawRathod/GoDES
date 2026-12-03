package simclock

import (
	"context"
	"time"
)

// deadlineContext is a context.Context whose Err() reports whether the configured sim-time deadline has been crossed.
type deadlineContext struct {
	clock    Clock
	deadline time.Time
	parent   context.Context
}

// newDeadlineContext creates a context.Context whose Err() reports DeadlineExceeded once the clock crosses the deadline.
func newDeadlineContext(clk Clock, deadline time.Time, parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	dc := &deadlineContext{
		clock:    clk,
		deadline: deadline,
		parent:   parent,
	}
	return dc, func() {}
}

// Deadline returns the configured deadline and true.
func (c *deadlineContext) Deadline() (time.Time, bool) {
	if c == nil {
		return time.Time{}, false
	}
	return c.deadline, true
}

// Done returns nil.
func (c *deadlineContext) Done() <-chan struct{} { return nil }

// Err returns DeadlineExceeded iff the Clock (sim time) has crossed the configured deadline.
func (c *deadlineContext) Err() error {
	if c == nil {
		return nil
	}
	// Check parent first.
	if err := c.parent.Err(); err != nil {
		return err
	}
	if c.clock.Now().After(c.deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// Value delegates to the parent context.
func (c *deadlineContext) Value(key any) any {
	if c == nil || c.parent == nil {
		return nil
	}
	return c.parent.Value(key)
}
