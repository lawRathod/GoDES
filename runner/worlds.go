package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// worldsEnv is the environment variable that turns a bench into a world scan.
const worldsEnv = "DSTWORLDS"

// parseSeedSpec reads a seed set: `1`, `1,7,42`, `1-64`, or a mix (`1-3,9,20-22`).
func parseSeedSpec(spec string) ([]int64, error) {
	var out []int64
	seen := map[int64]bool{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			a, err := strconv.ParseInt(strings.TrimSpace(lo), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("DSTWORLDS=%q: %q is not a seed range", spec, part)
			}
			z, err := strconv.ParseInt(strings.TrimSpace(hi), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("DSTWORLDS=%q: %q is not a seed range", spec, part)
			}
			if z < a {
				return nil, fmt.Errorf("DSTWORLDS=%q: range %q counts backwards; write %d-%d", spec, part, z, a)
			}
			for s := a; s <= z; s++ {
				if !seen[s] {
					seen[s] = true
					out = append(out, s)
				}
			}
			continue
		}
		s, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("DSTWORLDS=%q: %q is not a seed", spec, part)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("DSTWORLDS=%q names no seed", spec)
	}
	return out, nil
}

// worldIndexLine is one seed's world as an index entry: `WORLD <bench>@seed<N> {json}`.
func worldIndexLine[S any](b Bench[S], seed int64, world any) (string, error) {
	raw, err := json.Marshal(world)
	if err != nil {
		return "", fmt.Errorf("runner: %s@seed%d: the world this bench draws is not indexable as JSON: %w",
			b.Name, seed, err)
	}
	return fmt.Sprintf("WORLD %s@seed%d %s", b.Name, seed, raw), nil
}

// scanWorlds prints one index line per seed and returns the count. `logf` is the bench's log sink (t.Logf
// in a real run), injected so the scan can be exercised by a test without a *testing.T.
func scanWorlds[S any](b Bench[S], spec string, logf func(format string, args ...any)) (int, error) {
	seeds, err := parseSeedSpec(spec)
	if err != nil {
		return 0, err
	}
	if b.World == nil {
		return 0, fmt.Errorf("runner: %s: DSTWORLDS=%q asked for the world index, but this bench declares no "+
			"World hook, so the space it draws from cannot be enumerated", b.Name, spec)
	}
	for _, s := range seeds {
		line, err := worldIndexLine(b, s, b.World(s))
		if err != nil {
			return 0, err
		}
		logf("%s", line)
	}
	return len(seeds), nil
}

// worldsSpec is DSTWORLDS, or "" when the caller wants a run.
func worldsSpec() string { return os.Getenv(worldsEnv) }
