package runner

import (
	"fmt"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/seed"
)

// Step is one stimulus instant in a run's script: at script time At, call Do.
type Step struct {
	At seed.SimTime
	Do func()
}

// Director walks a stimulus script inside a synctest bubble.
type Director struct {
	steps []Step

	mu      sync.Mutex
	timer   *time.Timer // pending link; nil while a step runs and once stopped
	stopped bool
	i       int
	// at is the script instant the walk has REACHED. A step is due when its At
	// is at or before it, which is what makes equal instants run back to back.
	at seed.SimTime
}

// NewDirector validates a script and returns a Director that walks it.
func NewDirector(steps []Step) (*Director, error) {
	var prev seed.SimTime
	for i, s := range steps {
		if i > 0 && s.At < prev {
			return nil, fmt.Errorf("runner: script step %d is out of order: %s after %s", i, s.At, prev)
		}
		prev = s.At
	}
	return &Director{steps: steps}, nil
}

// Len reports how many steps the script holds.
func (d *Director) Len() int { return len(d.steps) }

// Start begins the walk and returns once the first wait is armed.
func (d *Director) Start() {
	d.drain()
}

// Stop cancels the pending step and drops every step after it.
func (d *Director) Stop() {
	d.mu.Lock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.stopped = true
	d.mu.Unlock()
}

// fire runs after the timer for instant at elapses, advancing the walk to it.
func (d *Director) fire(at seed.SimTime) {
	d.mu.Lock()
	d.timer = nil
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.at = at
	d.mu.Unlock()
	d.drain()
}

// drain runs every step that is due at the walk's current instant, then arms one timer for the next step.
func (d *Director) drain() {
	for {
		d.mu.Lock()
		if d.stopped || d.i >= len(d.steps) {
			d.mu.Unlock()
			return
		}
		s := d.steps[d.i]
		if s.At > d.at {
			at := s.At
			delta := at.Sub(d.at.Int64())
			d.timer = time.AfterFunc(time.Duration(delta.Int64())*time.Millisecond, func() { d.fire(at) })
			d.mu.Unlock()
			return
		}
		d.i++
		d.mu.Unlock()

		if s.Do != nil {
			s.Do()
		}
	}
}
