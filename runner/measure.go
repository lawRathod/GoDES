package runner

import "sort"

// Point is one instant of a named measure, in milliseconds from the run's origin.
type Point struct {
	AtMs int64   `json:"at_ms"`
	V    float64 `json:"v"`
}

// maxSeriesPoints bounds one series in a row.
const maxSeriesPoints = 2000

// Series is one measure's values over the run.
type Series struct {
	// Name is the measure's own name, as the bench reports it. Names are bench-scoped: two benches may
	// both report "depth", and a reader groups on (bench, exp, name) rather than assuming one meaning.
	Name string `json:"name"`
	Unit string `json:"unit"`
	// Points are in the order the bench sampled them. A measure absent from one sample is a GAP, not a
	// zero: the points skip that instant, and a plot draws the gap that actually happened.
	Points []Point `json:"points"`
	Folded int64   `json:"folded,omitempty"`
}

// seriesOf transposes a bench's samples into one Series per measure name, sorted by name.
func seriesOf(samples []Sample, units map[string]string) []Series {
	if len(samples) == 0 {
		return nil
	}
	// The union of both maps: Values is what the regime judges, Recorded is what the bench wants plotted
	// anyway. A name in both is taken from Values below (the judged value wins).
	seen := make(map[string]struct{}, len(samples[0].Values)+len(samples[0].Recorded))
	for _, s := range samples {
		for name := range s.Values {
			seen[name] = struct{}{}
		}
		for name := range s.Recorded {
			seen[name] = struct{}{}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []Series
	for _, name := range names {
		pts := make([]Point, 0, len(samples))
		for _, s := range samples {
			v, ok := s.Values[name]
			if !ok {
				v, ok = s.Recorded[name]
			}
			if !ok {
				continue
			}
			pts = append(pts, Point{AtMs: s.AtMs, V: v})
		}
		if len(pts) == 0 {
			continue
		}
		var folded int64
		if len(pts) > maxSeriesPoints {
			pts, folded = foldPoints(pts)
		}
		out = append(out, Series{Name: name, Unit: units[name], Points: pts, Folded: folded})
	}
	return out
}

// foldPoints thins a series to maxSeriesPoints by taking every stride-th point and keeping the last one, and reports how many points that dropped.
func foldPoints(pts []Point) ([]Point, int64) {
	stride := (len(pts) + maxSeriesPoints - 1) / maxSeriesPoints
	kept := make([]Point, 0, maxSeriesPoints+1)
	for i := 0; i < len(pts); i += stride {
		kept = append(kept, pts[i])
	}
	if last := pts[len(pts)-1]; kept[len(kept)-1].AtMs != last.AtMs {
		kept = append(kept, last)
	}
	return kept, int64(len(pts) - len(kept))
}
