package etcd

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

func TestExponentialInterarrivals(t *testing.T) {
	const draws = 10_000
	for _, rate := range []int{9, 12} {
		mean := time.Duration(float64(time.Second) / float64(rate))
		rng := rand.New(rand.NewSource(1))
		var sum, sumSq, clipped float64
		for i := 0; i < draws; i++ {
			g := float64(expGap(rng, mean))
			sum += g
			sumSq += g * g
			if g == float64(time.Millisecond) {
				clipped++
			}
		}
		gotMean := sum / draws
		variance := sumSq/draws - gotMean*gotMean
		cv := math.Sqrt(variance) / gotMean
		t.Logf("lambda=%d mean_draw=%.0fus mean_expected=%.0fus cv=%.3f clipped=%d", rate, gotMean/1e3, float64(mean)/1e3, cv, int(clipped))
		// Fixed-interval arrivals have cv = 0; an exponential has cv = 1. The band is wide enough for the
		// standard error of a 1e4-draw sample (sqrt(1/2n) = 0.007) and no wider.
		if cv < 0.9 || cv > 1.1 {
			t.Fatalf("lambda=%d: cv %.3f is not an exponential inter-arrival (expected ≈ 1)", rate, cv)
		}
		if rel := math.Abs(gotMean-float64(mean)) / float64(mean); rel > 0.03 {
			t.Fatalf("lambda=%d: mean %.0fus differs from the requested %.0fus by %.1f%%", rate, gotMean/1e3, float64(mean)/1e3, rel*100)
		}
	}
}
