package runner

import (
	"fmt"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// NodeControl is how a bench stops and starts one simulated node for a
// scheduled node fault. Stop is Env.Crash's stop callback: it abandons the
// node's process state after the disk and transport have been cut. Start brings
// a fresh process up over the same mount and addresses.
//
// A pause needs no control: it freezes the node's goroutines in the run queue
// and resumes them at the window's end, with no process stop.
type NodeControl struct {
	Stop  func()
	Start func() error
}

// nodeWindow is one node fault resolved by the director.
type nodeWindow struct {
	index   int // declaration order, the schedule's coverage index
	fault   faults.Fault
	rtIndex uint32 // runtime node index
}

// nodeDirector runs a run's node fault windows on the bubble's clock. It is
// created after Build (the controls need a built world) and stopped before the
// bench's own Stop. Its callbacks run on timer goroutines labelled node 0, so a
// pause's thaw cannot itself be frozen by the node it resumes.
type nodeDirector struct {
	env      Env
	sched    *faults.Schedule
	start    time.Time
	controls map[string]NodeControl

	mu      sync.Mutex
	timers  []*time.Timer
	frozen  map[string]bool
	stopped bool
	err     error
}

// hasNodeFaults reports whether s declares a fault at the node site.
func hasNodeFaults(s *faults.Schedule) bool {
	if s == nil {
		return false
	}
	for _, f := range s.Faults() {
		if f.Site.IsNode() {
			return true
		}
	}
	return false
}

// startNodeDirector validates and arms s's node windows. start is the run's
// origin, the same instant the transport and disk schedules call zero: an
// unanchored [start, end) is measured from it. A window that already opened by
// the time the built world exists cannot be honoured, so it is refused rather
// than fired late.
func startNodeDirector(e Env, s *faults.Schedule, control func() map[string]NodeControl,
	start time.Time) (*nodeDirector, error) {
	if !hasNodeFaults(s) {
		return nil, nil
	}
	if rtseam.InitFaultBase() == 0 {
		return nil, fmt.Errorf("runner: node faults need the runtime fault seam: run with -tags dstseam,dstfault and the overlay")
	}
	d := &nodeDirector{
		env:      e,
		sched:    s,
		start:    start,
		controls: map[string]NodeControl{},
		frozen:   map[string]bool{},
	}
	if control != nil {
		d.controls = control()
	}
	for i, f := range s.Faults() {
		if !f.Site.IsNode() {
			continue
		}
		index, ok := rtseam.NodeIndexByName(f.Node)
		if !ok {
			return nil, fmt.Errorf("runner: node fault %s on %q: the node was never registered; start its goroutines with Env.Node or WithNode", f.Kind, f.Node)
		}
		switch f.Kind {
		case faults.Pause:
			// No process control is needed.
		case faults.CrashProcess, faults.CrashHost:
			c, ok := d.controls[f.Node]
			if !ok || c.Stop == nil || c.Start == nil {
				return nil, fmt.Errorf("runner: node fault %s on %q needs Bench.NodeControl with both Stop and Start", f.Kind, f.Node)
			}
			if !e.disk.mounted(f.Node) {
				return nil, fmt.Errorf("runner: node fault %s on %q: the node mounted no disk, so a crash has no durability boundary", f.Kind, f.Node)
			}
		default:
			return nil, fmt.Errorf("runner: node fault %s on %q is not a crash or a pause", f.Kind, f.Node)
		}
		w := nodeWindow{index: i, fault: f, rtIndex: index}
		if f.Anchor != "" {
			anchor := f.Anchor
			s.OnMark(func(name string, at time.Duration) {
				if name != anchor {
					return
				}
				// The mark is on the bench's clock; move its Start offset onto
				// the director's clock. A mark that is already older than Start
				// (it happened during Build) fires now, late but visible.
				delay := at + f.Start - time.Since(d.start)
				if delay < 0 {
					delay = 0
				}
				d.arm(w, delay)
			})
			continue
		}
		deadline := start.Add(f.Start)
		delay := deadline.Sub(time.Now())
		if delay < 0 {
			return nil, fmt.Errorf("runner: node fault %s on %q opens at %v, before the built world exists (%v late); move it later or anchor it",
				f.Kind, f.Node, f.Start, -delay)
		}
		d.arm(w, delay)
	}
	return d, nil
}

// arm schedules one window to begin after delay. It is called for an absolute
// window at construction and for an anchored one when its mark arrives, when
// delay is the fault's own Start offset from the mark.
func (d *nodeDirector) arm(w nodeWindow, delay time.Duration) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.timers = append(d.timers, time.AfterFunc(delay, func() { d.begin(w) }))
	d.mu.Unlock()
}

// begin fires one window: freeze or crash the node, then schedule its end.
func (d *nodeDirector) begin(w nodeWindow) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	f := w.fault
	switch f.Kind {
	case faults.Pause:
		if !rtseam.NodeFreeze(w.rtIndex) {
			d.setErr(fmt.Errorf("node pause on %q: this build has no run queue to freeze", f.Node))
			return
		}
		d.mu.Lock()
		d.frozen[f.Node] = true
		d.mu.Unlock()
	case faults.CrashProcess, faults.CrashHost:
		c := d.controls[f.Node]
		var err error
		if f.Kind == faults.CrashProcess {
			err = d.env.CrashProcess(f.Node, c.Stop)
		} else {
			err = d.env.CrashHost(f.Node, c.Stop)
		}
		if err != nil {
			d.setErr(fmt.Errorf("node %s on %q: %w", f.Kind, f.Node, err))
			return
		}
	}
	d.sched.MarkNodeFired(w.index)
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.timers = append(d.timers, time.AfterFunc(f.End-f.Start, func() { d.end(w) }))
	d.mu.Unlock()
}

// end fires the window's close: resume a pause, or restore and start a crashed
// node. An error here is the run's error, not a silent partial recovery.
func (d *nodeDirector) end(w nodeWindow) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	f := w.fault
	var err error
	switch f.Kind {
	case faults.Pause:
		if !rtseam.NodeThaw(w.rtIndex) {
			err = fmt.Errorf("node pause on %q: this build has no run queue to thaw", f.Node)
		}
		d.mu.Lock()
		delete(d.frozen, f.Node)
		d.mu.Unlock()
	case faults.CrashProcess, faults.CrashHost:
		c := d.controls[f.Node]
		if rerr := d.env.Restart(f.Node); rerr != nil {
			err = fmt.Errorf("restart %q: %w", f.Node, rerr)
			break
		}
		if serr := c.Start(); serr != nil {
			err = fmt.Errorf("start %q: %w", f.Node, serr)
		}
	}
	if err != nil {
		d.setErr(err)
	}
	d.sched.MarkNodeHealed(w.index, time.Since(d.start))
}

func (d *nodeDirector) setErr(err error) {
	d.mu.Lock()
	if d.err == nil {
		d.err = err
	}
	d.mu.Unlock()
}

// Err is the first failure a window reported. A crash that could not cut its
// disk or restart its process makes the run fail rather than claim the window
// happened.
func (d *nodeDirector) Err() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// Close stops pending timers and thaws any node whose pause is still open, so
// the bench's own Stop can run its goroutines. A crash window left open is not
// restarted here: the bench is tearing the world down, and resurrecting a
// server after its Stop began would race the teardown.
func (d *nodeDirector) Close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.stopped = true
	for _, t := range d.timers {
		t.Stop()
	}
	d.timers = nil
	open := make([]string, 0, len(d.frozen))
	for node := range d.frozen {
		open = append(open, node)
	}
	d.frozen = map[string]bool{}
	d.mu.Unlock()
	for _, node := range open {
		if index, ok := rtseam.NodeIndexByName(node); ok {
			rtseam.NodeThaw(index)
		}
	}
}
