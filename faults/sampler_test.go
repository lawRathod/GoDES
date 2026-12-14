package faults

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOffControlIsIdentity(t *testing.T) {
	var nilSched *Schedule
	for _, w := range []Sampler{nilSched.At(SiteWrite), mustSched(t, 7, Fault{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 500}).At(SiteWrite)} {
		if _, ok := w.Hit(0, "p"); ok {
			t.Fatal("an unarmed site took an event")
		}
		if _, ok := w.Magnitude(0, "p"); ok {
			t.Fatal("an unarmed site applied a magnitude")
		}
		if _, ok := w.Active(0); ok {
			t.Fatal("an unarmed site reported an armed window")
		}
	}
	// Rate 0 is an explicit "never", even inside a window.
	zero := mustSched(t, 7, Fault{Site: SiteWrite, Kind: Drop, Rate: 0})
	if _, ok := zero.At(SiteWrite).Hit(0, "p"); ok {
		t.Fatal("Rate 0 took an event")
	}
}

// TestRateCertainty: 1000 takes every event; the draw is skipped, so it consumes no ordinal.
func TestRateCertainty(t *testing.T) {
	s := mustSched(t, 7, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000})
	w := s.At(SiteWrite)
	for i := 0; i < 50; i++ {
		if _, ok := w.Hit(0, "p"); !ok {
			t.Fatalf("call %d: Rate 1000 missed", i)
		}
	}
}

// TestPerEventShareIsAShare: with one key, a Rate of 500 must take *some* events and not others.
func TestPerEventShareIsAShare(t *testing.T) {
	s := mustSched(t, 7, Fault{Site: SiteWrite, Kind: Drop, Key: "peer", Rate: 500})
	w := s.At(SiteWrite)
	taken := 0
	for i := 0; i < 400; i++ {
		if _, ok := w.Hit(0, "peer"); ok {
			taken++
		}
	}
	if taken == 0 || taken == 400 {
		t.Fatalf("Rate 500 took %d/400 of one key's events: not a share", taken)
	}
	if taken < 120 || taken > 280 { // ~5 sigma around 200; a spread this wide means the hash is bad
		t.Fatalf("Rate 500 took %d/400: outside the plausible band for a fair draw", taken)
	}
}

func TestKeysAreIndependentAndStable(t *testing.T) {
	alone := mustSched(t, 11, Fault{Site: SiteWrite, Kind: Drop, Rate: 500}).At(SiteWrite)
	aloneAns := make([]bool, 64)
	for i := range aloneAns {
		_, aloneAns[i] = alone.Hit(0, "A")
	}

	both := mustSched(t, 11, Fault{Site: SiteWrite, Kind: Drop, Rate: 500}).At(SiteWrite)
	for i := range aloneAns {
		if _, ok := both.Hit(0, "A"); ok != aloneAns[i] {
			t.Fatalf("event %d: interleaving another key changed A's answer", i)
		}
		if _, _ = both.Hit(0, "B"); false {
			t.Fatal("unreachable")
		}
	}

	// Independence: the two keys must not be taking the same events.
	a := mustSched(t, 11, Fault{Site: SiteWrite, Kind: Drop, Rate: 500}).At(SiteWrite)
	b := mustSched(t, 11, Fault{Site: SiteWrite, Kind: Drop, Rate: 500}).At(SiteWrite)
	same := 0
	for i := 0; i < 200; i++ {
		_, oka := a.Hit(0, "A")
		_, okb := b.Hit(0, "B")
		if oka == okb {
			same++
		}
	}
	if same > 160 { // independent 50% draws agree ~50%; identical streams would agree 100%
		t.Fatalf("two keys agreed on %d/200 decisions: the draws are not independent", same)
	}
}

func TestSeedContract(t *testing.T) {
	draw := func(seed int64) []bool {
		s := mustSched(t, uint64(seed), Fault{Site: SiteWrite, Kind: Drop, Rate: 300})
		w := s.At(SiteWrite)
		out := make([]bool, 200)
		for i := range out {
			_, out[i] = w.Hit(0, "peer")
		}
		return out
	}
	first := draw(99)
	for run := 0; run < 5; run++ {
		got := draw(99)
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("run %d, event %d differs from the first run at the same seed", run, i)
			}
		}
	}

	a, c := draw(99), draw(100)
	diff := 0
	for i := range a {
		if a[i] != c[i] {
			diff++
		}
	}
	if diff == 0 {
		t.Fatal("a different fault seed produced an identical decision sequence")
	}
}

func TestQuantumDrawIsStableWithinAQuantum(t *testing.T) {
	s := mustSched(t, 7, Fault{Site: SiteWrite, Kind: Drop, Rate: 500, Draw: DrawQuantum})
	w := s.At(SiteWrite)

	// Inside one quantum [100, 200): the same verdict, whatever the event key or instant.
	first, ok := w.Hit(100*time.Millisecond, "a")
	for _, at := range []time.Duration{101 * time.Millisecond, 137 * time.Millisecond, 199 * time.Millisecond} {
		again, ok2 := w.Hit(at, "b")
		if ok2 != ok || again.Kind != first.Kind {
			t.Fatalf("quantum decision changed at %d: %v/%v then %v/%v", at, first.Kind, ok, again.Kind, ok2)
		}
	}

	// Across quanta the verdicts do vary.
	taken := 0
	for q := int64(0); q < 200; q++ {
		if _, ok := w.Hit(time.Duration(q)*100*time.Millisecond, "a"); ok {
			taken++
		}
	}
	if taken == 0 || taken == 200 {
		t.Fatalf("Rate 500 per quantum took %d/200 quanta", taken)
	}
}

// TestMagnitudeComposition: scales multiply, offsets add, and a Rate on a magnitude applies it
// to a share of events rather than all of them.
func TestMagnitudeComposition(t *testing.T) {
	s := mustSched(t, 7,
		Fault{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 500},
		Fault{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 500},
		Fault{Site: SiteTimer, Kind: Skew, Rate: 1000, Offset: 30 * time.Millisecond},
	)
	m, ok := s.At(SiteTimer).Magnitude(0, "any")
	if !ok {
		t.Fatal("no magnitude reported")
	}
	if m.Scale != 250 { // 0.5 x 0.5
		t.Fatalf("want Scale 250, got %d", m.Scale)
	}
	if m.Offset != 30*time.Millisecond {
		t.Fatalf("want Offset 30ms, got %v", m.Offset)
	}

	// An unscaled Delay is the identity but still reports, so a site applies "nothing"
	// deliberately rather than by not asking.
	id := mustSched(t, 7, Fault{Site: SiteTimer, Kind: Delay, Rate: 1000})
	if m, ok := id.At(SiteTimer).Magnitude(0, ""); !ok || m.Scale != 1000 || m.Offset != 0 {
		t.Fatalf("want identity magnitude, got %+v ok=%v", m, ok)
	}

	// A split rate applies the magnitude to a share: some events get it, some do not.
	part := mustSched(t, 7, Fault{Site: SiteTimer, Kind: Delay, Rate: 500, Scale: 2000})
	w := part.At(SiteTimer)
	scaled, plain := 0, 0
	for i := 0; i < 200; i++ {
		if m, ok := w.Magnitude(0, "e"); ok && m.Scale == 2000 {
			scaled++
		} else {
			plain++
		}
	}
	if scaled == 0 || plain == 0 {
		t.Fatalf("a split rate gave scaled=%d plain=%d: not a share", scaled, plain)
	}
}

func TestCoverageAndRecovery(t *testing.T) {
	s := mustSched(t, 7,
		Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 100 * time.Millisecond, End: 200 * time.Millisecond},
		Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Key: "never-open", Start: 900 * time.Millisecond, End: 999 * time.Millisecond},
	)
	w := s.At(SiteWrite)
	w.Hit(50*time.Millisecond, "p")  // before the window: reached stays false
	w.Hit(150*time.Millisecond, "p") // inside: reached, fired
	w.Hit(160*time.Millisecond, "p") // fired again
	w.Hit(500*time.Millisecond, "p") // after: the recovery edge

	cov := s.Coverage()
	if len(cov) != 2 {
		t.Fatalf("want 2 coverage rows, got %d", len(cov))
	}
	if cov[0].Reached != true || cov[0].Fired != 2 {
		t.Fatalf("want reached with 2 fired, got reached=%v fired=%d", cov[0].Reached, cov[0].Fired)
	}
	if !cov[0].Healed || cov[0].Recovered != 500*time.Millisecond {
		t.Fatalf("want heal observed at 500, got healed=%v at %d", cov[0].Healed, cov[0].Recovered)
	}
	if cov[1].Reached {
		t.Fatal("a window never observed open was marked reached")
	}
	if got := s.Unreached(); len(got) != 1 || got[0].Key != "never-open" {
		t.Fatalf("want the unarmed window unreported, got %+v", got)
	}
}

// TestActiveDrawsNothing: Active is a query for reporting paths, so it must not consume
// decisions -- otherwise a diagnostic line would change the run.
func TestActiveDrawsNothing(t *testing.T) {
	with := mustSched(t, 7, Fault{Site: SiteWrite, Kind: Drop, Rate: 500})
	without := mustSched(t, 7, Fault{Site: SiteWrite, Kind: Drop, Rate: 500})
	for i := 0; i < 40; i++ {
		with.At(SiteWrite).Active(0)
	}
	for i := 0; i < 40; i++ {
		_, a := with.At(SiteWrite).Hit(0, "p")
		_, b := without.At(SiteWrite).Hit(0, "p")
		if a != b {
			t.Fatalf("event %d: calling Active changed the decisions", i)
		}
	}
}

func mustSched(t *testing.T, seed uint64, fs ...Fault) *Schedule {
	t.Helper()
	s, err := New(seed, 0, fs...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// TestDrawFormulaIsThePublishedOne pins the sampler's decision sequence to the exported two-part draw.
func TestDrawFormulaIsThePublishedOne(t *testing.T) {
	const (
		runSeed = 4242
		rate    = 350
	)
	site, kind, key := SiteWrite, Drop, "peer:1"
	s := mustSched(t, runSeed, Fault{Site: site, Kind: kind, Key: key, Rate: rate})
	w := s.At(site)

	name := CoinName(site, kind, key)
	for ord := uint64(0); ord < 300; ord++ {
		_, got := w.Hit(0, key)
		want := CoinFrom(name, runSeed, ord)%1000 < rate
		if got != want {
			t.Fatalf("decision %d: sampler said %v, the published formula says %v", ord, got, want)
		}
	}

	// Quantum mode draws on the quantum index, with the key deliberately not hashed.
	q := mustSched(t, runSeed, Fault{Site: site, Kind: kind, Rate: rate, Draw: DrawQuantum})
	qw := q.At(site)
	qname := CoinName(site, kind, "")
	for i := uint64(0); i < 100; i++ {
		at := time.Duration(i) * Quantum
		_, got := qw.Hit(at, "any-key-ignored")
		want := CoinFrom(qname, runSeed, i)%1000 < rate
		if got != want {
			t.Fatalf("quantum %d: sampler said %v, the published formula says %v", i, got, want)
		}
	}
}

func TestDrawDistributesOverRealisticKeys(t *testing.T) {
	keys := []string{
		"tasqueue-redis:6379",
		"127.0.0.1:40000",
		"etcd-0.etcd:2379",
	}
	for _, key := range keys {
		for _, seed := range []uint64{0, 42, 7} {
			s, err := New(seed, 0, Fault{
				Site: SiteWrite, Kind: Drop, Rate: 20, Key: key,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			w := s.At(SiteWrite)
			fired := 0
			for i := 0; i < 612; i++ {
				if _, ok := w.Hit(0, key); ok {
					fired++
				}
			}
			// 612 draws at 2%: the mean is ~12, and the chance of zero is about 4e-6. Anything
			// near zero here means the derivation is not mixing.
			if fired == 0 {
				t.Errorf("key=%q seed=%d: a 2%% draw took no decision in 612 messages", key, seed)
			}
			if fired > 60 {
				t.Errorf("key=%q seed=%d: a 2%% draw took %d decisions in 612", key, seed, fired)
			}
		}
	}
}

func TestCountedFaultTakesTheFirstN(t *testing.T) {
	const n = 3
	s, err := New(7, 0, Fault{Site: SiteWrite, Kind: Drop, Rate: 1000, Count: n})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w := s.At(SiteWrite)
	fired := 0
	for i := 0; i < 20; i++ {
		if _, ok := w.Hit(0, "peer"); ok {
			fired++
		}
	}
	if fired != n {
		t.Fatalf("a certain Count %d fired %d times: want exactly %d", n, fired, n)
	}
	for i := 0; i < 5; i++ {
		if _, ok := w.Hit(0, "peer"); ok {
			t.Fatal("a spent count fired again")
		}
	}
	if cov := s.Coverage(); cov[0].Fired != n {
		t.Fatalf("coverage says %d fires, want %d", cov[0].Fired, n)
	}
}

// TestCountedFaultAtARateIsAtMostN: the count bounds a probabilistic fault rather than guaranteeing
// it -- "at most three of these, whichever they are" -- so a rate and a count compose.
func TestCountedFaultAtARateIsAtMostN(t *testing.T) {
	const n = 5
	s, err := New(11, 0, Fault{Site: SiteWrite, Kind: Fail, Rate: 500, Count: n})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w := s.At(SiteWrite)
	fired := 0
	for i := 0; i < 200; i++ {
		if _, ok := w.Hit(0, "peer"); ok {
			fired++
		}
	}
	if fired != n {
		t.Fatalf("a 50%% fault with Count %d fired %d times in 200 attempts: want exactly %d", n, fired, n)
	}
}

// TestCountedMagnitudeAppliesToTheFirstN: the count is not an event-primitive special case -- "delay
// the first three writes, then run at full speed" is one declaration.
func TestCountedMagnitudeAppliesToTheFirstN(t *testing.T) {
	s, err := New(7, 0, Fault{Site: SiteIO, Kind: Delay, Rate: 1000, Offset: 9 * time.Millisecond, Count: 2})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w := s.At(SiteIO)
	scaled, plain := 0, 0
	for i := 0; i < 10; i++ {
		if m, ok := w.Magnitude(0, "op"); ok && m.Offset == 9*time.Millisecond {
			scaled++
		} else {
			plain++
		}
	}
	if scaled != 2 || plain != 8 {
		t.Fatalf("want the first 2 scaled and 8 plain, got %d/%d", scaled, plain)
	}
}

func TestMagnitudeJitterSpreadsAndReproduces(t *testing.T) {
	const jitter = 40
	read := func(s *Schedule) []int64 {
		w := s.At(SiteWrite)
		out := make([]int64, 0, 200)
		for i := 0; i < 200; i++ {
			m, ok := w.Magnitude(0, "peer-1")
			if !ok {
				t.Fatalf("call %d: no magnitude", i)
			}
			out = append(out, m.Jitter.Milliseconds())
		}
		return out
	}

	jittered := read(mustSched(t, 11, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: time.Duration(jitter) * time.Millisecond}))
	distinct := map[int64]bool{}
	for i, v := range jittered {
		if v < 0 || v > jitter {
			t.Fatalf("call %d: jitter %d is outside [0,%d]", i, v, jitter)
		}
		distinct[v] = true
	}
	if len(distinct) < 3 {
		t.Fatalf("200 draws produced %d distinct values: a jitter that does not spread is an offset", len(distinct))
	}
	// Same seed, same declaration, same sequence -- the draws are addressable, not stream-ordered.
	again := read(mustSched(t, 11, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: time.Duration(jitter) * time.Millisecond}))
	for i := range jittered {
		if jittered[i] != again[i] {
			t.Fatalf("call %d: %d != %d on a repeated run", i, jittered[i], again[i])
		}
	}
	// A different seed is a different spread (otherwise the seed is not what draws it).
	other := read(mustSched(t, 12, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: time.Duration(jitter) * time.Millisecond}))
	if slices.Equal(jittered, other) {
		t.Fatal("two seeds produced the same 200 draws")
	}

	// The control: an offset with no jitter is the identity spread -- every event equal.
	flat := read(mustSched(t, 11, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Offset: 7 * time.Millisecond}))
	for i, v := range flat {
		if v != 0 {
			t.Fatalf("call %d: an undrawn jitter reported %d ticks", i, v)
		}
	}
}

// TestConcurrentSamplers drives one schedule from several goroutines, the way a bench with one
// connection per goroutine and several syscall goroutines does. Under -race it pins the sampler's
// mutable state -- coverage, per-key ordinals, marks and the decision count -- to a lock, and it
// checks that sharing the schedule does not change a key's ordinal-addressed decision stream or
// let a Count bound overrun.
func TestConcurrentSamplers(t *testing.T) {
	const (
		runSeed   = 909
		workers   = 8
		perWorker = 200
		// More attempts than the bound, so a racing check-then-fire would overrun it.
		counted = workers * perWorker * 3 / 4
	)
	fs := make([]Fault, 0, workers+3)
	for w := 0; w < workers; w++ {
		fs = append(fs, Fault{Site: SiteWrite, Kind: Drop, Rate: 500, Key: fmt.Sprintf("conn-%d", w)})
	}
	fs = append(fs,
		Fault{Site: SiteDial, Kind: Fail, Rate: 1000, Count: counted},
		Fault{Site: SiteIO, Kind: Delay, Rate: 1000, Jitter: 40 * time.Millisecond},
		Fault{Site: SiteTimer, Kind: Delay, Rate: 1000, Anchor: "open", Jitter: 10 * time.Millisecond},
	)
	s, err := New(runSeed, 0, fs...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.Mark("open", 0) // the anchored magnitude fault is live for the whole run

	write := s.At(SiteWrite)
	dial := s.At(SiteDial)
	ioView := s.At(SiteIO)
	timer := s.At(SiteTimer)

	var (
		wg         sync.WaitGroup
		mismatch   atomic.Int64
		writeTaken atomic.Int64
		dialTaken  atomic.Int64
		badMag     atomic.Int64
		readErr    atomic.Int64
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			key := fmt.Sprintf("conn-%d", w)
			name := CoinName(SiteWrite, Drop, key)
			mark := fmt.Sprintf("seen-%d", w)
			s.Mark(mark, time.Duration(w)*time.Millisecond)
			if !s.Marked(mark) {
				readErr.Add(1)
			}
			for i := 0; i < perWorker; i++ {
				at := time.Duration(i) * time.Millisecond
				_, got := write.Hit(at, key)
				want := CoinFrom(name, runSeed, uint64(i))%1000 < 500
				if got != want {
					mismatch.Add(1)
				}
				if got {
					writeTaken.Add(1)
				}
				if _, ok := dial.Hit(at, "dial"); ok {
					dialTaken.Add(1)
				}
				if m, ok := ioView.Magnitude(at, "read"); !ok || m.Jitter < 0 || m.Jitter > 40*time.Millisecond {
					badMag.Add(1)
				}
				if m, ok := timer.Magnitude(at, "tick"); !ok || m.Jitter < 0 || m.Jitter > 10*time.Millisecond {
					badMag.Add(1)
				}
				if i%20 == 0 {
					if len(s.Coverage()) != len(fs) || len(s.ResolvedWindows()) != len(fs) {
						readErr.Add(1)
					}
					_ = s.Unreached()
					_, _ = write.Active(at)
				}
			}
		}(w)
	}
	wg.Wait()

	if got := mismatch.Load(); got != 0 {
		t.Fatalf("%d decisions diverged from their key's ordinal-addressed draw", got)
	}
	if got := badMag.Load(); got != 0 {
		t.Fatalf("%d magnitude calls missed or reported jitter outside its declared range", got)
	}
	if got := readErr.Load(); got != 0 {
		t.Fatalf("%d concurrent reads observed incomplete schedule state", got)
	}
	if got, want := dialTaken.Load(), int64(counted); got != want {
		t.Fatalf("a counted fault applied %d times, want exactly %d", got, want)
	}

	cov := s.Coverage()
	if len(cov) != len(fs) {
		t.Fatalf("coverage has %d rows, want %d", len(cov), len(fs))
	}
	var writeFired uint64
	for i := 0; i < workers; i++ {
		writeFired += cov[i].Fired
	}
	if got, want := writeFired, uint64(writeTaken.Load()); got != want {
		t.Fatalf("coverage records %d write fires, the decisions took %d", got, want)
	}
	if got, want := cov[workers].Fired, uint64(counted); got != want {
		t.Fatalf("the counted fault fired %d times, want exactly %d", got, want)
	}
	if got, want := cov[workers+1].Fired, uint64(workers*perWorker); got != want {
		t.Fatalf("the io magnitude fired %d times, want %d", got, want)
	}
	if got, want := cov[workers+2].Fired, uint64(workers*perWorker); got != want {
		t.Fatalf("the anchored magnitude fired %d times, want %d", got, want)
	}

	const readsPerWorker = perWorker / 20 // the Active calls
	if got, want := s.Decisions(), uint64(workers*(perWorker*4+readsPerWorker)); got != want {
		t.Fatalf("the schedule answered %d decisions, want %d", got, want)
	}
	if got := s.Unmarked(); len(got) != 0 {
		t.Fatalf("declared anchors are unmarked after every goroutine marked: %v", got)
	}
	if got := s.Unreached(); len(got) != 0 {
		t.Fatalf("faults armed by the concurrent run were unreached: %+v", got)
	}
	for w := 0; w < workers; w++ {
		if !s.Marked(fmt.Sprintf("seen-%d", w)) {
			t.Fatalf("mark seen-%d was lost", w)
		}
	}
}

// jitterDraws samples n extra delays, in whole milliseconds, from one armed
// Delay window on one key.
func jitterDraws(t *testing.T, seed uint64, f Fault, n int) []int64 {
	t.Helper()
	w := mustSched(t, seed, f).At(SiteWrite)
	out := make([]int64, n)
	for i := range out {
		m, ok := w.Magnitude(0, "peer-1")
		if !ok {
			t.Fatalf("draw %d: no magnitude", i)
		}
		out[i] = m.Jitter.Milliseconds()
	}
	return out
}

// jitterSample is the shape evidence one draw sequence carries.
type jitterSample struct {
	mean       float64 // sample mean, milliseconds
	atMostMean float64 // share of draws at or below the declared mean
	p95        int64   // nearest-rank 95th percentile, milliseconds
	max        int64   // largest draw, milliseconds
}

func sampleJitter(draws []int64, mean int64) jitterSample {
	sorted := slices.Clone(draws)
	slices.Sort(sorted)
	var sum int64
	atMost := 0
	for _, d := range sorted {
		sum += d
		if d <= mean {
			atMost++
		}
	}
	return jitterSample{
		mean:       float64(sum) / float64(len(sorted)),
		atMostMean: float64(atMost) / float64(len(sorted)),
		// Nearest rank: the ceil(0.95*n)-th smallest value.
		p95: sorted[(len(sorted)*95+99)/100-1],
		max: sorted[len(sorted)-1],
	}
}

// expLike reports whether a sample has the exponential shape a Dist=exp
// declaration promises, with expected values from the distribution rather than
// from the implementation: mean Jitter; P(X <= mean) = 1-e^-1 = 0.632; the 95th
// percentile at -ln(0.05) = 2.996 means; nothing beyond ExpJitterCap means.
// The bands cover sampling error at 20,000 draws and are far too narrow for the
// default uniform draw, which the control below relies on.
func expLike(s jitterSample, mean int64) bool {
	m := float64(mean)
	return s.mean >= 0.975*m && s.mean <= 1.025*m &&
		s.atMostMean >= 0.61 && s.atMostMean <= 0.655 &&
		s.p95 >= 55 && s.p95 <= 65 &&
		s.max >= 0 && s.max <= int64(ExpJitterCap)*mean
}

// TestExpJitterHasTheExponentialShape pins the drawn distribution and its
// failing control: the same assertions on the default uniform draw must fail,
// or they do not say which distribution was drawn.
func TestExpJitterHasTheExponentialShape(t *testing.T) {
	const (
		seed  = 11
		mean  = 20
		draws = 20000
	)
	exp := sampleJitter(jitterDraws(t, seed, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000,
		Jitter: mean * time.Millisecond, Dist: DistExp}, draws), mean)
	if !expLike(exp, mean) {
		t.Fatalf("exp jitter sample %+v is not exponential with mean %dms "+
			"(want mean 19.5..20.5, P(<=mean) 0.61..0.655, p95 55..65ms, max <= %dms)",
			exp, mean, ExpJitterCap*mean)
	}
	t.Logf("exp jitter: mean=%.2fms P(<=mean)=%.3f p95=%dms max=%dms over %d draws",
		exp.mean, exp.atMostMean, exp.p95, exp.max, draws)
	uniform := sampleJitter(jitterDraws(t, seed, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000,
		Jitter: mean * time.Millisecond}, draws), mean)
	if expLike(uniform, mean) {
		t.Fatalf("uniform jitter passed the exponential assertions (%+v): the control does not discriminate", uniform)
	}
	t.Logf("uniform jitter: mean=%.2fms P(<=mean)=%.3f p95=%dms max=%dms over %d draws",
		uniform.mean, uniform.atMostMean, uniform.p95, uniform.max, draws)
}

const expDrawsChildEnv = "GODES_EXP_JITTER_CHILD"

// TestExpJitterSameSeedAcrossProcesses re-executes the test binary: the draws
// are a pure function of the seed, not of process state.
func TestExpJitterSameSeedAcrossProcesses(t *testing.T) {
	draws := func() string {
		w := mustSched(t, 11, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000,
			Jitter: 20 * time.Millisecond, Dist: DistExp}).At(SiteWrite)
		var b strings.Builder
		for i := 0; i < 256; i++ {
			m, ok := w.Magnitude(0, "peer-1")
			if !ok {
				t.Fatalf("draw %d: no magnitude", i)
			}
			fmt.Fprintf(&b, "%d,", m.Jitter.Milliseconds())
		}
		return b.String()
	}
	if os.Getenv(expDrawsChildEnv) == "1" {
		fmt.Println("EXPDRAWS=" + draws())
		return
	}
	want := draws()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		cmd := exec.Command(exe, "-test.run=^TestExpJitterSameSeedAcrossProcesses$", "-test.count=1")
		cmd.Env = append(os.Environ(), expDrawsChildEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child %d: %v\n%s", i, err, out)
		}
		got := ""
		for _, line := range strings.Split(string(out), "\n") {
			if s, ok := strings.CutPrefix(line, "EXPDRAWS="); ok {
				got = s
			}
		}
		if got != want {
			t.Fatalf("child %d drew %q, parent drew %q", i, got, want)
		}
	}
}
