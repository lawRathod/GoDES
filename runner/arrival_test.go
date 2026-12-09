package runner

import (
	"math"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/seed"
)

// TestArrivalScheduleIsAFunctionOfTheWorld is the contract every bench's load rests on: the schedule depends
// on the Arrival and the RNG and nothing else. Two calls, and two RNGs of the same seed, must agree exactly.
func TestArrivalScheduleIsAFunctionOfTheWorld(t *testing.T) {
	a := Arrival{Kind: ArrivalExp, Mean: 37 * time.Millisecond}
	first, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(1, "arrival"))
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	second, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(1, "arrival"))
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	if len(first) != len(second) {
		t.Fatalf("the same seed scheduled %d and then %d arrivals", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("instant %d moved: %v then %v", i, first[i], second[i])
		}
	}
	// A different seed must move them: otherwise the seed is not doing anything and a sweep varies nothing.
	other, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(2, "arrival"))
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	if len(other) == len(first) && other[0] == first[0] {
		t.Fatalf("seed 2 scheduled the same %d arrivals starting at %v as seed 1", len(other), other[0])
	}
}

func TestArrivalExpIsPoissonAndKeepsItsMean(t *testing.T) {
	const mean, n = 37, 10_000
	a := Arrival{Kind: ArrivalExp, Mean: mean * time.Millisecond}
	r := seed.NewSubstreamRNG(1, "arrival")
	var sum, sumSq, floor float64
	for i := 0; i < n; i++ {
		g := a.gap(r)
		sum += g
		sumSq += g * g
		if g < 1 {
			floor++
		}
	}
	gotMean := sum / n
	cv := math.Sqrt(sumSq/n-gotMean*gotMean) / gotMean
	t.Logf("exp mean_draw=%.2fms want=%dms cv=%.3f sub_ms_draws=%.2f%%", gotMean, mean, cv, 100*floor/(n))
	if rel := math.Abs(gotMean-float64(mean)) / float64(mean); rel > 0.02 {
		t.Fatalf("mean %.2fms differs from the requested %dms by %.1f%%", gotMean, mean, 100*rel)
	}
	if cv < 0.9 || cv > 1.1 {
		t.Fatalf("cv %.3f is not an exponential inter-arrival (expect 1; a fixed cadence is 0)", cv)
	}
}

// TestArrivalConstIsExact: a fixed cadence must not be approximated.
func TestArrivalConstIsExact(t *testing.T) {
	a := Arrival{Kind: ArrivalConst, Mean: 100 * time.Millisecond}
	sched, err := a.Schedule(1_000*time.Millisecond, seed.NewSubstreamRNG(1, "arrival"))
	if err != nil {
		t.Fatalf("Schedule: %v", err)
	}
	if len(sched) != 10 {
		t.Fatalf("const@100ms over 1000ms scheduled %d arrivals, want 10", len(sched))
	}
	for i, at := range sched {
		if want := time.Duration(100*(i+1)) * time.Millisecond; at != want {
			t.Fatalf("arrival %d at %v, want %v", i, at, want)
		}
	}
}

// TestArrivalScheduleBounds: no instant at 0 (the caller's own start) and none past the horizon -- a schedule
// that fires late would make the cell's last write land after the run the record describes.
func TestArrivalScheduleBounds(t *testing.T) {
	for _, kind := range []string{ArrivalConst, ArrivalExp} {
		a := Arrival{Kind: kind, Mean: 37 * time.Millisecond}
		sched, err := a.Schedule(60_000*time.Millisecond, seed.NewSubstreamRNG(7, "arrival"))
		if err != nil {
			t.Fatalf("%s: Schedule: %v", kind, err)
		}
		if len(sched) == 0 {
			t.Fatalf("%s: empty schedule", kind)
		}
		if sched[0] <= 0 {
			t.Fatalf("%s: first arrival at %v, want > 0", kind, sched[0])
		}
		if last := sched[len(sched)-1]; last > 60_000*time.Millisecond {
			t.Fatalf("%s: last arrival at %v is past the horizon", kind, last)
		}
		for i := 1; i < len(sched); i++ {
			if sched[i] < sched[i-1] {
				t.Fatalf("%s: instants went backwards at %d: %v then %v", kind, i, sched[i-1], sched[i])
			}
		}
	}
}

// TestArrivalRefusesWhatItCannotHonour: an unknown kind is refused by name, and a zero mean is refused rather
// than dividing into an infinite schedule.
func TestArrivalRefusesWhatItCannotHonour(t *testing.T) {
	for _, c := range []struct {
		a    Arrival
		want string
	}{
		{Arrival{Kind: "poisson", Mean: 37 * time.Millisecond}, "unknown arrival kind"},
		{Arrival{Kind: ArrivalExp}, "mean must be positive"},
		{Arrival{Kind: ArrivalConst, Mean: -time.Millisecond}, "mean must be positive"},
		{Arrival{Kind: ArrivalExp, Mean: time.Microsecond}, "mean must be at least 1ms"},
	} {
		err := c.a.Validate()
		if err == nil || !contains(err.Error(), c.want) {
			t.Errorf("Validate(%+v) = %v, want an error containing %q", c.a, err, c.want)
		}
		if _, serr := c.a.Schedule(1_000*time.Millisecond, seed.NewSubstreamRNG(1, "arrival")); serr == nil {
			t.Errorf("Schedule(%+v) accepted an invalid arrival", c.a)
		}
	}
	if _, err := (Arrival{Kind: ArrivalExp, Mean: 37 * time.Millisecond}).Schedule(0, seed.NewSubstreamRNG(1, "arrival")); err == nil {
		t.Error("Schedule accepted a zero horizon")
	}
}

// TestArrivalStringSeparatesProcessesFromRates: the identity a record carries must not render two different
// processes alike, which is the whole reason the process travels with the world.
func TestArrivalStringSeparatesProcessesFromRates(t *testing.T) {
	if got := (Arrival{Kind: ArrivalExp, Mean: 37 * time.Millisecond}).String(); got != "exp@37ms" {
		t.Fatalf("String() = %q, want exp@37ms", got)
	}
	if (Arrival{Kind: ArrivalExp, Mean: 37 * time.Millisecond}).String() == (Arrival{Kind: ArrivalConst, Mean: 37 * time.Millisecond}).String() {
		t.Fatal("exp and const render alike, so a record could not tell them apart")
	}
}
