package faults

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// ErrBadSpec is returned for a malformed environment fault spec.
var ErrBadSpec = errors.New("faults: malformed fault spec")

// spec is one environment carrier: the variable name, the site and primitive it declares, and
// how its permille field is read.
type spec struct {
	env  string
	site Site
	kind Kind
	key  string
	// scale says the permille field is a magnitude (Delay's Scale, with Rate 1000 because a
	// magnitude applies to every eligible event) rather than a rate.
	scale bool
}

// specs is the environment vocabulary, in a fixed order so the faults a schedule reports come back in a stable sequence.
var specs = []spec{
	{env: "DSTCLOCK", site: SiteClock, kind: Delay, scale: true},
	{env: "DSTDEADLINE", site: SiteTimer, kind: Delay, scale: true},
	{env: "DSTTIMERDROP", site: SiteTimer, kind: Drop},
	{env: "DSTSTRAND", site: SiteSched, kind: Drop, key: "runq"},
	{env: "DSTLOSTWAKE", site: SiteSched, kind: Drop, key: "sem"},
	{env: "DSTSEEDCOLLAPSE", site: SiteRand, kind: Collapse},
}

func CarriersSetFromEnv(getenv func(string) string) map[string]string {
	if getenv == nil {
		return nil
	}
	out := map[string]string{}
	for _, sp := range specs {
		if v := strings.TrimSpace(getenv(sp.env)); v != "" {
			out[sp.env] = v
		}
	}
	return out
}

func FromEnv(getenv func(string) string) ([]Fault, error) {
	if getenv == nil {
		return nil, fmt.Errorf("faults: FromEnv: nil getenv")
	}
	var out []Fault
	for _, sp := range specs {
		raw := getenv(sp.env)
		if raw == "" {
			continue
		}
		start, end, permille, err := parseSpec(raw)
		if err != nil {
			return nil, fmt.Errorf("faults: malformed %s=%q: %w", sp.env, raw, err)
		}
		f := Fault{
			Site:  sp.site,
			Kind:  sp.kind,
			Key:   sp.key,
			Start: start,
			End:   end,
		}
		if sp.scale {
			f.Scale, f.Rate = permille, 1000
		} else {
			f.Rate = permille
		}
		if err := f.Validate(); err != nil {
			return nil, fmt.Errorf("faults: malformed %s=%q: %w", sp.env, raw, err)
		}
		out = append(out, f)
	}
	return out, nil
}

// SeedFromEnv reads DSTFAULTSEED, the fault seed.
func SeedFromEnv(getenv func(string) string) (uint64, error) {
	if getenv == nil {
		return 0, fmt.Errorf("faults: SeedFromEnv: nil getenv")
	}
	raw := getenv("DSTFAULTSEED")
	if raw == "" {
		return 0, nil
	}
	var v uint64
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("faults: DSTFAULTSEED=%q: %w: want an unsigned decimal", raw, ErrBadSpec)
		}
		v = v*10 + uint64(c-'0')
	}
	return v, nil
}

func ActorFromEnv(getenv func(string) string) (uint64, error) {
	if getenv == nil {
		return 0, fmt.Errorf("faults: ActorFromEnv: nil getenv")
	}
	raw := getenv("DSTFAULTACTOR")
	if raw == "" {
		return 0, nil
	}
	var v uint64
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("faults: malformed DSTFAULTACTOR=%q: %w: want an unsigned decimal",
				raw, ErrBadSpec)
		}
		v = v*10 + uint64(c-'0')
	}
	return v, nil
}

// parseSpec splits "start:end:permille" into the three numbers, refusing anything else. The
// two instants are written in milliseconds, the unit every user-facing fault spec uses.
func parseSpec(raw string) (start, end time.Duration, permille uint64, err error) { //nolint:gocritic // three values, not a slice
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("%w: want exactly startMs:endMs:permille, got %q", ErrBadSpec, raw)
	}
	var vals [3]uint64
	for i, p := range parts {
		v, ok := parseUint(p)
		if !ok {
			return 0, 0, 0, fmt.Errorf("%w: %q is not an unsigned decimal", ErrBadSpec, raw)
		}
		vals[i] = v
	}
	return time.Duration(vals[0]) * time.Millisecond, time.Duration(vals[1]) * time.Millisecond, vals[2], nil
}

// maxMilliseconds is the largest whole-millisecond instant a time.Duration can carry.
const maxMilliseconds = uint64(math.MaxInt64) / uint64(time.Millisecond)

func parseUint(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if v > maxMilliseconds/10 {
			return 0, false
		}
		v = v*10 + uint64(c-'0')
	}
	if v > maxMilliseconds {
		return 0, false
	}
	return v, true
}
