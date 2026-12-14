package main

import (
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/runner"
)

// viewStoryWindowMs is the story panel's rate smoothing window. It is a panel
// choice, not a world setting: five seconds keeps a Poisson stream legible.
const viewStoryWindowMs = 5000

// viewRatePoint is one smoothed rate sample. AtMs is the bin centre.
type viewRatePoint struct {
	AtMs int64   `json:"at_ms"`
	V    float64 `json:"v"`
}

// viewPortraitPoint is one phase-portrait sample: offered load against goodput.
type viewPortraitPoint struct {
	T int64   `json:"t"`
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// viewPortrait is the portrait's data for the armed and control runs. Both use
// the same window and the armed run's offering window, so the two paths stay
// comparable.
type viewPortrait struct {
	WindowMs int64               `json:"window_ms"`
	Armed    []viewPortraitPoint `json:"armed,omitempty"`
	Control  []viewPortraitPoint `json:"control,omitempty"`
}

// isCountSeries reports whether a series holds counts per sample bucket (the
// unit the story and portrait turn into a rate), as opposed to a value that is
// already a rate.
func isCountSeries(s runner.Series) bool {
	u := strings.TrimSpace(s.Unit)
	return u == "" || strings.EqualFold(u, "count")
}

// seriesBucketMs is the width of one sample bucket, read from the series' own
// timestamps. It is the median positive gap: a missing sample leaves one large
// gap and must not redefine the bucket. A series with fewer than two points has
// no cadence of its own; the timeline grid is the fallback.
func seriesBucketMs(s runner.Series) int64 {
	gaps := make([]int64, 0, len(s.Points))
	for i := 1; i < len(s.Points); i++ {
		if d := s.Points[i].AtMs - s.Points[i-1].AtMs; d > 0 {
			gaps = append(gaps, d)
		}
	}
	if len(gaps) == 0 {
		return 100
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	return gaps[len(gaps)/2]
}

// pointRate converts one count bucket to per-second units. A series that is
// already a rate is returned unchanged.
func pointRate(v float64, dtMs int64, count bool) float64 {
	if !count || dtMs <= 0 {
		return v
	}
	return v * 1000 / float64(dtMs)
}

// storyRates turns a series into the story panel's points: one per window,
// holding the events per second over the buckets that sample covers. It uses
// each point's own gap, so a 1 s series and a 100 ms series with the same load
// both read as that load instead of one reading ten times the other.
func storyRates(s runner.Series, endMs int64) []viewRatePoint {
	if len(s.Points) == 0 {
		return nil
	}
	pts := append([]runner.Point(nil), s.Points...)
	sort.Slice(pts, func(i, j int) bool { return pts[i].AtMs < pts[j].AtMs })
	count := isCountSeries(s)
	bucket := seriesBucketMs(s)
	type bin struct {
		sumV, sumDt float64
		n           int
	}
	bins := map[int64]*bin{}
	for i, p := range pts {
		dt := bucket
		if i > 0 {
			if d := p.AtMs - pts[i-1].AtMs; d > 0 {
				dt = d
			}
		}
		key := floorDiv(p.AtMs, viewStoryWindowMs)
		b := bins[key]
		if b == nil {
			b = &bin{}
			bins[key] = b
		}
		b.sumV += p.V
		b.sumDt += float64(dt)
		b.n++
	}
	keys := make([]int64, 0, len(bins))
	for k := range bins {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]viewRatePoint, 0, len(keys))
	for _, k := range keys {
		b := bins[k]
		v := 0.0
		if count {
			if b.sumDt > 0 {
				v = b.sumV / (b.sumDt / 1000)
			}
		} else if b.n > 0 {
			v = b.sumV / float64(b.n)
		}
		out = append(out, viewRatePoint{AtMs: k*viewStoryWindowMs + viewStoryWindowMs/2, V: v})
	}
	if len(out) == 0 {
		return nil
	}
	// The panel draws every lane across the whole axis. Extend the first and
	// last means to the run's edges, as the old renderer did.
	out[0].AtMs = 0
	if endMs > out[len(out)-1].AtMs {
		out = append(out, viewRatePoint{AtMs: endMs, V: out[len(out)-1].V})
	}
	return out
}

// floorDiv is floor(a/b) for a positive b.
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// viewSeriesRates computes the bucket width and the story points for every
// series. The bucket itself travels in the page data so a reader (and a test)
// can see the cadence the rates were built from.
func viewSeriesRates(rec viewRecord, tl *viewTimeline) (map[string]int64, map[string][]viewRatePoint) {
	buckets := make(map[string]int64, len(rec.Series))
	rates := make(map[string][]viewRatePoint, len(rec.Series))
	end := viewSpan(rec, tl)
	for _, s := range rec.Series {
		buckets[s.Name] = seriesBucketMs(s)
		if pts := storyRates(s, end); len(pts) > 0 {
			rates[s.Name] = pts
		}
	}
	return buckets, rates
}

// viewSpan is the page's virtual axis: the latest of the declared horizon, the
// series, the phases and the timeline. It mirrors the renderer's span so the
// story's edge points stop at the same place the axis does.
func viewSpan(rec viewRecord, tl *viewTimeline) int64 {
	span := rec.HorizonMs
	for _, s := range rec.Series {
		if n := len(s.Points); n > 0 && s.Points[n-1].AtMs > span {
			span = s.Points[n-1].AtMs
		}
	}
	for _, p := range rec.Phases {
		if p.EndMs > span {
			span = p.EndMs
		}
	}
	if tl != nil {
		if tl.Meta != nil && tl.Meta.SpanMs > span {
			span = tl.Meta.SpanMs
		}
		for _, s := range tl.Samples {
			if s.AtMs+100 > span {
				span = s.AtMs + 100
			}
		}
		for _, e := range tl.Events {
			if e.AtMs > span {
				span = e.AtMs
			}
		}
	}
	if span < 100 {
		span = 100
	}
	// The renderer rounds the axis up to a whole 100 ms bucket.
	return (span + 99) / 100 * 100
}

// viewPortraitEnd is where the armed run stopped offering: an offering phase's
// end, else a drain's start, else the run's whole span. A drain offers nothing,
// so its completions must not draw a line back to zero load.
func viewPortraitEnd(rec viewRecord, span int64) int64 {
	for _, p := range rec.Phases {
		if p.EndMs > p.StartMs && strings.EqualFold(p.Name, "offering") {
			if p.EndMs < span {
				return p.EndMs
			}
			return span
		}
	}
	for _, p := range rec.Phases {
		if p.StartMs > 0 && strings.EqualFold(p.Name, "drain") {
			if p.StartMs < span {
				return p.StartMs
			}
			return span
		}
	}
	return span
}

// portraitPairs turns offered and goodput into one (offered, goodput) rate point
// per offering sample, then one mean per averaging window. Both axes use the
// bucket the sample itself covers, never the timeline's grid.
func portraitPairs(offered, goodput runner.Series, windowMs, endMs int64) []viewPortraitPoint {
	if len(offered.Points) == 0 || len(goodput.Points) == 0 || windowMs <= 0 {
		return nil
	}
	ops := append([]runner.Point(nil), offered.Points...)
	gps := append([]runner.Point(nil), goodput.Points...)
	sort.Slice(ops, func(i, j int) bool { return ops[i].AtMs < ops[j].AtMs })
	sort.Slice(gps, func(i, j int) bool { return gps[i].AtMs < gps[j].AtMs })
	countO, countG := isCountSeries(offered), isCountSeries(goodput)
	bucketO, bucketG := seriesBucketMs(offered), seriesBucketMs(goodput)
	exact := make(map[int64]int, len(gps))
	for i, p := range gps {
		exact[p.AtMs] = i
	}
	type bin struct {
		sumX, sumY float64
		n          int
	}
	bins := map[int64]*bin{}
	prev := int64(-1)
	for _, p := range ops {
		if p.AtMs >= endMs {
			continue
		}
		dt := bucketO
		if prev >= 0 {
			if d := p.AtMs - prev; d > 0 {
				dt = d
			}
		}
		prev = p.AtMs
		x := pointRate(p.V, dt, countO)
		gv, gdt := 0.0, bucketG
		if i, ok := exact[p.AtMs]; ok {
			gv = gps[i].V
			if i > 0 {
				if d := gps[i].AtMs - gps[i-1].AtMs; d > 0 {
					gdt = d
				}
			}
		} else {
			gv = interpSeries(gps, p.AtMs)
		}
		y := pointRate(gv, gdt, countG)
		key := floorDiv(p.AtMs, windowMs)
		b := bins[key]
		if b == nil {
			b = &bin{}
			bins[key] = b
		}
		b.sumX += x
		b.sumY += y
		b.n++
	}
	keys := make([]int64, 0, len(bins))
	for k := range bins {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]viewPortraitPoint, 0, len(keys))
	for _, k := range keys {
		b := bins[k]
		if b.n == 0 {
			continue
		}
		out = append(out, viewPortraitPoint{
			T: k*windowMs + windowMs/2,
			X: b.sumX / float64(b.n),
			Y: b.sumY / float64(b.n),
		})
	}
	return out
}

// interpSeries reads a series at an instant, linearly between its points.
func interpSeries(pts []runner.Point, t int64) float64 {
	if len(pts) == 0 {
		return 0
	}
	if t <= pts[0].AtMs {
		return pts[0].V
	}
	for i := 1; i < len(pts); i++ {
		if pts[i].AtMs >= t {
			a, b := pts[i-1], pts[i]
			if b.AtMs == a.AtMs {
				return b.V
			}
			f := float64(t-a.AtMs) / float64(b.AtMs-a.AtMs)
			return a.V + (b.V-a.V)*f
		}
	}
	return pts[len(pts)-1].V
}

// viewPortraitFor builds the portrait for the armed run and, when given, its
// control. The control is read with the armed run's window and offering end.
func viewPortraitFor(rec viewRecord, control *viewRecord, windowMs, endMs int64) *viewPortrait {
	find := func(r viewRecord, name string) *runner.Series {
		for i := range r.Series {
			if r.Series[i].Name == name {
				return &r.Series[i]
			}
		}
		return nil
	}
	off, good := find(rec, "offered"), find(rec, "goodput")
	if off == nil || good == nil {
		return nil
	}
	p := &viewPortrait{WindowMs: windowMs, Armed: portraitPairs(*off, *good, windowMs, endMs)}
	if control != nil {
		co, cg := find(*control, "offered"), find(*control, "goodput")
		if co != nil && cg != nil {
			p.Control = portraitPairs(*co, *cg, windowMs, endMs)
		}
	}
	return p
}
