package dists

// Source draws uniform random values in [0, 1) from a deterministic random source.
type Source interface {
	// Float64 returns a uniform draw in [0, 1).
	Float64() float64
}

// FuncSource adapts a plain func() float64 into a Source.
type FuncSource func() float64

// Float64 implements Source.
func (f FuncSource) Float64() float64 { return f() }

func unitGuard(u float64) float64 {
	if u <= 0 {
		return 1e-12
	}
	if u >= 1 {
		return 1 - 1e-12
	}
	return u
}
