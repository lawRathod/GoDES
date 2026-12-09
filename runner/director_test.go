package runner

import (
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/seed"
)

// recorder collects step instants.
type recorder struct {
	mu sync.Mutex
	at []int64
}

func (r *recorder) add(v int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at = append(r.at, v)
}

func (r *recorder) got() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.at...)
}

// walk runs one script inside a fresh bubble and returns the virtual instant of every step, in milliseconds from the start of the walk.
func walk(t *testing.T, steps []Step) []int64 {
	t.Helper()
	rec := &recorder{}
	var from time.Time
	script := make([]Step, len(steps))
	for i, s := range steps {
		do := s.Do
		script[i] = Step{At: s.At, Do: func() {
			rec.add(time.Since(from).Milliseconds())
			if do != nil {
				do()
			}
		}}
	}
	d, err := NewDirector(script)
	if err != nil {
		t.Fatalf("NewDirector: %v", err)
	}
	last := steps[len(steps)-1].At
	synctest.Test(t, func(*testing.T) {
		from = time.Now()
		d.Start()
		time.Sleep(time.Duration(last.Int64()+1) * time.Millisecond)
		d.Stop()
	})
	return rec.got()
}

func TestDirectorWalksScriptOnVirtualTime(t *testing.T) {
	steps := []Step{
		{At: 0},
		{At: 5},
		{At: 5},
		{At: 12},
		{At: 40},
	}
	want := []int64{0, 5, 5, 12, 40}

	first := walk(t, steps)
	if len(first) != len(want) {
		t.Fatalf("steps fired = %v, want %v", first, want)
	}
	for i, got := range first {
		if got != want[i] {
			t.Fatalf("step %d landed at +%dms, want +%dms (all: %v)", i, got, want[i], first)
		}
	}
	for run := 1; run < 5; run++ {
		got := walk(t, steps)
		if len(got) != len(want) {
			t.Fatalf("run %d fired %d steps, want %d", run, len(got), len(want))
		}
		for i := range got {
			if got[i] != first[i] {
				t.Fatalf("run %d step %d landed at +%dms, first run had +%dms", run, i, got[i], first[i])
			}
		}
	}
}

func TestDirectorStepAtStartRunsBeforeStartReturns(t *testing.T) {
	ran := false
	d, err := NewDirector([]Step{{At: 0, Do: func() { ran = true }}, {At: 5}})
	if err != nil {
		t.Fatalf("NewDirector: %v", err)
	}
	synctest.Test(t, func(*testing.T) {
		d.Start()
		if !ran {
			t.Error("step at At=0 had not run when Start returned")
		}
		d.Stop()
	})
}

// TestDirectorStopDropsThePendingStep covers cancellation: a step armed for a later
// instant never fires once Stop has run, and Stop is idempotent.
func TestDirectorStopDropsThePendingStep(t *testing.T) {
	fired := false
	d, err := NewDirector([]Step{{At: 50, Do: func() { fired = true }}})
	if err != nil {
		t.Fatalf("NewDirector: %v", err)
	}
	synctest.Test(t, func(*testing.T) {
		d.Start()
		d.Stop()
		d.Stop()
		time.Sleep(100 * time.Millisecond)
	})
	if fired {
		t.Fatal("a step after Stop fired")
	}
}

// TestDirectorRejectsOutOfOrderScript covers the authoring error: a plan that
// cannot be executed is refused, and the error names the offending step.
func TestDirectorRejectsOutOfOrderScript(t *testing.T) {
	_, err := NewDirector([]Step{{At: 10}, {At: 4}})
	if err == nil {
		t.Fatal("out-of-order script accepted")
	}
	if !strings.Contains(err.Error(), "step 1") {
		t.Fatalf("error does not name the offending step: %v", err)
	}
}

// TestDirectorEmptyScriptIsInert covers the zero-step and nil-Do cases: Start arms
// nothing and a missing Do is a no-op rather than a panic.
func TestDirectorEmptyScriptIsInert(t *testing.T) {
	d, err := NewDirector(nil)
	if err != nil {
		t.Fatalf("NewDirector(nil): %v", err)
	}
	if d.Len() != 0 {
		t.Fatalf("Len = %d, want 0", d.Len())
	}
	synctest.Test(t, func(*testing.T) { d.Start(); d.Stop() })

	ran := false
	d, err = NewDirector([]Step{{At: 1}, {At: 2, Do: func() { ran = true }}})
	if err != nil {
		t.Fatalf("NewDirector: %v", err)
	}
	synctest.Test(t, func(*testing.T) {
		d.Start()
		time.Sleep(4 * time.Millisecond)
		d.Stop()
	})
	if !ran {
		t.Fatal("step with a Do did not run")
	}
}

func TestDirectorDeltaIsSaturating(t *testing.T) {
	huge := seed.SimTime(1<<62 + 7)
	if delta := huge.Sub(0); delta != huge {
		t.Fatalf("Sub(0) = %d, want %d (saturating)", delta, huge)
	}
	if delta := seed.SimTime(0).Sub(huge.Int64()); delta != 0 {
		t.Fatalf("Sub(huge) = %d, want 0 (saturated, not wrapped)", delta)
	}
	if delta := seed.SimTime(5).Sub(5); delta != 0 {
		t.Fatalf("Sub(5) at 5 = %d, want 0 (equal instants arm nothing)", delta)
	}
}

func TestDriveRunsScriptWhileTheRunBodySleeps(t *testing.T) {
	rec := &recorder{}
	script, err := NewDirector([]Step{
		{At: 1, Do: func() { rec.add(1) }},
		{At: 2, Do: func() { rec.add(2) }},
		{At: 3, Do: func() { rec.add(3) }},
	})
	if err != nil {
		t.Fatalf("NewDirector: %v", err)
	}
	wedged := Drive(t, Options{
		Name:   "script-fires",
		Budget: time.Minute,
		Script: func() *Director { return script },
	}, func(*testing.T) error {
		time.Sleep(50 * time.Millisecond)
		return nil
	})
	if wedged {
		t.Fatal("run reported wedged")
	}
	want := []int64{1, 2, 3}
	got := rec.got()
	if len(got) != len(want) {
		t.Fatalf("steps fired = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("steps fired = %v, want %v (order is the script's)", got, want)
		}
	}
}

func TestDriveHaltsDirectorSoAHealthyRunIsNotReportedWedged(t *testing.T) {
	late := false
	script, err := NewDirector([]Step{{At: 60000, Do: func() { late = true }}})
	if err != nil {
		t.Fatalf("NewDirector: %v", err)
	}
	wedged := Drive(t, Options{
		Name:   "script-outlives-run",
		Budget: time.Minute,
		Script: func() *Director { return script },
	}, func(*testing.T) error {
		time.Sleep(time.Millisecond)
		return nil
	})
	if wedged {
		t.Fatal("healthy run with a longer script reported wedged")
	}
	if late {
		t.Fatal("a step beyond the run's end ran")
	}
}
