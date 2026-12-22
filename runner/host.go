package runner

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
)

// hostEnv is the process environment as a run needs it, read before the
// synctest bubble. Inside a bubble os.Getenv sees only the calling node's
// declared environment, which is empty for the harness; a runner setting read
// there silently becomes "". Every setting a run's record or pins need is
// captured here first, and in-bubble code reads the snapshot.
type hostEnv struct {
	values  map[string]string
	cwd     string
	pins    []Pin
	pinsErr error
}

// captureHostEnv snapshots the host environment and the pin files. It must run
// outside a bubble. The snapshot is the one source for DST_RECORD,
// DST_RECORD_TAGS, DST_RECORD_OVERLAY, GODES_RUN_GODES_ROOT, GODES_ROOT,
// GODES_RUN_DIRTY, DSTPIN and DSTPINFILE after this point.
func captureHostEnv() *hostEnv {
	h := &hostEnv{values: make(map[string]string, len(os.Environ()))}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		h.values[name] = value
	}
	h.cwd, _ = os.Getwd()
	h.pins, h.pinsErr = pinsFrom(h.get(pinsEnv), h.get(pinsFileEnv))
	return h
}

// get reads one captured host value. An unset name is indistinguishable from
// an empty one, exactly as os.Getenv would report it.
func (h *hostEnv) get(name string) string {
	if h == nil {
		return ""
	}
	return h.values[name]
}

// root is the GoDES checkout whose commit and x/sys copy a row names, as the
// tools named it. A run inside the checkout falls back to the working tree.
func (h *hostEnv) root() string {
	for _, name := range []string{"GODES_RUN_GODES_ROOT", "GODES_ROOT"} {
		if dir := h.get(name); dir != "" {
			return dir
		}
	}
	return h.cwd
}

// dirty reports whether the checkout had tracked modifications when the run
// was captured. The tools resolve it before the run; a direct runner caller
// without that setting asks git here, outside the bubble.
func (h *hostEnv) dirty() bool {
	switch h.get("GODES_RUN_DIRTY") {
	case "1", "true":
		return true
	case "0", "false":
		return false
	}
	return dirtyWorktree(h.root())
}

// identity resolves the build facts a row written from inside the bubble
// carries. It is all file reads and captured values, so it neither spawns a
// process on the bench's clock nor depends on the node environment.
func (h *hostEnv) identity() identity {
	return identity{
		toolchain: runtime.Version(),
		commit:    headCommitFiles(h.root()),
		dirty:     h.dirty(),
		tags:      h.get("DST_RECORD_TAGS"),
		overlay:   hashFile(h.get("DST_RECORD_OVERLAY")),
		xsys:      xsysVersionOf(h.root()),
	}
}

// inBubble is true from the instant a synctest bubble starts until it ends.
// A runner read of the host environment in that window would see the node's
// environment, so it is refused instead of returning "".
var inBubble atomic.Bool

// bubbleSettings is the arm Drive is running: the host snapshot and the
// declared environment captureEnv recorded. Pins and the identity paths read
// the host; Getenv serves a declared name from the captured map, so a bench
// knob declared in Bench.Env keeps working inside the bubble instead of
// reading the node's empty environment.
type bubbleSettings struct {
	host     *hostEnv
	declared map[string]string
}

var activeBubble atomic.Pointer[bubbleSettings]

func enterBubble(h *hostEnv, declared map[string]string) {
	activeBubble.Store(&bubbleSettings{host: h, declared: declared})
	inBubble.Store(true)
}

func leaveBubble() {
	inBubble.Store(false)
	activeBubble.Store(nil)
}

// bubbleArgv0 is os.Args[0] while a bubble runs: the unlabelled harness's virtual executable,
// the path os.Executable and /proc/self/exe already report inside it. go test starts the binary
// from a fresh build directory whose random name varies in length, so a system that records its
// command line (CockroachDB stores os.Args in its node status, which reaches its WAL) would
// otherwise write different bytes in every process. The launch digest records the real argv.
const bubbleArgv0 = "/usr/local/bin/godes"

// swapArgv0 sets os.Args[0] to name and returns the function that restores it, so a re-exec
// after the bubble (godes.Run starts each seed in a fresh process) still finds the binary.
func swapArgv0(name string) func() {
	if len(os.Args) == 0 {
		return func() {}
	}
	prev := os.Args[0]
	os.Args[0] = name
	return func() { os.Args[0] = prev }
}

func hostReadRefused(name string) {
	panic(fmt.Sprintf("runner: read of host environment %q inside the synctest bubble: "+
		"inside a bubble os.Getenv is the calling node's environment, so the host value is not there. "+
		"Read it before the run (runner.Getenv or runner.Options/Bench.Env); a record that missed it would replay a different world", name))
}

// hostGetenv is the runner's own host lookup. It panics inside a bubble: a
// setting the runner needs there must come from Options' captured snapshot.
func hostGetenv(name string) string {
	if inBubble.Load() {
		hostReadRefused(name)
	}
	return os.Getenv(name)
}
