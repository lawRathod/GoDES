package conformance

import (
	"context"
	"time"
)

var clockTimerFires = Case{
	Name: "time/timer-fires",
	Run: func(env Env) []string {
		t := time.NewTimer(20 * time.Millisecond)
		defer t.Stop()
		select {
		case <-t.C:
			return []string{"fired=true"}
		case <-time.After(5 * time.Second):
			return []string{"fired=false"}
		}
	},
	Want: []string{"fired=true"},
}

var clockTimerStop = Case{
	Name: "time/timer-stop-before-fire",
	Run: func(env Env) []string {
		t := time.NewTimer(time.Hour)
		return []string{Fact("stop", t.Stop())}
	},
	Want: []string{"stop=true"},
}

var clockTimerStopAfterFire = Case{
	Name: "time/timer-stop-after-unconsumed-fire",
	Run: func(env Env) []string {
		t := time.NewTimer(20 * time.Millisecond)
		time.Sleep(60 * time.Millisecond)
		return []string{Fact("stop", t.Stop())}
	},
	Want: []string{"stop=true"},
}

var clockTimerStopAfterConsumedFire = Case{
	Name: "time/timer-stop-after-consumed-fire",
	Run: func(env Env) []string {
		t := time.NewTimer(20 * time.Millisecond)
		<-t.C
		return []string{Fact("stop", t.Stop())}
	},
	Want: []string{"stop=false"},
}

var clockTimerResetActive = Case{
	Name: "time/timer-reset-active",
	Run: func(env Env) []string {
		t := time.NewTimer(time.Hour)
		reset := t.Reset(2 * time.Hour)
		stop := t.Stop()
		return []string{Fact("reset", reset), Fact("stop", stop)}
	},
	Want: []string{"reset=true", "stop=true"},
}

// clockTimerResetAfterFire pins Reset on a fired timer whose channel was never
// received: Go keeps it active, so Reset reports true.
var clockTimerResetAfterFire = Case{
	Name: "time/timer-reset-after-unconsumed-fire",
	Run: func(env Env) []string {
		t := time.NewTimer(20 * time.Millisecond)
		time.Sleep(60 * time.Millisecond)
		reset := t.Reset(time.Hour)
		stop := t.Stop()
		return []string{Fact("reset", reset), Fact("stop", stop)}
	},
	Want: []string{"reset=true", "stop=true"},
}

// clockTimerResetAfterConsumedFire pins Reset after the fired value was
// received: the timer is expired, so Reset reports false and starts again.
var clockTimerResetAfterConsumedFire = Case{
	Name: "time/timer-reset-after-consumed-fire",
	Run: func(env Env) []string {
		t := time.NewTimer(20 * time.Millisecond)
		<-t.C
		reset := t.Reset(time.Hour)
		stop := t.Stop()
		return []string{Fact("reset", reset), Fact("stop", stop)}
	},
	Want: []string{"reset=false", "stop=true"},
}

var clockTickerStop = Case{
	Name: "time/ticker-stop",
	Run: func(env Env) []string {
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		<-tk.C
		tk.Stop()
		select {
		case <-tk.C:
			return []string{"tick-after-stop=true"}
		case <-time.After(50 * time.Millisecond):
			return []string{"tick-after-stop=false"}
		}
	},
	Want: []string{"tick-after-stop=false"},
}

var clockTickerReset = Case{
	Name: "time/ticker-reset",
	Run: func(env Env) []string {
		tk := time.NewTicker(time.Hour)
		defer tk.Stop()
		tk.Reset(20 * time.Millisecond)
		start := time.Now()
		<-tk.C
		elapsed := time.Since(start)
		return []string{Fact("tick", true), Fact("not-early", elapsed >= 20*time.Millisecond)}
	},
	Want: []string{"tick=true", "not-early=true"},
}

// clockMonotonic: a monotonic reading advances with the elapsed time, and
// stripping it (Round(0)) leaves a wall reading that advanced by the same
// amount.
var clockMonotonic = Case{
	Name: "time/monotonic-reading",
	Run: func(env Env) []string {
		t1 := time.Now()
		time.Sleep(30 * time.Millisecond)
		t2 := time.Now()
		mono := t2.Sub(t1)
		wall := t2.Round(0).Sub(t1.Round(0))
		diff := wall - mono
		if diff < 0 {
			diff = -diff
		}
		return []string{
			Fact("after", t2.After(t1)),
			Fact("monotonic-advances", mono >= 30*time.Millisecond),
			Fact("wall-matches-monotonic", diff <= 5*time.Millisecond),
		}
	},
	Want: []string{"after=true", "monotonic-advances=true", "wall-matches-monotonic=true"},
}

var clockContextDeadline = Case{
	Name: "time/context-deadline",
	Run: func(env Env) []string {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		<-ctx.Done()
		return []string{Fact("ctx", Kind(ctx.Err()))}
	},
	Want: []string{"ctx=context.DeadlineExceeded"},
}

var clockContextCancel = Case{
	Name: "time/context-cancel",
	Run: func(env Env) []string {
		ctx, cancel := context.WithCancel(context.Background())
		done := ctx.Done()
		cancel()
		<-done
		return []string{Fact("ctx", Kind(ctx.Err()))}
	},
	Want: []string{"ctx=context.Canceled"},
}
