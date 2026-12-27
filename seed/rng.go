package seed

import (
	"encoding/binary"
	"hash/fnv"
	"math/bits"
	"math/rand/v2"

	"github.com/lawRathod/GoDES/internal/seam"
)

// RNG defines deterministic random primitives used by the engine.
type RNG interface {
	Uint64() uint64
	Int64N(n int64) int64
	Float64() float64
}

type stdlibRNG struct {
	r *rand.Rand
}

func newStdlibRNG(seed uint64) *stdlibRNG {
	return &stdlibRNG{r: rand.New(rand.NewPCG(seed, seed^0x9E3779B97F4A7C15))}
}

// A run on a branch path perturbs substream draws from the same moment the
// runtime's decisions change: once seam.SeamBranchKey is non-zero, every draw
// takes exactly one value from the stream and mixes the key into it. Without
// a branch the stream's own methods run, so an unbranched run is unchanged.

func (s *stdlibRNG) Uint64() uint64 {
	if k := seam.SeamBranchKey(); k != 0 {
		return salted(s.r.Uint64(), k)
	}
	return s.r.Uint64()
}

func (s *stdlibRNG) Int64N(n int64) int64 {
	if n <= 0 {
		return 0
	}
	if k := seam.SeamBranchKey(); k != 0 {
		hi, _ := bits.Mul64(salted(s.r.Uint64(), k), uint64(n))
		return int64(hi)
	}
	return s.r.Int64N(n)
}

func (s *stdlibRNG) Float64() float64 {
	if k := seam.SeamBranchKey(); k != 0 {
		return float64(salted(s.r.Uint64(), k)>>11) * 0x1.0p-53
	}
	return s.r.Float64()
}

// salted is splitmix64's finalizer over a draw and the branch key.
func salted(v, k uint64) uint64 {
	x := v ^ k
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

func deriveSubstreamSeed(root uint64, name string) uint64 {
	h := fnv.New64a()
	buf := [8]byte{}
	binary.LittleEndian.PutUint64(buf[:], root)
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(name))
	return h.Sum64()
}

// DeriveSubstreamSeed returns the deterministic seed of the named substream under root.
func DeriveSubstreamSeed(root uint64, name string) uint64 {
	return deriveSubstreamSeed(root, name)
}

func NewSubstreamRNG(root uint64, name string) RNG {
	return newStdlibRNG(deriveSubstreamSeed(root, name))
}
