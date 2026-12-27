package seam

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// The runtime keeps the first 262,144 events and a rolling tail of the last
// 65,536, plus a checkpointed hash chain; see runtime_overlay/_seam/trace.go.

// SchedPolicy is the run-queue policy a run asks the runtime to use.
type SchedPolicy uint32

const (
	// SchedFIFO never uses the runnext slot, so goroutines run in ready order.
	SchedFIFO SchedPolicy = iota
	// SchedSeeded flips the runnext coin from the seeded stream.
	SchedSeeded
	// SchedLIFO always uses the runnext slot, so the newest-ready goroutine runs next.
	SchedLIFO
	// SchedPriority runs the goroutines of the highest-class node first; a
	// node's class comes from SetNodePriorities. Within a class, ready order.
	SchedPriority
	// SchedRandPrio is the older randomized-priority policy: each goroutine's
	// class is a seeded draw over K levels at spawn, and it may be promoted or
	// demoted once, with probability 1/K per ready. Within a class, ready order.
	// Its records and specs spell it randprio:K.
	SchedRandPrio
	// SchedPCT is the ASPLOS 2010 policy: a random permutation of initial
	// priorities, then d-1 change points drawn over a k-step budget; at a
	// change point the running goroutine's priority drops below every initial
	// priority. Its records and specs spell it pct:d.
	SchedPCT
)

// MaxRandPrioLevels is the largest K the runtime accepts for randprio.
const MaxRandPrioLevels = 254

// MaxPCTDepth is the largest bug depth the runtime accepts for pct:d.
const MaxPCTDepth = 1024

// MaxPCTSteps is the largest step budget pct:d accepts.
const MaxPCTSteps = 1<<31 - 1

func (p SchedPolicy) String() string {
	switch p {
	case SchedFIFO:
		return "fifo"
	case SchedSeeded:
		return "seeded"
	case SchedLIFO:
		return "lifo"
	case SchedPriority:
		return "priority"
	case SchedRandPrio:
		return "randprio"
	case SchedPCT:
		return "pct"
	default:
		return "unknown"
	}
}

// SchedSpec is a policy with its parameters. K is randprio's level count;
// Depth is pct:d's bug depth and Steps its k-step budget. The unused fields
// are zero.
type SchedSpec struct {
	Policy SchedPolicy
	K      uint32
	Depth  uint32
	Steps  uint32
}

// String is the spelling DSTSCHED and -sched accept: "randprio:K", "pct:d",
// or the bare name. pct's step budget is a separate input (the -pct-steps
// flag or a record's sched block), so it is not part of this spelling.
func (s SchedSpec) String() string {
	switch s.Policy {
	case SchedRandPrio:
		return fmt.Sprintf("randprio:%d", s.K)
	case SchedPCT:
		return fmt.Sprintf("pct:%d", s.Depth)
	}
	return s.Policy.String()
}

// WithSteps returns s with pct's step budget set. It is a no-op for every
// other policy.
func (s SchedSpec) WithSteps(steps uint32) SchedSpec {
	if s.Policy == SchedPCT {
		s.Steps = steps
	}
	return s
}

// Validate checks the parameter that belongs to the selected policy. Steps is
// required for pct; a run with no known k must fail rather than guess.
func (s SchedSpec) Validate() error {
	switch s.Policy {
	case SchedFIFO, SchedSeeded, SchedLIFO, SchedPriority:
		if s.K != 0 || s.Depth != 0 || s.Steps != 0 {
			return fmt.Errorf("scheduler policy %s takes no parameter", s.Policy)
		}
	case SchedRandPrio:
		if s.K < 1 || s.K > MaxRandPrioLevels || s.Depth != 0 || s.Steps != 0 {
			return fmt.Errorf("scheduler policy randprio needs K in 1..%d", MaxRandPrioLevels)
		}
	case SchedPCT:
		if s.Depth < 1 || s.Depth > MaxPCTDepth {
			return fmt.Errorf("scheduler policy pct needs a bug depth in 1..%d", MaxPCTDepth)
		}
		if s.K != 0 {
			return fmt.Errorf("scheduler policy pct:d takes no randprio K")
		}
		if s.Steps < 1 {
			return fmt.Errorf("scheduler policy pct:%d needs a step budget k: pass -pct-steps N, set pct_steps in a sweep spec, or replay a record that states it (the old pct:K policy is now randprio:K)", s.Depth)
		}
		if s.Steps > MaxPCTSteps {
			return fmt.Errorf("scheduler policy pct:%d: step budget k must be <= %d", s.Depth, MaxPCTSteps)
		}
	default:
		return fmt.Errorf("unknown scheduler policy %d", s.Policy)
	}
	return nil
}

// ParseSched accepts exactly the names the overlay understands: fifo, seeded,
// lifo, priority, randprio:K with K in 1..MaxRandPrioLevels, and pct:d with d
// in 1..MaxPCTDepth. An unknown name or an out-of-range parameter is an error,
// never a fallback to fifo. pct:d's step budget is separate; Validate refuses
// it when it is missing.
func ParseSched(s string) (SchedSpec, error) {
	switch s {
	case "fifo":
		return SchedSpec{Policy: SchedFIFO}, nil
	case "seeded":
		return SchedSpec{Policy: SchedSeeded}, nil
	case "lifo":
		return SchedSpec{Policy: SchedLIFO}, nil
	case "priority":
		return SchedSpec{Policy: SchedPriority}, nil
	}
	if rest, ok := strings.CutPrefix(s, "randprio"); ok {
		if rest == "" {
			return SchedSpec{}, fmt.Errorf("scheduler policy randprio needs a level count: randprio:K with K in 1..%d", MaxRandPrioLevels)
		}
		digits, ok := strings.CutPrefix(rest, ":")
		k, err := strconv.ParseUint(digits, 10, 32)
		if !ok || err != nil || k < 1 || k > MaxRandPrioLevels {
			return SchedSpec{}, fmt.Errorf("scheduler policy %q: randprio:K needs K in 1..%d", s, MaxRandPrioLevels)
		}
		return SchedSpec{Policy: SchedRandPrio, K: uint32(k)}, nil
	}
	if rest, ok := strings.CutPrefix(s, "pct"); ok {
		if rest == "" {
			return SchedSpec{}, fmt.Errorf("scheduler policy pct needs a bug depth: pct:d with d in 1..%d (the old pct:K policy is now randprio:K)", MaxPCTDepth)
		}
		digits, ok := strings.CutPrefix(rest, ":")
		d, err := strconv.ParseUint(digits, 10, 32)
		if !ok || err != nil || d < 1 || d > MaxPCTDepth {
			return SchedSpec{}, fmt.Errorf("scheduler policy %q: pct:d needs d in 1..%d", s, MaxPCTDepth)
		}
		return SchedSpec{Policy: SchedPCT, Depth: uint32(d)}, nil
	}
	return SchedSpec{}, fmt.Errorf("unknown scheduler policy %q (have fifo, seeded, lifo, priority, randprio:K, pct:d)", s)
}

// SchedState is what the runtime actually did for this process.
type SchedState struct {
	Policy SchedPolicy
	// K is randprio's level count; 0 for every other policy.
	K uint32
	// Depth and Steps are pct:d's bug depth and k-step budget.
	Depth uint32
	Steps uint32
	// StepCount is the number of scheduling decisions the run actually made,
	// and ChangePoints the d-1 points drawn from [1, Steps].
	StepCount    uint64
	ChangePoints []uint32
	Procs        int32
	AsyncPreempt bool
	// Forced is true when the seam changed either effective value from what
	// the runtime would have used without it.
	Forced bool
}

// SetSched sets the runtime's run-queue policy for the rest of the process.
// It reports whether the build carries the seam; a stock build cannot honour
// a policy request.
func SetSched(s SchedSpec) bool {
	if s.Validate() != nil {
		return false
	}
	return setSched(s)
}

// SchedSnapshot reports the runtime's effective scheduler state. The bool is
// false for a stock build, which has no seam to report.
func SchedSnapshot() (SchedState, bool) { return schedSnapshot() }

// ResetSched starts a fresh scheduler run in this process. The runner calls it
// at the start of every arm so pct's step counter, change points and
// priorities do not leak from one arm into the next. A stock build, or a
// policy without per-run state, has nothing to reset.
func ResetSched() { resetSched() }

// SeamPresent reports whether this binary carries the probe at all: true in a dstseam build, false in a stock build.
func SeamPresent() bool { present, _ := SeamState(); return present }

// SeamCoverage returns the number of seam draws made by goroutines that carry a per-goroutine identity (stamped) and by those that do not (unstamped).
func SeamCoverage() (stamped, unstamped uint64) { return seamCoverage() }

// SeamLockReset zeroes the lock-acquisition counters.
func SeamLockReset() { seamLockReset() }

// SeamLockEnable turns the lock counters on (true) or off (false).
func SeamLockEnable(on bool) {
	if on {
		seamLockEnable(1)
		return
	}
	seamLockEnable(0)
}

func SeamLockTotals() (try, contended, blocked uint64) {
	return seamLockTotal(1), seamLockTotal(2), seamLockTotal(3)
}

// SeamLockWrite writes the lock report: a total line, then one line per lock that saw contention, busiest first.
func SeamLockWrite(w io.Writer) (int, error) {
	type row struct {
		addr               uintptr
		try, cont, blocked uint32
	}
	var rows []row
	for i := uint32(0); i < seamLockCap(); i++ {
		addr, try, cont, blocked := seamLockAt(i)
		if addr == 0 {
			continue
		}
		rows = append(rows, row{addr, try, cont, blocked})
	}
	sort.Slice(rows, func(i, j int) bool {
		wi := int(rows[i].try) + int(rows[i].cont) + int(rows[i].blocked)
		wj := int(rows[j].try) + int(rows[j].cont) + int(rows[j].blocked)
		if wi != wj {
			return wi > wj
		}
		return rows[i].addr < rows[j].addr
	})
	try, cont, blocked := SeamLockTotals()
	if _, err := fmt.Fprintf(w, "LOCKTOTAL try=%d cont=%d block=%d locks=%d\n",
		try, cont, blocked, len(rows)); err != nil {
		return 0, err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(w, "LOCK addr=%#x try=%d cont=%d block=%d\n",
			r.addr, r.try, r.cont, r.blocked); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// SeamIOReset zeroes the durability counter.
func SeamIOReset() { seamIOReset() }

// SeamIORead is the number of durability operations (fsync/fdatasync) the process has issued since SeamIOReset: every one that reaches the seam, armed or not.
func SeamIORead() uint64 { return seamIORead() }

func SeamTrapRead() uint64 { return seamTrapRead() }

// SeamFileCostArmed reports whether the runtime holds a registered file-cost model. It exists so a
// bench can distinguish "the charge is zero" from "the charge never got installed".
func SeamFileCostArmed() bool { return seamFileCostArmed() }

// SeamNetSkips is the number of net calls that were NOT simulated because the calling goroutine was already inside the seam's net hook -- i.e.
func SeamNetSkips() uint64 { return seamNetSkips() }

func SeamIOWrite(w io.Writer) (int, error) {
	if _, err := fmt.Fprintf(w, "SEAMIO fsyncs=%d\n", SeamIORead()); err != nil {
		return 0, err
	}
	return 1, nil
}

func SeamReachReset() { seamReachReset() }

// SeamReachEnable turns reach counting on (true) or off (false).
func SeamReachEnable(on bool) {
	if on {
		seamReachEnable(1)
		return
	}
	seamReachEnable(0)
}

func SeamReachWrite(w io.Writer) (int, error) {
	type siteAgg struct {
		actors uint64
		draws  uint64
	}
	agg := make(map[uint32]*siteAgg)
	var total uint64
	for i := uint32(0); i < seamReachCap(); i++ {
		actor, site, count := seamReachAt(i)
		if count == 0 || actor == 0 {
			continue
		}
		a := agg[site]
		if a == nil {
			a = &siteAgg{}
			agg[site] = a
		}
		a.actors++
		a.draws += uint64(count)
		total += uint64(count)
	}
	sites := make([]uint32, 0, len(agg))
	for s := range agg {
		sites = append(sites, s)
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i] < sites[j] })
	if _, err := fmt.Fprintf(w, "REACH total_draws=%d sites=%d overflow=%d\n",
		total, len(sites), seamReachOverflow()); err != nil {
		return 0, err
	}
	for _, s := range sites {
		if _, err := fmt.Fprintf(w, "REACH site=%d actors=%d draws=%d\n",
			s, agg[s].actors, agg[s].draws); err != nil {
			return 0, err
		}
	}
	return len(sites), nil
}

const (
	seamGateReach uint64 = 1 << iota
	seamGateLocks
	seamGateIdent
	seamGateEsc
	seamGateTrace
)

func SeamFeatureWrite(w io.Writer) (int, error) {
	if !SeamPresent() {
		return 0, nil
	}
	m := seamGateMask()
	bit := func(b uint64) int {
		if m&b != 0 {
			return 1
		}
		return 0
	}
	return fmt.Fprintf(w, "SEAMFEAT seed=%d reach=%d locks=%d ident=%d esc=%d trace=%d sweep=%d\n",
		seamSeedValue(), bit(seamGateReach), bit(seamGateLocks), bit(seamGateIdent),
		bit(seamGateEsc), bit(seamGateTrace), seamSwitchDelayK())
}

func SeamIdentReset() { seamIdentReset() }

// SeamIdentEnable turns the identity table on (true) or off (false). On is the
// runtime default (DSTIDENT=0 switches it off).
func SeamIdentEnable(on bool) {
	if on {
		seamIdentEnable(1)
		return
	}
	seamIdentEnable(0)
}

func SeamIdentWrite(w io.Writer) (int, error) {
	n := 0
	for i := uint32(0); i < seamIdentCap(); i++ {
		actor, parent, spawnPC, blockPC, live := seamIdentAt(i)
		if live == 0 {
			continue
		}
		if _, err := fmt.Fprintf(w, "IDENT actor=%#x parent=%#x spawn=%#x block=%#x\n",
			actor, parent, spawnPC, blockPC); err != nil {
			return n, err
		}
		n++
	}
	if _, err := fmt.Fprintf(w, "IDENT live=%d table=%d overflow=%d\n",
		seamIdentLive(), seamIdentCap(), seamIdentOverflow()); err != nil {
		return n, err
	}
	return n, nil
}

// SeamEscapeReset zeroes the escape counter.
func SeamEscapeReset() { seamEscapeReset() }

// SeamEscapeEnable turns the escape counter on (true) or off (false). On is the
// runtime default (DSTESC=0 switches it off).
func SeamEscapeEnable(on bool) {
	if on {
		seamEscapeEnable(1)
		return
	}
	seamEscapeEnable(0)
}

// SeamEscapeWrite writes the blocking syscalls the run made while a bubble was in scope, by caller PC:  ESCAPE total=N pcs=N overflow=N ESCAPE pc=0x...
func SeamEscapeWrite(w io.Writer) (int, error) {
	n := 0
	for i := uint32(0); i < seamEscapeCap(); i++ {
		pc, count := seamEscapeAt(i)
		if count == 0 {
			continue
		}
		if _, err := fmt.Fprintf(w, "ESCAPE pc=%#x count=%d\n", pc, count); err != nil {
			return n, err
		}
		n++
	}
	if _, err := fmt.Fprintf(w, "ESCAPE total=%d pcs=%d overflow=%d\n",
		seamEscapeTotal(), seamEscapeCap(), seamEscapeOverflow()); err != nil {
		return n, err
	}
	return n, nil
}

// PointerStats is the pointer-identity table's state. Overflow is the number
// of pointer-key hashes that found the table full and fell back to the
// address; a non-zero value means map iteration is no longer a function of the
// seed.
type PointerStats struct {
	Limit    uint64 `json:"limit"`
	Used     uint64 `json:"used"`
	Overflow uint64 `json:"overflow"`
}

// SeamPointerStats reads the pointer-identity table's counters. It returns nil
// when the run has no overlay seam.
func SeamPointerStats() *PointerStats { return seamPointerStats() }

// SeamPointerOverflowReset zeroes the overflow counter at the start of an arm.
// The table itself is permanent: identities assigned in an earlier arm must
// still be found by a later one.
func SeamPointerOverflowReset() { seamPointerOverflowReset() }

// SeamTraceReset zeroes the trace's event count and hash.
func SeamTraceReset() { seamTraceReset() }

// SeamTraceEnable turns the schedule trace on for this process.
func SeamTraceEnable() { seamTraceEnable() }

// SeamTraceDisable stops adding events to the schedule trace. A bench that
// ends in a system's own non-reproducible teardown tail can stop the trace at
// the end of the window it owns, so the stream it compares is the one it
// controls.
func SeamTraceDisable() { seamTraceDisable() }

// SeamTraceStats returns the recorded event count and the order-sensitive hash over every recorded event.
func SeamTraceStats() (events, hash uint64) { return seamTraceStats() }

// SeamBranchArm installs a branch path on the trace SeamTraceReset just
// started: once the trace has recorded at[i] events, salt[i] is folded into
// every later runtime decision. A reset disarms it. It reports false in a
// stock build or when the path is longer than the runtime keeps.
func SeamBranchArm(at, salt []uint64) bool { return seamBranchArm(at, salt) }

// SeamBranchKey is the salt the runtime's decisions mix in now: 0 until the
// trace reaches the branch path's first point, and always 0 without a path.
// Library randomness outside the runtime (seed's substreams) mixes in the same
// key, so a branch perturbs both from the same moment.
func SeamBranchKey() uint64 {
	k, _ := seamBranchState()
	return k
}

// SeamBranchReached is how many of the armed branch points the trace reached.
func SeamBranchReached() int {
	_, n := seamBranchState()
	return int(n)
}

// TraceCheckStride is the number of events between two checkpoint hashes. The
// hash at checkpoint i covers events 0 through (i+1)*TraceCheckStride-1.
const TraceCheckStride = 4096

// TraceEvent is one schedule-trace event: what happened, whose seed the event
// belongs to, the goroutine, and the site. Index is the event's absolute
// position in the trace. A spawn's and a ready's site is the parent or waker
// goroutine; a park's site is the caller PC.
type TraceEvent struct {
	Index  uint64
	Kind   uint8
	Actor  uint64
	Goid   uint64
	Parent uint64
}

// TraceWindow is the verbatim slice of the trace the runtime kept. It is the
// first Prefix events plus the last TailCap events; when the two ranges meet,
// Events holds every event. TailFrom is the absolute index of the first event
// in the tail range and equals the total event count when there is no tail.
// Checkpoints is the hash chain, one entry per TraceCheckStride events.
type TraceWindow struct {
	Events      []TraceEvent
	Checkpoints []uint64
	Prefix      int
	TailFrom    uint64
}

// SeamTraceWindow returns the retained event ranges and the checkpoint hash
// chain. The hash from SeamTraceStats covers every event, including the ones
// between the prefix and the tail.
func SeamTraceWindow() TraceWindow {
	count, prefix, tailStart := seamTraceStored()
	w := TraceWindow{Prefix: int(prefix), TailFrom: tailStart}
	if count == 0 {
		return w
	}
	w.Events = make([]TraceEvent, 0, prefix+(count-tailStart))
	for i := uint64(0); i < prefix; i++ {
		kind, actor, goid, parent := seamTraceAt(i)
		w.Events = append(w.Events, TraceEvent{Index: i, Kind: kind, Actor: actor, Goid: goid, Parent: parent})
	}
	for i := tailStart; i < count; i++ {
		kind, actor, goid, parent := seamTraceAt(i)
		w.Events = append(w.Events, TraceEvent{Index: i, Kind: kind, Actor: actor, Goid: goid, Parent: parent})
	}
	n := seamTraceChecks()
	w.Checkpoints = make([]uint64, n)
	for i := uint64(0); i < n; i++ {
		w.Checkpoints[i] = seamTraceCheckAt(i)
	}
	return w
}

// SeamTraceEvents returns the window's events. The hash from SeamTraceStats
// covers every event, including ones this window does not retain.
func SeamTraceEvents() []TraceEvent { return SeamTraceWindow().Events }

func SeamTraceWrite(w io.Writer) (uint64, error) {
	window := SeamTraceWindow()
	events, _ := seamTraceStats()
	for i, ck := range window.Checkpoints {
		if _, err := fmt.Fprintf(w, "CK %d %d\n", (i+1)*TraceCheckStride, ck); err != nil {
			return uint64(i), err
		}
	}
	for _, e := range window.Events {
		if _, err := fmt.Fprintf(w, "EV %d kind=%d actor=%d goid=%d parent=%d\n",
			e.Index, e.Kind, e.Actor, e.Goid, e.Parent); err != nil {
			return e.Index, err
		}
	}
	return events, nil
}

// SeamTraceDump writes SeamTraceWrite to a new file at path.
func SeamTraceDump(path string) error {
	if !SeamPresent() {
		return fmt.Errorf("schedule trace requested but this binary carries no seam probe (build the overlay arm)")
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := SeamTraceWrite(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
