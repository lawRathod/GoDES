package runner

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestSeriesOfTransposesSortsAndCarriesUnits(t *testing.T) {
	got := seriesOf(
		[]Sample{
			{AtMs: 0, Values: map[string]float64{"term": 2, "applied": 10}},
			{AtMs: 100, Values: map[string]float64{"term": 3, "applied": 12}},
		},
		map[string]string{"term": "", "applied": ""},
	)
	if len(got) != 2 {
		t.Fatalf("series = %d, want 2 (one per measure): %+v", len(got), got)
	}
	// Sorted by name, NOT by map order: "applied" < "term".
	if got[0].Name != "applied" || got[1].Name != "term" {
		t.Fatalf("series order = %q,%q, want applied,term: map iteration order is randomized and a row "+
			"that reorders itself cannot be diffed against its own repeat", got[0].Name, got[1].Name)
	}
	if want := []Point{{AtMs: 0, V: 10}, {AtMs: 100, V: 12}}; len(got[0].Points) != 2 ||
		got[0].Points[0] != want[0] || got[0].Points[1] != want[1] {
		t.Fatalf("applied points = %+v, want %+v", got[0].Points, want)
	}
	if got[1].Points[1].V != 3 {
		t.Fatalf("term points = %+v, want the second sample's 3", got[1].Points)
	}
}

func TestSeriesOfDeclaresUnitsByNameAndLeavesTheRestUndeclared(t *testing.T) {
	got := seriesOf(
		[]Sample{{AtMs: 0, Values: map[string]float64{"latency": 7, "depth": 4}}},
		map[string]string{"latency": "ms"},
	)
	units := map[string]string{}
	for _, s := range got {
		units[s.Name] = s.Unit
	}
	if units["latency"] != "ms" {
		t.Fatalf("latency unit = %q, want ms", units["latency"])
	}
	if units["depth"] != "" {
		t.Fatalf("depth unit = %q, want empty (undeclared, which is not the same as dimensionless)", units["depth"])
	}
}

func TestSeriesOfKeepsAGapRatherThanAZero(t *testing.T) {
	// The middle sample did not carry "depth" at all. That is ABSENT, and absent is not 0: a plot that
	// invented a zero there would draw a queue that drained and refilled when it never drained.
	got := seriesOf([]Sample{
		{AtMs: 0, Values: map[string]float64{"depth": 5}},
		{AtMs: 100, Values: map[string]float64{"other": 1}},
		{AtMs: 200, Values: map[string]float64{"depth": 6}},
	}, nil)
	if len(got) != 2 {
		t.Fatalf("series = %d, want 2 (depth and other): %+v", len(got), got)
	}
	if len(got[0].Points) != 2 {
		t.Fatalf("depth points = %+v, want 2 (the absent instant is a gap, not a zero)", got[0].Points)
	}
	if got[0].Points[1].AtMs != 200 {
		t.Fatalf("depth's second point is at %d, want 200: the gap must not be renumbered", got[0].Points[1].AtMs)
	}
}

func TestSeriesOfFoldsALongSeriesAndKeepsTheLastPoint(t *testing.T) {
	const n = 5000
	samples := make([]Sample, n)
	for i := range samples {
		samples[i] = Sample{AtMs: int64(i), Values: map[string]float64{"depth": float64(i)}}
	}
	got := seriesOf(samples, nil)
	if len(got) != 1 {
		t.Fatalf("series = %d, want 1", len(got))
	}
	s := got[0]
	if len(s.Points) > maxSeriesPoints+1 {
		t.Fatalf("kept %d points, want at most %d", len(s.Points), maxSeriesPoints+1)
	}
	if want := int64(n - len(s.Points)); s.Folded != want {
		t.Fatalf("folded = %d, want %d: a folded series must say how much is missing", s.Folded, want)
	}
	if s.Points[0].AtMs != 0 {
		t.Fatalf("first point at %d, want 0", s.Points[0].AtMs)
	}
	if last := s.Points[len(s.Points)-1]; last.AtMs != n-1 || last.V != n-1 {
		t.Fatalf("last point = %+v, want the run's final sample: the end is where a stall shows", last)
	}
}

func TestSeriesOfShortSeriesIsNotFolded(t *testing.T) {
	samples := make([]Sample, maxSeriesPoints)
	for i := range samples {
		samples[i] = Sample{AtMs: int64(i), Values: map[string]float64{"depth": 1}}
	}
	s := seriesOf(samples, nil)[0]
	if s.Folded != 0 || len(s.Points) != maxSeriesPoints {
		t.Fatalf("a series at the cap was folded: kept %d folded %d", len(s.Points), s.Folded)
	}
}

func TestSeriesOfNoSamplesIsNothing(t *testing.T) {
	if got := seriesOf(nil, map[string]string{"depth": ""}); got != nil {
		t.Fatalf("series = %+v, want nil: a bench that sampled nothing has no series, not an empty one", got)
	}
	if got := seriesOf([]Sample{{AtMs: 0}}, nil); got != nil {
		t.Fatalf("series = %+v, want nil for a sample carrying no measure", got)
	}
}

func TestSeriesIsOutsideTheFingerprint(t *testing.T) {
	// A digest is an identity and a series is a measurement. Two runs that concluded the same thing must
	// fingerprint alike whatever they observed on the way -- the rule Details and Regime already follow.
	base := Record{
		Bench: "b", Seed: 1, Arm: "quiet", Profile: "quiet", Outcome: "ran", Envelope: "e",
		Checks: []CheckRecord{{Name: "x", State: "PASS"}},
	}
	withSeries := base
	withSeries.Series = []Series{{Name: "depth", Points: []Point{{AtMs: 0, V: 1}, {AtMs: 1, V: 99}}}}
	if a, b := fingerprintOf(base), fingerprintOf(withSeries); a != b {
		t.Fatalf("fingerprint moved with the series: %s vs %s", a, b)
	}
}

func TestRecordOfStampsTheSchemaVersion(t *testing.T) {
	r := recordOf(Bench[struct{}]{Name: "b"}, 1, "quiet", "quiet", "ran", "", nil,
		nil, nil, nil, "", nil, nil, nil, time.Millisecond, runEnv{})
	if r.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1: a reader cannot stay compatible with rows whose shape it "+
			"must infer from which keys happen to be present", r.SchemaVersion)
	}
}

func TestSeriesOfCarriesRecordedMeasuresBesideJudgedOnes(t *testing.T) {
	got := seriesOf([]Sample{{
		AtMs:     100,
		Values:   map[string]float64{"task_rate": 0.5},
		Recorded: map[string]float64{"backlog": 42, "pending": 3},
	}}, map[string]string{"task_rate": "count/ms", "backlog": "count", "pending": "count"})
	byName := map[string]Series{}
	for _, s := range got {
		byName[s.Name] = s
	}
	if len(got) != 3 {
		t.Fatalf("series = %d, want 3 (1 judged + 2 recorded): %+v", len(got), byName)
	}
	if byName["backlog"].Points[0].V != 42 || byName["backlog"].Unit != "count" {
		t.Fatalf("backlog series = %+v, want {unit count, v 42}: a recorded measure must reach the row "+
			"with its unit, or the plot it exists for still cannot be labelled", byName["backlog"])
	}
	if byName["task_rate"].Unit != "count/ms" {
		t.Fatalf("task_rate unit = %q, want count/ms: a rate with no unit to declare is how a corpus ends "+
			"up reporting zero declarations", byName["task_rate"].Unit)
	}
}

func TestRecordedMeasuresAreNeverJudgedByTheRegime(t *testing.T) {
	// The contract that keeps the split honest: a value in Recorded cannot move a regime verdict, however
	// far it travels. If this fails, the split is cosmetic and the old trade-off is back.
	samples := []Sample{
		{AtMs: 0, Values: map[string]float64{"task_rate": 1}, Recorded: map[string]float64{"backlog": 0}},
		{AtMs: 100, Values: map[string]float64{"task_rate": 1}, Recorded: map[string]float64{"backlog": 500}},
	}
	window := RegimeWindow{StartMs: 0, EndMs: 100}
	withRecorded := SummarizeRegime(samples, window, DefaultRegimeTolerance())
	for i := range samples {
		samples[i].Recorded = nil
	}
	without := SummarizeRegime(samples, window, DefaultRegimeTolerance())
	if !reflect.DeepEqual(withRecorded, without) {
		t.Fatalf("a recorded measure changed the regime verdict:\n with %+v\n without %+v",
			withRecorded, without)
	}
}

func TestSeriesUnitIsAlwaysEmittedSoADeclaredCountIsVisible(t *testing.T) {
	b, err := json.Marshal(Series{Name: "depth", Unit: "count", Points: []Point{{AtMs: 0, V: 1}}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := back["unit"]; !ok {
		t.Fatalf("series JSON dropped the unit key: %s", b)
	}
	if back["unit"] != "count" {
		t.Fatalf("unit = %v, want count: %s", back["unit"], b)
	}
}
