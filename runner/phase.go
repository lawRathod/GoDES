package runner

import (
	"sort"

	"github.com/lawRathod/GoDES/faults"
)

// Phase is one named interval of a run, in milliseconds from the run's origin.
type Phase struct {
	Name string `json:"name"`
	// StartMs and EndMs bound the interval, half-open, on the run's own clock. EndMs == 0 means "runs to
	// the end of the run", which is how an open-ended fault window is written.
	StartMs int64 `json:"start_ms"`
	EndMs   int64 `json:"end_ms"`
}

// StoryLane names one series the viewer's compact story panel should show.
// Rate says the series is a count per sample and should be converted to a
// per-second rate; a gauge (in-flight requests, slots, backlog) leaves it false.
type StoryLane struct {
	Name string `json:"name"`
	Rate bool   `json:"rate,omitempty"`
}

// phasesOf assembles the run's phases: the armed fault windows, then what the bench declared, sorted by start instant and then by name.
func phasesOf(sched *faults.Schedule, declared []Phase) []Phase {
	var out []Phase
	if sched != nil {
		for _, f := range sched.Faults() {
			// A fault with no window is not an interval: it fires wherever the site happens to be
			// reached, and inventing [0,0) for it would put a zero-width phase on a chart.
			if f.Start <= 0 && f.End <= 0 {
				continue
			}
			out = append(out, Phase{
				Name:    "fault/" + string(f.Site) + "/" + string(f.Kind),
				StartMs: f.Start.Milliseconds(),
				EndMs:   f.End.Milliseconds(),
			})
		}
		if w := RegimeWindowOf(sched); w.Declared() {
			out = append(out, Phase{Name: "fault", StartMs: w.StartMs, EndMs: w.EndMs})
		}
	}
	out = append(out, declared...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartMs != out[j].StartMs {
			return out[i].StartMs < out[j].StartMs
		}
		return out[i].Name < out[j].Name
	})
	return out
}
