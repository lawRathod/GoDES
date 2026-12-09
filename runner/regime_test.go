package runner

import (
	"strings"
	"testing"
	"time"
)

func samples(pairs ...any) []Sample {
	out := make([]Sample, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, Sample{AtMs: int64(pairs[i].(int)), Values: pairs[i+1].(map[string]float64)})
	}
	return out
}

func TestRegimeNoSamplesIsARecusal(t *testing.T) {
	r := SummarizeRegime(nil, RegimeWindow{}, DefaultRegimeTolerance())
	if r.Samples != 0 {
		t.Fatalf("samples = %d, want 0", r.Samples)
	}
	if r.Metastable || len(r.Moved) != 0 || len(r.NotReturned) != 0 {
		t.Fatalf("an empty series must not testify: %+v", r)
	}
	// The line must not read as a quiet run: recovered is na and samples says 0.
	line := r.Line("")
	if want := "REGIME samples=0 metrics=0 moved= not_returned= recovered=na drift= unjudged= monitor=na window_ms=na held= late="; line != want {
		t.Fatalf("line = %q, want %q", line, want)
	}
}

func TestRegimeOneSampleHasNoTrend(t *testing.T) {
	r := SummarizeRegime(samples(0, map[string]float64{"depth": 3}), RegimeWindow{}, DefaultRegimeTolerance())
	if r.Metastable {
		t.Fatalf("one sample cannot show a state that did not return: %+v", r)
	}
	if len(r.Moved) != 0 {
		t.Fatalf("moved = %v, want none", r.Moved)
	}
	if len(r.Metrics) != 1 || !r.Metrics[0].Judged {
		t.Fatalf("the single metric should be judged against itself: %+v", r.Metrics)
	}
}

func TestRegimeMoveAndReturn(t *testing.T) {
	// Baseline 10, pushed to 200 inside the window, back to 10 after it.
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 10},
		500, map[string]float64{"depth": 11},
		1000, map[string]float64{"depth": 200},
		1500, map[string]float64{"depth": 199},
		2000, map[string]float64{"depth": 10},
		3000, map[string]float64{"depth": 10},
	), RegimeWindow{StartMs: 1000, EndMs: 1500}, DefaultRegimeTolerance())

	if r.Metastable {
		t.Fatalf("a state that returned must not read as metastable: %+v", r.NotReturned)
	}
	if len(r.Moved) != 1 || r.Moved[0] != "depth" {
		t.Fatalf("moved = %v, want [depth]", r.Moved)
	}
	if !r.HasRecoveryMs || r.RecoveryMs != 500 {
		t.Fatalf("recovery = %d (set=%v), want 500ms from the last out-of-band sample at 1500", r.RecoveryMs, r.HasRecoveryMs)
	}
	m := r.Metrics[0]
	if m.Baseline != 10.5 || m.Peak != 200 || m.PeakAtMs != 1000 || m.End != 10 || !m.Returned {
		t.Fatalf("metric = %+v", m)
	}
}

func TestRegimeMoveAndNotReturn(t *testing.T) {
	// The discovery case: the push is over (window closed at 1500) and the state is still out at the end.
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 0},
		1000, map[string]float64{"depth": 400},
		1500, map[string]float64{"depth": 380},
		4000, map[string]float64{"depth": 250},
		9000, map[string]float64{"depth": 120},
	), RegimeWindow{StartMs: 1000, EndMs: 1500}, DefaultRegimeTolerance())

	if !r.Metastable {
		t.Fatal("a state still out at the end must read as metastable")
	}
	if len(r.NotReturned) != 1 || r.NotReturned[0] != "depth" {
		t.Fatalf("not_returned = %v, want [depth]", r.NotReturned)
	}
	if r.HasRecoveryMs {
		t.Fatalf("nothing returned, so there is no recovery time: %d", r.RecoveryMs)
	}
	line := r.Line("")
	if want := "REGIME samples=5 metrics=1 moved=depth not_returned=depth recovered=na drift=depth:+120 unjudged= monitor=na window_ms=1000:1500 held= late="; line != want {
		t.Fatalf("line = %q\nwant %q", line, want)
	}
}

func TestRegimeQuietRunIsNotEmptyAndNotRecovered(t *testing.T) {
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 5},
		1000, map[string]float64{"depth": 5},
		2000, map[string]float64{"depth": 6}, // inside the default band of 1
	), RegimeWindow{StartMs: 500, EndMs: 1500}, DefaultRegimeTolerance())
	if r.Metastable || len(r.Moved) != 0 {
		t.Fatalf("a run inside its band must not move: %+v", r)
	}
	if r.HasRecoveryMs {
		t.Fatal("a run that never left is not a recovery, and must not print recovered=0")
	}
	if len(r.Moved) == 0 && r.Line("") == "" {
		t.Fatal("the line still has to be printed for a quiet run")
	}
}

func TestRegimeMetricAbsentFromTheLastSampleIsUnjudged(t *testing.T) {
	// The doctrine case: absence is not zero. `backlog` moves and then stops being reported, so the run
	// cannot say it returned -- and must not say it failed to either.
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 3, "backlog": 0},
		1000, map[string]float64{"depth": 3, "backlog": 99},
		2000, map[string]float64{"depth": 3},
	), RegimeWindow{StartMs: 500, EndMs: 1500}, DefaultRegimeTolerance())

	if r.Metastable {
		t.Fatalf("an unobserved metric is not a failure: %+v", r.NotReturned)
	}
	if len(r.Unjudged) != 1 || r.Unjudged[0] != "backlog" {
		t.Fatalf("unjudged = %v, want [backlog]", r.Unjudged)
	}
	var backlog RegimeMetric
	for _, m := range r.Metrics {
		if m.Name == "backlog" {
			backlog = m
		}
	}
	if backlog.Judged || backlog.Returned {
		t.Fatalf("backlog must be unjudged and not returned: %+v", backlog)
	}
	if !backlog.Moved {
		t.Fatal("the move is still evidence even though the return is unknown")
	}
}

func TestRegimeMetricWithoutBaselineIsUnjudged(t *testing.T) {
	// A metric that only appears AFTER the window has no baseline to return to.
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 1},
		2000, map[string]float64{"depth": 1, "late": 500},
	), RegimeWindow{StartMs: 500, EndMs: 1500}, DefaultRegimeTolerance())
	if len(r.Unjudged) != 1 || r.Unjudged[0] != "late" {
		t.Fatalf("unjudged = %v, want [late]", r.Unjudged)
	}
	if r.Metastable {
		t.Fatal("no baseline means no verdict")
	}
}

func TestRegimeAbsoluteFloorOnAZeroBaseline(t *testing.T) {
	// Baseline 0 (a drained queue): the relative band is 0, so only the floor can bring it back.
	tol := DefaultRegimeTolerance() // Abs 1
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 0},
		1000, map[string]float64{"depth": 9},
		3000, map[string]float64{"depth": 1}, // within the floor => returned
	), RegimeWindow{StartMs: 500, EndMs: 1500}, tol)
	if r.Metastable {
		t.Fatalf("depth 1 is inside the floor band of baseline 0: %+v", r.NotReturned)
	}
	if !r.HasRecoveryMs || r.RecoveryMs != 2000 {
		t.Fatalf("recovery = %d, want 2000ms", r.RecoveryMs)
	}

	strict := SummarizeRegime(samples(
		0, map[string]float64{"depth": 0},
		1000, map[string]float64{"depth": 9},
		3000, map[string]float64{"depth": 1},
	), RegimeWindow{StartMs: 500, EndMs: 1500}, RegimeTolerance{Rel: 0.10})
	if !strict.Metastable {
		t.Fatal("without an absolute floor a zero baseline can never be returned to")
	}
}

func TestRegimeASecondExcursionMeasuresTheFinalRecovery(t *testing.T) {
	r := SummarizeRegime(samples(
		0, map[string]float64{"depth": 10},
		1000, map[string]float64{"depth": 99},
		1500, map[string]float64{"depth": 10}, // first return at 500ms
		2000, map[string]float64{"depth": 99}, // pushed again
		4000, map[string]float64{"depth": 10}, // final return at 2000ms
	), RegimeWindow{StartMs: 500, EndMs: 1000}, DefaultRegimeTolerance())
	if !r.HasRecoveryMs || r.RecoveryMs != 2000 {
		t.Fatalf("recovery = %d, want the FINAL 2000ms (not the quicker first return)", r.RecoveryMs)
	}
	if r.Metastable {
		t.Fatal("it did return, twice")
	}
}

func TestRegimePeakIsReportedWhenNothingMoved(t *testing.T) {
	r := SummarizeRegime(samples(
		0, map[string]float64{"term": 2},
		1000, map[string]float64{"term": 2},
		2000, map[string]float64{"term": 3}, // inside a declared half-unit... no: 1 > 0.5 band, so this moves
	), RegimeWindow{}, RegimeTolerance{Abs: 0.5, Rel: 0.10})
	m := r.Metrics[0]
	if m.Peak != 3 || m.PeakDeviation != 1 {
		t.Fatalf("peak = %v (%v), want 3 (1)", m.Peak, m.PeakDeviation)
	}
	if !m.Moved {
		t.Fatal("with a half-unit band, a full term step is a move")
	}
}

func TestRegimeBaselineSettledIsReported(t *testing.T) {
	// A baseline drawn from a converging world makes every later sample look like an excursion. The flag
	// exists so a reader can tell that apart from a real push, instead of inferring it.
	converging := SummarizeRegime(samples(
		0, map[string]float64{"spread": 40},
		100, map[string]float64{"spread": 2},
		200, map[string]float64{"spread": 0},
		300, map[string]float64{"spread": 0},
	), RegimeWindow{StartMs: 200, EndMs: 260}, RegimeTolerance{Abs: 1, Rel: 0.10})
	m := converging.Metrics[0]
	if m.BaselineSettled {
		t.Fatalf("a baseline spanning 40 -> 2 is not settled: %+v", m)
	}
	if m.BaselineSamples != 2 {
		t.Fatalf("baseline samples = %d, want the two before the window", m.BaselineSamples)
	}
	settled := SummarizeRegime(samples(
		0, map[string]float64{"spread": 0},
		100, map[string]float64{"spread": 0},
		300, map[string]float64{"spread": 0},
	), RegimeWindow{StartMs: 200, EndMs: 260}, RegimeTolerance{Abs: 1, Rel: 0.10})
	if !settled.Metrics[0].BaselineSettled {
		t.Fatal("a flat baseline is settled")
	}
}

func TestRegimeVerdictRequiresADeclaredEpisode(t *testing.T) {
	series := samples(
		0, map[string]float64{"depth": 20},
		100, map[string]float64{"depth": 3},
		200, map[string]float64{"depth": 0},
	)
	noWindow := SummarizeRegime(series, RegimeWindow{}, DefaultRegimeTolerance())
	if len(noWindow.Moved) == 0 {
		t.Fatal("the excursion is still evidence even with no episode declared")
	}
	if noWindow.Metastable || len(noWindow.NotReturned) != 0 {
		t.Fatalf("no episode, no verdict: %+v", noWindow.NotReturned)
	}
	if d := noWindow.Metrics[0].Drift; d != -20 {
		t.Fatalf("drift = %v, want -20 reported as a measurement", d)
	}
	if !strings.Contains(noWindow.Line(""), "drift=depth:-20") {
		t.Fatalf("the line must carry the drift as a number: %q", noWindow.Line(""))
	}

	// The same series WITH an episode declared (the push opens at 50ms and the state is still out at the
	// end) is a verdict.
	withWindow := SummarizeRegime(series, RegimeWindow{StartMs: 50, EndMs: 90}, DefaultRegimeTolerance())
	if !withWindow.Metastable || len(withWindow.NotReturned) != 1 {
		t.Fatalf("a declared episode makes this a verdict: %+v", withWindow.NotReturned)
	}
}

func TestRegimeUnsettledBaselineIsUnjudged(t *testing.T) {
	series := samples(
		0, map[string]float64{"depth": 0},
		10, map[string]float64{"depth": 20},
		20, map[string]float64{"depth": 51}, // window opens here, mid-growth
		40, map[string]float64{"depth": 100},
		200, map[string]float64{"depth": 0},
	)
	r := SummarizeRegime(series, RegimeWindow{StartMs: 20, EndMs: 60}, DefaultRegimeTolerance())
	m := r.Metrics[0]
	if m.BaselineSettled {
		t.Fatalf("a baseline spanning 0 -> 51 is not settled: %+v", m)
	}
	if m.Judged || m.Moved || m.Returned {
		t.Fatalf("an unsettled baseline must not produce a verdict: %+v", m)
	}
	if r.Metastable || len(r.NotReturned) != 0 {
		t.Fatalf("no verdict, so no metastable: %+v", r.NotReturned)
	}
	if len(r.Unjudged) != 1 || r.Unjudged[0] != "depth" {
		t.Fatalf("unjudged = %v, want [depth]", r.Unjudged)
	}
	if m.Peak != 100 || m.End != 0 {
		t.Fatalf("the measurements are still reported: peak=%v end=%v", m.Peak, m.End)
	}
}

func TestRegimeDeterministicAndDetailRenders(t *testing.T) {
	in := samples(
		0, map[string]float64{"a": 1, "b": 5},
		1000, map[string]float64{"a": 50, "b": 5},
		2000, map[string]float64{"a": 50, "b": 5},
	)
	first := SummarizeRegime(in, RegimeWindow{StartMs: 500, EndMs: 1500}, DefaultRegimeTolerance())
	second := SummarizeRegime(in, RegimeWindow{StartMs: 500, EndMs: 1500}, DefaultRegimeTolerance())
	if first.Line("") != second.Line("") || len(first.Detail()) != len(second.Detail()) {
		t.Fatal("the same series must summarise identically: a sweep compares rows")
	}
	// Metrics and the names in the line are sorted, so two runs of one world cannot differ by map order.
	if first.Metrics[0].Name != "a" || first.Metrics[1].Name != "b" {
		t.Fatalf("metrics must be sorted: %+v", first.Metrics)
	}
	detail := first.Detail()
	if len(detail) != 2 {
		t.Fatalf("detail = %v", detail)
	}
	if got := detail[0]; got == "" || got[:1] != "a" {
		t.Fatalf("detail line = %q", got)
	}
	_ = time.Millisecond // keeps the import honest if the file is edited
}

func TestRegimeALongExcursionIsHeldEvenThoughItReturned(t *testing.T) {
	in := samples(
		0, map[string]float64{"depth": 10},
		500, map[string]float64{"depth": 10},
		1000, map[string]float64{"depth": 200},
		1100, map[string]float64{"depth": 200},
		1200, map[string]float64{"depth": 200},
		1300, map[string]float64{"depth": 10},
		1500, map[string]float64{"depth": 10},
	)
	p := DefaultRegimePolicy()
	r := SummarizeRegimeWith(in, RegimeWindow{StartMs: 1000, EndMs: 1500}, p)

	if len(r.NotReturned) != 0 {
		t.Fatalf("it returned, so nothing is out at the end: %v", r.NotReturned)
	}
	if len(r.Held) != 1 || r.Held[0] != "depth" {
		t.Fatalf("held = %v, want [depth]: three consecutive out-of-band samples is a regime, not a blip", r.Held)
	}
	if !r.Metastable {
		t.Fatal("a held excursion is a metastable verdict even when the run ended after the return")
	}
	m := r.Metrics[0]
	if m.OutSamples != 3 || m.LongestOutSamples != 3 || m.LongestOutMs != 200 {
		t.Fatalf("out=%d longest=%d(+%dms), want 3, 3, 200", m.OutSamples, m.LongestOutSamples, m.LongestOutMs)
	}
	if !m.Held || !m.Returned || m.Late {
		t.Fatalf("metric verdicts: held=%v returned=%v late=%v", m.Held, m.Returned, m.Late)
	}
	if !strings.Contains(r.Line(""), "held=depth") {
		t.Fatalf("line must carry the verdict: %s", r.Line(""))
	}
	if got := r.Detail()[0]; !strings.Contains(got, "HELD-THEN-RETURNED") {
		t.Fatalf("detail = %q", got)
	}
}

func TestRegimeABlipIsNotHeld(t *testing.T) {
	// The failing control for Held: two samples out of band is one flapping poller, not a regime.
	in := samples(
		0, map[string]float64{"depth": 10},
		500, map[string]float64{"depth": 10},
		1000, map[string]float64{"depth": 200},
		1100, map[string]float64{"depth": 200},
		1200, map[string]float64{"depth": 10},
		1500, map[string]float64{"depth": 10},
	)
	r := SummarizeRegimeWith(in, RegimeWindow{StartMs: 1000, EndMs: 1500}, DefaultRegimePolicy())
	if len(r.Held) != 0 || r.Metastable {
		t.Fatalf("two out-of-band samples must not hold: held=%v metastable=%v", r.Held, r.Metastable)
	}
	if got := r.Metrics[0].LongestOutSamples; got != 2 {
		t.Fatalf("longest_out=%d, want 2 (the measurement is still reported for a non-held excursion)", got)
	}
}

func TestRegimeAbsenceBreaksTheExcursionRun(t *testing.T) {
	// Two out-of-band instants with an unobserved gap between them are not one excursion: absence is not
	// evidence of continuity, exactly as absence is not zero.
	in := samples(
		0, map[string]float64{"depth": 10},
		500, map[string]float64{"depth": 10},
		1000, map[string]float64{"depth": 200},
		1100, map[string]float64{"other": 1},
		1200, map[string]float64{"depth": 200},
		1300, map[string]float64{"depth": 10},
		1500, map[string]float64{"depth": 10},
	)
	p := DefaultRegimePolicy()
	p.PersistSamples = 2
	r := SummarizeRegimeWith(in, RegimeWindow{StartMs: 1000, EndMs: 1500}, p)
	if got := r.Metrics[0].LongestOutSamples; got != 1 {
		t.Fatalf("longest_out=%d, want 1: the unobserved instant must break the run", got)
	}
	if len(r.Held) != 0 {
		t.Fatalf("held=%v, want none", r.Held)
	}
	if got := r.Metrics[0].OutSamples; got != 2 {
		t.Fatalf("out=%d, want 2: the count is not broken by absence, only the run", got)
	}
}

func TestRegimeASlowRecoveryIsLate(t *testing.T) {
	// It came back, but far slower than the episode's budget allows.
	in := samples(
		0, map[string]float64{"depth": 10},
		500, map[string]float64{"depth": 10},
		1000, map[string]float64{"depth": 200},
		1500, map[string]float64{"depth": 10},
		1600, map[string]float64{"depth": 10},
	)
	p := DefaultRegimePolicy()
	p.PersistSamples = 0 // the other verdict, on its own
	p.RecoveryBudgetMs = 100
	r := SummarizeRegimeWith(in, RegimeWindow{StartMs: 1000, EndMs: 1500}, p)

	if len(r.Late) != 1 || r.Late[0] != "depth" {
		t.Fatalf("late = %v, want [depth] (recovery took 500ms against a 100ms budget)", r.Late)
	}
	if !r.Metastable || len(r.NotReturned) != 0 {
		t.Fatalf("late is a verdict and nothing was out at the end: metastable=%v not_returned=%v", r.Metastable, r.NotReturned)
	}
	if got := r.Detail()[0]; !strings.Contains(got, "LATE-RETURN") {
		t.Fatalf("detail = %q", got)
	}
}

func TestRegimeZeroPolicyKeepsTheHistoricalMeaning(t *testing.T) {
	in := samples(
		0, map[string]float64{"depth": 10},
		500, map[string]float64{"depth": 10},
		1000, map[string]float64{"depth": 200},
		1100, map[string]float64{"depth": 200},
		1200, map[string]float64{"depth": 200},
		1300, map[string]float64{"depth": 10},
		1500, map[string]float64{"depth": 10},
	)
	r := SummarizeRegime(in, RegimeWindow{StartMs: 1000, EndMs: 1500}, DefaultRegimeTolerance())
	if len(r.Held) != 0 || len(r.Late) != 0 || r.Metastable {
		t.Fatalf("the historical entry point must not acquire verdicts: held=%v late=%v metastable=%v",
			r.Held, r.Late, r.Metastable)
	}
	if got := r.Metrics[0].LongestOutSamples; got != 3 {
		t.Fatalf("the MEASUREMENT is still reported: longest_out=%d, want 3", got)
	}
}

// --- The pair: what separates the fault from the workload ------------------------------------------

func TestRegimeDiffWithholdsAMetricBothArmsShare(t *testing.T) {
	armed := Regime{Moved: []string{"applied_spread", "fsm_variants", "max_term"},
		Held: []string{"applied_spread", "max_term"}}
	control := Regime{Moved: []string{"applied_spread", "fsm_variants"},
		Held: []string{"applied_spread"}}
	d := RegimeDiffOf(armed, control)
	if len(d.Moved) != 1 || d.Moved[0] != "max_term" {
		t.Fatalf("only_moved = %v, want [max_term]: the shared ramp is the workload", d.Moved)
	}
	if len(d.Held) != 1 || d.Held[0] != "max_term" {
		t.Fatalf("only_held = %v, want [max_term]", d.Held)
	}
	if !d.FaultSpecific() {
		t.Fatal("a metric only the armed arm held is a fault-specific state change")
	}
	if !strings.Contains(d.Line(), "only_moved=max_term") {
		t.Fatalf("line = %q", d.Line())
	}
}

func TestRegimeDiffEmptyWhenTheFaultChangedNoState(t *testing.T) {
	both := Regime{Moved: []string{"applied_spread", "fsm_variants"}, Held: []string{"applied_spread"}}
	d := RegimeDiffOf(both, both)
	if d.FaultSpecific() {
		t.Fatalf("the two arms share every state change, so nothing is attributable to the fault: %s", d.Line())
	}
}

func TestRegimeDiffNeverMutatesItsInputs(t *testing.T) {
	// A diff that sorts its inputs in place would reorder a record's own lists, which a sweep compares.
	armed := Regime{Moved: []string{"z", "a"}}
	control := Regime{Moved: []string{"m"}}
	_ = RegimeDiffOf(armed, control)
	if armed.Moved[0] != "z" || armed.Moved[1] != "a" {
		t.Fatalf("the armed verdict was reordered in place: %v", armed.Moved)
	}
}
