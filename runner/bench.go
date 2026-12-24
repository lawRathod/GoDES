package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/seam"
	"github.com/lawRathod/GoDES/seed"
	"math"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// State is what a check concluded.
type State uint8

const (
	// Pass: the evidence was available and the invariant held.
	Pass State = iota
	// Fail: the evidence was available and the invariant did not hold.
	Fail
	// Na: the evidence was not available. The check recuses itself.
	Na
)

func (s State) String() string {
	switch s {
	case Pass:
		return "PASS"
	case Fail:
		return "FAIL"
	default:
		return "NA"
	}
}

// Verdict is one check's conclusion, with the detail a reader needs to act on it.
type Verdict struct {
	Name   string
	State  State
	Detail string
}

// Env is the world the runner hands a bench: the run's seed, its clock, and -- when the build has one -- the simulated network.
type Env struct {
	Seed int64
	Net  *seam.Registry
	// Schedule is the run's fault schedule, shared by every plane. Nil when nothing is armed, so a
	// bench never has to ask whether faults are on: it has no fault code at all.
	Schedule *faults.Schedule
	RunDir   string

	// disk is the arm's simulated disk, made on the first Mount.
	disk *armDisk
}

// WithNode runs fn with the calling goroutine labelled name, so every goroutine
// fn starts belongs to that simulated node, directly or transitively. The label
// is identity only: it feeds no draw, scheduling or fault decision. The
// previous label is restored when fn returns, which keeps the harness and the
// node's own goroutines apart.
func WithNode(name string, fn func()) {
	prev := rtseam.SetNode(name)
	defer rtseam.SetNodeIndex(prev)
	fn()
}

// NodeOptions overrides the fixed identity a simulated node reports. The zero
// value keeps every default: the hostname is the node name, os/user.Current is
// godes (uid/gid 1000, home /home/godes), runtime.NumCPU is 4, /proc/meminfo
// reports 4 GiB, and time.Local is UTC. A zero UID, GID, NumCPU, MemBytes or
// ZoneOffset means the default.
type NodeOptions struct {
	Hostname string
	Username string
	UID      int
	GID      int
	Home     string
	NumCPU   int
	// MemBytes is the node's memory, reported as /proc/meminfo's MemTotal.
	MemBytes   int64
	Zone       string
	ZoneOffset time.Duration
}

func (o NodeOptions) identity() rtseam.NodeIdentity {
	return rtseam.NodeIdentity{
		Hostname:   o.Hostname,
		Username:   o.Username,
		UID:        o.UID,
		GID:        o.GID,
		Home:       o.Home,
		NumCPU:     o.NumCPU,
		MemBytes:   o.MemBytes,
		Zone:       o.Zone,
		ZoneOffset: o.ZoneOffset,
	}
}

// merge folds a later option into o. A zero field means "not set", so a later
// empty option cannot clear an earlier one.
func (o NodeOptions) merge(next NodeOptions) NodeOptions {
	if next.Hostname != "" {
		o.Hostname = next.Hostname
	}
	if next.Username != "" {
		o.Username = next.Username
	}
	if next.UID != 0 {
		o.UID = next.UID
	}
	if next.GID != 0 {
		o.GID = next.GID
	}
	if next.Home != "" {
		o.Home = next.Home
	}
	if next.NumCPU != 0 {
		o.NumCPU = next.NumCPU
	}
	if next.MemBytes != 0 {
		o.MemBytes = next.MemBytes
	}
	if next.Zone != "" {
		o.Zone = next.Zone
	}
	if next.ZoneOffset != 0 {
		o.ZoneOffset = next.ZoneOffset
	}
	return o
}

// WithNodeOptions is WithNode plus the identity the node reports. The identity
// is declared first, so every goroutine fn starts sees it.
func WithNodeOptions(name string, opts NodeOptions, fn func()) {
	prev := rtseam.SetNodeIndex(rtseam.DeclareNode(name, opts.identity()))
	defer rtseam.SetNodeIndex(prev)
	fn()
}

// Node is the bench-facing form of WithNode: a bench that has the run's Env
// starts a node's goroutines with env.Node("n1", fn), optionally declaring the
// identity they report with env.Node("n1", fn, NodeOptions{...}). A system that
// labels a service deep inside its own startup calls WithNode directly.
func (e Env) Node(name string, fn func(), opts ...NodeOptions) {
	if len(opts) == 0 {
		WithNode(name, fn)
		return
	}
	merged := opts[0]
	for _, next := range opts[1:] {
		merged = merged.merge(next)
	}
	WithNodeOptions(name, merged, fn)
}

// NodeConfig is what a simulated node reports to raw syscalls and what its
// goroutines see as their environment. Zero values keep the defaults: pid
// 1000+index, the other ids 1000, uname's nodename the node's name, and an
// empty environment.
type NodeConfig = rtseam.NodeConfig

// ConfigureNode declares name's identity and environment without entering it.
// It is the declaration half of NodeWith, for a bench that labels a service
// from inside the service's own startup.
func (e Env) ConfigureNode(name string, cfg NodeConfig) { rtseam.ConfigureNode(name, cfg) }

// NodeWith declares name's identity and environment, then runs fn with the
// calling goroutine labelled name and every goroutine fn starts labelled too.
// The host environment is never visible inside; cfg.Env is the node's whole
// environment.
func (e Env) NodeWith(name string, cfg NodeConfig, fn func()) {
	rtseam.ConfigureNode(name, cfg)
	WithNode(name, fn)
}

// Bench is one system under the runner's lifecycle.
type Bench[S any] struct {
	// Name labels the run in a budget abort and in the report line.
	Name string
	// TestName is the Go test that called Run, for a bench that is a user's
	// godes test rather than a TestBench. It is the test itself, including any
	// enclosing subtests but not the seed subtest, so the record can print and
	// replay a selector for it. Empty for a bench.
	TestName string
	Exp      string
	// Seeds are the runs. One seed is one world: it draws the config and the fault schedule.
	Seeds []int64
	// Budget is the wall-clock limit for one seed. A wedged bubble cannot advance virtual time, so
	// only a real timer ends it.
	Budget time.Duration
	Faults bool
	// Profile is the fault profile a caller chose in code: "quiet", "degraded",
	// "adversarial", "slowlink" or one of their @N narrowings. DSTFAULTS still
	// wins, because the command line owns the run. It replaces the Faults bool's
	// "adversarial or quiet" choice, so a bench or a godes test can name any
	// profile without an environment variable.
	Profile string
	// Sched selects the run-queue policy: "fifo" (the default), "seeded",
	// "lifo", "priority", "randprio:K" (the older randomized-priority policy)
	// or "pct:d" (real PCT with bug depth d). DSTSCHED overrides it for one
	// process, which is how `godes bench -sched` and a sweep cell choose a
	// policy without a new bench binary.
	Sched string
	// RandPrioLevels is randprio's K when Sched is the bare "randprio". It
	// must agree with a K spelled in Sched; randprio with no K is refused.
	RandPrioLevels int
	// PCTDepth is pct's d when Sched is the bare "pct"; PCTSteps is pct's
	// k-step budget. pct with no k anywhere is refused: a run never guesses.
	PCTDepth int
	PCTSteps int
	// NodePriority is the priority policy's table: node name -> class, higher
	// runs first, "" is the unlabelled harness, and an unnamed node is class
	// 0. Other policies ignore it.
	NodePriority        map[string]uint8
	FileCost            seam.FileCost
	RequiresNet         bool
	StreamDrop          bool
	OneBubblePerProcess bool
	Determinism         bool

	// NodeFaults are declared on top of the profile's faults. They may name a
	// node; NodeNames is the set of names a target may use, because the runner
	// installs the schedule before the bench's Build declares its nodes. A fault
	// that names an undeclared node fails here, not when the target goroutine
	// first runs.
	NodeFaults []faults.Fault
	NodeNames  []string
	// Env names the host environment variables this bench reads before Run,
	// for example TEMPORAL_PINS. The runner captures their values outside the
	// synctest bubble and records them in the row's inputs; replay restores
	// exactly those values, and a recorded empty value means "unset". A read
	// through runner.Getenv that is not declared here fails the run, so a
	// record cannot silently omit what selected its world. GODES_EXPERIMENT,
	// DSTWINDOW and the DST_* world-knob namespace are captured without a
	// declaration.
	Env []string
	// NodeControl returns how the runner stops and starts the nodes a
	// scheduled crash names, once the world is built. It is called after Build
	// and before Drive only when the schedule has a node fault; every node a
	// crash targets must have an entry with both callbacks, and a pause needs
	// none. The callbacks are the bench's own: Stop abandons the process after
	// the crash has cut its disk and transport, and Start brings a fresh one up
	// over the same mount and addresses.
	NodeControl func(S) map[string]NodeControl

	// Build is the ONE way this system comes up, inside the runner's bubble.
	Build func(t *testing.T, e Env) (S, error)
	// Drive is the ONE way the system is asked to do something: the bench's own verbs, called once
	// per run, after Build.
	Drive func(t *testing.T, s S) error
	Stop  func(t *testing.T, s S)
	// Checks are this bench's invariants, read while the system is still up.
	Checks func(s S) []Verdict
	// Describe names the world this seed drew, for the run's line. Nil prints the seed alone.
	Describe func(s S) string
	World    func(seed int64) any
	Details  func(s S) any
	// Samples is the bridge to the row's plot-shaped series. A bench with no time series
	// states why in SamplesNote instead; record check treats an unstated absence as a
	// malformed row.
	Samples func(s S) []Sample
	// SamplesNote is the row's top-level "samples" field when Samples is nil. It must start
	// with "n/a" and give the reason the world has no series to plot.
	SamplesNote string
	PushWindow  func(s S) RegimeWindow
	Tolerance   func(s S) RegimeTolerance
	Units       map[string]string
	Phases      func(s S) []Phase
	// Story names the series the viewer's compact panel should show, in order.
	// Empty keeps the generic offered/goodput/backlog/retries/p99 set.
	Story     []StoryLane
	Monitor   func(s S) string
	Deadlines func(s S) map[string]int
	Envelope  func(s S) string
	Script    func(s S) ([]Step, error)
	Horizon   time.Duration
	Settle    time.Duration
	// ExpectsStall says the world is meant to stop making progress (a
	// deliberate deadlock probe, for example). A detected wedge then records
	// a no_wedge verdict of NA instead of FAIL, and a deadlock before the
	// checks does not fail the test.
	ExpectsStall bool
	// OnRecord, when set, receives every arm's row after the arm finishes.
	// godes.Run uses it to keep a failing seed's record for its replay
	// command; the record is otherwise written only when DST_RECORD names a
	// root.
	OnRecord func(Record)
}

const defaultSettle = 5 * time.Millisecond

// armsEnv turns a bench into a listing of the arms the runner would run for
// the resolved profile. The sweep uses it to decide whether a cell is complete
// without running the cell again.
const armsEnv = "DSTARMS"

// Run drives one bench over its seeds and reports each run. It is the whole of a bench's entry
// point: a test function that calls it has no lifecycle left to get wrong.
func Run[S any](t *testing.T, b Bench[S]) {
	t.Helper()
	defer envReadsResume()
	if os.Getenv(pinsHelpEnv) != "" {
		if b.World == nil {
			t.Fatalf("runner: %s: declares no World, so it has no knobs to pin", b.Name)
		}
		seed := int64(1)
		if s := seedsOf(b); len(s) > 0 {
			seed = s[0]
		}
		fmt.Print(PinsHelp(b.Name, b.World(seed)))
		return
	}
	if os.Getenv(armsEnv) != "" {
		listArms(t, b)
		return
	}
	if spec := worldsSpec(); spec != "" {
		n, err := scanWorlds(b, spec, t.Logf)
		if err != nil {
			t.Fatalf("%v", err)
		}
		t.Logf("runner: %s: indexed %d seed(s) under %s=%s; nothing was run", b.Name, n, worldsEnv, spec)
		return
	}
	if budgetOf(b) <= 0 {
		t.Fatalf("runner: %s: a wall-clock budget is required (a wedged bubble cannot advance virtual time)", b.Name)
	}
	if b.Build == nil || b.Drive == nil {
		t.Fatalf("runner: %s: Build and Drive are required", b.Name)
	}
	for _, s := range seedsOf(b) {
		runSeed(t, b, s)
	}
}

// budgetOf is the wall-clock limit for one run: the bench's, overridable from OUTSIDE by DSTBUDGET (a Go duration string).
func budgetOf[S any](b Bench[S]) time.Duration {
	if v := os.Getenv("DSTBUDGET"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return b.Budget
}

// seedsOf is the bench's seeds, overridden wholesale by DSTSEED when it is set (one global
// run seed identifies a run on every leg).
func seedsOf[S any](b Bench[S]) []int64 {
	if g, ok := seed.Global(); ok {
		return []int64{g}
	}
	if len(b.Seeds) == 0 {
		return []int64{seed.Default(0)}
	}
	return b.Seeds
}

// listArms is the -arms listing: it resolves the profile and schedule exactly
// as runSeed does, then prints the arm names without building anything.
func listArms[S any](t *testing.T, b Bench[S]) {
	t.Helper()
	profile, err := profileFor(b)
	if err != nil {
		t.Fatalf("runner: %s: %v", b.Name, err)
	}
	runSeed := int64(1)
	if seeds := seedsOf(b); len(seeds) > 0 {
		runSeed = seeds[0]
	}
	sched, err := scheduleForRun(runSeed, profile, b.NodeFaults, b.NodeNames)
	if err != nil {
		t.Fatalf("runner: %s: fault schedule: %v", b.Name, err)
	}
	fmt.Printf("ARMS %s profile=%s arms=%s\n", b.Name, profile, strings.Join(expectedArms(b, sched), ","))
}

// expectedArms is the arm set runSeed will produce for this schedule. Keep it
// in step with Run: it is what a sweep trusts when it decides a cell is done.
func expectedArms[S any](b Bench[S], sched *faults.Schedule) []string {
	quiet := sched == nil
	if b.OneBubblePerProcess {
		if quiet {
			return []string{"quiet"}
		}
		return []string{"armed"}
	}
	arms := []string{"quiet"}
	if !quiet {
		arms = []string{"armed", "control"}
	}
	if b.Determinism {
		if ok, _ := determinismClaimable(); ok {
			if quiet {
				arms = append(arms, "quiet-again")
			} else {
				arms = append(arms, "control-again")
			}
		}
	}
	return arms
}

// profileFor resolves the fault profile: the environment wins, then the bench's flag, then quiet.
func splitProfile(name string) (base string, only int, err error) {
	base, only = name, -1
	i := strings.IndexByte(name, '@')
	if i < 0 {
		return base, only, nil
	}
	n, convErr := strconv.Atoi(name[i+1:])
	if convErr != nil {
		return "", 0, fmt.Errorf("fault index in %q is not a number", name)
	}
	return name[:i], n, nil
}

func profileFor[S any](b Bench[S]) (string, error) {
	switch v := os.Getenv("DSTFAULTS"); v {
	case "":
		if b.Profile != "" {
			return b.Profile, nil
		}
		if b.Faults {
			return faults.ProfileAdversarial, nil
		}
		return faults.ProfileQuiet, nil
	case "1", "on", "true", "yes":
		return faults.ProfileAdversarial, nil
	case "0", "off", "false", "no":
		return faults.ProfileQuiet, nil
	default:
		base, _, err := splitProfile(v)
		if err != nil {
			return "", err
		}
		if _, ok := faults.Profile(base); !ok {
			return "", fmt.Errorf("unknown fault profile %q: have %v", base, faults.Profiles())
		}
		// The caller's own spelling is kept, suffix and all: the record then says that this run was
		// narrowed, and to what.
		return v, nil
	}
}

// profileArmsFaults reports whether a profile name -- or one of the on/off spellings a caller may pass instead -- asks for any fault at all.
func profileArmsFaults(name string) bool {
	switch name {
	case "", "0", "off", "false", "no", "none", faults.ProfileQuiet:
		return false
	}
	base, _, err := splitProfile(name)
	if err != nil {
		return true
	}
	fs, ok := faults.Profile(base)
	if !ok {
		// An unknown name is an error the caller must see, never a quiet run: it is a misspelling, and
		// treating it as "no faults" would hide it.
		return true
	}
	return len(fs) > 0
}

// runSeed runs one seed's world, as one or more ARMS.
func runSeed[S any](t *testing.T, b Bench[S], runSeed int64) {
	t.Helper()

	profile, err := profileFor(b)
	if err != nil {
		t.Fatalf("runner: %s: %v", b.Name, err)
	}
	sched, err := scheduleForRun(runSeed, profile, b.NodeFaults, b.NodeNames)
	if err != nil {
		t.Fatalf("runner: %s: fault schedule: %v", b.Name, err)
	}
	if err := applySchedPolicy(b); err != nil {
		t.Fatalf("runner: %s: %v", b.Name, err)
	}
	if err := applyCPUModel(); err != nil {
		t.Fatalf("runner: %s: %v", b.Name, err)
	}

	recordOut := func(r Record) {
		emit(t, r)
		if b.OnRecord != nil {
			b.OnRecord(r)
		}
	}

	if sched == nil {
		first := runArm(t, b, runSeed, profile, "quiet", nil, RegimeWindow{})
		recordOut(first)
		if b.OneBubblePerProcess {
			t.Logf("runner: %s@seed%d: one arm per process -- this target keeps process-global state that "+
				"adopts the first bubble, so the pair and the determinism check are taken across runs and "+
				"joined on (bench, seed)", b.Name, runSeed)
			return
		}
		if b.Determinism {
			if ok, why := determinismClaimable(); !ok {
				t.Logf("runner: %s@seed%d: determinism not claimed -- %s. The seam is what makes a run "+
					"reproducible, so without it this is an assertion rather than a check", b.Name, runSeed, why)
				return
			}
			again := runArm(t, b, runSeed, profile, "quiet-again", nil, RegimeWindow{})
			recordOut(again)
			if again.Fingerprint != first.Fingerprint {
				t.Errorf("runner: %s@seed%d: the instrument is not deterministic -- two identical runs "+
					"produced different evidence (%s vs %s). Every other row of this sweep is void until "+
					"that is fixed", b.Name, runSeed, first.Fingerprint, again.Fingerprint)
			}
		}
		return
	}

	if b.OneBubblePerProcess {
		// Only the armed arm: the control is another run of the same seed with no profile, and the join
		// is the analysis's. Running both here would be a second bubble in this process.
		recordOut(runArm(t, b, runSeed, profile, "armed", sched, RegimeWindow{}))
		t.Logf("runner: %s@seed%d: one arm per process -- the control is a separate run of this seed "+
			"with DSTFAULTS=quiet, joined on (bench, seed)", b.Name, runSeed)
		return
	}
	armed := runArm(t, b, runSeed, profile, "armed", sched, RegimeWindow{})
	episode := RegimeWindowOf(sched)
	control := runArm(t, b, runSeed, profile, "control", nil, episode)
	if armed.Regime != nil && control.Regime != nil {
		diff := RegimeDiffOf(*armed.Regime, *control.Regime)
		t.Logf("%s@seed%d: %s", b.Name, runSeed, diff.Line())
	}
	armed.FingerprintControl = control.Fingerprint
	recordOut(armed)
	recordOut(control)

	if armed.Fingerprint == control.Fingerprint {
		t.Logf("runner: %s@seed%d: the fault fired %d time(s) and the evidence is identical to the "+
			"control; this cell cannot witness the fault", b.Name, runSeed, armed.Faults.Fired)
	}

	if b.Determinism {
		if ok, why := determinismClaimable(); !ok {
			t.Logf("runner: %s@seed%d: determinism not claimed -- %s", b.Name, runSeed, why)
			return
		}
		again := runArm(t, b, runSeed, profile, "control-again", nil, episode)
		recordOut(again)
		if again.Fingerprint != control.Fingerprint {
			t.Errorf("runner: %s@seed%d: the instrument is not deterministic -- two identical runs "+
				"produced different evidence (%s vs %s). Every other row of this sweep is void until "+
				"that is fixed", b.Name, runSeed, control.Fingerprint, again.Fingerprint)
		}
	}
}

// applySchedPolicy resolves and installs the run-queue policy for this process.
// DSTSCHED is the override a probe or `godes bench -sched` uses; otherwise the
// bench's own declaration applies; otherwise fifo. A non-fifo policy needs the
// runtime seam, so a stock build fails instead of pretending to honour it.
func applySchedPolicy[S any](b Bench[S]) error {
	spec, err := schedSpecOf(b)
	if err != nil {
		return err
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	if !rtseam.SetSched(spec) && spec.Policy != rtseam.SchedFIFO {
		return fmt.Errorf("scheduler policy %s needs the runtime seam: run with -tags dstseam and the overlay", spec)
	}
	return nil
}

// schedSpecOf is applySchedPolicy's resolution without the install. A bench's
// bare "randprio" takes K from RandPrioLevels, and a bare "pct" takes d from
// PCTDepth. pct's k comes from DSTPCTSTEPS (the -pct-steps flag), falling back
// to PCTSteps for a bench's own declaration; it is never guessed.
func schedSpecOf[S any](b Bench[S]) (rtseam.SchedSpec, error) {
	if b.RandPrioLevels < 0 || b.PCTDepth < 0 || b.PCTSteps < 0 || b.PCTSteps > int(rtseam.MaxPCTSteps) {
		return rtseam.SchedSpec{}, fmt.Errorf("RandPrioLevels/PCTDepth/PCTSteps are out of range")
	}
	if v := os.Getenv("DSTSCHED"); v != "" {
		spec, err := rtseam.ParseSched(v)
		if err != nil {
			return spec, err
		}
		if spec.Policy == rtseam.SchedPCT {
			steps, err := pctStepsFromEnv()
			if err != nil {
				return spec, err
			}
			if steps == 0 {
				return spec, fmt.Errorf("scheduler policy pct:%d needs a step budget: pass -pct-steps N (DSTPCTSTEPS); the old pct:K policy is now randprio:K", spec.Depth)
			}
			spec.Steps = steps
		}
		return spec, spec.Validate()
	}
	name := b.Sched
	if name == "" {
		if b.RandPrioLevels != 0 || b.PCTDepth != 0 || b.PCTSteps != 0 {
			return rtseam.SchedSpec{}, fmt.Errorf("RandPrioLevels/PCTDepth/PCTSteps are set but Sched is empty")
		}
		return rtseam.SchedSpec{Policy: rtseam.SchedFIFO}, nil
	}
	if name == "randprio" && b.RandPrioLevels != 0 {
		name = fmt.Sprintf("randprio:%d", b.RandPrioLevels)
	}
	if name == "pct" && b.PCTDepth != 0 {
		name = fmt.Sprintf("pct:%d", b.PCTDepth)
	}
	spec, err := rtseam.ParseSched(name)
	if err != nil {
		return spec, err
	}
	switch spec.Policy {
	case rtseam.SchedRandPrio:
		if b.RandPrioLevels != 0 && int(spec.K) != b.RandPrioLevels {
			return spec, fmt.Errorf("RandPrioLevels=%d disagrees with Sched=%q", b.RandPrioLevels, b.Sched)
		}
		if b.PCTDepth != 0 || b.PCTSteps != 0 {
			return spec, fmt.Errorf("PCTDepth/PCTSteps are set but Sched is randprio, not pct")
		}
	case rtseam.SchedPCT:
		if b.PCTDepth != 0 && int(spec.Depth) != b.PCTDepth {
			return spec, fmt.Errorf("PCTDepth=%d disagrees with Sched=%q", b.PCTDepth, b.Sched)
		}
		steps, err := pctStepsFromEnv()
		if err != nil {
			return spec, err
		}
		if steps == 0 {
			steps = uint32(b.PCTSteps)
		}
		if steps == 0 {
			return spec, fmt.Errorf("scheduler policy pct:%d needs PCTSteps or the -pct-steps flag: a run never guesses k (the old pct:K policy is now randprio:K)", spec.Depth)
		}
		spec.Steps = steps
	default:
		if b.RandPrioLevels != 0 || b.PCTDepth != 0 || b.PCTSteps != 0 {
			return spec, fmt.Errorf("RandPrioLevels/PCTDepth/PCTSteps are set but Sched is %q", b.Sched)
		}
	}
	return spec, spec.Validate()
}

// pctStepsFromEnv reads DSTPCTSTEPS, the -pct-steps flag's environment form.
// An empty value is 0 (unknown); a malformed one is an error, never a guess.
func pctStepsFromEnv() (uint32, error) {
	v := os.Getenv("DSTPCTSTEPS")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(v, 10, 31)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("DSTPCTSTEPS=%q: want a step budget in 1..%d", v, rtseam.MaxPCTSteps)
	}
	return uint32(n), nil
}

// determinismClaimable reports whether this build can even make the claim.
func determinismClaimable() (bool, string) {
	present, active := rtseam.SeamState()
	switch {
	case !present:
		return false, "this build carries no runtime seam (needs -tags dstseam and the overlay)"
	case !active:
		return false, "the runtime seam is off (DSTSEED=0: stock-behaving scheduling, no seed)"
	}
	return true, ""
}

// scheduleFor builds the run's fault schedule from the profile, or nil when the profile declares nothing.
func doseOf() (float64, error) {
	v := os.Getenv("DSTDOSE")
	if v == "" {
		return 1, nil
	}
	d, err := strconv.ParseFloat(v, 64)
	if err != nil || d <= 0 || math.IsInf(d, 0) || math.IsNaN(d) {
		return 0, fmt.Errorf("DSTDOSE=%q: want a positive finite multiplier (1 is the profile as declared)", v)
	}
	return d, nil
}

func scaleMagnitudes(fs []faults.Fault, d float64) ([]faults.Fault, error) {
	out := make([]faults.Fault, len(fs))
	copy(out, fs)
	scaled := 0
	for i := range out {
		if out[i].Scale != 0 {
			next := uint64(math.Round(1000 + (float64(out[i].Scale)-1000)*d))
			if next == 0 || next == 1000 {
				return nil, fmt.Errorf("DSTDOSE=%.3g drives the scale of fault %d to %d permille, which injects nothing", d, i, next)
			}
			out[i].Scale, scaled = next, scaled+1
		}
		if out[i].Offset != 0 {
			next := time.Duration(math.Round(float64(out[i].Offset/time.Millisecond)*d)) * time.Millisecond
			if next == 0 {
				return nil, fmt.Errorf("DSTDOSE=%.3g rounds the offset of fault %d to zero", d, i)
			}
			out[i].Offset, scaled = next, scaled+1
		}
	}
	if scaled == 0 {
		return nil, fmt.Errorf("DSTDOSE=%.3g: no armed fault carries a magnitude, so the dose would inject nothing", d)
	}
	return out, nil
}

// applyOverrides applies DSTDOSE, DSTANCHOR, DSTRATE and DSTWINDOW, refusing every form that would change
// nothing. It is called BEFORE the empty-schedule check on purpose: see the comment at the call site.
func applyOverrides(fs []faults.Fault) ([]faults.Fault, error) {
	d, err := doseOf()
	if err != nil {
		return nil, err
	}
	if d != 1 {
		if len(fs) == 0 {
			return nil, fmt.Errorf("DSTDOSE=%.3g: nothing is armed, so the dose would inject nothing", d)
		}
		if fs, err = scaleMagnitudes(fs, d); err != nil {
			return nil, err
		}
	}
	if mark := os.Getenv("DSTANCHOR"); mark != "" {
		if mark != "drive" {
			return nil, fmt.Errorf("DSTANCHOR=%q: want \"drive\", the only mark this runner makes", mark)
		}
		applied, skipped := 0, 0
		for i := range fs {
			if fs[i].Anchor == "" && (fs[i].Start != 0 || fs[i].End != 0) {
				if fs[i].Site.IsMachine() {
					skipped++
					continue
				}
				fs[i].Anchor = mark
				applied++
			}
		}
		if applied == 0 && skipped == 0 {
			return nil, fmt.Errorf("DSTANCHOR=%q: nothing armed carries a window, so anchoring would change nothing", mark)
		}
	}
	if r := os.Getenv("DSTRATE"); r != "" {
		permille, err := strconv.Atoi(strings.TrimSpace(r))
		if err != nil || permille <= 0 || permille > 1000 {
			return nil, fmt.Errorf("DSTRATE=%q: want a rate in permille, 1..1000 (1000 delays/drops every event)", r)
		}
		applied := 0
		for i := range fs {
			// Reset and bandwidth have no event share to override: their one
			// firing is the connection's or the wire's, not a sampled subset.
			if fs[i].Rate != 0 && fs[i].Kind != faults.Reset && fs[i].Kind != faults.Bandwidth {
				fs[i].Rate = uint64(permille)
				applied++
			}
		}
		if applied == 0 {
			return nil, fmt.Errorf("DSTRATE=%q: nothing armed carries a rate, so the override would change nothing", r)
		}
	}
	if w := os.Getenv("DSTWINDOW"); w != "" {
		parts := strings.Split(w, ",")
		if len(parts) != 2 {
			return nil, fmt.Errorf("DSTWINDOW=%q: want start,end in milliseconds", w)
		}
		start, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		end, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || start < 0 || (end != 0 && end <= start) {
			return nil, fmt.Errorf("DSTWINDOW=%q: want start,end in milliseconds with 0 <= start and end == 0 (open-ended) or end > start", w)
		}
		applied := 0
		for i := range fs {
			if fs[i].Start != 0 || fs[i].End != 0 {
				fs[i].Start, fs[i].End = time.Duration(start)*time.Millisecond, time.Duration(end)*time.Millisecond
				applied++
			}
		}
		if applied == 0 {
			return nil, fmt.Errorf("DSTWINDOW=%q: nothing armed carries a window, so the override would change nothing", w)
		}
	}
	return fs, nil
}

// resolvedFaultsEnv carries a record's resolved schedule into a replay. It is
// the record's fault list, not a profile name: replay must not re-derive the
// schedule from a profile whose definition could differ.
const resolvedFaultsEnv = "DSTFAULTS_RESOLVED"

// scheduleForRun is scheduleFor with the replay override: when the
// environment names a resolved schedule, that schedule is built verbatim
// (targets included) instead of resolving the profile and its overrides.
func scheduleForRun(runSeed int64, name string, extra []faults.Fault, nodes []string) (*faults.Schedule, error) {
	raw := os.Getenv(resolvedFaultsEnv)
	if raw == "" {
		return scheduleFor(runSeed, name, extra, nodes)
	}
	var in []FaultInput
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, fmt.Errorf("%s: %w", resolvedFaultsEnv, err)
	}
	if len(in) == 0 {
		return nil, nil
	}
	names := append([]string(nil), nodes...)
	fs := make([]faults.Fault, 0, len(in))
	for i, row := range in {
		f, err := row.Fault()
		if err != nil {
			return nil, fmt.Errorf("%s: fault %d: %w", resolvedFaultsEnv, i, err)
		}
		fs = append(fs, f)
		names = append(names, f.Node, f.Peer)
	}
	s, err := faults.NewFor(uint64(runSeed), 0, names, fs...)
	if err != nil {
		return nil, fmt.Errorf("runner: %s: %w", resolvedFaultsEnv, err)
	}
	if err := validateDiskFaults(s); err != nil {
		return nil, err
	}
	return s, nil
}

func scheduleFor(runSeed int64, name string, extra []faults.Fault, nodes []string) (*faults.Schedule, error) {
	profile, only, err := splitProfile(name)
	if err != nil {
		return nil, err
	}
	fs, ok := faults.Profile(profile)
	if !ok {
		return nil, fmt.Errorf("unknown fault profile %q: have %v", profile, faults.Profiles())
	}
	if only >= 0 {
		if only >= len(fs) {
			return nil, fmt.Errorf("%s declares %d fault(s), so @%d is out of range", profile, len(fs), only)
		}
		// One fault, armed alone: the narrowing the sweep's firings are for.
		fs = fs[only : only+1]
	}
	fs = append(fs, extra...)
	fs, err = applyOverrides(fs)
	if err != nil {
		return nil, err
	}
	if len(fs) == 0 {
		return nil, nil
	}
	s, err := faults.NewFor(uint64(runSeed), 0, nodes, fs...)
	if err != nil {
		return nil, err
	}
	if err := validateDiskFaults(s); err != nil {
		return nil, err
	}
	return s, nil
}

// runArm is ONE run: the planes are installed from the arm's schedule, and the bench's functions are called in order inside one bubble.
func runArm[S any](t *testing.T, b Bench[S], runSeed int64, profile, arm string,
	sched *faults.Schedule, episode RegimeWindow) Record {
	t.Helper()

	// Snapshot the host environment and resolve the build identity before the
	// bubble: inside it os.Getenv is the node's environment, so a row written
	// there would otherwise lose its tags, overlay, dirty flag, root and x/sys
	// version. The identity is file reads only, so it adds no goroutines whose
	// ids the trace would then shift.
	host := captureHostEnv()
	id := host.identity()

	// Node labels belong to the run that declares them. The table is
	// process-wide (the runtime's identity is), so start each arm's record
	// from an empty one.
	rtseam.ResetNodes()
	// pct's step counter, change points and priorities belong to one arm. A
	// second arm in this process must start the same world as the first.
	rtseam.ResetSched()
	// The priority table is by node name, so it is declared again for every
	// arm and binds each node as the arm registers it.
	if len(b.NodePriority) > 0 {
		rtseam.SetNodePriorities(b.NodePriority)
	}
	// The CPU ledger is per arm too: busy is what THIS arm's nodes were charged.
	rtseam.ResetCPU()

	// The disk charge is per arm as well: the bench's model, with the runner's exponential
	// fsync latency replacing the fsync component when vfs.fsync_mean_ms is set. Off by
	// default, so a run that does not pin it installs exactly the model the bench declared.
	fileCost, err := fileCostFor(b.FileCost, runSeed)
	if err != nil {
		t.Fatalf("runner: %s: %v", b.Name, err)
	}

	var runStart time.Time
	// cpuSpan is the virtual span the CPU ledger covers: the bubble's start to
	// the end of this arm's teardown.
	var cpuSpan time.Duration
	var (
		reg    *seam.Registry
		ok     bool
		netObs *netObserver
	)
	if b.RequiresNet {
		netObs = newNetObserver(func() int64 { return time.Since(runStart).Milliseconds() })
		reg, ok = seam.Install(seam.Config{
			Observer:   netObs,
			FileCost:   fileCost,
			Schedule:   sched,
			StreamDrop: b.StreamDrop,
			Seed:       uint64(runSeed),
			Clock: func() time.Duration {
				return max(time.Since(runStart), 0)
			},
		})
		if !ok {
			t.Skipf("runner: %s: no net seam in this build: run with -tags dstnet and the overlay", b.Name)
		}
		if fileCost != nil {
			// A declared cost that cannot be charged is indistinguishable from a zero cost in the
			// record, so refuse the run rather than measure nothing.
			if !reg.SetFileCost(fileCost) {
				t.Skipf("runner: %s: declares a FileCost but this build has no io seam: "+
					"run with -tags dstseam and the overlay", b.Name)
			}
			reg.ResetFileIO()
		}
	}

	var (
		sys       S
		built     bool
		verdicts  []Verdict
		details   any
		deadlines map[string]int
		wedge     *Wedge
		// teardownLeaks is the same block when the body returned and only
		// idle goroutines remained. It is recorded under its own key and
		// judged by no_teardown_leak, never no_wedge.
		teardownLeaks *Wedge
		envelope      string
		desc          string
		setupErr      error
		regime        *Regime
		monitor       string
		samples       []Sample
		driveMarkMs   int64
	)
	label := fmt.Sprintf("%s@seed%d", b.Name, runSeed)

	wallStart := time.Now()
	runDir := ""
	if root := host.get("DST_RECORD"); root != "" {
		var err error
		if runDir, err = newRunDir(root, b.Name, expOf(b, profile), runSeed, wallStart); err != nil {
			t.Fatalf("runner: %s: %v", label, err)
		}
	}
	renv, err := captureRunEnv(b)
	if err != nil {
		t.Fatalf("%v", err)
	}
	// The replay description is resolved here, before the bubble, so a run
	// that fails before its checks still leaves a row replay can rerun.
	inputsTpl := inputsOf(b, runSeed, arm, profile, sched, nil, renv)
	var (
		recTrace  TraceRecord
		recWindow rtseam.TraceWindow
	)
	disk := newArmDisk(sched, func() time.Duration { return max(time.Since(runStart), 0) })
	// The Antithesis SDK's output descriptor, when the test links the SDK. Found before the
	// bubble; its writes land in the capture with the bubble time and the writing node.
	var ip sinker
	if disk.ip != nil {
		ip = disk.ip
	}
	sdk, err := attachSDK(ip, host.get(AntithesisOutputEnv), func() int64 {
		if runStart.IsZero() {
			return 0
		}
		return time.Since(runStart).Milliseconds()
	})
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	phase := &atomic.Value{}
	// A seam build captures the deadlock kind in the wedge table; a stock build
	// (and every runner test) learns it from the recovered panic so the same
	// teardown-leak judgment works without the overlay.
	var deadlockMainExited bool
	opts := Options{
		phase:              phase,
		startedAt:          wallStart,
		deadlockMainExited: &deadlockMainExited,
		Name:               label,
		BenchName:          b.Name,
		BenchExp:           b.Exp,
		BenchSeed:          runSeed,
		BenchArm:           arm,
		BenchProfile:       profile,
		BenchArmed:         armedOf(sched),
		RunDir:             runDir,
		Budget:             budgetOf(b),
		Schedule:           sched,
		Episode:            episode,
		Pinned:             renv.pinNames,
		host:               host,
		buildID:            &id,
		inputs:             inputsTpl,
		env:                renv.env,
		ExpectsStall:       b.ExpectsStall,
		// A nil schedule here is the runner's own decision that this arm is fault-free (the control, or a
		// quiet cell), so Drive must not go behind it and read DSTFAULTS. See Options.Unfaulted.
		Unfaulted: sched == nil,
		Report: func() string {
			if !built || b.Describe == nil {
				return ""
			}
			return b.Describe(sys)
		},
		OnEvidence: func(tr TraceRecord, window rtseam.TraceWindow) {
			recTrace, recWindow = tr, window
		},
		OnFail: func() {
			row := abortRecord(b, runSeed, arm, profile, sched, runDir, id, inputsTpl, renv, recTrace, recWindow)
			if b.OnRecord != nil {
				b.OnRecord(row)
			}
			// A drive error already wrote the specific run-failed row, with
			// the error the run returned and its checks. The generic abort row
			// must not overwrite it: "the run's test assertions failed" is
			// less than the truth.
			if failureRowsWritten[rowKey(row)] {
				return
			}
			if row.RunDir != "" {
				if err := writeRecordFile(row.RunDir, row); err != nil {
					fmt.Fprintf(os.Stderr, "runner: %s: %v\n", label, err)
				}
			}
		},
	}
	wedged := Drive(t, opts, func(bt *testing.T) error {
		if runStart.IsZero() {
			runStart = time.Now()
		}

		var runErr error
		if b.World != nil {
			if perr := VerifyPins(b.World(runSeed)); perr != nil {
				bt.Fatalf("%v", perr)
			}
		}
		opts.setPhase("build")
		env := Env{Seed: runSeed, Net: reg, Schedule: sched, RunDir: runDir, disk: disk}
		s, err := b.Build(bt, env)
		switch {
		case err != nil:
			setupErr = err
		default:
			sys, built = s, true
			var director *nodeDirector
			if setupErr == nil && hasNodeFaults(sched) {
				var derr error
				director, derr = startNodeDirector(env, sched, func() map[string]NodeControl {
					if b.NodeControl == nil {
						return nil
					}
					return b.NodeControl(sys)
				}, runStart)
				if derr != nil {
					setupErr = derr
				}
			}
			if b.Script != nil && setupErr == nil {
				steps, serr := b.Script(sys)
				if serr != nil {
					setupErr = serr
				} else if d, derr := NewDirector(steps); derr != nil {
					setupErr = derr
				} else {
					d.Start()
					defer d.Stop()
				}
			}
			if b.Describe != nil {
				desc = b.Describe(sys)
			}
			if setupErr == nil {
				opts.setPhase("drive")
				driveMarkMs = time.Since(runStart).Milliseconds()
				if sched != nil {
					sched.Mark("drive", time.Duration(driveMarkMs)*time.Millisecond)
				}
				if err := b.Drive(bt, sys); err != nil {
					runErr = fmt.Errorf("drive: %w", err)
				}
				if derr := director.Err(); derr != nil && runErr == nil {
					runErr = fmt.Errorf("node fault: %w", derr)
				}
				{
					opts.setPhase("checks")
					if b.Describe != nil {
						desc = b.Describe(sys)
					}
					if b.Checks != nil {
						verdicts = b.Checks(sys)
					}
					if v := doseVerdict(sched, b.RequiresNet, driveMarkMs); v != nil {
						verdicts = append(verdicts, *v)
					}
					verdicts = append(verdicts, *pctChangePointVerdict())
					if b.Details != nil {
						details = b.Details(sys)
					}
					if b.Envelope != nil {
						envelope = b.Envelope(sys)
					}
					if b.Deadlines != nil {
						deadlines = b.Deadlines(sys)
					}
					if b.Monitor != nil {
						monitor = b.Monitor(sys)
					}
					if b.Samples != nil {
						samples = b.Samples(sys)
						window := episodeWindow(episode, sched)
						if b.PushWindow != nil {
							window = b.PushWindow(sys)
						}
						policy := DefaultRegimePolicy()
						if b.Tolerance != nil {
							policy.Tolerance = b.Tolerance(sys)
						}
						summary := SummarizeRegimeWith(samples, window, policy)
						regime = &summary
					}
				}
				if runErr != nil {
					emitRunFailure(opts, runErr, desc, verdicts, details, envelope, regime)
				}
			}
			// Stop runs even when Drive failed: a half-driven world is still a live world.
			opts.setPhase("stop")
			if director != nil {
				if derr := director.Err(); derr != nil && runErr == nil {
					runErr = fmt.Errorf("node fault: %w", derr)
				}
				director.Close()
			}
			if b.Stop != nil {
				b.Stop(bt, sys)
			}
		}

		settle := b.Settle
		if settle == 0 {
			settle = defaultSettle
		}
		opts.setPhase("settle")
		time.Sleep(settle)

		if ok {
			opts.setPhase("teardown")
			reg.Uninstall()
			_ = reg.Close()
		}
		cpuSpan = time.Since(runStart)
		return runErr
	})

	if v := strictSyscallVerdict(); v != nil {
		verdicts = append(verdicts, *v)
	}
	if v := pointerOverflowVerdict(); v != nil {
		verdicts = append(verdicts, *v)
	}
	sdkRec := sdk.record(sdkNodeName)
	verdicts = append(verdicts, propertyVerdicts(sdkRec)...)
	vfsRec, vfsErr := disk.close()
	if vfsErr != nil {
		t.Errorf("runner: %s: removing the simulated disk: %v", label, vfsErr)
	}
	if fs := vfsFaultsOf(sched); len(fs) > 0 && (vfsRec == nil || len(vfsRec.Mounts) == 0) {
		t.Fatalf("runner: %s: the schedule declares %v, which act only on a mounted disk, "+
			"but this bench mounted none: call Env.Mount(node) before using files", label, fs)
	}

	outcome := "ran"
	switch {
	case wedged:
		checksRan := len(verdicts) > 0
		w := WedgeAtDeadlock()
		if w == nil && deadlockMainExited {
			w = teardownFallback("deadlock")
		} else if w == nil {
			w = wedgeFallback("deadlock")
		}
		if w.Reason == "teardown" {
			// The body returned: the bench finished its drive, checks and stop.
			// Leftovers now are idle process-lifetime goroutines in a
			// dependency, not a run that stopped making progress. Keep the
			// per-goroutine evidence, but under teardown_leaks and with its own
			// NA verdict, so no_wedge does not fail a finished run.
			teardownLeaks = w
			verdicts = append(verdicts, teardownVerdicts(w)...)
			t.Logf("runner: %s: the world finished; %s is a teardown leak, not a wedge",
				label, wedgeSummary(w))
		} else {
			wedge = w
			verdicts = append(verdicts, deadlockVerdicts(wedge, b.ExpectsStall)...)
			if checksRan {
				summary := wedgeSummary(wedge)
				if netObs != nil {
					if worst := netObs.MaxLatencyMs(); worst > 0 {
						summary += fmt.Sprintf(" (worst applied delivery latency %dms)", worst)
					}
				}
				t.Logf("runner: %s: checks completed, but the world did not quiesce: %s", label, summary)
			} else {
				outcome = "wedged"
				if b.ExpectsStall {
					t.Logf("runner: %s: the bubble deadlocked as declared: %s", label, wedgeSummary(wedge))
				} else {
					t.Errorf("runner: %s: the bubble deadlocked before any check could run: %s", label, wedgeSummary(wedge))
				}
			}
		}
	case setupErr != nil:
		outcome = "setup-failed"
	}

	r := recordOf(b, runSeed, arm, profile, outcome, desc, details, deadlines, wedge, teardownLeaks, envelope, sched,
		verdicts, regime, time.Since(wallStart), renv)
	r.Inputs = inputsOf(b, runSeed, arm, profile, sched, r.Nodes, renv)
	if r.Inputs != nil {
		// inputsOf resolves the launch from the live process. The second call
		// runs after the bubble, where os.Environ is the node's environment,
		// so keep the vector the first call captured before the bubble.
		if inputsTpl != nil {
			r.Inputs.Launch = inputsTpl.Launch
			r.Inputs.Binary = inputsTpl.Binary
		}
		r.Inputs.Trace, r.traceWindow = recTrace, recWindow
		if r.Inputs.Trace.Hash == "" {
			r.Inputs.Trace, r.traceWindow = traceSnapshot()
		}
	}
	r.Series = seriesOf(samples, b.Units)
	r.Samples = b.SamplesNote
	r.CPU = cpuBlock(cpuSpan.Milliseconds())
	r.VFS = vfsRec
	// The run's phases: the armed fault windows (the runner's, from the schedule) plus whatever the bench
	// marked. Read only when the system came up -- a bench's phases are a function of its build.
	var declared []Phase
	if setupErr == nil && b.Phases != nil {
		declared = b.Phases(sys)
	}
	r.Phases = phasesOf(sched, append(declared, setupPhase(sdkRec)...))
	r.Antithesis = sdkRec
	// The row lands in the directory the run created before Build, and carries the run's own start as its
	// `at`: the two then name the same instant, and the directory a reader opens is the one the row says.
	r.RunDir = runDir
	if r.At == "" {
		r.At = wallStart.UTC().Format(time.RFC3339)
	}
	if netObs != nil {
		var bypasses []string
		if reg != nil {
			bypasses = reg.Bypasses()
		}
		r.Network = netObs.Snapshot(bypasses)
	}
	if reg != nil && fileCost != nil {
		fio := reg.FileIOStats()
		r.Faults.Machine.FileIO = &fio
	}
	// The timeline is assembled from finished evidence, after the bubble: it
	// adds no goroutine, timer or sample point inside the run, so the trace and
	// fingerprint are unchanged. The file is written beside record.json.
	ledger, _ := rtseam.CPUSnapshot()
	goroutines, _ := rtseam.GoroutineSnapshot()
	if tl, err := buildTimeline(r, netObs, disk, ledger, goroutines); err != nil {
		t.Errorf("runner: %s: %v", label, err)
	} else {
		r.timeline = tl
	}
	report(t, label, arm, profile, sched, desc, setupErr, b.RequiresNet, verdicts)
	// The regime line, printed whether or not anything moved: a sweep reads it, and a run that did not
	// feed the channel prints nothing at all rather than a line that would read as a quiet state.
	if regime != nil {
		t.Log(regime.Line(monitor))
	}
	return r
}

// report is the run's line: the world the seed drew, what the checks concluded, and whether the faults did anything at all.
func report(t *testing.T, label, arm, profile string, sched *faults.Schedule, desc string, setupErr error, netPlane bool, verdicts []Verdict) {
	t.Helper()
	quiet := sched == nil
	pass, fail, na := tally(verdicts)
	line := fmt.Sprintf("BENCH %s arm=%s profile=%s checks=pass:%d fail:%d na:%d", label, arm, profile, pass, fail, na)
	if setupErr != nil {
		line += fmt.Sprintf(" setup=failed detail=%q", setupErr)
	}
	if desc != "" {
		line += " " + desc
	}
	if sched != nil {
		line += fmt.Sprintf(" net=%s", planeToken(netPlane))
		if _, c := coverageOf(sched, netPlane); c != "" {
			line += " " + c
		}
	}
	t.Log(line)

	if setupErr != nil {
		if quiet {
			t.Errorf("SETUP %s failed and nothing was armed: %v", label, setupErr)
		} else {
			t.Logf("SETUP %s failed under an armed profile: %v", label, setupErr)
		}
		return
	}

	for _, v := range verdicts {
		switch v.State {
		case Pass:
		case Fail:
			// An SDK assertion is the test's own assertion, so it fails an armed arm too; a
			// bench's check under faults is a finding the cell reports.
			if quiet || strings.HasPrefix(v.Name, propertyCheckPrefix) {
				t.Errorf("CHECK %s %s %s %s", label, v.Name, v.State, v.Detail)
			} else {
				t.Logf("CHECK %s %s %s %s", label, v.Name, v.State, v.Detail)
			}
		default:
			t.Logf("CHECK %s %s %s %s", label, v.Name, v.State, v.Detail)
		}
	}
}

// planeToken names whether the transport plane exists in this run.
func planeToken(installed bool) string {
	if installed {
		return "on"
	}
	return "absent"
}

// tally counts the verdicts by state.
func tally(vs []Verdict) (pass, fail, na int) {
	for _, v := range vs {
		switch v.State {
		case Pass:
			pass++
		case Fail:
			fail++
		default:
			na++
		}
	}
	return pass, fail, na
}

func expOf[S any](b Bench[S], profile string) string {
	if b.Exp != "" {
		return b.Exp
	}
	return profile
}

func recordOf[S any](b Bench[S], seed int64, arm, profile, outcome, desc string, details any,
	deadlines map[string]int, wedge, teardownLeaks *Wedge, envelope string, sched *faults.Schedule, verdicts []Verdict,
	regime *Regime, wall time.Duration, env runEnv) Record {
	r := Record{
		Bench: b.Name,
		// The schema this row was written against. Bumped only when a reader would otherwise misread an
		// older row: 1 added Series, Units and SchemaVersion itself.
		SchemaVersion: 1,
		Exp:           expOf(b, profile),
		Seed:          seed,
		Arm:           arm,
		Profile:       profile,
		Outcome:       outcome,
		Describe:      desc,
		Details:       details,
		Deadlines:     deadlines,
		Wedge:         wedge,
		TeardownLeaks: teardownLeaks,
		Regime:        regime,
		WallMs:        wall.Milliseconds(),
		HorizonMs:     b.Horizon.Milliseconds(),
		Nodes:         nodeRecords(),
		Syscalls:      rtseam.SyscallSnapshot(),
		Pointer:       pointerRecord(),
		Sched:         schedBlock(),

		Pinned: env.pinNames,
		Story:  append([]StoryLane(nil), b.Story...),
	}
	r.Clocks = clockRecords(sched)
	if b.World != nil {
		w := b.World(seed)
		r.World = w
		if err := VerifyPins(w); err != nil {
			r.Failure = err.Error()
			r.Outcome = "setup-failed"
		}
	}
	f, _ := coverageOf(sched, b.RequiresNet)
	r.Faults = f
	for _, v := range verdicts {
		r.Checks = append(r.Checks, CheckRecord{Name: v.Name, State: v.State.String(), Detail: v.Detail})
	}
	r.Envelope = envelope
	r.Fingerprint = fingerprintOf(r)
	return r
}

// pointerRecord is the record's pointer block, present only on an overflow so
// a healthy row stays byte-identical to one written before the table existed.
func pointerRecord() *rtseam.PointerStats {
	st := rtseam.SeamPointerStats()
	if st == nil || st.Overflow == 0 {
		return nil
	}
	return st
}

// pointerOverflowVerdict fails the run's determinism claim when the
// pointer-identity table was full: the map stayed correct, but a pointer key's
// order stopped being a function of the seed.
func pointerOverflowVerdict() *Verdict {
	st := rtseam.SeamPointerStats()
	if st == nil || st.Overflow == 0 {
		return nil
	}
	return &Verdict{
		Name:  "pointer_identity_overflow",
		State: Fail,
		Detail: fmt.Sprintf("%d pointer-key hash(es) fell back to the address (table limit %d, used %d); map iteration is no longer a function of the seed",
			st.Overflow, st.Limit, st.Used),
	}
}

// nodeRecords is the seam's node table in the record's own type.
func nodeRecords() []NodeRecord {
	nodes := rtseam.Nodes()
	if len(nodes) == 0 {
		return nil
	}
	out := make([]NodeRecord, len(nodes))
	for i, n := range nodes {
		out[i] = NodeRecord{
			Name:  n.Name,
			Index: n.Index,
			Identity: NodeIdentityBlock{
				Hostname: n.Hostname,
				PID:      n.PID,
				UID:      n.UID,
				GID:      n.GID,
				NumCPU:   n.NumCPU,
				MemBytes: n.MemBytes,
				Zone:     n.Zone,
				EnvKeys:  n.EnvKeys,
			},
		}
	}
	return out
}

// fingerprintOf is the identity of what a run CONCLUDED: the bench's declared envelope, and the verdicts.
func fingerprintOf(r Record) string {
	h := sha256.New()
	for _, c := range r.Checks {
		fmt.Fprintf(h, "check %s %s\n", c.Name, c.State)
	}
	if r.Envelope != "" {
		fmt.Fprintf(h, "envelope %s\n", r.Envelope)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// pctChangePointVerdict is the PCT reachability check. A pct run draws d-1
// change points from [1,k]; a point beyond the run's actual scheduling
// decisions never fires, so the run did not exercise the policy it named.
// The sched block already records both values; this verdict makes the miss
// loud instead of leaving a silent FIFO-shaped result.
func pctChangePointVerdict() *Verdict {
	return pctChangePointVerdictOf(schedBlock())
}

func pctChangePointVerdictOf(st *Sched) *Verdict {
	if st == nil || st.Policy != "pct" {
		return &Verdict{Name: "pct_change_points_reached", State: Na,
			Detail: "the scheduler is not pct, so there is no change point to reach"}
	}
	if len(st.ChangePoints) == 0 {
		return &Verdict{Name: "pct_change_points_reached", State: Pass,
			Detail: fmt.Sprintf("pct d=%d has no change points (step_count=%d)", st.Depth, st.StepCount)}
	}
	var beyond []string
	for _, cp := range st.ChangePoints {
		if uint64(cp) > st.StepCount {
			beyond = append(beyond, strconv.FormatUint(uint64(cp), 10))
		}
	}
	if len(beyond) > 0 {
		return &Verdict{Name: "pct_change_points_reached", State: Fail,
			Detail: fmt.Sprintf("pct d=%d steps=%d change point(s) %s beyond step_count=%d; lower -pct-steps or lengthen the run",
				st.Depth, st.Steps, strings.Join(beyond, ","), st.StepCount)}
	}
	return &Verdict{Name: "pct_change_points_reached", State: Pass,
		Detail: fmt.Sprintf("pct d=%d steps=%d change point(s)=%v within step_count=%d",
			st.Depth, st.Steps, st.ChangePoints, st.StepCount)}
}

func doseVerdict(sched *faults.Schedule, netPlane bool, driveMarkMs int64) *Verdict {
	if sched == nil || len(armedOf(sched)) == 0 {
		return &Verdict{Name: "fault_delivered_the_dose", State: Na,
			Detail: "nothing is armed in this run, so there is no dose to judge"}
	}
	f, _ := coverageOf(sched, netPlane)
	thin := thinWindows(sched, driveMarkMs)
	detail := fmt.Sprintf("%d fault(s) declared, %d reached, %d fired", f.Declared, f.Reached, f.Fired)
	if thin != "" {
		detail += "; " + thin
	}
	if f.Fired == 0 {
		return &Verdict{Name: "fault_delivered_the_dose", State: Fail,
			Detail: detail + " — the episode this run exists to measure never happened"}
	}
	if thin != "" {
		return &Verdict{Name: "fault_delivered_the_dose", State: Fail,
			Detail: detail + " — move the window with DSTWINDOW=<start>,<end> or use an open-ended profile"}
	}
	return &Verdict{Name: "fault_delivered_the_dose", State: Pass, Detail: detail}
}

// LIMIT: this assumes the episode is aimed at the workload.
func thinWindows(sched *faults.Schedule, driveMarkMs int64) string {
	const keep = 2 // the workload must get at least half the window
	var out []string
	for _, w := range sched.ResolvedWindows() {
		if !w.Resolved || w.Anchored || w.EndMs == 0 {
			continue // open-ended: it never closes early
		}
		start := w.StartMs
		if driveMarkMs > start {
			start = driveMarkMs
		}
		kept := w.EndMs - start
		if kept < 0 {
			kept = 0
		}
		total := w.EndMs - w.StartMs
		if total > 0 && kept*keep < total {
			out = append(out, fmt.Sprintf("%s/%s [%d,%d)ms kept %d%% of its window for a workload marked at %dms",
				w.Site, w.Kind, w.StartMs, w.EndMs, 100*kept/total, driveMarkMs))
		}
	}
	return strings.Join(out, "; ")
}
