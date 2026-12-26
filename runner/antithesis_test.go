package runner

import (
	"fmt"
	"strings"
	"testing"
)

// sdkAssertLine is one antithesis_assert line in the shape the Antithesis Go SDK v0.9.0 writes.
func sdkAssertLine(id, assertType, display string, hit, mustHit, cond bool, details string) string {
	return fmt.Sprintf(`{"antithesis_assert":{"location":{"class":"","function":"f","file":"/x/a_test.go",`+
		`"begin_line":58,"begin_column":0},"assert_type":%q,"display_type":%q,"message":%q,"id":%q,`+
		`"hit":%t,"must_hit":%t,"condition":%t,"details":%s}}`,
		assertType, display, id, id, hit, mustHit, cond, details)
}

func testNodeName(n uint32) string {
	switch n {
	case 1:
		return "server"
	case 2:
		return "client"
	}
	return fmt.Sprintf("unexpected-node-%d", n)
}

func TestDecodeSDKMixedLines(t *testing.T) {
	spaced := `{ "left" : 85,  "right": 45 }`
	lines := []sdkLine{
		// A catalog entry for "m" before it runs: it must not count as a report.
		{atMs: 1, node: 1, p: []byte(sdkAssertLine("m", "always", "Always", false, true, true, "null"))},
		{atMs: 5, node: 1, p: []byte(sdkAssertLine("z-catalog", "always", "Always", false, true, true, "null"))},
		{atMs: 10, node: 2, p: []byte(sdkAssertLine("m", "always", "Always", true, true, true, `{"left":1,"right":2}`))},
		{atMs: 20, node: 2, p: []byte(sdkAssertLine("m", "always", "Always", true, true, false, spaced))},
		{atMs: 30, node: 1, p: []byte(`{"antithesis_setup":{"status":"complete","details":{"addr":"x"}}}`)},
		{atMs: 40, node: 2, p: []byte(`{"antithesis_setup":{"status":"complete","details":{"addr":"y"}}}`)},
		{atMs: 50, node: 0, p: []byte(`{"deposits finished":{ "sent" : 285 }}`)},
		{atMs: 60, node: 1, p: []byte(`{"antithesis_guidance":{"guidance_type":"numeric"}}`)},
		{atMs: 61, node: 1, p: []byte("not json")},
		// One write carrying two lines.
		{atMs: 70, node: 1, p: []byte(
			sdkAssertLine("batch", "reachability", "Reachable", true, true, true, "null") + "\n" +
				sdkAssertLine("batch", "reachability", "Reachable", true, true, true, "null") + "\n")},
	}
	rec := decodeSDK(lines, testNodeName)
	if rec == nil {
		t.Fatal("decodeSDK returned nil for non-empty input")
	}

	var ids []string
	for _, p := range rec.Properties {
		ids = append(ids, p.ID)
	}
	if got, want := strings.Join(ids, ","), "batch,m,z-catalog"; got != want {
		t.Fatalf("property IDs = %s, want %s (sorted by ID)", got, want)
	}
	batch, m, cat := rec.Properties[0], rec.Properties[1], rec.Properties[2]

	if !m.Reached || !m.True || !m.False || m.Reports != 2 {
		t.Errorf("m: reached=%t true=%t false=%t reports=%d, want true true true 2", m.Reached, m.True, m.False, m.Reports)
	}
	if m.Kind != "always" || !m.MustHit || m.Location != "/x/a_test.go:58" || m.Message != "" {
		t.Errorf("m: kind=%q must_hit=%t location=%q message=%q", m.Kind, m.MustHit, m.Location, m.Message)
	}
	if m.FirstFalse == nil {
		t.Fatal("m: FirstFalse is nil")
	}
	if m.FirstFalse.AtMs != 20 || m.FirstFalse.Node != "client" || string(m.FirstFalse.Details) != `{"left":85,"right":45}` {
		t.Errorf("m.FirstFalse = {%d %q %s}, want {20 \"client\" {\"left\":85,\"right\":45}}",
			m.FirstFalse.AtMs, m.FirstFalse.Node, m.FirstFalse.Details)
	}
	if m.FirstTrue == nil || m.FirstTrue.AtMs != 10 || m.FirstTrue.Node != "client" {
		t.Errorf("m.FirstTrue = %+v, want at 10ms on client", m.FirstTrue)
	}

	if cat.Reached || cat.Reports != 0 || cat.True || cat.False {
		t.Errorf("z-catalog (hit:false only) = %+v, want unreached with no reports", cat)
	}

	if !batch.Reached || batch.Reports != 2 || batch.Kind != "reachable" {
		t.Errorf("batch: reached=%t reports=%d kind=%q, want true 2 reachable", batch.Reached, batch.Reports, batch.Kind)
	}
	if batch.FirstTrue == nil || batch.FirstTrue.Node != "server" || batch.FirstTrue.AtMs != 70 || batch.FirstTrue.Details != nil {
		t.Errorf("batch.FirstTrue = %+v, want at 70ms on server with no details", batch.FirstTrue)
	}

	if rec.SetupMs == nil || *rec.SetupMs != 30 || rec.SetupNode != "server" {
		t.Errorf("setup = %v on %q, want the first: 30 on server", rec.SetupMs, rec.SetupNode)
	}
	if ph := setupPhase(rec); len(ph) != 1 || ph[0] != (Phase{Name: "setup", StartMs: 0, EndMs: 30}) {
		t.Errorf("setupPhase = %+v, want [{setup 0 30}]", ph)
	}

	if len(rec.Events) != 1 {
		t.Fatalf("events = %+v, want one", rec.Events)
	}
	if e := rec.Events[0]; e.Name != "deposits finished" || e.AtMs != 50 || e.Node != "" || string(e.Details) != `{"sent":285}` {
		t.Errorf("event = {%q %d %q %s}, want {\"deposits finished\" 50 \"\" {\"sent\":285}}", e.Name, e.AtMs, e.Node, e.Details)
	}

	if len(rec.Ignored) != 2 || rec.Ignored["antithesis_guidance"] != 1 || rec.Ignored["malformed"] != 1 {
		t.Errorf("ignored = %v, want map[antithesis_guidance:1 malformed:1]", rec.Ignored)
	}
}

func TestPropertyVerdictsPerRun(t *testing.T) {
	falseAt := &PropertyReport{AtMs: 20, Node: "client", Details: []byte(`{"left":85,"right":45}`)}
	trueAt := &PropertyReport{AtMs: 7, Node: "server"}
	rec := &AntithesisRecord{Properties: []PropertyRecord{
		{ID: "always-false", Kind: "always", Reached: true, True: true, False: true, Reports: 2, FirstTrue: trueAt, FirstFalse: falseAt},
		{ID: "always-true", Kind: "always", Reached: true, True: true, Reports: 1, FirstTrue: trueAt},
		{ID: "aou-unreached", Kind: "always_or_unreachable"},
		{ID: "unreach-hit", Kind: "unreachable", Reached: true, True: true, Reports: 1, FirstTrue: trueAt},
		{ID: "unreach-quiet", Kind: "unreachable"},
		{ID: "some-never-true", Kind: "sometimes", Reached: true, False: true, Reports: 1, FirstFalse: falseAt},
		{ID: "some-true", Kind: "sometimes", Reached: true, True: true, Reports: 1, FirstTrue: trueAt},
	}}
	want := map[string]State{
		"always-false":    Fail,
		"always-true":     Pass,
		"aou-unreached":   Na,
		"unreach-hit":     Fail,
		"unreach-quiet":   Pass,
		"some-never-true": Na,
		"some-true":       Pass,
	}
	vs := propertyVerdicts(rec)
	if len(vs) != len(want) {
		t.Fatalf("got %d verdicts, want %d: %+v", len(vs), len(want), vs)
	}
	got := map[string]Verdict{}
	for _, v := range vs {
		id, ok := strings.CutPrefix(v.Name, "property: ")
		if !ok {
			t.Errorf("verdict name %q lacks the \"property: \" prefix", v.Name)
		}
		got[id] = v
	}
	for id, st := range want {
		v, ok := got[id]
		if !ok {
			t.Errorf("no verdict for %q", id)
			continue
		}
		if v.State != st {
			t.Errorf("%s: state %v (%q), want %v", id, v.State, v.Detail, st)
		}
	}
	d := got["always-false"].Detail
	if !strings.Contains(d, `{"left":85,"right":45}`) || !strings.Contains(d, "on client") || !strings.Contains(d, "20ms") {
		t.Errorf("always-false detail = %q, want the first false report's time, node and details", d)
	}
	if propertyVerdicts(nil) != nil {
		t.Error("propertyVerdicts(nil) != nil")
	}
}

func TestSummarizePropertiesAcrossSeeds(t *testing.T) {
	run := func(ps ...PropertyRecord) *AntithesisRecord { return &AntithesisRecord{Properties: ps} }
	reachedTrue := func(id, kind string) PropertyRecord {
		return PropertyRecord{ID: id, Kind: kind, Reached: true, True: true, Reports: 1}
	}
	reachedFalse := func(id, kind string) PropertyRecord {
		return PropertyRecord{ID: id, Kind: kind, Reached: true, False: true, Reports: 1}
	}
	unreached := func(id, kind string, mustHit bool) PropertyRecord {
		return PropertyRecord{ID: id, Kind: kind, MustHit: mustHit}
	}
	runs := []*AntithesisRecord{
		run(reachedTrue("s-once", "sometimes"), reachedFalse("s-never", "sometimes"),
			unreached("a-musthit", "always", true), reachedTrue("r-one", "reachable"),
			reachedTrue("a-false", "always")),
		nil,
		run(reachedFalse("s-once", "sometimes"), reachedFalse("s-never", "sometimes"),
			unreached("a-musthit", "always", true), unreached("r-one", "reachable", true),
			reachedFalse("a-false", "always")),
		run(reachedFalse("s-once", "sometimes"), unreached("s-never", "sometimes", false),
			unreached("a-musthit", "always", true), unreached("r-one", "reachable", true),
			reachedTrue("a-false", "always")),
		nil,
	}
	const seeds = 3
	sums := SummarizeProperties(runs)

	var order []string
	byID := map[string]PropertySummary{}
	for _, s := range sums {
		order = append(order, s.ID)
		byID[s.ID] = s
	}
	// Ordered by kind, then ID.
	if got, want := strings.Join(order, ","), "a-false,a-musthit,r-one,s-never,s-once"; got != want {
		t.Errorf("summary order = %s, want %s", got, want)
	}
	for id, s := range byID {
		if s.Seeds != seeds {
			t.Errorf("%s: Seeds = %d, want %d (nil runs are skipped)", id, s.Seeds, seeds)
		}
	}
	if s := byID["s-once"]; s.True != 1 || s.Reached != 3 || s.False != 2 {
		t.Errorf("s-once = %+v, want True 1 Reached 3 False 2", s)
	}

	fail := map[string]string{}
	for id, s := range byID {
		fail[id] = s.Failure(seeds)
	}
	if f := fail["s-once"]; f != "" {
		t.Errorf("s-once (true in one seed) fails: %q", f)
	}
	if f := fail["s-never"]; !strings.Contains(f, "never true") {
		t.Errorf("s-never failure = %q, want it to say never true", f)
	}
	if f := fail["a-musthit"]; !strings.Contains(f, "never reached") {
		t.Errorf("a-musthit failure = %q, want it to say never reached", f)
	}
	if f := fail["r-one"]; f != "" {
		t.Errorf("r-one (reached in one seed) fails: %q", f)
	}
	if f := fail["a-false"]; f != "false in 1 of 3 seeds" {
		t.Errorf("a-false failure = %q, want %q", f, "false in 1 of 3 seeds")
	}
}

func TestDecodeSDKEmpty(t *testing.T) {
	if rec := decodeSDK(nil, testNodeName); rec != nil {
		t.Errorf("decodeSDK(nil) = %+v, want nil", rec)
	}
	if rec := decodeSDK([]sdkLine{{atMs: 1, node: 1, p: []byte("\n\n")}}, testNodeName); rec != nil {
		t.Errorf("decodeSDK(blank lines) = %+v, want nil", rec)
	}
	if ph := setupPhase(nil); ph != nil {
		t.Errorf("setupPhase(nil) = %+v, want nil", ph)
	}
}
