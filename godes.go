// Package godes runs an ordinary Go test inside GoDES's simulated world: a
// virtual clock, a simulated network and per-node files, so the same test can
// run over many seeds and reproduce each one exactly.
//
// A test calls Run once. Each seed is one subtest, and a failing seed prints the
// command that reruns it:
//
//	func TestTwoNodes(t *testing.T) {
//		godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
//			address := make(chan string, 1)
//			w.Node("server", godes.NodeOptions{}, func() {
//				ln, err := net.Listen("tcp", "127.0.0.1:0")
//				if err != nil {
//					w.T().Error(err)
//					return
//				}
//				defer ln.Close()
//				address <- ln.Addr().String()
//				conn, err := ln.Accept()
//				if err != nil {
//					w.T().Error(err)
//					return
//				}
//				defer conn.Close()
//				if _, err := bufio.NewReader(conn).ReadString('\n'); err != nil {
//					w.T().Error(err)
//					return
//				}
//				fmt.Fprintln(conn, "pong")
//				// The client closes after reading the reply.
//				io.Copy(io.Discard, conn)
//			})
//			w.Node("client", godes.NodeOptions{}, func() {
//				conn, err := net.Dial("tcp", <-address)
//				if err != nil {
//					w.T().Error(err)
//					return
//				}
//				defer conn.Close()
//				fmt.Fprintln(conn, "ping")
//				line, err := bufio.NewReader(conn).ReadString('\n')
//				if err != nil || line != "pong\n" {
//					w.T().Errorf("read %q, %v", line, err)
//				}
//			})
//		})
//	}
//
// The test is built and run by `go tool godes test`, which supplies the runtime
// overlay, the dstseam and dstfault build tags, one processor, and a generated
// -modfile for the tracked x/sys copy. A plain `go test` builds stock and
// Run fails closed rather than run unseeded.
package godes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
)

// Options describes one test's worlds.
type Options struct {
	// Seeds are the runs. One seed is one world: it draws the fault schedule
	// and the seeded scheduling policy. Empty means seed 42, the same default
	// `runner.Bench` uses. GODES_SEED (set by `godes test -seed N`) selects one
	// seed and makes it the only subtest; DSTSEED, which also seeds the
	// runtime, wins when set.
	Seeds []int64

	// Faults is a fault profile: "quiet" (the zero value), "degraded",
	// "adversarial", "slowlink", another name `faults.Profile` knows, or one of
	// them narrowed with @N to arm a single fault. DSTFAULTS (set by
	// `godes test -faults`) wins.
	Faults string

	// Sched is the run-queue policy: "fifo" (the zero value), "seeded",
	// "lifo", "priority", "randprio:K" (the older randomized-priority policy)
	// or "pct:d" (real PCT with bug depth d). DSTSCHED wins.
	Sched string

	// PCTSteps is pct:d's k-step budget. It is required for pct:d unless
	// DSTPCTSTEPS names one (the -pct-steps flag). A pct run with no known k
	// fails rather than guessing.
	PCTSteps int

	// PCTDepth is pct:d's bug depth when Sched is the bare "pct". It must
	// agree with a depth spelled in Sched.
	PCTDepth int

	// Budget is the wall-clock limit for one seed. A wedged world cannot
	// advance virtual time, so only a real timer can end it. Zero means one
	// minute. DSTBUDGET wins.
	Budget time.Duration

	// NodeFaults are armed on top of the profile's faults. A fault may name a
	// node; NodeNames declares the names a target may use, because the schedule
	// is built before the world starts.
	NodeFaults []faults.Fault
	NodeNames  []string

	// NodePriority is the priority policy's table: node name to class, higher
	// classes first. It is read only when Sched is "priority" (or DSTSCHED
	// selects it).
	NodePriority map[string]uint8

	// Env names the host environment variables this test reads before Run,
	// for example a knob that selects the cell. The runner captures their
	// values outside the synctest bubble and records them; replay restores
	// exactly those values. A read through godes.Getenv that is not declared
	// here fails the seed rather than writing a record replay cannot trust.
	Env []string

	// NodeControl returns the Stop and Start callbacks a scheduled crash needs,
	// once the world is built. A pause needs none. The callbacks are the test's
	// own: Stop abandons the node's process after the crash has cut its disk and
	// transport, and Start brings a fresh one up over the same mount and
	// addresses.
	NodeControl func(*World) map[string]NodeControl

	// ExpectsStall says the world is meant to stop making progress. A detected
	// deadlock is then reported as NA instead of failing the test.
	ExpectsStall bool
}

// NodeOptions is the identity a simulated node reports: hostname, user, home,
// CPU count and time zone. The zero value reports the node's name as its
// hostname, godes as its user, four CPUs and UTC.
type NodeOptions = runner.NodeOptions

// NodeControl is how a scheduled node crash stops and starts the test's server.
// It is runner's type so a test and a bench use the same callbacks.
type NodeControl = runner.NodeControl

// Run runs fn once per seed, each as a subtest named seed=N. fn starts the
// world's goroutines with World.Node; Run returns after every node function has
// returned, then reports a node's panic as the run's failure.
//
// Run must be called from a test binary built with `go tool godes test` (or the
// same overlay and tags). A stock build fails closed instead of pretending the
// world is simulated.
func Run(t *testing.T, opts Options, fn func(*World)) {
	t.Helper()
	if fn == nil {
		t.Fatalf("godes: Run needs a world function")
	}
	// godes test runs this binary once with GODES_ENV_PROBE before the real
	// launch, only to learn the names in Options.Env. Those names are code,
	// not shell state; the probe writes them and returns before any world.
	if probe := os.Getenv("GODES_ENV_PROBE"); probe != "" {
		f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("godes: env probe %s: %v", probe, err)
		}
		for _, name := range opts.Env {
			if name == "" {
				continue
			}
			if _, err := fmt.Fprintln(f, name); err != nil {
				_ = f.Close()
				t.Fatalf("godes: env probe %s: %v", probe, err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatalf("godes: env probe %s: %v", probe, err)
		}
		return
	}
	if present, active := rtseam.SeamState(); !present {
		t.Fatalf("godes: this build carries no runtime seam, so the world would be the real one: " +
			"run the test with `go tool godes test`, which adds -tags dstseam,dstfault and the generated overlay " +
			"(plain `go test` builds stock)")
	} else if !active {
		t.Fatalf("godes: the runtime seam is off (DSTSEED=0), so this would be a stock-behaving run: unset DSTSEED")
	}
	if opts.Sched != "" {
		name := opts.Sched
		if name == "pct" && opts.PCTDepth > 0 {
			name = fmt.Sprintf("pct:%d", opts.PCTDepth)
		}
		if _, err := rtseam.ParseSched(name); err != nil {
			t.Fatalf("godes: %v", err)
		}
	}
	if opts.PCTSteps < 0 || opts.PCTDepth < 0 {
		t.Fatalf("godes: PCTSteps and PCTDepth must not be negative")
	}
	if opts.Budget < 0 {
		t.Fatalf("godes: Budget %s is negative", opts.Budget)
	}

	seeds := opts.Seeds
	switch {
	case hasGlobalSeed():
		// DSTSEED is the bench contract and also seeds the runtime, so it wins.
		global, _ := seed.Global()
		seeds = []int64{global}
	case len(seeds) == 0:
		seeds = []int64{seed.Default(0)}
	}
	seen := map[int64]bool{}
	inChild := hasGlobalSeed() || os.Getenv(childMarker) != ""
	// props is each seed child's Antithesis SDK evidence, judged across the seeds once every
	// subtest has run: a Sometimes needs one seed where it held, not every seed.
	var props []*runner.AntithesisRecord
	if !inChild {
		defer func() { judgeProperties(t, props, len(seen)) }()
	}
	for _, s := range seeds {
		if s <= 0 {
			t.Fatalf("godes: seed %d: want a positive seed", s)
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		t.Run(fmt.Sprintf("seed=%d", s), func(st *testing.T) {
			st.Helper()
			var (
				records []runner.Record
				childIn string
			)
			st.Cleanup(func() {
				if !st.Failed() {
					return
				}
				path := ""
				if inChild {
					if p, err := writeReplayRecord(records); err != nil {
						st.Logf("godes: seed %d: no replay record: %v", s, err)
					} else {
						path = p
						if os.Getenv(childMarker) != "" {
							// The parent process owns the user-facing line;
							// this process's output is only its log.
							_, _ = fmt.Fprintf(os.Stdout, "%s %s\n", replayRecordMarker, path)
							return
						}
					}
				} else if p := markerPath(childIn); p != "" {
					path = p
				}
				if path != "" {
					st.Logf("rerun this seed:\n  go tool godes replay %s", shellQuote(path))
					return
				}
				st.Logf("rerun this seed: no record was written (the seed failed before the runner produced a row)")
			})
			if inChild {
				// This process is already one seed's: a rerun named it, or
				// godes.Run is running inside the child that did.
				runSeed(st, opts, fn, s, func(r runner.Record) { records = append(records, r) })
				if os.Getenv(childMarker) != "" {
					announceProperties(records)
				}
				return
			}
			// A world is reproducible only when it is the first one this
			// process runs: the runtime's pointer identities, map hash key and
			// goroutine stamps survive a bubble. Run it in a fresh test binary,
			// exactly as a bench runs one seed per process.
			childIn = runSeedChild(st, s)
			if rec, ok := markerProperties(childIn); ok {
				props = append(props, rec)
			}
		})
	}
}

// childMarker keeps a seed child from re-execing again even if the test it runs
// clears DSTSEED for its own purposes.
const childMarker = "GODES_SEED_CHILD"

// hasGlobalSeed reports whether DSTSEED named a process-wide seed.
func hasGlobalSeed() bool {
	_, ok := seed.Global()
	return ok
}

// replayRecordMarker is the one machine-readable line a seed child prints when
// its record is worth replaying. The parent reads it and owns the human rerun
// line, so the user sees one command rather than the child's log copy too.
const replayRecordMarker = "GODESRECORD"

// propertiesMarker is the line a seed child prints with its Antithesis SDK evidence, so the
// parent can judge the assertions that only mean something across seeds.
const propertiesMarker = "GODESPROPS"

// announceProperties prints the seed's SDK evidence for the parent. Every seed prints the line,
// even one with no evidence, so the parent counts it among the seeds judged.
func announceProperties(records []runner.Record) {
	var rec *runner.AntithesisRecord
	for _, r := range records {
		if r.Antithesis != nil {
			rec = r.Antithesis
		}
	}
	if rec == nil {
		rec = &runner.AntithesisRecord{}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(os.Stdout, "%s %s\n", propertiesMarker, b)
}

// markerProperties is the SDK evidence a child announced; false when it announced none (it
// failed before its world finished).
func markerProperties(output string) (*runner.AntithesisRecord, bool) {
	for _, line := range strings.Split(output, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), propertiesMarker+" ")
		if !ok {
			continue
		}
		var rec runner.AntithesisRecord
		if json.Unmarshal([]byte(v), &rec) == nil {
			return &rec, true
		}
	}
	return nil, false
}

// judgeProperties prints the property table over the seeds and fails the test for a Sometimes
// that was never true, a must-hit assertion that was never reached, a false Always or a reached
// Unreachable. A test that reported no SDK assertion prints nothing.
func judgeProperties(t *testing.T, runs []*runner.AntithesisRecord, seeds int) {
	t.Helper()
	sums := runner.SummarizeProperties(runs)
	if len(sums) == 0 {
		return
	}
	// A seed that never announced (it crashed) cannot vouch for a property; judge only the
	// seeds that did, and say so.
	if len(runs) < seeds {
		t.Logf("godes: %d of %d seeds reported their properties", len(runs), seeds)
	}
	t.Logf("godes: Antithesis SDK properties\n%s", runner.PropertyTable(sums, len(runs)))
	for _, s := range sums {
		if f := s.Failure(len(runs)); f != "" {
			t.Errorf("PROPERTY %s %q: %s", s.Kind, s.ID, f)
		}
	}
}

// markerPath is the last record path a child announced, or "".
func markerPath(output string) string {
	path := ""
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, replayRecordMarker+" ") {
			path = strings.TrimSpace(strings.TrimPrefix(line, replayRecordMarker+" "))
		}
	}
	return path
}

// writeReplayRecord keeps one failing seed's record in a fresh directory and
// returns its path. The nominal arm (quiet or armed) is the one whose rerun
// reproduces the seed; the control arms are the same world without the faults.
func writeReplayRecord(records []runner.Record) (string, error) {
	if len(records) == 0 {
		return "", errors.New("the runner produced no row")
	}
	pick := records[0]
	// The arm whose assertions failed is the one to replay. If the failure
	// was not caught by an arm's abort row, the nominal (quiet or armed) arm is
	// the world the seed is about; the again and control rows are the same
	// world by another name.
	for _, r := range records {
		if r.Outcome == "test-failed" {
			pick = r
			break
		}
		if r.Arm == "quiet" || r.Arm == "armed" {
			pick = r
		}
	}
	pick.Outcome = "test-failed"
	pick.Failure = "the seed's test assertions failed"
	if pick.Inputs != nil {
		pick.Inputs.TestFailed = true
	}
	dir, err := os.MkdirTemp("", "godes-replay-")
	if err != nil {
		return "", err
	}
	return runner.WriteRecord(dir, pick)
}

// runSeedChild runs one seed in a fresh copy of this test binary, with DSTSEED
// set, and reports the child's output as this subtest's log. The child has the
// same build, working directory and flags, so its trace is the one a
// `godes test -seed N` rerun produces. It returns the child's combined output.
func runSeedChild(t *testing.T, s int64) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("godes: locating the test binary for seed %d: %v", s, err)
	}
	cmd := exec.Command(exe, childArgs(os.Args[1:], runPattern(t.Name()))...)
	cmd.Env = childEnv(s)
	out, runErr := cmd.CombinedOutput()
	if len(out) > 0 {
		t.Logf("godes: seed %d in its own process:\n%s", s, strings.TrimRight(string(out), "\n"))
	}
	if runErr != nil {
		t.Errorf("godes: seed %d failed: %v", s, runErr)
	}
	return string(out)
}

// runPattern turns a test's full name into a go test -run pattern that selects
// it and its current seed subtest, quoting every component.
func runPattern(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return strings.Join(parts, "/")
}

// childArgs forwards this test binary's flags to the seed child, replacing the
// parent's -test.run with the seed's subtest and forcing one run. Flags that
// name one output file (-test.count, -test.coverprofile, -test.testlogfile) are
// the parent's: a child cannot share them.
func childArgs(args []string, pattern string) []string {
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-test.run" || a == "--test.run":
			i++
		case strings.HasPrefix(a, "-test.run=") || strings.HasPrefix(a, "--test.run="):
		case a == "-test.count" || a == "--test.count":
			i++
		case strings.HasPrefix(a, "-test.count="):
		case a == "-test.coverprofile" || a == "--test.coverprofile":
			i++
		case strings.HasPrefix(a, "-test.coverprofile=") || strings.HasPrefix(a, "--test.coverprofile="):
		case a == "-test.testlogfile" || a == "--test.testlogfile":
			i++
		case strings.HasPrefix(a, "-test.testlogfile="):
		default:
			out = append(out, a)
		}
	}
	return append(out, "-test.run="+pattern, "-test.count=1")
}

// childEnv is this process's environment with DSTSEED naming the child's seed,
// the parent's own seed removed, and the child marker set.
func childEnv(s int64) []string {
	out := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, seed.Env+"=") || strings.HasPrefix(kv, childMarker+"=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, seed.Env+"="+strconv.FormatInt(s, 10), childMarker+"=1")
}

// runSeed is one seed's world, as one runner arm. The runner owns the bubble,
// the seam, the fault schedule and the disk; godes only adapts the user's
// world function to its Build/Drive pair.
func runSeed(t *testing.T, opts Options, fn func(*World), s int64, onRecord func(runner.Record)) {
	t.Helper()

	b := runner.Bench[*World]{
		Name:         t.Name(),
		TestName:     t.Name(),
		OnRecord:     onRecord,
		Seeds:        []int64{s},
		Budget:       budgetOf(opts.Budget),
		Profile:      opts.Faults,
		Sched:        opts.Sched,
		PCTDepth:     opts.PCTDepth,
		PCTSteps:     opts.PCTSteps,
		NodePriority: opts.NodePriority,
		NodeFaults:   opts.NodeFaults,
		NodeNames:    opts.NodeNames,
		Env:          opts.Env,
		ExpectsStall: opts.ExpectsStall,
		// A user's test may hold package-level state that adopts the first
		// bubble (context's closed channel is one), and the armed and control
		// arms would run the test twice anyway. Each seed is already its own
		// process, so one bubble per process is the whole world.
		OneBubblePerProcess: true,
		// A test that talks to a peer needs the simulated transport, and one
		// that does not is unaffected by its presence. Requiring it makes the
		// stock-build failure a clear one rather than a skipped test.
		RequiresNet: true,
		Build: func(bt *testing.T, e runner.Env) (*World, error) {
			w := &World{t: bt, env: e}
			fn(w)
			return w, nil
		},
		Drive: func(bt *testing.T, w *World) error {
			w.wg.Wait()
			w.mu.Lock()
			defer w.mu.Unlock()
			return errors.Join(w.errs...)
		},
		NodeControl: func(w *World) map[string]NodeControl {
			if opts.NodeControl == nil {
				return nil
			}
			return opts.NodeControl(w)
		},
	}
	runner.Run(t, b)
}

// Getenv reads a host environment variable for a test that calls Run, and
// records that the test read it. Declare the name in Options.Env: the runner
// captures the value outside the synctest bubble and replay restores it, so a
// cell selected by the environment is still reproducible from its record.
func Getenv(name string) string { return runner.Getenv(name) }

// budgetOf is a seed's wall-clock limit. Zero means one minute: a user test
// should not have to name a budget to get the runner's wedge protection.
func budgetOf(d time.Duration) time.Duration {
	if d == 0 {
		return time.Minute
	}
	return d
}

// World is one seed's world. Its methods are safe for the test goroutine and
// every node goroutine Run starts.
type World struct {
	t   *testing.T
	env runner.Env

	wg   sync.WaitGroup
	mu   sync.Mutex
	errs []error
}

// Seed is the run seed this world drew.
func (w *World) Seed() int64 { return w.env.Seed }

// Schedule is this run's resolved fault schedule, or nil when nothing is armed.
func (w *World) Schedule() *faults.Schedule { return w.env.Schedule }

// T is the seed's test. Assertions inside a node function must use it:
// the *testing.T a test function closes over belongs to the parent, and
// marking the parent does not fail this seed's subtest or print its rerun
// command.
func (w *World) T() *testing.T { return w.t }

// Node starts fn in a goroutine labelled name, so every goroutine fn starts
// belongs to that simulated node. opts is the identity the node reports; the
// zero value keeps the defaults. Run waits for every node function to return.
//
// A node function should do the node's whole lifetime and return when it is
// done. Report a failed assertion with w.T().Error and return; w.T().Fatal
// cannot end a test from another goroutine.
func (w *World) Node(name string, opts NodeOptions, fn func()) {
	if fn == nil {
		w.fail(fmt.Errorf("godes: Node(%q) needs a function", name))
		return
	}
	w.mu.Lock()
	w.wg.Add(1)
	w.mu.Unlock()
	go func() {
		defer w.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				w.fail(fmt.Errorf("godes: node %q panicked: %v", name, r))
			}
		}()
		runner.WithNodeOptions(name, opts, fn)
	}()
}

// Mount gives node a simulated disk and returns its root directory. The mount
// lives for this seed only. See runner.Env.Mount for the durability boundary a
// crash uses.
func (w *World) Mount(node string) (string, error) { return w.env.Mount(node) }

// Crash cuts node's power: its durable disk image is restored and its mount and
// transport stay down until Restart. stop, when non-nil, tears down the node's
// process state after the cut.
func (w *World) Crash(node string, stop func()) error { return w.env.Crash(node, stop) }

// Restart brings a crashed node back over the same mount and addresses.
func (w *World) Restart(node string) error { return w.env.Restart(node) }

// VFSDigest is the simulated disk's digest over every mount: logical names and
// file contents, never host paths. A test can log it to compare two processes.
func (w *World) VFSDigest() (string, error) { return w.env.VFSDigest() }

// fail records a node failure. Drive returns it after every node function has
// returned, so the runner reports it as the run's error.
func (w *World) fail(err error) {
	w.mu.Lock()
	w.errs = append(w.errs, err)
	w.mu.Unlock()
}

// shellQuote makes a value safe to paste into a POSIX shell. The values here
// are a test name and a package path, so single quotes are enough; a literal
// quote is closed, escaped and reopened.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		safe := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%_+=:,./-", r)
		if !safe {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return s
}
