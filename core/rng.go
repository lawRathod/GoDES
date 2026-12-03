package core

import (
	"encoding/binary"
	"hash/fnv"
	"math/rand/v2"
	"sync"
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

func (s *stdlibRNG) Uint64() uint64 {
	return s.r.Uint64()
}

func (s *stdlibRNG) Int64N(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return s.r.Int64N(n)
}

func (s *stdlibRNG) Float64() float64 {
	return s.r.Float64()
}

// lockedRNG serializes draws through the simulation mutex — race-free.
type lockedRNG struct {
	mu    *sync.Mutex
	inner RNG
}

func (l *lockedRNG) Uint64() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.Uint64()
}

func (l *lockedRNG) Int64N(n int64) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.Int64N(n)
}

func (l *lockedRNG) Float64() float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.Float64()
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
