package runner

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/faults"
)

// Sample is one instant of a run's state, as named scalars, on the run's own clock.
type Sample struct {
	AtMs     int64
	Values   map[string]float64
	Recorded map[string]float64
}

// RegimeWindow bounds the episode whose aftermath is judged: the armed fault window, in ms from the run origin (half-open, matching faults.Fault).
type RegimeWindow struct {
	StartMs int64
	EndMs   int64
}

// Declared reports whether a window was set at all.
func (w RegimeWindow) Declared() bool { return w.StartMs != 0 || w.EndMs != 0 }

// RegimeTolerance is the band a metric must be inside to count as "back at baseline".
type RegimeTolerance struct {
	Abs float64
	Rel float64
}

// DefaultRegimeTolerance is deliberately loose.
func DefaultRegimeTolerance() RegimeTolerance { return RegimeTolerance{Abs: 1, Rel: 0.10} }

// RegimePolicy is the band plus the two questions a band alone cannot answer.
type RegimePolicy struct {
	Tolerance      RegimeTolerance
	PersistSamples int
	// RecoveryBudgetMs is the longest return the caller is willing to call a recovery. A metric that came
	// back after longer than this is LATE. 0 disables the verdict.
	RecoveryBudgetMs int64
}

func DefaultRegimePolicy() RegimePolicy {
	return RegimePolicy{Tolerance: DefaultRegimeTolerance(), PersistSamples: 3}
}

// RegimeMetric is one metric's excursion through the run.
type RegimeMetric struct {
	Name string
	// Baseline is the mean of the pre-window samples that carried this metric (the first sample when no
	// window was declared). Zero with Judged=false when no baseline sample carried it.
	Baseline float64
	// Peak is the sample farthest from baseline, and PeakDeviation its distance. PeakAtMs names when.
	Peak          float64
	PeakDeviation float64
	PeakAtMs      int64
	// End is the last sample that carried the metric, and OutAtEnd whether it was still outside the band.
	End      float64
	OutAtEnd bool
	// Moved is true when the metric left the band at any judged instant.
	Moved bool
	// Returned is Moved && Judged && !OutAtEnd. ReturnMs is the gap from the last out-of-band instant to
	// the first in-band one after it, and is only set when Returned.
	Returned     bool
	ReturnMs     int64
	HasReturnMs  bool
	ReturnedAtMs int64
	LastOutAtMs  int64
	hadOutOfBand bool
	// Judged is false when the metric had no baseline or was absent from the final sample: the run cannot
	// testify about it, and it is counted in neither Moved nor NotReturned.
	Judged bool
	// Band is the half-width actually applied, after the absolute floor.
	Band float64
	// Drift is the end value minus the baseline: always reported for a judged metric, because it is a
	// MEASUREMENT. It is not the verdict -- see NotReturned's gate below for why the two must be separate.
	Drift           float64
	BaselineSamples int
	BaselineSettled bool
	// BaselineMin and BaselineMax bound the samples the baseline came from.
	BaselineMin       float64
	BaselineMax       float64
	OutSamples        int
	LongestOutSamples int
	LongestOutMs      int64
	Held              bool
	Late              bool
}

// Regime is a run's state verdict: what moved, and what had not come back.
type Regime struct {
	Samples int
	Window  RegimeWindow
	// Metrics is every metric any sample carried, sorted by name.
	Metrics []RegimeMetric
	// Moved names metrics that left the band; NotReturned the subset still out at the final sample, which
	// is the discovery verdict; Unjudged the metrics the run cannot testify about.
	Moved         []string
	NotReturned   []string
	Unjudged      []string
	Held          []string
	Late          []string
	Metastable    bool
	RecoveryMs    int64
	HasRecoveryMs bool
	// Tolerance is what the verdict was computed with, carried so a row can be read without guessing.
	Tolerance RegimeTolerance
	// Policy is the whole policy the verdict was computed with, for the two thresholds Tolerance does not
	// carry. A row that reports `held=` can be read without opening the bench.
	Policy RegimePolicy
}

// RegimeWindowOf derives the episode's bounds from the armed schedule: the earliest Start any fault declares, and the latest End.
func RegimeWindowOf(sched *faults.Schedule) RegimeWindow {
	var w RegimeWindow
	for _, rw := range sched.ResolvedWindows() {
		if !rw.Resolved {
			continue
		}
		if rw.StartMs > 0 && (w.StartMs == 0 || rw.StartMs < w.StartMs) {
			w.StartMs = rw.StartMs
		}
		if rw.EndMs > 0 && rw.EndMs > w.EndMs {
			w.EndMs = rw.EndMs
		}
	}
	return w
}

// SummarizeRegime is the whole channel: pure arithmetic over a finished series, no clock, no goroutines.
func SummarizeRegime(samples []Sample, window RegimeWindow, tol RegimeTolerance) Regime {
	return SummarizeRegimeWith(samples, window, RegimePolicy{Tolerance: tol})
}

// SummarizeRegimeWith is SummarizeRegime plus the two verdicts a band cannot express.
func SummarizeRegimeWith(samples []Sample, window RegimeWindow, p RegimePolicy) Regime {
	tol := p.Tolerance
	r := Regime{Samples: len(samples), Window: window, Tolerance: tol, Policy: p}
	if len(samples) == 0 {
		return r
	}

	// Baseline: the samples before the window opens, or the first sample when no window was declared.
	// A window that opens at 0 means nothing precedes the push, and the first sample is all we have.
	baselineEnd := 0 // exclusive index
	if window.Declared() && window.StartMs > 0 {
		for baselineEnd < len(samples) && samples[baselineEnd].AtMs < window.StartMs {
			baselineEnd++
		}
	}
	if baselineEnd == 0 {
		baselineEnd = 1
	}

	sums := map[string]float64{}
	counts := map[string]int{}
	for _, s := range samples[:baselineEnd] {
		for name, v := range s.Values {
			sums[name] += v
			counts[name]++
		}
	}

	names := map[string]struct{}{}
	for _, s := range samples {
		for name := range s.Values {
			names[name] = struct{}{}
		}
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)

	for _, name := range sorted {
		m := RegimeMetric{Name: name}
		if counts[name] == 0 {
			// No baseline sample carried it: nothing to compare against, so the run cannot testify about
			// whether it returned. Peak and last-seen are still reported for a reader.
			m.Judged = false
			m.Peak, m.PeakAtMs, m.End = extreme(samples, name)
			r.Metrics = append(r.Metrics, m)
			r.Unjudged = append(r.Unjudged, name)
			continue
		}
		m.Baseline = sums[name] / float64(counts[name])
		m.Band = math.Max(tol.Abs, tol.Rel*math.Abs(m.Baseline))
		m.BaselineSamples = counts[name]
		m.BaselineMin, m.BaselineMax = math.Inf(1), math.Inf(-1)
		for _, s := range samples[:baselineEnd] {
			if v, ok := s.Values[name]; ok {
				m.BaselineMin = math.Min(m.BaselineMin, v)
				m.BaselineMax = math.Max(m.BaselineMax, v)
			}
		}
		m.BaselineSettled = m.BaselineMax-m.BaselineMin <= m.Band
		if !m.BaselineSettled {
			m.Judged = false
			m.Peak, m.PeakAtMs, m.End = extreme(samples, name)
			r.Metrics = append(r.Metrics, m)
			r.Unjudged = append(r.Unjudged, name)
			continue
		}

		var runSamples int     // consecutive judged samples outside the band
		var runFirstAtMs int64 // when the current run began
		for i := baselineEnd; i < len(samples); i++ {
			v, ok := samples[i].Values[name]
			if !ok {
				// Absence: this instant does not testify about this metric, and it also breaks an excursion
				// run -- two out-of-band samples with an unobserved gap between them are not one excursion.
				runSamples = 0
				continue
			}
			dev := math.Abs(v - m.Baseline)
			if i == baselineEnd || dev > m.PeakDeviation {
				m.PeakDeviation, m.Peak, m.PeakAtMs = dev, v, samples[i].AtMs
			}
			if dev > m.Band {
				if runSamples == 0 {
					runFirstAtMs = samples[i].AtMs
				}
				runSamples++
				m.OutSamples++
				if runSamples > m.LongestOutSamples {
					m.LongestOutSamples = runSamples
				}
				if d := samples[i].AtMs - runFirstAtMs; d > m.LongestOutMs {
					m.LongestOutMs = d
				}
				m.Moved = true
				m.LastOutAtMs = samples[i].AtMs
				m.hadOutOfBand = true
				m.HasReturnMs = false
				m.ReturnedAtMs = 0
				m.ReturnMs = 0
			} else {
				runSamples = 0
				if m.hadOutOfBand && !m.HasReturnMs {
					m.ReturnedAtMs = samples[i].AtMs
					m.ReturnMs = samples[i].AtMs - m.LastOutAtMs
					m.HasReturnMs = true
				}
			}
		}

		if v, lastIdx := lastCarried(samples, name); lastIdx == len(samples)-1 {
			m.End = v
			m.Judged = true
			m.OutAtEnd = math.Abs(v-m.Baseline) > m.Band
		} else {
			m.Judged = false
			if lastIdx >= 0 {
				m.End = v // what was last seen, for a reader; not a verdict
			}
			r.Unjudged = append(r.Unjudged, name)
		}

		m.Returned = m.Moved && m.Judged && !m.OutAtEnd
		if m.Judged {
			m.Drift = m.End - m.Baseline
		}
		if m.Moved {
			r.Moved = append(r.Moved, name)
		}
		if m.Moved && m.Judged && m.OutAtEnd && window.Declared() {
			r.NotReturned = append(r.NotReturned, name)
		}
		if p.PersistSamples > 0 && m.Moved && m.Judged && window.Declared() &&
			m.LongestOutSamples >= p.PersistSamples {
			m.Held = true
			r.Held = append(r.Held, name)
		}
		if p.RecoveryBudgetMs > 0 && m.Returned && m.HasReturnMs && m.ReturnMs > p.RecoveryBudgetMs {
			m.Late = true
			r.Late = append(r.Late, name)
		}
		if m.HasReturnMs && m.ReturnMs > r.RecoveryMs {
			r.RecoveryMs = m.ReturnMs
			r.HasRecoveryMs = true
		}
		r.Metrics = append(r.Metrics, m)
	}

	r.Metastable = len(r.NotReturned) > 0 || len(r.Held) > 0 || len(r.Late) > 0
	return r
}

// extreme returns the value farthest from zero and the last value seen, for a metric with no baseline.
// It is used only to give a reader something to look at; such a metric is never judged.
func extreme(samples []Sample, name string) (peak float64, atMs int64, end float64) {
	best := -1.0
	for _, s := range samples {
		v, ok := s.Values[name]
		if !ok {
			continue
		}
		if a := math.Abs(v); a > best {
			best, peak, atMs = a, v, s.AtMs
		}
		end = v
	}
	return peak, atMs, end
}

// lastCarried returns the last value seen for a metric and the index of the sample that carried it, or (-1) when no sample did.
func lastCarried(samples []Sample, name string) (float64, int) {
	for i := len(samples) - 1; i >= 0; i-- {
		if v, ok := samples[i].Values[name]; ok {
			return v, i
		}
	}
	return 0, -1
}

// Line renders the regime as the run's greppable `REGIME` line, the way `INVARIANT name ok=state` is the greppable form of a check.
func (r Regime) Line(monitor string) string {
	if monitor == "" {
		monitor = "na"
	}
	recovered := "na"
	if r.HasRecoveryMs {
		recovered = fmt.Sprintf("%d", r.RecoveryMs)
	}
	// The drift, as numbers, for every judged metric that ended away from its baseline -- including the
	// structural end-of-work decay of a quiet finite run, which is a measurement and not a verdict.
	var drift []string
	for _, m := range r.Metrics {
		if m.Judged && math.Abs(m.Drift) > m.Band {
			drift = append(drift, fmt.Sprintf("%s:%+.3g", m.Name, m.Drift))
		}
	}
	sort.Strings(drift)
	window := "na"
	if r.Window.Declared() {
		window = fmt.Sprintf("%d:%d", r.Window.StartMs, r.Window.EndMs)
	}
	// held/late are appended rather than woven in: every token before them keeps the position it had, so no
	// existing reader of this line changes meaning.
	return fmt.Sprintf("REGIME samples=%d metrics=%d moved=%s not_returned=%s recovered=%s drift=%s unjudged=%s monitor=%s window_ms=%s held=%s late=%s",
		r.Samples, len(r.Metrics), names(r.Moved), names(r.NotReturned), recovered, strings.Join(drift, ","),
		names(r.Unjudged), monitor, window, names(r.Held), names(r.Late))
}

func names(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return strings.Join(xs, ",")
}

// Detail renders the per-metric table for a record's details, so a row that flags `not_returned` can be
// read without re-running the cell.
func (r Regime) Detail() []string {
	out := make([]string, 0, len(r.Metrics))
	for _, m := range r.Metrics {
		verdict := "returned"
		switch {
		case !m.Judged:
			verdict = "unjudged"
		case m.OutAtEnd:
			verdict = "NOT-RETURNED"
		case m.Late:
			verdict = "LATE-RETURN"
		case m.Held:
			verdict = "HELD-THEN-RETURNED"
		case !m.Moved:
			verdict = "never-moved"
		}
		line := fmt.Sprintf("%s baseline=%.4g peak=%.4g(%.4g) end=%.4g band=%.4g %s",
			m.Name, m.Baseline, m.Peak, m.PeakDeviation, m.End, m.Band, verdict)
		line += fmt.Sprintf(" drift=%+.4g", m.Drift)
		if m.Moved {
			line += fmt.Sprintf(" out=%d longest_out=%d(+%dms)", m.OutSamples, m.LongestOutSamples, m.LongestOutMs)
		}
		if m.HasReturnMs {
			line += fmt.Sprintf(" returned_at=%dms(+%dms)", m.ReturnedAtMs, m.ReturnMs)
		}
		out = append(out, line)
	}
	return out
}

// episodeWindow decides which fault window a row is judged against.
func episodeWindow(episode RegimeWindow, sched *faults.Schedule) RegimeWindow {
	if episode.Declared() {
		return episode
	}
	return RegimeWindowOf(sched)
}

// RegimeDiff is the part of one arm's state verdict that the other arm does not share.
type RegimeDiff struct {
	// Moved, NotReturned, Held and Late are the armed arm's names MINUS the control's, sorted.
	Moved       []string
	NotReturned []string
	Held        []string
	Late        []string
	// Compared is false when an arm carried no regime at all (a bench that feeds no samples), in which case
	// every list is empty for a reason a reader must not read as agreement.
	Compared bool
}

// RegimeDiffOf takes the armed arm's verdict and subtracts the control's. Names present in both are
// withheld: they are the world, not the fault.
func RegimeDiffOf(armed, control Regime) RegimeDiff {
	d := RegimeDiff{Compared: true}
	d.Moved = minus(armed.Moved, control.Moved)
	d.NotReturned = minus(armed.NotReturned, control.NotReturned)
	d.Held = minus(armed.Held, control.Held)
	d.Late = minus(armed.Late, control.Late)
	return d
}

// minus returns the members of a that b does not carry, sorted, without mutating either input.
func minus(a, b []string) []string {
	if len(a) == 0 {
		return nil
	}
	drop := make(map[string]struct{}, len(b))
	for _, x := range b {
		drop[x] = struct{}{}
	}
	out := make([]string, 0, len(a))
	for _, x := range a {
		if _, shared := drop[x]; !shared {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// Line renders the pair's difference as the run's greppable `REGIMEDIFF` line.
func (d RegimeDiff) Line() string {
	compared := "yes"
	if !d.Compared {
		compared = "no"
	}
	return fmt.Sprintf("REGIMEDIFF compared=%s only_moved=%s only_not_returned=%s only_held=%s only_late=%s",
		compared, names(d.Moved), names(d.NotReturned), names(d.Held), names(d.Late))
}

// FaultSpecific reports whether the armed arm's state verdict contains anything the control's did not: the
// property a cell must have before a regime change can be attributed to the fault rather than the workload.
func (d RegimeDiff) FaultSpecific() bool {
	return len(d.Moved) > 0 || len(d.NotReturned) > 0 || len(d.Held) > 0 || len(d.Late) > 0
}
