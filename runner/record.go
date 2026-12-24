package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lawRathod/GoDES/net/seam"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// armedOf names what a schedule armed, nil-safely: the quiet arm has no schedule at all, and a row must be
// able to say "nothing was armed" without the renderer dereferencing a nil pointer to find that out.
func armedOf(s *faults.Schedule) []string {
	if s == nil {
		return nil
	}
	return faults.Describe(s.Faults())
}

// Record is one run's row.
type Record struct {
	// Identity. Every row carries the process facts, so a file stays readable after being
	// concatenated across sweeps, machines and commits.
	Bench         string `json:"bench"`
	Seed          int64  `json:"seed"`
	SchemaVersion int    `json:"schema_version,omitempty"`
	Exp           string `json:"exp,omitempty"`
	Arm           string `json:"arm"`
	Profile       string `json:"profile"`
	Outcome       string `json:"outcome"` // ran | setup-failed | run-failed | refused | wedged | budget-aborted
	Phase         string `json:"phase,omitempty"`
	Failure       string `json:"failure,omitempty"`
	Commit        string `json:"commit,omitempty"`
	// Dirty says the GoDES checkout had tracked modifications when the row was
	// written. A replay refuses a row from a dirty tree: a commit alone does
	// not name the code that ran.
	Dirty     bool   `json:"dirty"`
	Toolchain string `json:"toolchain,omitempty"`
	Tags      string `json:"tags,omitempty"`
	Overlay   string `json:"overlay,omitempty"`
	// XSys is the golang.org/x/sys version the tracked copy was cut from. The
	// benches build against that copy, so it is part of the runtime a row saw.
	XSys string `json:"xsys,omitempty"`
	At   string `json:"at,omitempty"`

	World    any    `json:"world,omitempty"`
	Describe string `json:"describe,omitempty"`
	// Nodes is the run's simulated-node table in index order, exactly as the
	// seam registered it. Index 0 is the unlabelled harness and is implicit;
	// a run that declared no node leaves the field out.
	Nodes []NodeRecord `json:"nodes,omitempty"`
	// Syscalls is the raw-syscall report: every trap inside the bubble that
	// the seam did not virtualise, counted by number, with the address-space
	// bookkeeping reported apart in runtime_memory. A run with neither omits
	// it.
	Syscalls *rtseam.SyscallStats `json:"syscalls,omitempty"`
	// Pointer is present only when the pointer-identity table overflowed:
	// the count of pointer-key hashes that fell back to the address, and the
	// table state that caused it. A non-zero block also adds the failing
	// pointer_identity_overflow check, so the run's claim is void.
	Pointer *rtseam.PointerStats `json:"pointer,omitempty"`
	// VFS is the simulated disk's block: the nodes that mounted one and the path calls that
	// bypassed it. A run that mounted nothing omits it.
	VFS *VFSRecord `json:"vfs,omitempty"`
	// Sched is the scheduler the run actually used. It is absent in a stock
	// build, which has no seam to force or report one.
	Sched *Sched `json:"sched,omitempty"`
	// CPU is the modelled CPU ledger: the rates, and each node's busy time
	// over the run's virtual span. It is absent in a stock build, which has no
	// ledger, and on a row written before the run finished.
	CPU *CPU `json:"cpu,omitempty"`
	// HorizonMs is the VIRTUAL length the bench's plan asked for, when it declares one. It is recorded so a
	// cell can be read as "10 s of virtual time" -- the wall budget is the harness's cost, not the world's.
	HorizonMs int64          `json:"horizon_ms,omitempty"`
	Pinned    []string       `json:"pinned,omitempty"`
	Details   any            `json:"details,omitempty"`
	Deadlines map[string]int `json:"deadlines,omitempty"`
	Regime    *Regime        `json:"regime,omitempty"`
	Series    []Series       `json:"series,omitempty"`
	// Samples is the stated reason a bench has no series ("n/a: ..."), so a reader can tell
	// "no channel" from "an unfed channel". A bench with series leaves it empty.
	Samples string  `json:"samples,omitempty"`
	Phases  []Phase `json:"phases,omitempty"`
	// Story is the bench's ordered story-panel selection. It is absent when
	// the bench keeps the generic offered/goodput/backlog/retries/p99 set.
	Story []StoryLane `json:"story,omitempty"`
	// Clocks is the declared per-node clock: the steps that move only that
	// node's wall reading and the windows in which it drifts. Omitted when no
	// clock fault targets a node, so an untargeted row is unchanged.
	Clocks []ClockRecord `json:"clocks,omitempty"`
	// Wedge is present only when the run stopped making progress: the
	// goroutines stuck on each node and why. A healthy run omits it.
	Wedge *Wedge `json:"wedge,omitempty"`
	// TeardownLeaks is present when the bench's body returned but goroutines
	// were still parked in the bubble. The same per-goroutine evidence as a
	// wedge, under its own key so a reader never mistakes a dependency's idle
	// process-lifetime goroutines for a stalled run. no_wedge passes;
	// no_teardown_leak carries the NA verdict.
	TeardownLeaks *Wedge `json:"teardown_leaks,omitempty"`
	// Inputs is everything replay needs to rerun this exact arm: the command's
	// target, the resolved fault schedule, the pins' values, the scheduler, the
	// node declarations, and the trace digest. The build identity (commit,
	// toolchain, overlay, x/sys) lives in the top-level fields it already had.
	Inputs *Inputs `json:"inputs,omitempty"`

	Faults Faults `json:"faults"`

	Checks []CheckRecord `json:"checks,omitempty"`
	// Antithesis is the Antithesis SDK's assertions, setup signal and events, present when the
	// test links the SDK and reported anything. Each assertion is also a "property: <id>" check.
	Antithesis *AntithesisRecord `json:"antithesis,omitempty"`

	Envelope           string `json:"envelope,omitempty"`
	Fingerprint        string `json:"fingerprint,omitempty"`
	FingerprintControl string `json:"fingerprint_control,omitempty"`

	WallMs       int64  `json:"wall_ms"`
	WallMsUnread string `json:"wall_ms_unread,omitempty"`

	Network *Network `json:"network,omitempty"`

	RunDir string `json:"-"`
	// RecordRoot is DST_RECORD as read outside the bubble. A row written from
	// inside the bubble needs it because the host variable is not visible there.
	RecordRoot string `json:"-"`
	// buildID is the identity a row written from inside the bubble resolved
	// there. It is nil for a normal row, which stamps itself after the bubble.
	buildID *identity
	// timeline is the run's timeline.ndjson, assembled after the bubble and
	// written beside record.json. It is not a JSON field, so it is outside
	// the fingerprint and a reader never sees it in the row.
	timeline []byte
	// traceWindow is the arm's retained trace (prefix plus rolling tail) and
	// its checkpoint hash chain, written beside record.json as trace.events.
	// It is captured while the seam's counters still belong to this arm, and
	// is not serialised.
	traceWindow rtseam.TraceWindow
}

// Sched is the effective scheduler state for one row: the policy the run
// asked for, the P count and async-preemption setting the runtime ended up
// with, and whether the seam had to override the host to get there.
type Sched struct {
	Policy string `json:"policy"`
	// K is randprio's level count; absent for every other policy.
	K uint32 `json:"k,omitempty"`
	// Depth is pct:d's bug depth, Steps its k-step budget, StepCount the
	// scheduling decisions the run actually made, and ChangePoints the d-1
	// points drawn from [1, Steps]. Absent outside pct.
	Depth        uint32   `json:"depth,omitempty"`
	Steps        uint32   `json:"steps,omitempty"`
	StepCount    uint64   `json:"step_count,omitempty"`
	ChangePoints []uint32 `json:"change_points,omitempty"`
	// Classes is the priority policy's node table (name -> class, "" is the
	// harness), recorded only under that policy.
	Classes      map[string]uint8 `json:"classes,omitempty"`
	Procs        int32            `json:"procs"`
	AsyncPreempt bool             `json:"async_preempt"`
	Forced       bool             `json:"forced"`
}

type Faults struct {
	Declared  uint64       `json:"declared"`
	Reached   uint64       `json:"reached"`
	Fired     uint64       `json:"fired"`
	Decisions uint64       `json:"decisions,omitempty"`
	Transport Plane        `json:"transport"`
	Machine   MachinePlane `json:"machine"`
	// Node is one node crash or pause's engagement. Absent when the run
	// declared no node fault, so an untargeted row is unchanged.
	Node *Plane `json:"node,omitempty"`
	// VFS is the simulated disk's engagement. Absent when the run declared no disk fault, so a
	// record from a run that never armed one is unchanged.
	VFS   *Plane   `json:"vfs,omitempty"`
	Armed []string `json:"armed,omitempty"`
	// Targeted is one row per fault that names a node or a link, because a
	// targeted declaration is what a reader must be able to check one dose at a
	// time. Omitted when nothing is targeted.
	Targeted []TargetRow `json:"targeted,omitempty"`
	// NoPlane names declared faults whose plane was never installed, and Unreached those the owning
	// plane never reached. An armed fault that reached nothing makes its cell INCONCLUSIVE, not clean.
	NoPlane   []string `json:"no_plane,omitempty"`
	Unreached []string `json:"unreached,omitempty"`
	Unread    string   `json:"unread,omitempty"`
}

// TargetRow is one targeted fault's armed/reached/fired account. The plane's
// aggregate counters stay in Plane/MachinePlane; this row says which target
// the dose reached.
type TargetRow struct {
	Site    string `json:"site"`
	Kind    string `json:"kind"`
	Node    string `json:"node,omitempty"`
	Peer    string `json:"peer,omitempty"`
	Armed   bool   `json:"armed"`
	Reached bool   `json:"reached"`
	Fired   uint64 `json:"fired"`
}

// ClockRecord is one node's declared clock, in the units a reader compares:
// milliseconds from the run's origin, and permille for a drift rate.
type ClockRecord struct {
	Node string `json:"node"`
	// OffsetMs is the constant offset the node starts with: every step declared
	// at instant 0, added together.
	OffsetMs int64              `json:"offset_ms,omitempty"`
	Steps    []ClockStepRecord  `json:"steps,omitempty"`
	Drift    []ClockDriftRecord `json:"drift,omitempty"`
	// Monotonic states the rule this run followed, so a reader does not have to
	// infer it from the numbers.
	Monotonic string `json:"monotonic"`
}

// ClockStepRecord is one scheduled forward jump of a node's wall clock.
type ClockStepRecord struct {
	AtMs     int64 `json:"at_ms"`
	OffsetMs int64 `json:"offset_ms"`
}

// ClockDriftRecord is one window in which a node's clock ran at Scale
// permille. EndMs == 0 is open-ended. The offset the window accumulates stays
// after it closes: the rate returns to 1000, the reading does not snap back.
type ClockDriftRecord struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Scale   uint64 `json:"scale"`
}

// clockMonotonic is the documented rule: a wall step does not move the
// monotonic reading (real hosts keep measuring through a settimeofday), while
// drift moves both (a faster crystal makes both readings run fast).
const clockMonotonic = "step-excluded-drift-included"

// Plane is one plane's engagement.
type Plane struct {
	Declared uint64 `json:"declared"`
	Reached  uint64 `json:"reached"`
	Fired    uint64 `json:"fired"`
}

// CheckRecord is one invariant's verdict, as data.
type CheckRecord struct {
	Name   string `json:"name"`
	State  string `json:"state"` // PASS | FAIL | NA
	Detail string `json:"detail,omitempty"`
}

// NodeRecord is one simulated node: the name a bench declared, the index the
// runtime stamped on the goroutines that node started, and the identity the
// system saw for it. The record states the values, so a run can be read without
// re-deriving the defaults, and it lists only environment variable names: the
// values are the service's and never leave the bubble.
type NodeRecord struct {
	Name     string            `json:"name"`
	Index    uint32            `json:"index"`
	Identity NodeIdentityBlock `json:"identity"`
}

// NodeIdentityBlock is one node's effective identity as package os, os/user,
// runtime.NumCPU and the raw-syscall layer report it.
type NodeIdentityBlock struct {
	Hostname string   `json:"hostname"`
	PID      int      `json:"pid"`
	UID      int      `json:"uid"`
	GID      int      `json:"gid"`
	NumCPU   int      `json:"num_cpu"`
	MemBytes int64    `json:"mem_bytes"`
	Zone     string   `json:"zone"`
	EnvKeys  []string `json:"env_keys,omitempty"`
}

// MachinePlane is the machine plane's section: the dose counters every plane reports, plus the file charge's own account when the bench declared a cost model.
type MachinePlane struct {
	Plane
	FileIO *seam.FileIO `json:"file_io,omitempty"`
}

// Network is the transport plane's account of a run: what each link carried, how that moved over virtual time, and whether any socket escaped the simulation.
type Network struct {
	// Links is one row per labelled endpoint pair, in label order.
	Links []LinkStat `json:"links,omitempty"`
	// Series buckets the run on the schedule's own 100ms grid, so the series and the fault window
	// share an axis.
	Series []Bucket `json:"series,omitempty"`
	// Bypasses is how many addresses escaped the seam. It must be zero for a simulated run to mean
	// anything, which is why it is recorded rather than assumed.
	Bypasses int   `json:"bypasses"`
	Folded   int64 `json:"folded,omitempty"`
}

// LinkStat is one link's accounting.
type LinkStat struct {
	Link         string `json:"link"` // "<conn> -> <peer>", the labels the seam resolves addresses to
	Messages     int64  `json:"messages"`
	Bytes        int64  `json:"bytes"`
	Drops        int64  `json:"drops,omitempty"`
	MaxQueue     int64  `json:"max_queue,omitempty"`
	Delayed      int64  `json:"delayed,omitempty"`
	LatencyMsSum int64  `json:"latency_ms_sum,omitempty"`
	LatencyMsMax int64  `json:"latency_ms_max,omitempty"`
}

// Bucket is one interval of the run's traffic.
type Bucket struct {
	AtMs     int64 `json:"at_ms"`
	Messages int64 `json:"messages"`
	MaxQueue int64 `json:"max_queue,omitempty"`
}

// Inputs is one arm's replay description. Every field is a value the run used,
// not a value it concluded: replay reruns the same command from this block and
// compares the fingerprint and the trace digest.
type Inputs struct {
	// Kind is "bench" or "test": which GoDES subcommand reruns it.
	Kind string `json:"kind"`
	// Target is the bench name or directory (for a bench), or the package
	// argument (for a test), exactly as the command was given it.
	Target string `json:"target,omitempty"`
	// Dir is the working directory the command was launched from. Replay runs
	// there so relative targets and a user's local replaces mean the same.
	Dir string `json:"dir,omitempty"`
	// Package is the import path replay's package argument named, when it can
	// be read from go.mod.
	Package string `json:"package,omitempty"`
	// PackageDir is the package's source directory as the test process saw it.
	PackageDir string `json:"package_dir,omitempty"`
	// Test is the Go test that called godes.Run, without its seed subtest.
	// TestFn is the go test -run expression that selects it (or the bench's
	// own -run selection).
	Test   string `json:"test,omitempty"`
	TestFn string `json:"test_fn,omitempty"`
	// Arm names the row: quiet, armed, control and their again forms.
	Arm     string `json:"arm"`
	Seed    int64  `json:"seed"`
	Profile string `json:"profile"`
	// BudgetMs is the wall-clock budget the command gave the arm.
	BudgetMs int64 `json:"budget_ms,omitempty"`
	// TestTimeout is the go test -timeout value the command gave the test
	// binary. It reaches the bubble in argv, so both its value and its argv
	// width are part of the launch layout replay must reproduce.
	TestTimeout string `json:"test_timeout,omitempty"`
	// Launch is the canonical command vector (argv, cwd, environment) that
	// started the test binary, with the checkout root replaced by <ROOT>.
	// Replay refuses a different one before the bubble.
	Launch LaunchInput `json:"launch,omitempty"`
	// Binary is the content hash of the test binary that wrote this row.
	// Replay rebuilds the same command and refuses a different binary.
	Binary BinaryInput `json:"binary,omitempty"`
	// Strict is the raw-syscall verdict's mode, which can change the checks.
	Strict bool `json:"strict,omitempty"`
	// Env is the host environment that selected or shaped the run: every name
	// the bench declared in Bench.Env (with an empty value when it was unset),
	// plus GODES_EXPERIMENT, DSTWINDOW and the DST_* world knobs that were set.
	// Replay unsets every ambient variable in those namespaces and restores
	// exactly this map, so the shell that replays cannot substitute a world.
	Env map[string]string `json:"env"`
	// Pins are the resolved world and runner knobs as name=value, files
	// already applied. Replay passes them as DSTPIN.
	Pins []string `json:"pins,omitempty"`
	// Faults is the resolved schedule in declaration order, not the profile
	// name it came from. Windows is the same schedule with anchored windows
	// resolved to absolute milliseconds.
	Faults  []FaultInput  `json:"faults,omitempty"`
	Windows []WindowInput `json:"windows,omitempty"`
	Sched   SchedInput    `json:"sched"`
	// Nodes is the run's simulated-node table, so a replay can refuse a
	// different declaration rather than merely a different outcome.
	Nodes []NodeRecord `json:"nodes,omitempty"`
	// Trace is the schedule trace's digest: the value replay compares after it
	// reruns. Stored is how many events the sibling trace.events file keeps
	// verbatim; Hash covers every event.
	Trace TraceRecord `json:"trace"`
	// TestFailed says the seed's test assertions failed. Replaying such a
	// record must fail again; a record from a passing cell must not.
	TestFailed bool `json:"test_failed,omitempty"`
	// Shrunk says this row is a shrink result, whose schedule may differ from
	// the bench's declaration. Replay forces the recorded schedule only for
	// such a row; a normal record runs its own declaration exactly once.
	Shrunk bool `json:"shrunk,omitempty"`
}

// TraceRecord is the schedule trace's digest as the record states it.
type TraceRecord struct {
	Events uint64 `json:"events"`
	Hash   string `json:"hash"`
	Stored uint64 `json:"stored,omitempty"`
}

// SchedInput is the replay-relevant part of the scheduler: the policy, pct's
// level count and the priority table. Procs and async preemption are forced by
// the tool and are not inputs.
type SchedInput struct {
	Policy       string           `json:"policy"`
	K            uint32           `json:"k,omitempty"`
	Depth        uint32           `json:"depth,omitempty"`
	Steps        uint32           `json:"steps,omitempty"`
	ChangePoints []uint32         `json:"change_points,omitempty"`
	Classes      map[string]uint8 `json:"classes,omitempty"`
}

// FaultInput is one resolved fault. Durations are exact strings (for example
// "5ms") so a sub-millisecond declaration reruns unchanged, and the field set
// is the whole of faults.Fault: a replay that ignored one would not rerun the
// same schedule.
type FaultInput struct {
	Site      string `json:"site"`
	Kind      string `json:"kind"`
	Key       string `json:"key,omitempty"`
	Node      string `json:"node,omitempty"`
	Peer      string `json:"peer,omitempty"`
	Start     string `json:"start,omitempty"`
	End       string `json:"end,omitempty"`
	Anchor    string `json:"anchor,omitempty"`
	Rate      uint64 `json:"rate,omitempty"`
	Count     uint64 `json:"count,omitempty"`
	Scale     uint64 `json:"scale,omitempty"`
	Bandwidth uint64 `json:"bandwidth,omitempty"`
	Offset    string `json:"offset,omitempty"`
	Jitter    string `json:"jitter,omitempty"`
	Dist      string `json:"dist,omitempty"`
	Repeat    uint64 `json:"repeat,omitempty"`
	Draw      string `json:"draw,omitempty"`
}

// WindowInput is one window with its anchor resolved to an absolute instant.
// An anchored window states both its declaration (FaultInput.Anchor) and where
// that anchor landed, so a replay can prove it resolved the same way.
type WindowInput struct {
	Site     string `json:"site"`
	Kind     string `json:"kind"`
	StartMs  int64  `json:"start_ms"`
	EndMs    int64  `json:"end_ms,omitempty"`
	Anchored bool   `json:"anchored,omitempty"`
	Resolved bool   `json:"resolved"`
	Node     string `json:"node,omitempty"`
	Peer     string `json:"peer,omitempty"`
}

// FaultInput renders one fault for the record.
func FaultInputOf(f faults.Fault) FaultInput {
	out := FaultInput{
		Site: string(f.Site), Kind: string(f.Kind), Key: f.Key, Node: f.Node, Peer: f.Peer,
		Start: durString(f.Start), End: durString(f.End), Anchor: f.Anchor,
		Rate: f.Rate, Count: f.Count, Scale: f.Scale, Bandwidth: f.Bandwidth,
		Offset: durString(f.Offset), Jitter: durString(f.Jitter), Dist: distString(f.Dist), Repeat: f.Repeat,
		Draw: f.Draw.String(),
	}
	if f.Draw == faults.DrawEvent {
		out.Draw = ""
	}
	return out
}

// Fault turns a record row back into the declaration it was rendered from.
func (f FaultInput) Fault() (faults.Fault, error) {
	start, err := parseDur(f.Start)
	if err != nil {
		return faults.Fault{}, fmt.Errorf("fault %s at %s: start: %w", f.Kind, f.Site, err)
	}
	end, err := parseDur(f.End)
	if err != nil {
		return faults.Fault{}, fmt.Errorf("fault %s at %s: end: %w", f.Kind, f.Site, err)
	}
	offset, err := parseDur(f.Offset)
	if err != nil {
		return faults.Fault{}, fmt.Errorf("fault %s at %s: offset: %w", f.Kind, f.Site, err)
	}
	jitter, err := parseDur(f.Jitter)
	if err != nil {
		return faults.Fault{}, fmt.Errorf("fault %s at %s: jitter: %w", f.Kind, f.Site, err)
	}
	out := faults.Fault{
		Site: faults.Site(f.Site), Kind: faults.Kind(f.Kind), Key: f.Key, Node: f.Node, Peer: f.Peer,
		Start: start, End: end, Anchor: f.Anchor, Rate: f.Rate, Count: f.Count, Scale: f.Scale,
		Bandwidth: f.Bandwidth, Offset: offset, Jitter: jitter, Repeat: f.Repeat,
	}
	switch f.Dist {
	case "", "uniform":
		// The zero value and the explicit spelling draw the same shape; the
		// declaration is kept as written so a rerun renders the same row.
		out.Dist = faults.Dist(f.Dist)
	case "exp":
		out.Dist = faults.DistExp
	default:
		return out, fmt.Errorf("fault %s at %s: dist %q is not uniform or exp", f.Kind, f.Site, f.Dist)
	}
	switch f.Draw {
	case "", "DrawEvent":
		out.Draw = faults.DrawEvent
	case "DrawQuantum":
		out.Draw = faults.DrawQuantum
	default:
		return out, fmt.Errorf("fault %s at %s: draw %q is not DrawEvent or DrawQuantum", f.Kind, f.Site, f.Draw)
	}
	return out, nil
}

// durString renders a duration exactly, and the zero value as absent.
func durString(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return d.String()
}

// distString renders a fault's draw shape, and the uniform zero value as absent, so
// a record written before Dist existed is byte-identical to one written after it.
func distString(d faults.Dist) string {
	if d == faults.DistUniform {
		return ""
	}
	return string(d)
}

// parseDur reads a duration the record rendered.
func parseDur(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

// WindowsOf renders a schedule's resolved windows for the record.
func WindowsOf(s *faults.Schedule) []WindowInput {
	windows := s.ResolvedWindows()
	if len(windows) == 0 {
		return nil
	}
	out := make([]WindowInput, len(windows))
	for i, w := range windows {
		out[i] = WindowInput{
			Site: string(w.Site), Kind: string(w.Kind), StartMs: w.StartMs, EndMs: w.EndMs,
			Anchored: w.Anchored, Resolved: w.Resolved, Node: w.Node, Peer: w.Peer,
		}
	}
	return out
}

// runEnv is the command's replay description as the host named it. It is read
// before the bubble because a node's environment is the node's whole
// environment: the host's GODES_RUN_* and pin names are not visible inside.
type runEnv struct {
	target      string
	dir         string
	testFn      string
	testTimeout string
	strict      bool
	pins        []string
	pinNames    []string
	// env is the host environment the bench declared and the runner owns,
	// captured before the bubble. It is the whole of what replay restores.
	env map[string]string
}

// captureRunEnv reads the run description before the bubble starts. It also
// drains the names the bench read through Getenv and refuses an undeclared
// host setting, so a record carries everything that selected the run.
func captureRunEnv[S any](b Bench[S]) (runEnv, error) {
	e := runEnv{
		target:      os.Getenv("GODES_RUN_TARGET"),
		dir:         os.Getenv("GODES_RUN_DIR"),
		testFn:      os.Getenv("GODES_RUN_TEST_FN"),
		testTimeout: os.Getenv("GODES_RUN_TEST_TIMEOUT"),
		strict:      os.Getenv("DSTSTRICT") != "",
	}
	if pins, err := allPins(); err == nil {
		for _, p := range pins {
			e.pins = append(e.pins, p.Name+"="+p.Value)
		}
	}
	e.pinNames = PinNames()
	env, err := captureEnv(b.Name, b.Env)
	if err != nil {
		return e, err
	}
	e.env = env
	return e, nil
}

// inputsOf is one arm's replay description. nodes is the row's own node table,
// read after the arm so it names the identities the arm really declared.
func inputsOf[S any](b Bench[S], seed int64, arm, profile string, sched *faults.Schedule, nodes []NodeRecord, env runEnv) *Inputs {
	in := &Inputs{
		Kind:        "bench",
		Target:      env.target,
		Dir:         env.dir,
		Arm:         arm,
		Seed:        seed,
		Profile:     profile,
		BudgetMs:    budgetOf(b).Milliseconds(),
		TestTimeout: env.testTimeout,
		Strict:      env.strict,
		Env:         env.env,
		Nodes:       nodes,
		Launch:      launchInput(),
		Binary:      binaryInput(),
	}
	if cwd, err := os.Getwd(); err == nil {
		in.PackageDir = cwd
		in.Package = packageImportPath(cwd)
	}
	if in.Dir == "" {
		in.Dir = in.PackageDir
	}
	if b.TestName != "" {
		in.Kind = "test"
		in.Test = strings.TrimSuffix(b.TestName, seedSubtest(b.TestName))
		in.Test = strings.TrimSuffix(in.Test, "/")
		in.TestFn = anchoredTestPattern(in.Test)
		if in.Target == "" {
			in.Target = in.Package
			if in.Target == "" {
				in.Target = "."
			}
		}
	} else if env.testFn != "" {
		in.TestFn = env.testFn
	} else {
		in.TestFn = "^TestBench$"
	}
	if in.Target == "" {
		in.Target = b.Name
	}
	in.Pins = env.pins
	if sched != nil {
		for _, f := range sched.Faults() {
			in.Faults = append(in.Faults, FaultInputOf(f))
		}
		in.Windows = WindowsOf(sched)
	}
	in.Sched = SchedInput{Policy: "fifo"}
	if sc := schedBlock(); sc != nil {
		in.Sched = SchedInput{
			Policy:       sc.Policy,
			K:            sc.K,
			Depth:        sc.Depth,
			Steps:        sc.Steps,
			ChangePoints: sc.ChangePoints,
			Classes:      sc.Classes,
		}
	}
	return in
}

// seedSubtest is the trailing "/seed=N" component godes.Run adds, or "".
func seedSubtest(name string) string {
	i := strings.LastIndex(name, "/seed=")
	if i < 0 {
		return ""
	}
	return name[i:]
}

// anchoredTestPattern turns a test name into the anchored go test -run pattern
// that selects it and its enclosing subtests.
func anchoredTestPattern(name string) string {
	if name == "" {
		return ""
	}
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return strings.Join(parts, "/")
}

// packageImportPath reads the nearest go.mod's module path and joins the
// package's directory to it. It is a file read, not a go list, so a record's
// writer does not spawn a process after the bubble.
func packageImportPath(dir string) string {
	rel := ""
	for {
		b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			module := ""
			for _, line := range strings.Split(string(b), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "module ") {
					module = strings.TrimSpace(strings.TrimPrefix(line, "module "))
					break
				}
			}
			if module == "" {
				return ""
			}
			if rel == "" {
				return module
			}
			return module + "/" + filepath.ToSlash(rel)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		base := filepath.Base(dir)
		if rel == "" {
			rel = base
		} else {
			rel = filepath.Join(base, rel)
		}
		dir = parent
	}
}

// abortRecord is the row a user assertion failure leaves. synctest.Test ends
// the test outside the bubble when the body failed, so the normal record path
// never runs; this row still carries the inputs and the trace, which is what a
// replay compares. Its fingerprint covers the empty check set both runs see.
// id and in are the identity and the replay description Drive captured before
// the bubble; a nil in falls back to resolving them here for a caller that did
// not supply them.
func abortRecord[S any](b Bench[S], seed int64, arm, profile string, sched *faults.Schedule, runDir string,
	id identity, in *Inputs, env runEnv, tr TraceRecord, window rtseam.TraceWindow) Record {
	r := Record{
		Bench:         b.Name,
		SchemaVersion: 1,
		Exp:           expOf(b, profile),
		Seed:          seed,
		Arm:           arm,
		Profile:       profile,
		Outcome:       "test-failed",
		Failure:       "the run's test assertions failed",
		RunDir:        runDir,
		Nodes:         nodeRecords(),
		Sched:         schedBlock(),
		Pinned:        env.pinNames,
		Story:         append([]StoryLane(nil), b.Story...),
		buildID:       &id,
	}
	if in != nil {
		cp := *in
		cp.Nodes = r.Nodes
		cp.Trace, r.traceWindow = tr, window
		if cp.Trace.Hash == "" {
			cp.Trace, r.traceWindow = traceSnapshot()
		}
		cp.TestFailed = b.TestName != ""
		r.Inputs = &cp
	} else {
		r.Inputs = inputsOf(b, seed, arm, profile, sched, r.Nodes, env)
		if r.Inputs != nil {
			r.Inputs.Trace, r.traceWindow = tr, window
			if r.Inputs.Trace.Hash == "" {
				r.Inputs.Trace, r.traceWindow = traceSnapshot()
			}
			r.Inputs.TestFailed = b.TestName != ""
		}
	}
	r.Fingerprint = fingerprintOf(r)
	return r
}

// traceSnapshot is the current arm's trace digest and its retained window.
func traceSnapshot() (TraceRecord, rtseam.TraceWindow) {
	events, hash := rtseam.SeamTraceStats()
	window := rtseam.SeamTraceWindow()
	return TraceRecord{Events: events, Hash: strconv.FormatUint(hash, 10), Stored: uint64(len(window.Events))}, window
}

// --- the sink ---------------------------------------------------------------------------------------

// recordRoot is the sink. DST_RECORD=<dir> is the ROOT of a run-per-directory layout; unset writes
// nothing. It must be read outside a bubble; an in-bubble writer carries the captured root.
func recordRoot() string { return hostGetenv("DST_RECORD") }

// runStamp renders the UTC instant at the head of a run's directory name. Second resolution and a
// fixed-width layout, so the names sort as strings into run order.
func runStamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// pathToken makes one path component out of a bench name.
func pathToken(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
	if out == "" {
		return "bench"
	}
	return out
}

// mkdirRecordDir is the mkdir syscall newRunDir uses. A test replaces it to
// record the fixed call sequence; production uses the direct syscall so no
// PathError is allocated for an existing parent.
var mkdirRecordDir = syscall.Mkdir

// newRunDir creates and returns <root>/<bench>/<exp>/<stamp>-s<seed> for a run
// that starts at `at`. It walks the same three components with the same direct
// mkdir calls every time, so an existing <bench>/<exp> and a missing one do
// not change the pre-bubble filesystem work or allocate a PathError. The run
// directory itself is always new; a same-second collision takes the next
// suffix.
func newRunDir(root, bench, exp string, seed int64, at time.Time) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("runner: creating %s: %w", root, err)
	}
	benchDir := filepath.Join(root, pathToken(bench))
	base := filepath.Join(benchDir, pathToken(exp))
	for _, dir := range []string{benchDir, base} {
		if err := mkdirRecordDir(dir, 0o755); err != nil && !errors.Is(err, syscall.EEXIST) {
			return "", fmt.Errorf("runner: creating %s: %w", dir, err)
		}
	}
	id := fmt.Sprintf("%s-s%d", runStamp(at), seed)
	for n := 1; ; n++ {
		name := id
		if n > 1 {
			name = fmt.Sprintf("%s-%d", id, n)
		}
		dir := filepath.Join(base, name)
		switch err := mkdirRecordDir(dir, 0o755); {
		case err == nil:
			return dir, nil
		case errors.Is(err, syscall.EEXIST):
			// Taken by a run in the same second; try the next suffix.
		default:
			return "", fmt.Errorf("runner: creating %s: %w", dir, err)
		}
	}
}

type identity struct {
	commit    string
	dirty     bool
	toolchain string
	tags      string
	overlay   string
	xsys      string
}

var (
	identityOnce  sync.Once
	identityValue identity
)

// recordRootDir is the GoDES checkout whose commit and x/sys copy a row names.
// The tools set GODES_RUN_GODES_ROOT for a run in another module; a run inside
// the checkout falls back to its working tree.
func recordRootDir() string {
	for _, name := range []string{"GODES_RUN_GODES_ROOT", "GODES_ROOT"} {
		if dir := hostGetenv(name); dir != "" {
			return dir
		}
	}
	return ""
}

func identityOf() identity {
	identityOnce.Do(func() {
		root := recordRootDir()
		tags := currentBuildTags()
		if tags == "" {
			// A stock go test build has no -tags setting; the tools still
			// name it stock so a row is readable.
			tags = hostGetenv("DST_RECORD_TAGS")
		}
		identityValue = identity{
			toolchain: runtime.Version(),
			tags:      tags,
			commit:    headCommit(root),
			dirty:     dirtyFromEnvOrGit(root),
			overlay:   hashFile(hostGetenv("DST_RECORD_OVERLAY")),
			xsys:      xsysVersionOf(root),
		}
	})
	return identityValue
}

// dirtyFromEnv is the dirty flag the tools resolved before the run, so a
// failure row written inside the bubble does not have to run git there. When
// no tool set it, a normal row asks git itself in dirtyWorktree.
func dirtyFromEnvOrGit(root string) bool {
	switch hostGetenv("GODES_RUN_DIRTY") {
	case "1", "true":
		return true
	case "0", "false":
		return false
	}
	return dirtyWorktree(root)
}

// dirtyWorktree reports whether root's tracked files differ from HEAD. It is
// the flag replay refuses on: a commit alone does not name uncommitted code.
// Untracked files are ignored because a run writes its records under ignored
// output directories, and their presence is not a source change.
func dirtyWorktree(root string) bool {
	if root == "" {
		var err error
		if root, err = os.Getwd(); err != nil {
			return false
		}
	}
	cmd := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=no")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(out))) > 0
}

// xsysVersionOf reads the tracked x/sys copy's provenance. The version is part
// of the patched runtime a bench builds against, so a record states it.
func xsysVersionOf(root string) string {
	if root == "" {
		var err error
		if root, err = os.Getwd(); err != nil {
			return ""
		}
	}
	b, err := os.ReadFile(filepath.Join(root, "third_party", "x-sys", "PROVENANCE.json"))
	if err != nil {
		return ""
	}
	var p struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return ""
	}
	return p.Version
}

// HeadCommit is the commit of the checkout at root, in the same short form a
// record states. Replay uses it so its identity check names exactly what a row
// carries.
func HeadCommit(root string) string { return headCommit(root) }

// XSysVersion is the tracked x/sys copy's version for a GoDES checkout. Replay
// compares it with the row's value.
func XSysVersion(root string) string { return xsysVersionOf(root) }

// DirtyWorktree reports whether root's tracked files differ from HEAD.
func DirtyWorktree(root string) bool { return dirtyWorktree(root) }

// OverlayDigest is the same digest a record stores for an overlay file.
func OverlayDigest(path string) string { return hashFile(path) }

// headCommit is the GoDES commit this binary was built from, or empty when git
// cannot answer. root is the checkout named by the tools; empty means the
// current directory.
func headCommit(root string) string {
	args := []string{"rev-parse", "--short", "HEAD"}
	if root != "" {
		args = append([]string{"-C", root}, args...)
	}
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// headCommitFiles resolves the same commit by reading .git. A row written from
// inside the bubble cannot spawn `git` there, because that would create
// goroutines on the bench's clock; the file reads do not. root is the checkout
// the tools named; empty means the current directory.
func headCommitFiles(root string) string {
	dir := root
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return ""
		}
	}
	for {
		git := filepath.Join(dir, ".git")
		if fi, err := os.Stat(git); err == nil {
			return readGitHead(git, fi.IsDir())
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// readGitHead resolves HEAD from a .git directory, or from the gitdir file a
// worktree uses. A failed resolution is an empty commit, not an error: a
// source tree without git history simply has no build commit to record.
func readGitHead(gitPath string, isDir bool) string {
	gitDir := gitPath
	if !isDir {
		b, err := os.ReadFile(gitPath)
		if err != nil {
			return ""
		}
		line := strings.TrimSpace(string(b))
		const prefix = "gitdir: "
		if !strings.HasPrefix(line, prefix) {
			return ""
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(filepath.Dir(gitPath), gitDir)
		}
	}
	return readGitHeadDir(gitDir)
}

func readGitHeadDir(gitDir string) string {
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(head))
	const refPrefix = "ref: "
	if !strings.HasPrefix(line, refPrefix) {
		return shortCommit(line)
	}
	ref := strings.TrimSpace(strings.TrimPrefix(line, refPrefix))
	if commit := readGitRef(gitDir, ref); commit != "" {
		return commit
	}
	// A worktree keeps its HEAD in the worktree's gitdir but its refs and
	// packed-refs in the common directory.
	common := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = strings.TrimSpace(string(b))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
		if commit := readGitRef(common, ref); commit != "" {
			return commit
		}
	}
	b, err := os.ReadFile(filepath.Join(common, "packed-refs"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == ref {
			return shortCommit(fields[0])
		}
	}
	return ""
}

func readGitRef(gitDir, ref string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(ref)))
	if err != nil {
		return ""
	}
	return shortCommit(strings.TrimSpace(string(b)))
}

// shortCommit mirrors `git rev-parse --short`: seven hexadecimal characters for
// a full object id. Anything else is empty, so a malformed HEAD does not become
// a plausible-looking commit.
func shortCommit(commit string) string {
	if len(commit) == 40 {
		for _, c := range commit {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return ""
			}
		}
		return commit[:7]
	}
	return ""
}

// hashFile is the first 12 hex characters of a file's SHA-256, or "none" when there is no such file.
// The overlay's identity matters because the runtime it patches is half of what a run is.
func hashFile(path string) string {
	if path == "" {
		return "none"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// stamp fills the process facts and the timestamp. A row written from inside
// the bubble carries the identity it resolved there.
func (r *Record) stamp() {
	var id identity
	if r.buildID != nil {
		id = *r.buildID
	} else {
		id = identityOf()
	}
	r.Commit, r.Toolchain, r.Tags, r.Overlay = id.commit, id.toolchain, id.tags, id.overlay
	r.Dirty, r.XSys = id.dirty, id.xsys
	if r.At == "" {
		r.At = time.Now().UTC().Format(time.RFC3339)
	}
}

// emitRow writes one row as one pretty-printed JSON object at <runDir>/record.json.
func emitRow(r Record) error {
	root := r.RecordRoot
	if root == "" && !inBubble.Load() {
		// An in-bubble row already carries the root Drive captured; reading
		// DST_RECORD here would see the node's empty environment.
		root = recordRoot()
	}
	// A failure row is written from inside the bubble. Its RunDir was created
	// before the bubble, so its existence -- not a second environment read --
	// decides whether the row has a home.
	if root == "" && r.RunDir == "" {
		return nil
	}
	dir := r.RunDir
	if dir == "" {
		at := time.Now()
		if r.At != "" {
			if started, perr := time.Parse(time.RFC3339, r.At); perr == nil {
				at = started
			}
		}
		exp := r.Exp
		if exp == "" {
			exp = r.Profile
		}
		var err error
		if dir, err = newRunDir(root, r.Bench, exp, r.Seed, at); err != nil {
			return err
		}
	}
	return writeRecordFile(dir, r)
}

// WriteRecord writes one record and its trace beside it in dir, and returns
// the record's path. godes.Run uses it to keep a failing seed's record in a
// fresh directory: its replay command names that file.
func WriteRecord(dir string, r Record) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("runner: creating %s: %w", dir, err)
	}
	if err := writeRecordFile(dir, r); err != nil {
		return "", err
	}
	return filepath.Join(dir, "record.json"), nil
}

// writeRecordFile is the one writer for record.json and its trace.events
// sibling. The trace is written from the arm's captured prefix, never from the
// process's current counters, so a later arm cannot replace an earlier row's
// events.
func writeRecordFile(dir string, r Record) error {
	r.stamp()
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("runner: encoding the record for %s@%d: %w", r.Bench, r.Seed, err)
	}
	b = append(b, '\n')
	path := filepath.Join(dir, "record.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return fmt.Errorf("runner: writing %s: %w", path, err)
	}
	if len(r.timeline) > 0 {
		tpath := filepath.Join(dir, TimelineFileName)
		if err := os.WriteFile(tpath, r.timeline, 0o644); err != nil {
			return fmt.Errorf("runner: writing %s: %w", tpath, err)
		}
	}
	tr := TraceRecord{}
	if r.Inputs != nil {
		tr = r.Inputs.Trace
	}
	if len(r.traceWindow.Events) > 0 || tr.Events > 0 {
		if err := writeTraceEvents(filepath.Join(dir, "trace.events"), r.traceWindow, tr); err != nil {
			return err
		}
	}
	return nil
}

// writeTraceEvents writes the retained event ranges, the checkpoint hash
// chain and a header naming the digest they belong to. A replay compares these
// lines to name the first divergent event; the digest alone can only say that
// one exists.
func writeTraceEvents(path string, window rtseam.TraceWindow, tr TraceRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("runner: writing %s: %w", path, err)
	}
	fmt.Fprintf(f, "# events=%d hash=%s stored=%d prefix=%d tail_from=%d check_stride=%d\n",
		tr.Events, tr.Hash, len(window.Events), window.Prefix, window.TailFrom, rtseam.TraceCheckStride)
	for i, ck := range window.Checkpoints {
		if _, err := fmt.Fprintf(f, "CK %d %d\n", (i+1)*rtseam.TraceCheckStride, ck); err != nil {
			_ = f.Close()
			return fmt.Errorf("runner: writing %s: %w", path, err)
		}
	}
	for _, e := range window.Events {
		if _, err := fmt.Fprintf(f, "EV %d kind=%d actor=%d goid=%d parent=%d\n", e.Index, e.Kind, e.Actor, e.Goid, e.Parent); err != nil {
			_ = f.Close()
			return fmt.Errorf("runner: writing %s: %w", path, err)
		}
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("runner: writing %s: %w", path, err)
	}
	return nil
}

// emitRunFailure is emitRow for a run that returned, reporting a failure on the run's own line.
func emitRunFailure(o Options, err error, desc string, verdicts []Verdict, details any, envelope string, regime *Regime) {
	at := ""
	if !o.startedAt.IsZero() {
		at = o.startedAt.UTC().Format(time.RFC3339)
	}
	id := identity{toolchain: runtime.Version(), commit: headCommitFiles("")}
	if o.buildID != nil {
		id = *o.buildID
	}
	row := Record{
		Bench:        o.BenchName,
		Seed:         o.BenchSeed,
		Arm:          o.BenchArm,
		Profile:      o.BenchProfile,
		Outcome:      "run-failed",
		Failure:      err.Error(),
		At:           at,
		Describe:     desc,
		Faults:       Faults{Armed: o.BenchArmed, Unread: "the run failed before the planes were read"},
		Details:      details,
		Regime:       regime,
		Exp:          o.exp(),
		Nodes:        nodeRecords(),
		Syscalls:     rtseam.SyscallSnapshot(),
		Sched:        schedBlock(),
		RunDir:       o.RunDir,
		RecordRoot:   o.RecordRoot,
		Pinned:       o.Pinned,
		Toolchain:    runtime.Version(),
		WallMsUnread: "written inside the bubble, where the clock is virtual",
		// The identity was resolved before the bubble from the captured host
		// environment and .git file reads: a node's environment does not carry
		// DST_RECORD_TAGS, GODES_RUN_GODES_ROOT or GODES_RUN_DIRTY, and a
		// subprocess started here would create goroutines on the bench's clock.
		buildID: &id,
	}
	// A row from a run that failed before its checks is still a run replay can
	// rerun: the inputs were resolved before the bubble, so replay neither
	// refuses the row nor has to guess which world it described.
	if o.inputs != nil {
		in := *o.inputs
		in.Nodes = row.Nodes
		in.Trace, row.traceWindow = traceSnapshot()
		in.TestFailed = in.Kind == "test"
		row.Inputs = &in
	}
	verdictsInto(&row, verdicts)
	row.Envelope = envelope
	if len(o.Pinned) > 0 && !strings.Contains(row.Envelope, "pinned=") {
		row.Envelope += " pinned=" + strings.Join(o.Pinned, "+")
	}
	if row.Envelope == "" {
		row.Envelope = "describe:" + desc
	}
	row.Fingerprint = fingerprintOf(row)
	key := rowKey(row)
	if failureRowsWritten[key] {
		return
	}
	if emitErr := emitRow(row); emitErr != nil {
		fmt.Fprintf(os.Stderr, "runner: %v (after a run failure: the row is all that is left of it)\n", emitErr)
		return
	}
	failureRowsWritten[key] = true
}

// verdictsInto copies a bench's verdicts onto a row, the same way the normal path does: a failed run deserves
// the same reading as any other, and until this existed it got none.
func verdictsInto(r *Record, verdicts []Verdict) {
	for _, v := range verdicts {
		r.Checks = append(r.Checks, CheckRecord{Name: v.Name, State: v.State.String(), Detail: v.Detail})
	}
}

// emitRefusal writes a row for a run the runner REFUSED before it started anything, and returns whether the row went out.
func emitRefusal(o Options, why string) {
	if err := emitRow(Record{
		Bench:    o.BenchName,
		Seed:     o.BenchSeed,
		Arm:      o.BenchArm,
		Profile:  o.BenchProfile,
		Outcome:  "refused",
		Failure:  why,
		Describe: "the run never started: the runner refused the declaration before installing anything",
		Faults:   Faults{Armed: o.BenchArmed, Unread: "nothing was installed, so there are no counters to read"},
		Exp:      o.exp(),
		Sched:    schedBlock(),
		RunDir:   o.RunDir,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "runner: %v (refusing: %s)\n", err, why)
	}
}

// emit writes one arm's row.
func emit(t *testing.T, r Record) {
	t.Helper()
	if failureRowsWritten[rowKey(r)] {
		return
	}
	if err := emitRow(r); err != nil {
		t.Errorf("runner: %v", err)
	}
}

// failureRowsWritten names the cells whose row was written by emitRunFailure. Process-global because one
// process runs a seed's arms sequentially, which is the same reason the watchdog can name the arm it kills.
var failureRowsWritten = map[string]bool{}

// schedBlock reads the runtime's effective scheduler state for the row.
func schedBlock() *Sched {
	st, ok := rtseam.SchedSnapshot()
	if !ok {
		return nil
	}
	sc := &Sched{
		Policy:       st.Policy.String(),
		K:            st.K,
		Depth:        st.Depth,
		Steps:        st.Steps,
		StepCount:    st.StepCount,
		ChangePoints: st.ChangePoints,
		Procs:        st.Procs,
		AsyncPreempt: st.AsyncPreempt,
		Forced:       st.Forced,
	}
	if st.Policy == rtseam.SchedPriority {
		sc.Classes = rtseam.NodePriorities()
	}
	return sc
}

// rowKey identifies one arm of one cell, which is the unit a record file may only carry once.
// The policy is part of the key: two policies at one seed are two different cells.
func rowKey(r Record) string {
	policy := ""
	if r.Sched != nil {
		policy = r.Sched.Policy
		switch {
		case r.Sched.K != 0:
			policy += fmt.Sprintf(":%d", r.Sched.K)
		case r.Sched.Depth != 0:
			policy += fmt.Sprintf(":%d", r.Sched.Depth)
		}
		if r.Sched.Steps != 0 {
			policy += fmt.Sprintf("@%d", r.Sched.Steps)
		}
	}
	return fmt.Sprintf("%s@%d/%s/%s/%s", r.Bench, r.Seed, r.Profile, r.Arm, policy)
}

// emitAbort is the budget path's writer.
func emitAbort(o Options) {
	row := Record{
		Bench:      o.BenchName,
		Seed:       o.BenchSeed,
		Arm:        o.BenchArm,
		Profile:    o.BenchProfile,
		Outcome:    "budget-aborted",
		Exp:        o.exp(),
		RunDir:     o.RunDir,
		RecordRoot: o.RecordRoot,
		Nodes:      nodeRecords(),
		Syscalls:   rtseam.SyscallSnapshot(),
		Sched:      schedBlock(),
		Pinned:     o.Pinned,
		// Which step it died in: the abort is written from OUTSIDE the bubble, where the bench's own
		// snapshot cannot be read safely or correctly. See Record.Phase.
		Phase: o.phaseName(),
		// The watchdog fires while the bubble is still live, where a host
		// environment read would see the node's empty environment. Stamp the
		// identity Drive captured before the bubble.
		buildID: o.buildID,
		// The dose travelled into the watchdog, so it is known and recorded; the counters are not, and
		// saying so is the whole point of this row.
		Faults: Faults{
			Armed:  o.BenchArmed,
			Unread: fmt.Sprintf("budget %s exhausted: the planes were never read", o.Budget),
		},
		WallMs: o.elapsedMs(),
	}
	// The budget is one of the two ways a run wedges. Capture what is still
	// live from outside the bubble and judge it like any other wedge, so the
	// row says which goroutines were stuck instead of only that time ran out.
	if w := WedgeLive(); w != nil {
		row.Wedge = w
		v := wedgeVerdict(w, o.ExpectsStall)
		row.Checks = append(row.Checks, CheckRecord{Name: v.Name, State: v.State.String(), Detail: v.Detail})
		row.Fingerprint = fingerprintOf(row)
	}
	if err := emitRow(row); err != nil {
		fmt.Fprintf(os.Stderr, "runner: %v\n", err)
	}
}

// --- the structured fault account -------------------------------------------------------------------

// targetedRows is one row per fault that names a node or a link. A machine
// slot's numbers come from the runtime's own per-window counters; every other
// plane's come from the schedule, which its hooks already update.
func targetedRows(s *faults.Schedule) []TargetRow {
	if s == nil {
		return nil
	}
	slots := machine.WindowStats()
	next := 0
	var out []TargetRow
	for _, c := range s.Coverage() {
		f := c.Fault
		slot := machine.SlotSite(f.Site)
		var reached bool
		var fired uint64
		if slot {
			if next < len(slots) && slots[next].Fault == f {
				reached, fired = slots[next].ReachedFired()
			}
			next++
		}
		if f.Node == "" && f.Peer == "" {
			continue
		}
		if !slot {
			reached, fired = c.Reached, c.Fired
		}
		out = append(out, TargetRow{
			Site: string(f.Site), Kind: string(f.Kind), Node: f.Node, Peer: f.Peer,
			Armed: true, Reached: reached, Fired: fired,
		})
	}
	return out
}

// clockRecords is the schedule's node clocks as the record states them.
func clockRecords(s *faults.Schedule) []ClockRecord {
	clocks := s.NodeClocks()
	if len(clocks) == 0 {
		return nil
	}
	out := make([]ClockRecord, 0, len(clocks))
	for _, c := range clocks {
		rec := ClockRecord{
			Node:      c.Node,
			OffsetMs:  c.InitialOffset().Milliseconds(),
			Monotonic: clockMonotonic,
		}
		for _, step := range c.Steps {
			rec.Steps = append(rec.Steps, ClockStepRecord{AtMs: step.At.Milliseconds(), OffsetMs: step.Offset.Milliseconds()})
		}
		for _, drift := range c.Drift {
			rec.Drift = append(rec.Drift, ClockDriftRecord{
				StartMs: drift.Start.Milliseconds(), EndMs: drift.End.Milliseconds(), Scale: drift.Scale,
			})
		}
		out = append(out, rec)
	}
	return out
}

// coverageOf is the one place the fault planes' engagement is read.
func coverageOf(s *faults.Schedule, netPlane bool) (Faults, string) {
	if s == nil {
		return Faults{}, ""
	}
	mArmed, mReached, mFired := machine.Stats()

	var (
		tArmed, tReached, tFired uint64
		nArmed, nReached, nFired uint64
		vArmed, vReached, vFired uint64
		unreached, noPlane       []string
	)
	for _, c := range s.Coverage() {
		// The node plane is the runner's director, so the schedule's own
		// coverage is its account. It is neither a transport nor a disk fault.
		if c.Fault.Site.IsNode() {
			nArmed++
			if c.Reached {
				nReached++
			} else {
				unreached = append(unreached, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
			}
			nFired += c.Fired
			continue
		}
		// A machine-owned site's row in this ledger can never move, so it is neither a transport count
		// nor evidence of an unreached fault.
		if machine.Owns(c.Fault.Site) {
			continue
		}
		// The VFS plane is Go code, so the schedule's own coverage is its account. It needs no
		// mount to be installed, but a run that arms one and mounts nothing is refused in runArm.
		if c.Fault.Site.IsDisk() {
			vArmed++
			if c.Reached {
				vReached++
			} else {
				unreached = append(unreached, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
			}
			vFired += c.Fired
			continue
		}
		if !netPlane {
			noPlane = append(noPlane, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
			continue
		}
		tArmed++
		if c.Reached {
			tReached++
		} else {
			unreached = append(unreached, fmt.Sprintf("%s/%s", c.Fault.Site, c.Fault.Kind))
		}
		tFired += c.Fired
	}

	f := Faults{
		Armed:     armedOf(s),
		Declared:  tArmed + mArmed + vArmed + nArmed,
		Reached:   tReached + mReached + vReached + nReached,
		Fired:     tFired + mFired + vFired + nFired,
		Decisions: s.Decisions(),
		Transport: Plane{Declared: tArmed, Reached: tReached, Fired: tFired},
		Machine:   MachinePlane{Plane: Plane{Declared: mArmed, Reached: mReached, Fired: mFired}},
		Targeted:  targetedRows(s),
		NoPlane:   noPlane,
		Unreached: unreached,
	}
	if nArmed > 0 {
		f.Node = &Plane{Declared: nArmed, Reached: nReached, Fired: nFired}
	}
	if vArmed > 0 {
		f.VFS = &Plane{Declared: vArmed, Reached: vReached, Fired: vFired}
	}

	out := fmt.Sprintf("faults=%d/%d/%d transport=%d/%d/%d machine=%d/%d/%d",
		f.Declared, f.Reached, f.Fired, tArmed, tReached, tFired, mArmed, mReached, mFired)
	if f.Node != nil {
		out += fmt.Sprintf(" node=%d/%d/%d", nArmed, nReached, nFired)
	}
	if f.VFS != nil {
		out += fmt.Sprintf(" vfs=%d/%d/%d", vArmed, vReached, vFired)
	}
	if len(unreached) > 0 {
		out += fmt.Sprintf(" unreached=%d %v", len(unreached), unreached)
	}
	if len(noPlane) > 0 {
		out += fmt.Sprintf(" no_plane=%d %v", len(noPlane), noPlane)
	}
	return f, out
}
