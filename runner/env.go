package runner

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

// Getenv reads a host environment variable and records that the bench asked
// for it. A bench test calls Getenv for every environment variable it reads
// before Run; Run refuses a read that Bench.Env did not declare, because a
// record that omitted it would replay a different world. A read inside the
// synctest bubble is served from the captured snapshot when the name was
// declared in Bench.Env (or belongs to a runner-owned namespace), and is
// refused loudly otherwise: os.Getenv there is the calling node's environment,
// never the host's, so the read would silently see "".
func Getenv(name string) string {
	if inBubble.Load() {
		// A declared name is served from the captured environment: its value
		// is in the record, so replay restores it. An undeclared read would
		// see the node's empty environment and silently change the world.
		if b := activeBubble.Load(); b != nil {
			if v, ok := b.declared[name]; ok {
				return v
			}
		}
		// A runner-owned namespace (GODES_EXPERIMENT, DST*) is captured when
		// set and legitimately unset otherwise; the runner, not the host
		// environment, owns both states.
		if runnerOwnsEnv(name) {
			return ""
		}
		hostReadRefused(name)
	}
	envReads.note(name)
	return os.Getenv(name)
}

// envReadRegistry is the process-wide set of host variables read through
// Getenv since the last Run. It is paused while a run is in flight so a read
// inside the bubble cannot be mistaken for a host selector.
type envReadRegistry struct {
	sync.Mutex
	names  map[string]bool
	paused bool
}

var envReads = envReadRegistry{names: map[string]bool{}}

func (r *envReadRegistry) note(name string) {
	if name == "" {
		return
	}
	r.Lock()
	defer r.Unlock()
	if !r.paused {
		r.names[name] = true
	}
}

// envReadsTake returns the names read since the last take and pauses recording
// for the rest of the run.
func envReadsTake() map[string]bool {
	envReads.Lock()
	defer envReads.Unlock()
	names := envReads.names
	envReads.names = map[string]bool{}
	envReads.paused = true
	return names
}

// envReadsResume lets the next Run record the reads between runs, including
// the next test's reads when one test binary runs several.
func envReadsResume() {
	envReads.Lock()
	defer envReads.Unlock()
	envReads.paused = false
}

// captureEnv resolves the host environment a run must record. Every declared
// name is captured, including one that is unset (the empty value says replay
// must unset it rather than inherit the shell's). The runner's own namespaces
// are captured without a declaration: GODES_EXPERIMENT selects the experiment,
// DSTWINDOW selects a fault window, and DST_* is the benches' world-knob
// namespace. Output, record and trace paths are not world inputs, so they are
// left out.
func captureEnv(bench string, declared []string) (map[string]string, error) {
	have := make(map[string]bool, len(declared))
	for _, name := range declared {
		switch {
		case name == "":
			return nil, fmt.Errorf("runner: %s: Bench.Env has an empty variable name", bench)
		case strings.Contains(name, "="):
			return nil, fmt.Errorf("runner: %s: Bench.Env entry %q is name=value; declare only the name", bench, name)
		case runnerSetsEnv(name):
			return nil, fmt.Errorf("runner: %s: Bench.Env declares %s, which the runner sets for deterministic replay", bench, name)
		case have[name]:
			return nil, fmt.Errorf("runner: %s: Bench.Env declares %s twice", bench, name)
		}
		have[name] = true
	}

	var missing []string
	for name := range envReadsTake() {
		if have[name] || runnerOwnsEnv(name) {
			continue
		}
		if os.Getenv(name) != "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("runner: %s reads %s without declaring %s in Bench.Env; a record would not capture what selected this run, so replay could run a different world",
			bench, strings.Join(missing, ", "), plural(len(missing), "it", "them"))
	}

	out := make(map[string]string, len(declared)+8)
	for _, name := range declared {
		out[name] = os.Getenv(name)
	}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if captureRunnerEnv(name) {
			out[name] = value
		}
	}
	return out, nil
}

// runnerSetsEnv reports whether the runner owns a variable's value on every
// run: a bench that declares one would record a value the runner overwrites.
func runnerSetsEnv(name string) bool {
	switch name {
	case "GOMAXPROCS", "GODEBUG", "GOTOOLCHAIN", "GOWORK":
		return true
	}
	return false
}

// runnerOwnsEnv reports whether the runner owns a variable: it restates the
// value on a rerun's command, or captures it from the DST_* world namespace.
func runnerOwnsEnv(name string) bool {
	return name == "GODES_EXPERIMENT" || strings.HasPrefix(name, "DST")
}

// captureRunnerEnv is the subset of the runner's namespaces a record restores.
// The DST* selectors that replay restates from the record's typed inputs
// (DSTSEED, DSTFAULTS, DSTPIN, ...) are left out, as are the paths a run writes.
func captureRunnerEnv(name string) bool {
	if name == "GODES_EXPERIMENT" || name == "DSTWINDOW" {
		return true
	}
	if !strings.HasPrefix(name, "DST_") {
		return false
	}
	switch name {
	case "DST_RECORD", "DST_RECORD_TAGS", "DST_RECORD_OVERLAY",
		"DST_SCHED_TRACE", "DST_GOLDEN_FILE",
		"DST_CSV", "DST_TRACE_CSV", "DST_METRICS":
		return false
	}
	return true
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
