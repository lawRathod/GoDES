package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// Options configures one drive. A project supplies its own callbacks so the
// runner stays ignorant of that project's record shape.
type Options struct {
	// Name identifies the run, so a budget abort names what it killed.
	Name         string
	BenchName    string
	BenchExp     string
	BenchSeed    int64
	BenchProfile string
	BenchArm     string
	BenchArmed   []string
	RunDir       string
	// startedAt is when Drive began, so the abort row can carry the wall time the run really took. Without
	// it that row reports wall_ms=0, which reads as an instantaneous run rather than as a cut one.
	startedAt time.Time
	phase     *atomic.Value
	Unfaulted bool
	Budget    time.Duration
	// OnStall is called when the budget fires or a deadlock is recovered, before
	// the run is abandoned. May be nil.
	OnStall func()
	// ExpectsStall says the bench's world is meant to stop making progress.
	// A detected wedge then records a no_wedge verdict of NA instead of FAIL,
	// and a deadlock before the checks is not a test failure. The process
	// still exits when the wall budget, not the simulation, is what ended it.
	ExpectsStall bool
	// deadlockMainExited receives the recovered deadlock's variant: true when
	// synctest reports that the bubble's main goroutine exited with blocked
	// goroutines remaining. A seam build also captures the kind; a stock build
	// (and the regression test) has only the panic text. The arm runner sets
	// this; a bench never does.
	deadlockMainExited *bool
	Schedule           *faults.Schedule
	Episode            RegimeWindow
	// Pinned is the pin names read before the bubble. A failure row is written
	// from inside the bubble, where the per-node environment cannot see DSTPIN.
	Pinned []string
	// RecordRoot is DST_RECORD read before the bubble. A failure row is written
	// from inside it, where the node environment cannot see the host variable.
	RecordRoot string
	// host is the process environment captured before the bubble. Every row
	// written inside it (a run failure, an abort) resolves its build identity
	// and pins from this snapshot, never from os.Getenv.
	host *hostEnv
	// buildID is the build identity resolved from host before the bubble. It
	// is what an in-bubble row stamps, so a row written where `git` cannot run
	// and the node environment is empty still says which code ran.
	buildID *identity
	// inputs is the replay description resolved before the bubble. A run that
	// fails before its checks still leaves a row replay can rerun.
	inputs *Inputs
	// env is the host environment captureEnv recorded for this bench: the
	// declared names and the runner-owned namespaces. Getenv serves a declared
	// name from it inside the bubble.
	env    map[string]string
	Report func() string
	Script func() *Director
	// OnFail is called from the bubble's defer when the body failed and
	// synctest.Test is about to end the test outside the bubble, which skips
	// the normal record path. It runs while the arm's counters still belong
	// to it, so a user assertion failure can still leave a replayable row.
	OnFail func()
	// OnEvidence receives the arm's trace digest at the instant the SEAMTRACE
	// line is printed, so the record stores the same digest a reader sees.
	OnEvidence func(TraceRecord, rtseam.TraceWindow)
}

// captureEvidence snapshots the trace at the evidence point. It is called
// immediately after printSeamEvidence, so the record and the printed line
// cover the same events.
func (o Options) captureEvidence() {
	if !rtseam.SeamPresent() || o.OnEvidence == nil {
		return
	}
	tr, window := traceSnapshot()
	o.OnEvidence(tr, window)
}

// setPhase records which step the run is in, as the caller moves through its bench's lifecycle (build,
// drive, checks, details, stop, settle).
func (o Options) setPhase(p string) {
	if o.phase != nil {
		o.phase.Store(p)
	}
}

// phaseName is the current step, or empty when Drive has not started.
func (o Options) phaseName() string {
	if o.phase == nil {
		return ""
	}
	if v, ok := o.phase.Load().(string); ok {
		return v
	}
	return ""
}

func (o Options) elapsedMs() int64 {
	if o.startedAt.IsZero() {
		return 0
	}
	ms := time.Since(o.startedAt).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func Drive(t *testing.T, o Options, run func(*testing.T) error) (wedged bool) {
	t.Helper()

	o.startedAt = time.Now()
	// Capture the host environment before the bubble: inside it os.Getenv is
	// the calling node's environment. Every setting an in-bubble row or a
	// bench's ApplyPins needs is served from this snapshot afterwards.
	if o.host == nil {
		o.host = captureHostEnv()
	}
	if o.buildID == nil {
		id := o.host.identity()
		o.buildID = &id
	}
	checkReplayGuard(t, o.host, o.inputs)
	if o.RecordRoot == "" {
		o.RecordRoot = o.host.get("DST_RECORD")
	}
	if o.phase == nil {
		o.phase = &atomic.Value{}
	}
	o.phase.Store("install")
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
		case <-time.After(o.Budget):
			o.stall()
			// The step, not o.report(): the bench's snapshot is computed on the bubble's clock and read
			// while the body still owns it. See Options.phase.
			fmt.Fprintf(os.Stderr, "RUNBUDGET %s: no result within %s: phase=%q\n",
				o.Name, o.Budget, o.phaseName())
			// Leave a row before the process ends: everything else this run knew dies with it.
			emitAbort(o)
			os.Exit(1)
		}
	}()

	// The syscall report is per arm, like the lock and I/O counters: a second
	// arm must not inherit the first one's traps.
	rtseam.SyscallReset()
	rtseam.SeamPointerOverflowReset()
	if rtseam.SeamPresent() {
		rtseam.SeamLockReset()
		// The durability counter is per run too: a second arm must not inherit the first one's fsyncs,
		// and fsync amplification is only meaningful against this run's own write count.
		rtseam.SeamIOReset()
		rtseam.SeamReachReset()
		rtseam.SeamTraceReset()
		rtseam.SeamTraceEnable()
	}
	// A branch path is armed on the trace that just started, so its points
	// count this arm's events and nothing before the bubble is salted.
	if raw := o.host.get(BranchEnv); raw != "" {
		path, err := ParseBranch(raw)
		if err == nil && !rtseam.SeamPresent() {
			err = fmt.Errorf("%s is set, but this binary has no runtime seam to branch", BranchEnv)
		}
		if err == nil {
			at, salt := make([]uint64, len(path)), make([]uint64, len(path))
			for i, p := range path {
				at[i], salt[i] = p.At, p.Salt
			}
			if !rtseam.SeamBranchArm(at, salt) {
				err = fmt.Errorf("the runtime refused %s=%s", BranchEnv, raw)
			}
		}
		if err != nil {
			msg := "runner: " + err.Error()
			emitRefusal(o, msg)
			t.Fatalf("%s", msg)
		}
	}
	// A wedge block belongs to the arm that captured it. Reset before the
	// bubble so a deadlock in an earlier arm cannot be read as this one's.
	rtseam.WedgeReset()

	machineOpts := machine.Options{
		Sleep: func(d time.Duration) {
			time.Sleep(d)
		},
	}
	if set := faults.CarriersSetFromEnv(os.Getenv); len(set) > 0 {
		names := make([]string, 0, len(set))
		for k := range set {
			names = append(names, k)
		}
		sort.Strings(names)
		msg := fmt.Sprintf("runner: %s set, but this run's faults come from a resolved schedule (profile %q): "+
			"a carrier alongside a schedule arms nothing. Name a profile with DSTFAULTS, or let the bench "+
			"declare the fault, and unset %s",
			strings.Join(names, ", "), o.BenchProfile, strings.Join(names, ", "))
		emitRefusal(o, msg)
		t.Fatalf("%s", msg)
	}
	var (
		armedFaults bool
		err         error
	)
	if o.Schedule != nil {
		// The bench's own declaration owns the faults: installed instead of the environment's
		// profile, which stays the default for a bench that declares nothing.
		armedFaults, err = machine.InstallWith(o.Schedule, machineOpts)
	} else if o.Unfaulted {
		machine.Uninstall()
		armedFaults = false
	} else {
		armedFaults, err = machine.InstallFromEnvWith(os.Getenv, machineOpts)
	}
	if err != nil {
		emitRefusal(o, err.Error())
		t.Fatalf("runner: %v", err)
	}
	if !o.Unfaulted && !armedFaults && profileArmsFaults(hostGetenv("DSTFAULTS")) {
		msg := fmt.Sprintf("runner: DSTFAULTS=%s asked for faults this build cannot install "+
			"(needs the patched runtime with -tags dstfault)", hostGetenv("DSTFAULTS"))
		emitRefusal(o, msg)
		t.Fatalf("%s", msg)
	}
	if !armedFaults && o.Schedule != nil {
		if mine := machineOwned(o.Schedule); len(mine) > 0 {
			msg := fmt.Sprintf("runner: %s declares %v, but this build cannot install machine faults: "+
				"needs the patched runtime with -tags dstfault", o.Name, mine)
			emitRefusal(o, msg)
			t.Fatalf("%s", msg)
		}
	}

	func() {
		defer func() {
			r := recover()
			if r == nil {
				// synctest.Test calls t.FailNow outside the bubble when the
				// body failed, which skips the evidence below. Keep the row
				// and print the evidence here, while this run's counters are
				// still its own.
				if t.Failed() {
					printSeamEvidence(o.host)
					o.captureEvidence()
					if o.OnFail != nil {
						o.OnFail()
					}
				}
				return
			}
			if !isDeadlock(r) {
				emitRunFailure(o, fmt.Errorf("panic: %v", r), "", nil, nil, "", nil)
				panic(r)
			}
			wedged = true
			if o.deadlockMainExited != nil {
				*o.deadlockMainExited = isMainExitedDeadlock(r)
			}
			if o.host.get("RUNNER_DUMP_DEADLOCK") != "" {
				fmt.Fprintf(os.Stderr, "DEADLOCK-DUMP %s: %v\n", o.Name, r)
				buf := make([]byte, 1<<20)
				n := runtime.Stack(buf, true)
				os.Stderr.Write(buf[:n])
			}
			o.stall()
		}()
		body := func(bt *testing.T) {
			if o.Script != nil {
				if script := o.Script(); script != nil {
					script.Start()
					defer script.Stop()
				}
			}
			if err := run(bt); err != nil {
				bt.Errorf("run: %v", err)
				emitRunFailure(o, err, o.report(), nil, nil, "", nil)
			}
		}
		// A bench runs in a synctest bubble, always: the bubble is the requirement, not a mode.
		cal := cpuCalStart()
		enterBubble(o.host, o.env)
		defer leaveBubble()
		if rtseam.SeamPresent() {
			defer swapArgv0(bubbleArgv0)()
		}
		synctest.Test(t, body)
		cpuCalReport(o.BenchArm, cal)
	}()
	if rtseam.SeamPresent() {
		printSeamEvidence(o.host)
		o.captureEvidence()
	}
	// Engagement, not just the declaration: armed > 0 with reached == 0 is the state,
	// and it has to be visible on the run's own evidence surface. Silent when nothing is armed.
	if line := machine.Report(); line != "" {
		fmt.Println(line)
	}
	return wedged
}

// printSeamEvidence writes the run's seam counters and trace digest. It runs
// once per arm: after the bubble on a healthy run, or from the bubble's defer
// when a failed body made synctest.Test end the test before the normal path.
func printSeamEvidence(h *hostEnv) {
	// What the run carried, first: a reader otherwise has to assume the defaults held, and
	// "the instrument was on" is not a thing to assume.
	_, _ = rtseam.SeamFeatureWrite(os.Stdout)
	_, _ = rtseam.SeamLockWrite(os.Stdout)
	_, _ = rtseam.SeamReachWrite(os.Stdout)
	_, _ = rtseam.SeamIOWrite(os.Stdout)
	events, hash := rtseam.SeamTraceStats()
	fmt.Printf("SEAMTRACE events=%d hash=%d\n", events, hash)
	if st := rtseam.SeamPointerStats(); st != nil && st.Overflow > 0 {
		fmt.Printf("SEAMPTR overflow=%d limit=%d used=%d\n", st.Overflow, st.Limit, st.Used)
	}
	if path := h.get("DST_SCHED_TRACE"); path != "" {
		if fi, err := os.Stat(path); err == nil && fi.IsDir() {
			path = filepath.Join(path, fmt.Sprintf("run-%d.trace", os.Getpid()))
		}
		if err := rtseam.SeamTraceDump(path); err != nil {
			fmt.Printf("SEAMTRACE dump_error=%q\n", err.Error())
		}
	}
	// The fidelity certificate: 0 means no socket reached the kernel through the re-entrancy guard.
	fmt.Printf("SEAMNET hook_skips=%d\n", rtseam.SeamNetSkips())
}

// stall invokes the run's stall callback when it has one.
func (o Options) stall() {
	if o.OnStall != nil {
		o.OnStall()
	}
}

// machineOwned names the schedule's faults that the machine plane owns, so that "another plane's
// business" -- which is skipped by design -- is never mistaken for "this build cannot install it".
func machineOwned(s *faults.Schedule) []string {
	var out []string
	for _, f := range s.Faults() {
		if machine.Owns(f.Site) {
			out = append(out, fmt.Sprintf("%s/%s", f.Site, f.Kind))
		}
	}
	return out
}

// report returns the run's snapshot line, empty when no reporter was supplied.
func (o Options) report() string {
	if o.Report == nil {
		return ""
	}
	return o.Report()
}

// isDeadlock reports whether a recovered value is synctest's deadlock panic.
func isDeadlock(r any) bool {
	return strings.Contains(fmt.Sprint(r), "deadlock")
}

// isMainExitedDeadlock reports the deadlock variant where the bubble's root
// goroutine has exited and blocked goroutines remain. That shape is a teardown
// leak, not a stalled world; synctest names it in the panic text.
func isMainExitedDeadlock(r any) bool {
	return strings.Contains(fmt.Sprint(r), "main bubble goroutine has exited")
}

func (o Options) exp() string {
	if o.BenchExp != "" {
		return o.BenchExp
	}
	return o.BenchProfile
}
