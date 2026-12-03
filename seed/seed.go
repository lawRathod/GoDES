package seed

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync"
)

// Env is the environment variable carrying the one run seed.
const Env = "DSTSEED"

// DefaultRunSeed is the single documented unseeded default: what "no seed given" means on every leg, instead of a locally-remembered convention.
const DefaultRunSeed int64 = 42

// ErrDeclaredMismatch reports a global run seed that disagrees with a pre-registered protocol seed.
var ErrDeclaredMismatch = errors.New("seed: DSTSEED disagrees with a pre-registered protocol seed")

// loader is the process-wide, once-read environment result.
var loader struct {
	once sync.Once
	seed int64
	set  bool
}

// Global returns the run seed supplied by the DSTSEED environment variable and whether one was supplied at all.
func Global() (int64, bool) {
	loader.once.Do(func() {
		loader.seed, loader.set = parse(os.Getenv(Env))
	})
	return loader.seed, loader.set
}

// Default returns explicit when it is non-zero, else DefaultRunSeed.
func Default(explicit int64) int64 {
	if explicit == 0 {
		return DefaultRunSeed
	}
	return explicit
}

// Resolve returns the effective run seed for a leg whose config declares explicit: the global (DSTSEED) seed when one is set and non-zero, else Default(explicit).
func Resolve(explicit int64) int64 {
	if g, ok := Global(); ok {
		return g
	}
	return Default(explicit)
}

func GuardDeclared(declared int64, what string) error {
	if declared == 0 {
		return nil
	}
	g, ok := Global()
	if !ok || g == declared {
		return nil
	}
	return fmt.Errorf("%w: %s=%d but %s is the pre-registered protocol seed %d; unset %s to run the registered sweep, or re-pre-register the seed set with %d before running it",
		ErrDeclaredMismatch, Env, g, what, declared, Env, g)
}

// parse reads a DSTSEED literal.
func parse(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("seed: %s must be a decimal integer, got %q", Env, s))
	}
	if v == 0 {
		return 0, false
	}
	if v > math.MaxInt64 {
		panic(fmt.Sprintf("seed: %s=%s exceeds the maximum run seed %d", Env, s, int64(math.MaxInt64)))
	}
	return int64(v), true
}
