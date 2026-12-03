package dists

import "math"

// gammaLnExp returns exp(lgamma(x)) = Gamma(x) for x > 0, computed via math.Lgamma for numerical stability.
func gammaLnExp(x float64) float64 {
	if x <= 0 {
		return 1
	}
	v, _ := math.Lgamma(x)
	return math.Exp(v)
}
