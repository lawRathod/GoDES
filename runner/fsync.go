package runner

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lawRathod/GoDES/net/seam"
	"github.com/lawRathod/GoDES/seed"
)

// fsyncMeanPin is the runner-owned pin that gives every fsync on a mounted disk a seeded
// exponential latency instead of a flat one. It is named after the operation it models, not a
// bench's world, so a disk-bound bench does not need its own knob. 0 (the default) leaves the
// bench's model exactly as declared: no wrapper is installed and no call changes.
const fsyncMeanPin = "vfs.fsync_mean_ms"

// fileCostFor is the charge this arm installs: the bench's model, with the runner's exponential
// fsync latency replacing the fsync component when the pin is set. A nil base is a valid model:
// the pin alone still charges fsyncs, which is what a bench that declares no flat disk cost needs.
func fileCostFor(base seam.FileCost, runSeed int64) (seam.FileCost, error) {
	mean, err := fsyncMean()
	if err != nil {
		return nil, err
	}
	if mean <= 0 {
		return base, nil
	}
	return newExpFsync(base, mean, uint64(runSeed)), nil
}

// fsyncMean reads vfs.fsync_mean_ms. An unknown or malformed vfs.* pin is an error here, never a
// silent default: a run must not report a world it did not run.
func fsyncMean() (time.Duration, error) {
	ps, err := allPins()
	if err != nil {
		return 0, err
	}
	for _, p := range ps {
		if !strings.HasPrefix(p.Name, "vfs.") {
			continue
		}
		if p.Name != fsyncMeanPin {
			return 0, fmt.Errorf("runner: unknown VFS pin %q (have %s)", p.Name, fsyncMeanPin)
		}
		n, err := strconv.Atoi(p.Value)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("runner: pin %s=%q must be a non-negative integer (milliseconds)", p.Name, p.Value)
		}
		return time.Duration(n) * time.Millisecond, nil
	}
	return 0, nil
}

// expFsync is a FileCost that replaces every fsync's cost with a draw from an exponential whose
// mean is the pin. Reads and writes keep the bench's declared model, including its jitter. The
// draw comes from one substream per node ("vfs.fsync.<node>"), so each member's barriers are
// independent and a seed replays every member's sequence.
//
// The charge is a duration the seam sleeps inside the bubble: the calling member's goroutine
// waits on the virtual clock, and the run's other work does not.
type expFsync struct {
	base seam.FileCost
	mean time.Duration
	seed uint64

	mu      sync.Mutex
	streams map[string]seed.RNG
}

func newExpFsync(base seam.FileCost, mean time.Duration, runSeed uint64) *expFsync {
	return &expFsync{base: base, mean: mean, seed: runSeed, streams: map[string]seed.RNG{}}
}

// Cost implements seam.FileCost.
func (e *expFsync) Cost(c seam.FileCall, draw float64) time.Duration {
	if c.Kind != seam.FileFsync {
		if e.base == nil {
			return 0
		}
		return e.base.Cost(c, draw)
	}
	u := e.next(fsyncNode(c.Path))
	// Inverse CDF of the exponential: -mean ln(1-u). u is in [0,1), so the argument is in (0,1].
	d := -float64(e.mean) * math.Log(1-u)
	if d < 0 {
		return 0 // a draw of zero is a zero-latency barrier, never a negative one
	}
	return time.Duration(d)
}

// next draws the next float64 from node's own substream.
func (e *expFsync) next(node string) float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.streams[node]
	if r == nil {
		r = seed.NewSubstreamRNG(e.seed, "vfs.fsync."+node)
		e.streams[node] = r
	}
	return r.Float64()
}

// ResetFileCost gives every node's stream back to its seed at the start of an arm. The runner
// already makes a fresh model per arm; this keeps the model correct if a caller reuses one.
func (e *expFsync) ResetFileCost() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.streams = map[string]seed.RNG{}
}

// Name is what the record states the charge was.
func (e *expFsync) Name() string {
	name := fmt.Sprintf("exp_fsync(mean=%dms)", e.mean.Milliseconds())
	if e.base != nil {
		if n, ok := e.base.(interface{ Name() string }); ok {
			name += "+" + n.Name()
		} else {
			name += "+custom"
		}
	}
	return name
}

// fsyncNode reads the node out of the interposer's name for a file, "vfs:<node>/<logical path>".
// A call on a descriptor the disk did not open has no node and shares the fallback stream.
func fsyncNode(path string) string {
	const prefix = "vfs:"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	rest := path[len(prefix):]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i]
	}
	return rest
}
