//go:build dstseed

package overlaycheck

import (
	crand "crypto/rand"
	"crypto/sha256"
	"fmt"
	mrand "math/rand"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// ---- helpers shared by the contracts -------------------------------------

const (
	selectTrials = 32
)

// selectSignature performs 32 selects with exactly two ready cases and records
// which case won as one bit each. With the seam on, the choice is a draw at
// address (actor, select, ordinal); reseeding must reproduce it.
func selectSignature() uint32 {
	var sig uint32
	for i := 0; i < selectTrials; i++ {
		a := make(chan struct{}, 1)
		b := make(chan struct{}, 1)
		a <- struct{}{}
		b <- struct{}{}
		select {
		case <-a:
			sig |= 1 << i
		case <-b:
		}
	}
	return sig
}

// runqSignature spawns n goroutines that race for a ticket and returns the
// order in which they got one. A fresh process with the same seed must produce
// the same order; the default run-queue policy is FIFO.
func runqSignature(n int) string {
	var ticket atomic.Int64
	order := make([]int, n)
	var wg sync.WaitGroup
	wg.Add(n)
	gate := make(chan struct{})
	for i := 0; i < n; i++ {
		go func(id int) {
			defer wg.Done()
			<-gate
			order[int(ticket.Add(1))-1] = id
		}(i)
	}
	close(gate)
	wg.Wait()
	out := make([]byte, 0, n)
	for _, id := range order {
		out = append(out, byte(id))
	}
	return fmt.Sprintf("%x", out)
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:8])
}

// childEnv returns the current environment with the named keys removed, then
// appends the requested assignments. exec would otherwise pass duplicates and
// the runtime's lookup order would decide which one wins.
func childEnv(overrides map[string]string) []string {
	drop := map[string]bool{
		// A child runs one named probe, not the contract inventory. Keeping
		// the suite flag would make its TestMain demand every contract.
		"OVERLAY_CONTRACT_SUITE": true,
		"OVERLAY_DUMP_CONTRACTS": true,
	}
	for k := range overrides {
		drop[k] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		if !drop[k] {
			env = append(env, kv)
		}
	}
	for k, v := range overrides {
		env = append(env, k+"="+v)
	}
	return env
}

// runTestBinary re-executes this test binary for one named child test. It is
// the contract suite's only way to observe startup-only state (DSTSEED,
// DSTSCHED, DSSWEEP) and deliberate deadlocks.
func runTestBinary(t *testing.T, name string, env map[string]string, timeout time.Duration) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.v", "-test.timeout=60s")
	cmd.Env = childEnv(env)
	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return string(out), fmt.Errorf("%s timed out after %v", name, timeout)
	}
	return string(out), err
}

func mustChild(t *testing.T, name string, env map[string]string, timeout time.Duration) string {
	t.Helper()
	out, err := runTestBinary(t, name, env, timeout)
	if err != nil {
		t.Fatalf("%s failed: %v\n%s", name, err, out)
	}
	return out
}

func field(t *testing.T, out, key string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, key+" ") {
			return strings.TrimSpace(strings.TrimPrefix(line, key))
		}
	}
	t.Fatalf("output has no %q line:\n%s", key, out)
	return ""
}

// ---- child probes --------------------------------------------------------

func TestChildSeedDump(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_SEED") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	synctest.Test(t, func(t *testing.T) {
		fmt.Printf("SEED %d\n", dstSeedValue())
		fmt.Printf("SELECT %08x\n", selectSignature())
		fmt.Printf("ORDER %s\n", runqSignature(8))
	})
}

func TestChildGateDump(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_GATES") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	m := dstGateMask()
	bit := func(b uint64) int {
		if m&b != 0 {
			return 1
		}
		return 0
	}
	fmt.Printf("GATES reach=%d locks=%d ident=%d esc=%d trace=%d replay=%d sweep=%d\n",
		bit(1<<0), bit(1<<1), bit(1<<2), bit(1<<3), bit(1<<4), (m>>8)&3, dstSwitchDelayK())
}

func TestChildSwitchDelay(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_DELAY") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	dstSetSeed(42)
	dstTraceReset()
	dstTraceEnable(1)
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		selectSignature()
		runqSignature(8)
	})
	events, _ := dstTraceStats()
	fmt.Printf("DELAY total=%d events=%d\n", dstDelayTotalN(), events)
}

func TestChildRunQueueDump(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_RUNQ") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	synctest.Test(t, func(t *testing.T) {
		fmt.Printf("ORDER %s\n", runqSignature(16))
	})
}

// TestChildSchedState is the scheduler probe. It deliberately does NOT call
// runtime.GOMAXPROCS(1): the overlay under test must force one P itself when
// the parent launches it with GOMAXPROCS=8.
func TestChildSchedState(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_SCHED") != "1" {
		t.Skip("child probe")
	}
	synctest.Test(t, func(t *testing.T) {
		policy, procs, async, forced := dstSchedState()
		fmt.Printf("SCHED policy=%d procs=%d async=%d forced=%d host=%d\n",
			policy, procs, async, forced, runtime.GOMAXPROCS(0))
		fmt.Printf("ORDER %s\n", runqSignature(16))
	})
}

// TestChildSchedLIFO wakes two parked goroutines from one goroutine, A then B.
// At one P the waker does not yield between the two closes, so the last one
// readied is the one the queue holds as newest: LIFO runs B first, FIFO runs
// A first.
func TestChildSchedLIFO(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_LIFO") != "1" {
		t.Skip("child probe")
	}
	policy, _, _, _ := dstSchedState()
	order := ""
	synctest.Test(t, func(t *testing.T) {
		a := make(chan struct{})
		b := make(chan struct{})
		done := make(chan int, 2)
		go func() {
			<-a
			done <- 1
		}()
		go func() {
			<-b
			done <- 2
		}()
		synctest.Wait()
		close(a)
		close(b)
		order = fmt.Sprintf("%d%d", <-done, <-done)
	})
	fmt.Printf("POLICY %d\n", policy)
	fmt.Printf("ORDER %s\n", order)
}

// ---- contracts -----------------------------------------------------------

// TestContractSeedEnv proves schedinit's seed rule: unset means 42, 0 is the
// explicit off switch, and a malformed value throws instead of falling back.
func TestContractSeedEnv(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:18",
	)

	base := mustChild(t, "TestChildSeedDump", map[string]string{
		"OVERLAY_CHILD_SEED": "1",
	}, 30*time.Second)
	if got := field(t, base, "SEED"); got != "42" {
		t.Fatalf("unset DSTSEED: want seed 42, got %s", got)
	}
	explicit := mustChild(t, "TestChildSeedDump", map[string]string{
		"OVERLAY_CHILD_SEED": "1",
		"DSTSEED":            "42",
	}, 30*time.Second)
	if got := field(t, explicit, "SEED"); got != "42" {
		t.Fatalf("DSTSEED=42: want seed 42, got %s", got)
	}
	if a, b := field(t, base, "SELECT"), field(t, explicit, "SELECT"); a != b {
		t.Fatalf("unset DSTSEED and DSTSEED=42 disagree: %s vs %s", a, b)
	}
	if a, b := field(t, base, "ORDER"), field(t, explicit, "ORDER"); a != b {
		t.Fatalf("unset DSTSEED and DSTSEED=42 disagree on order: %s vs %s", a, b)
	}

	off := mustChild(t, "TestChildSeedDump", map[string]string{
		"OVERLAY_CHILD_SEED": "1",
		"DSTSEED":            "0",
	}, 30*time.Second)
	if got := field(t, off, "SEED"); got != "0" {
		t.Fatalf("DSTSEED=0: want seed 0, got %s", got)
	}

	out, err := runTestBinary(t, "TestChildSeedDump", map[string]string{
		"OVERLAY_CHILD_SEED": "1",
		"DSTSEED":            "not-a-number",
	}, 30*time.Second)
	if err == nil {
		t.Fatalf("malformed DSTSEED was accepted:\n%s", out)
	}
	if !strings.Contains(out, "DSTSEED must be a decimal integer") {
		t.Fatalf("malformed DSTSEED failed for the wrong reason:\n%s", out)
	}
}

// TestContractFeatureGates proves every instrument starts on, each env var
// switches exactly its own bit, replay and sweep take their values, and an
// out-of-range value stops the process.
func TestContractFeatureGates(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:18")

	parse := func(out string) map[string]int {
		t.Helper()
		line := field(t, out, "GATES")
		m := map[string]int{}
		for _, kv := range strings.Fields(line) {
			parts := strings.SplitN(kv, "=", 2)
			if len(parts) != 2 {
				t.Fatalf("bad gate field %q", kv)
			}
			var v int
			if _, err := fmt.Sscanf(parts[1], "%d", &v); err != nil {
				t.Fatalf("bad gate value %q: %v", kv, err)
			}
			m[parts[0]] = v
		}
		return m
	}

	def := parse(mustChild(t, "TestChildGateDump", map[string]string{"OVERLAY_CHILD_GATES": "1"}, 30*time.Second))
	for _, k := range []string{"reach", "locks", "ident", "esc", "trace"} {
		if def[k] != 1 {
			t.Errorf("default %s=%d, want 1", k, def[k])
		}
	}
	if def["replay"] != 1 {
		t.Errorf("default replay=%d, want 1", def["replay"])
	}

	for _, spec := range []struct{ env, field string }{
		{"DSTREACH", "reach"}, {"DSTLOCKS", "locks"}, {"DSTIDENT", "ident"},
		{"DSTESC", "esc"}, {"DSTTRACE", "trace"},
	} {
		out := mustChild(t, "TestChildGateDump", map[string]string{
			"OVERLAY_CHILD_GATES": "1",
			spec.env:              "0",
		}, 30*time.Second)
		m := parse(out)
		if m[spec.field] != 0 {
			t.Errorf("%s=0 left %s=%d", spec.env, spec.field, m[spec.field])
		}
		sum := m["reach"] + m["locks"] + m["ident"] + m["esc"] + m["trace"]
		if sum != 4 {
			t.Errorf("%s=0 moved more than one flag: %v", spec.env, m)
		}
	}

	replay := parse(mustChild(t, "TestChildGateDump", map[string]string{
		"OVERLAY_CHILD_GATES": "1", "DSTREPLAY": "2",
	}, 30*time.Second))
	if replay["replay"] != 2 {
		t.Errorf("DSTREPLAY=2 -> replay=%d", replay["replay"])
	}
	sweep := parse(mustChild(t, "TestChildGateDump", map[string]string{
		"OVERLAY_CHILD_GATES": "1", "DSSWEEP": "3",
	}, 30*time.Second))
	if sweep["sweep"] != 3 {
		t.Errorf("DSSWEEP=3 -> sweep=%d", sweep["sweep"])
	}

	out, err := runTestBinary(t, "TestChildGateDump", map[string]string{
		"OVERLAY_CHILD_GATES": "1", "DSTREACH": "2",
	}, 30*time.Second)
	if err == nil {
		t.Fatalf("DSTREACH=2 was accepted:\n%s", out)
	}
	if !strings.Contains(out, "DSTREACH is out of range") {
		t.Fatalf("DSTREACH=2 failed for the wrong reason:\n%s", out)
	}

}

// TestContractSwitchDelay proves DSSWEEP inserts the requested number of
// yields per park, and that k=0 is the identity.
func TestContractSwitchDelay(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:14",
		"hooks/runtime/proc.hook:18",
	)
	zero := mustChild(t, "TestChildSwitchDelay", map[string]string{
		"OVERLAY_CHILD_DELAY": "1", "DSSWEEP": "0",
	}, 30*time.Second)
	if got := field(t, zero, "DELAY"); !strings.HasPrefix(got, "total=0 ") {
		t.Fatalf("DSSWEEP=0: want no delay, got %q", got)
	}
	on := mustChild(t, "TestChildSwitchDelay", map[string]string{
		"OVERLAY_CHILD_DELAY": "1", "DSSWEEP": "3",
	}, 30*time.Second)
	line := field(t, on, "DELAY")
	var total, events uint64
	if _, err := fmt.Sscanf(line, "total=%d events=%d", &total, &events); err != nil {
		t.Fatalf("bad DELAY line %q: %v", line, err)
	}
	if total == 0 {
		t.Fatalf("DSSWEEP=3 took no delay: %s", line)
	}
	if events == 0 {
		t.Fatalf("DSSWEEP=3 produced no trace events: %s", line)
	}
}

// TestContractSelectSeed proves a select's choice follows the actor's seeded
// stream: the same seed reproduces it, a different seed moves it.
func TestContractSelectSeed(t *testing.T) {
	declareContract(t, "hooks/runtime/select.hook:19")

	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		a := selectSignature()
		dstSetSeed(42)
		b := selectSignature()
		dstSetSeed(7)
		c := selectSignature()
		if a != b {
			t.Errorf("same seed produced different select signatures: %08x vs %08x", a, b)
		}
		if a == c {
			t.Errorf("seed 42 and seed 7 produced the same select signature %08x", a)
		}

		// The select site must own its draw, not share the cheap stream. The
		// patched cheaprand is itself seeded, so seededness alone would pass
		// even if this recipe were missing; shifting the cheap stream must not
		// move a select choice.
		dstSetSeed(42)
		shiftedBase := selectSignature()
		dstSetSeed(42)
		for i := 0; i < 7; i++ {
			_ = dstCheapRandProbe()
		}
		shifted := selectSignature()
		if shiftedBase != shifted {
			t.Errorf("select follows the cheap stream, not the select site: %08x vs %08x", shiftedBase, shifted)
		}
	})
}

// TestContractSchedForcedOneP proves the overlay itself makes a seeded run a
// simulation: a child launched with GOMAXPROCS=8 and async preemption on gets
// one P, no async preemption, and the same run-queue order as one launched with
// GOMAXPROCS=1 and asyncpreemptoff=1. It also proves the record's "forced" bit
// distinguishes an override from an environment that already agreed.
func TestContractSchedForcedOneP(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:133")

	type probe struct {
		procs, async, forced uint32
		host                 int
		order                string
	}
	run := func(gomax, preempt string) probe {
		t.Helper()
		out := mustChild(t, "TestChildSchedState", map[string]string{
			"OVERLAY_CHILD_SCHED": "1",
			"DSTSEED":             "42",
			"DSTSCHED":            "fifo",
			"GOMAXPROCS":          gomax,
			"GODEBUG":             "asyncpreemptoff=" + preempt,
		}, 30*time.Second)
		var p probe
		var policy uint32
		line := field(t, out, "SCHED")
		if _, err := fmt.Sscanf(line, "policy=%d procs=%d async=%d forced=%d host=%d",
			&policy, &p.procs, &p.async, &p.forced, &p.host); err != nil {
			t.Fatalf("bad SCHED line %q: %v", line, err)
		}
		if policy != 0 {
			t.Fatalf("policy = %d, want fifo (0)", policy)
		}
		p.order = field(t, out, "ORDER")
		return p
	}

	wide := run("8", "0")
	narrow := run("1", "1")
	if wide.procs != 1 || wide.host != 1 {
		t.Fatalf("GOMAXPROCS=8 got procs=%d host=%d, want 1 inside the bubble", wide.procs, wide.host)
	}
	if narrow.procs != 1 || narrow.host != 1 {
		t.Fatalf("GOMAXPROCS=1 got procs=%d host=%d, want 1", narrow.procs, narrow.host)
	}
	if wide.async != 0 || narrow.async != 0 {
		t.Fatalf("async preemption still on: wide=%d narrow=%d", wide.async, narrow.async)
	}
	if wide.order != narrow.order {
		t.Fatalf("GOMAXPROCS=8 and GOMAXPROCS=1 disagree on order:\n  8: %s\n  1: %s", wide.order, narrow.order)
	}
	if wide.order != "000102030405060708090a0b0c0d0e0f" {
		t.Fatalf("forced run is not ready order: %s", wide.order)
	}
	if wide.forced != 1 {
		t.Fatalf("GOMAXPROCS=8 asyncpreemptoff=0: forced=%d, want 1", wide.forced)
	}
	if narrow.forced != 0 {
		t.Fatalf("GOMAXPROCS=1 asyncpreemptoff=1: forced=%d, want 0 (the environment already agreed)", narrow.forced)
	}
}

// TestContractSchedPolicies proves the three-value policy setting: fifo is
// ready order for every seed; seeded is stable per seed across processes and
// differs from fifo at seed 42; and an unknown value stops the process.
func TestContractSchedPolicies(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:18",
		"hooks/runtime/proc.hook:70",
	)

	child := func(seed, policy string) string {
		t.Helper()
		out := mustChild(t, "TestChildSchedState", map[string]string{
			"OVERLAY_CHILD_SCHED": "1",
			"DSTSEED":             seed,
			"DSTSCHED":            policy,
			"GOMAXPROCS":          "1",
			"GODEBUG":             "asyncpreemptoff=1",
		}, 30*time.Second)
		return field(t, out, "ORDER")
	}

	const readyOrder = "000102030405060708090a0b0c0d0e0f"
	seeds := []string{"42", "7", "1234"}
	for _, seed := range seeds {
		if got := child(seed, "fifo"); got != readyOrder {
			t.Fatalf("fifo seed %s is not ready order: %s", seed, got)
		}
	}

	for _, seed := range seeds {
		first := child(seed, "seeded")
		for proc := 0; proc < 2; proc++ {
			if again := child(seed, "seeded"); again != first {
				t.Fatalf("seeded seed %s moved across processes: %s vs %s", seed, first, again)
			}
		}
		if seed == "42" && first == readyOrder {
			t.Fatalf("seeded seed 42 matches fifo: %s", first)
		}
	}
	if child("42", "seeded") == child("42", "fifo") {
		t.Fatal("seeded and fifo agree at the pinned seed 42")
	}

	out, err := runTestBinary(t, "TestChildSchedState", map[string]string{
		"OVERLAY_CHILD_SCHED": "1",
		"DSTSEED":             "42",
		"DSTSCHED":            "bogus",
		"GOMAXPROCS":          "1",
		"GODEBUG":             "asyncpreemptoff=1",
	}, 30*time.Second)
	if err == nil {
		t.Fatalf("DSTSCHED=bogus was accepted:\n%s", out)
	}
	if !strings.Contains(out, "DSTSCHED must be fifo, seeded, lifo, priority or pct:K") {
		t.Fatalf("DSTSCHED=bogus failed for the wrong reason:\n%s", out)
	}
}

// TestContractSchedLIFO proves lifo runs the newest-ready goroutine first. The
// probe parks A and B, then closes A's channel and then B's from one goroutine;
// with no yield between them B is the newest ready. The expected order is
// derived by hand: LIFO is "21", FIFO is "12".
func TestContractSchedLIFO(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:70")

	child := func(seed, policy string) string {
		t.Helper()
		out := mustChild(t, "TestChildSchedLIFO", map[string]string{
			"OVERLAY_CHILD_LIFO": "1",
			"DSTSEED":            seed,
			"DSTSCHED":           policy,
			"GOMAXPROCS":         "1",
			"GODEBUG":            "asyncpreemptoff=1",
		}, 30*time.Second)
		return field(t, out, "ORDER")
	}
	for _, seed := range []string{"42", "7", "1234"} {
		if got := child(seed, "fifo"); got != "12" {
			t.Fatalf("fifo seed %s ran %s, want 12 (A first, ready order)", seed, got)
		}
		if got := child(seed, "lifo"); got != "21" {
			t.Fatalf("lifo seed %s ran %s, want 21 (B, the newest ready, first)", seed, got)
		}
	}
}

// TestContractRunQueueShuffle proves the overflowing run queue shuffles at both
// sites with the seeded shuffle stream. The reach map records siteShuffle
// draws: spawning into a full local queue must make them at runqputslow, and
// draining the global batch afterwards must make more at runqputbatch. A
// fallback to cheaprandn, or a missing guard, produces no draw from this site.
func TestContractRunQueueShuffle(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:98",
		"hooks/runtime/proc.hook:104",
		"hooks/runtime/proc.hook:110",
		"hooks/runtime/proc.hook:116",
	)

	siteDraws := func(site uint32) uint64 {
		var total uint64
		for i := uint32(0); i < dstReachCapN(); i++ {
			_, s, count := dstReachAt(i)
			if s == site {
				total += uint64(count)
			}
		}
		return total
	}

	dstSetSeed(42)
	dstReachReset()
	dstReachEnable(1)
	defer dstReachEnable(0)
	const siteShuffle = 2

	const n = 300 // > local runq capacity: forces runqputslow
	gate := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			<-gate
		}()
	}

	// No child has run yet: any siteShuffle draw so far is runqputslow's.
	slowDraws := siteDraws(siteShuffle)
	if slowDraws == 0 {
		t.Fatalf("spawning into a full local queue made no seeded shuffle draw (runqputslow)")
	}

	close(gate)
	wg.Wait()

	// Draining the local queue pulls the global batch back through
	// runqputbatch, which must shuffle it with the same seeded site.
	if after := siteDraws(siteShuffle); after <= slowDraws {
		t.Fatalf("pulling the global queue made no seeded shuffle draw (before=%d after=%d)", slowDraws, after)
	}
	dstSetSeed(42)
}

// TestContractMapSeed proves map iteration draws from the map site, not the
// runtime fallback: the reach map records siteMap draws, the same seed over the
// same map reproduces the order, and a different seed moves it.
func TestContractMapSeed(t *testing.T) {
	declareContract(t, "hooks/runtime/rand.hook:32")

	const siteMap = 4
	dstSetSeed(42)
	dstReachReset()
	dstReachEnable(1)
	defer dstReachEnable(0)

	m := map[int]int{}
	for i := 0; i < 32; i++ {
		m[i] = i
	}
	iterate := func() string {
		var out []byte
		for k := range m {
			out = append(out, byte(k))
		}
		return string(out)
	}

	dstSetSeed(42)
	a := iterate()
	dstSetSeed(42)
	b := iterate()
	if a != b {
		t.Fatalf("same seed produced different map orders")
	}
	distinct := map[string]bool{a: true}
	for _, seed := range []uint64{7, 1234, 99, 5} {
		dstSetSeed(seed)
		distinct[iterate()] = true
	}
	if len(distinct) < 2 {
		t.Fatalf("five seeds produced one map order: iteration is not seeded")
	}

	var mapDraws uint64
	for i := uint32(0); i < dstReachCapN(); i++ {
		_, site, count := dstReachAt(i)
		if site == siteMap {
			mapDraws += uint64(count)
		}
	}
	if mapDraws == 0 {
		t.Fatalf("map creation/iteration made no siteMap draw: maps_rand fell back")
	}
	dstSetSeed(42)
}

// TestContractMathRandSeed proves the global math/rand source (runtime.rand)
// and NewSource's private seed (dstPrivateSeed) are seeded, while a deliberate
// fixed seed is the stock identity when the seam is off.
func TestContractMathRandSeed(t *testing.T) {
	declareContract(t,
		"hooks/runtime/rand.hook:28",
		"hooks/math/rand/rand.hook:20",
	)

	dstSetSeed(42)
	g1 := mrand.Int63()
	dstSetSeed(42)
	g2 := mrand.Int63()
	dstSetSeed(7)
	g3 := mrand.Int63()
	if g1 != g2 {
		t.Errorf("global math/rand is not reproducible: %d vs %d", g1, g2)
	}
	if g1 == g3 {
		t.Errorf("global math/rand ignores the seed")
	}

	src := func(seed uint64) int64 {
		dstSetSeed(seed)
		return mrand.New(mrand.NewSource(1)).Int63()
	}
	s1, s2, s3 := src(42), src(42), src(7)
	if s1 != s2 {
		t.Errorf("NewSource is not reproducible: %d vs %d", s1, s2)
	}
	if s1 == s3 {
		t.Errorf("NewSource ignores the seed")
	}

	// Seam off: an explicit seed is the stock seed. 5577006791947779410 is
	// math/rand's documented first Int63 for Source(1).
	dstSetSeed(0)
	if got := mrand.New(mrand.NewSource(1)).Int63(); got != 5577006791947779410 {
		t.Errorf("seam off changed a fixed NewSource seed: got %d", got)
	}
	dstSetSeed(42)
}

// TestContractCheapRandSeed proves the two runtime cheap draws are seeded. The
// probes call the same functions the scheduler and profiler call; omitting the
// hook makes them read the host-seeded per-M state, so two same-seed reads
// disagree.
func TestContractCheapRandSeed(t *testing.T) {
	declareContract(t,
		"hooks/runtime/rand.hook:36",
		"hooks/runtime/rand.hook:40",
	)

	dstSetSeed(42)
	a32 := dstCheapRandProbe()
	a64 := dstCheapRandU64Probe()
	dstSetSeed(42)
	b32 := dstCheapRandProbe()
	b64 := dstCheapRandU64Probe()
	dstSetSeed(7)
	c32 := dstCheapRandProbe()
	c64 := dstCheapRandU64Probe()
	if a32 != b32 {
		t.Errorf("cheaprand is not reproducible: %d vs %d", a32, b32)
	}
	if a64 != b64 {
		t.Errorf("cheaprandu64 is not reproducible: %d vs %d", a64, b64)
	}
	if a32 == c32 {
		t.Errorf("cheaprand ignores the seed")
	}
	if a64 == c64 {
		t.Errorf("cheaprandu64 ignores the seed")
	}
	dstSetSeed(42)
}

// TestContractCryptoRandSeed proves crypto/rand.Read is a seeded stream.
func TestContractCryptoRandSeed(t *testing.T) {
	declareContract(t, "hooks/crypto/internal/sysrand/rand.hook:28")

	read := func(seed uint64) string {
		dstSetSeed(seed)
		b := make([]byte, 32)
		if _, err := crand.Read(b); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", b)
	}
	a, b, c := read(42), read(42), read(7)
	if a != b {
		t.Fatalf("crypto/rand is not reproducible under one seed")
	}
	if a == c {
		t.Fatalf("crypto/rand ignores the seed")
	}
}
