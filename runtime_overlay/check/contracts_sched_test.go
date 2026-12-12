//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// ---- child probes --------------------------------------------------------

// TestChildSchedPriority installs the node -> class table named by
// OVERLAY_PRIO_TABLE ("node=class,..."), then spawns nine goroutines from one
// goroutine without yielding: goroutine i runs on node i%3+1. They all sit in
// the local run queue, in spawn order, when the spawner parks, so the order
// they start in is the pick order.
func TestChildSchedPriority(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_PRIO") != "1" {
		t.Skip("child probe")
	}
	for _, kv := range strings.Split(os.Getenv("OVERLAY_PRIO_TABLE"), ",") {
		node, class, ok := strings.Cut(kv, "=")
		n, err1 := strconv.Atoi(node)
		c, err2 := strconv.Atoi(class)
		if !ok || err1 != nil || err2 != nil {
			t.Fatalf("bad OVERLAY_PRIO_TABLE entry %q", kv)
		}
		dstSetNodePrio(uint32(n), uint32(c))
	}
	policy, _, _, _ := dstSchedState()
	order := ""
	synctest.Test(t, func(t *testing.T) {
		const n = 9
		var ticket atomic.Int64
		got := make([]byte, n)
		var wg sync.WaitGroup
		wg.Add(n)
		for i := 0; i < n; i++ {
			dstNodeSet(uint32(i%3 + 1))
			go func(id int) {
				defer wg.Done()
				got[int(ticket.Add(1))-1] = byte(id)
			}(i)
		}
		dstNodeSet(0)
		wg.Wait()
		order = fmt.Sprintf("%x", got)
	})
	fmt.Printf("POLICY %d\n", policy)
	fmt.Printf("ORDER %s\n", order)
}

// ---- contracts -----------------------------------------------------------

// TestContractSchedPriority proves the priority policy runs the goroutines of
// the higher-class node first and keeps ready (spawn) order within a class,
// and that a different table gives a different order. Goroutine i is on node
// i%3+1, so nodes hold {0,3,6}, {1,4,7} and {2,5,8}. The orders are derived by
// hand from the tables:
//
//	table A 1=1,2=3,3=2: node 2 (1,4,7), node 3 (2,5,8), node 1 (0,3,6)
//	table B 1=3,2=1,3=2: node 1 (0,3,6), node 3 (2,5,8), node 2 (1,4,7)
//
// fifo ignores the table and runs spawn order.
func TestContractSchedPriority(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:70",
		"hooks/runtime/proc.hook:135",
		"hooks/runtime/proc.hook:137",
	)

	child := func(seed, policy, table string) (uint32, string) {
		t.Helper()
		out := mustChild(t, "TestChildSchedPriority", map[string]string{
			"OVERLAY_CHILD_PRIO": "1",
			"OVERLAY_PRIO_TABLE": table,
			"DSTSEED":            seed,
			"DSTSCHED":           policy,
			"GOMAXPROCS":         "1",
			"GODEBUG":            "asyncpreemptoff=1",
		}, 30*time.Second)
		p, err := strconv.ParseUint(field(t, out, "POLICY"), 10, 32)
		if err != nil {
			t.Fatalf("bad POLICY line: %v\n%s", err, out)
		}
		return uint32(p), field(t, out, "ORDER")
	}

	const (
		tableA = "1=1,2=3,3=2"
		tableB = "1=3,2=1,3=2"
		wantA  = "010407020508000306"
		wantB  = "000306020508010407"
		spawn  = "000102030405060708"
	)
	for _, seed := range []string{"42", "7"} {
		policy, got := child(seed, "priority", tableA)
		if policy != 3 {
			t.Fatalf("DSTSCHED=priority reported policy %d, want 3", policy)
		}
		if got != wantA {
			t.Fatalf("priority table A seed %s ran %s, want %s", seed, got, wantA)
		}
		if _, got := child(seed, "priority", tableB); got != wantB {
			t.Fatalf("priority table B seed %s ran %s, want %s", seed, got, wantB)
		}
		if _, got := child(seed, "fifo", tableA); got != spawn {
			t.Fatalf("fifo with a priority table seed %s ran %s, want spawn order %s", seed, got, spawn)
		}
	}
}

// TestContractSchedRandPrio proves the renamed randprio policy: its order is a
// pure function of (seed, K) -- identical across three processes -- it moves
// when K moves at the pinned seed 42, and it is not the fifo order there.
func TestContractSchedRandPrio(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:18",
		"hooks/runtime/proc.hook:70",
		"hooks/runtime/proc.hook:135",
		"hooks/runtime/proc.hook:137",
	)

	child := func(seed, policy string) (string, string) {
		t.Helper()
		out := mustChild(t, "TestChildSchedState", map[string]string{
			"OVERLAY_CHILD_SCHED": "1",
			"DSTSEED":             seed,
			"DSTSCHED":            policy,
			"GOMAXPROCS":          "1",
			"GODEBUG":             "asyncpreemptoff=1",
		}, 30*time.Second)
		return field(t, out, "SCHED"), field(t, out, "ORDER")
	}

	const readyOrder = "000102030405060708090a0b0c0d0e0f"
	orders := map[string]string{}
	for _, seed := range []string{"42", "7", "1234"} {
		for _, k := range []string{"2", "5"} {
			policy := "randprio:" + k
			state, first := child(seed, policy)
			if !strings.HasPrefix(state, "policy=4 ") {
				t.Fatalf("DSTSCHED=%s reported %q, want policy=4", policy, state)
			}
			for proc := 0; proc < 2; proc++ {
				if _, again := child(seed, policy); again != first {
					t.Fatalf("%s seed %s moved across processes: %s vs %s", policy, seed, first, again)
				}
			}
			orders[seed+"/"+k] = first
		}
	}
	if orders["42/2"] == orders["42/5"] {
		t.Fatalf("randprio:2 and randprio:5 agree at the pinned seed 42: %s", orders["42/2"])
	}
	for _, k := range []string{"2", "5"} {
		if orders["42/"+k] == readyOrder {
			t.Fatalf("randprio:%s at seed 42 is the fifo order %s", k, readyOrder)
		}
	}
	if _, fifo := child("42", "fifo"); fifo != readyOrder {
		t.Fatalf("fifo at seed 42 ran %s, want %s", fifo, readyOrder)
	}
}

// TestContractSchedPCTInvalid proves both parameterized policies fail closed:
// randprio needs K in 1..254, and pct needs d in 1..1024 plus a step budget.
// A missing or malformed value stops the process instead of running fifo.
func TestContractSchedPCTInvalid(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:18")

	base := map[string]string{
		"OVERLAY_CHILD_SCHED": "1",
		"DSTSEED":             "42",
		"GOMAXPROCS":          "1",
		"GODEBUG":             "asyncpreemptoff=1",
	}
	for _, v := range []string{
		"randprio", "randprio:", "randprio:0", "randprio:255", "randprio:x", "randprio3",
		"pct", "pct:", "pct:0", "pct:1025", "pct:99999999999", "pct:x", "pct:3x", "pct3",
		"bogus",
	} {
		env := map[string]string{"DSTSCHED": v}
		for k, val := range base {
			env[k] = val
		}
		out, err := runTestBinary(t, "TestChildSchedState", env, 30*time.Second)
		if err == nil {
			t.Fatalf("DSTSCHED=%s was accepted:\n%s", v, out)
		}
		if !strings.Contains(out, "DSTSCHED") {
			t.Fatalf("DSTSCHED=%s failed for the wrong reason:\n%s", v, out)
		}
	}
	// pct:d with no step budget is refused, not guessed.
	env := map[string]string{"DSTSCHED": "pct:2"}
	for k, val := range base {
		env[k] = val
	}
	if out, err := runTestBinary(t, "TestChildSchedState", env, 30*time.Second); err == nil {
		t.Fatalf("DSTSCHED=pct:2 without DSTPCTSTEPS was accepted:\n%s", out)
	} else if !strings.Contains(out, "DSTPCTSTEPS") {
		t.Fatalf("DSTSCHED=pct:2 failed for the wrong reason:\n%s", out)
	}
	// A malformed step budget is refused too.
	for _, v := range []string{"0", "x", "2147483648"} {
		env := map[string]string{"DSTSCHED": "pct:2", "DSTPCTSTEPS": v}
		for k, val := range base {
			env[k] = val
		}
		if out, err := runTestBinary(t, "TestChildSchedState", env, 30*time.Second); err == nil {
			t.Fatalf("DSTPCTSTEPS=%s was accepted:\n%s", v, out)
		}
	}
	// The bounds themselves are accepted.
	for _, v := range []string{"randprio:1", "randprio:254"} {
		env := map[string]string{"DSTSCHED": v}
		for k, val := range base {
			env[k] = val
		}
		out := mustChild(t, "TestChildSchedState", env, 30*time.Second)
		if !strings.HasPrefix(field(t, out, "SCHED"), "policy=4 ") {
			t.Fatalf("DSTSCHED=%s did not select randprio:\n%s", v, out)
		}
	}
	for _, v := range []string{"pct:1", "pct:1024"} {
		env := map[string]string{"DSTSCHED": v, "DSTPCTSTEPS": "10"}
		for k, val := range base {
			env[k] = val
		}
		out := mustChild(t, "TestChildSchedState", env, 30*time.Second)
		if !strings.HasPrefix(field(t, out, "SCHED"), "policy=5 ") {
			t.Fatalf("DSTSCHED=%s did not select pct:\n%s", v, out)
		}
	}
}

// ---- real PCT -----------------------------------------------------------

// TestChildSchedPCT is the real-PCT probe. It prints the policy, d, k, the
// drawn change points and the scheduling-decision count; the calling
// goroutine's initial priority and spawn ordinal; a short two/three-worker
// trace; and, under OVERLAY_PCT_TIE=1, the order eight tied goroutines run in
// when released in reverse spawn order.
func TestChildSchedPCT(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_PCT") != "1" {
		t.Skip("child probe")
	}
	policy, _, _, _ := dstSchedState()
	depth, steps := dstSchedDepth(), dstSchedSteps()
	tieMode := os.Getenv("OVERLAY_PCT_TIE") == "1"
	synctest.Test(t, func(t *testing.T) {
		prio, ord := dstPrioProbe()
		n := dstPrioChangePointN()
		points := make([]string, n)
		for i := uint32(0); i < n; i++ {
			points[i] = strconv.FormatUint(uint64(dstPrioChangePointAt(i)), 10)
		}
		pointText := "-"
		if n > 0 {
			pointText = strings.Join(points, ",")
		}
		order := pctTrace(3, 3)
		fmt.Printf("PCT policy=%d depth=%d steps=%d points=%d step_count=%d prio=%d ord=%d\n",
			policy, depth, steps, n, dstPrioStepCount(), prio, ord)
		fmt.Printf("POINTS %s\n", pointText)
		fmt.Printf("ORDER %s\n", order)
		if tieMode {
			fmt.Printf("TIE %s\n", pctTieOrder(8))
		}
	})
}

// pctTrace runs n workers that each append their id and yield iters times.
// With one P and no demotion the trace alternates; a pct change point that
// demotes the running worker makes the same id appear twice in a row.
func pctTrace(n, iters int) string {
	trace := make([]byte, 0, n*iters)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iters; j++ {
				trace = append(trace, byte('a'+id))
				runtime.Gosched()
			}
		}(i)
	}
	wg.Wait()
	return string(trace)
}

// pctTieOrder parks n goroutines on their own channels, then releases them in
// reverse spawn order without yielding. Equal priorities therefore expose
// only the spawn-ordinal tie-break: with it the trace is a..h, without it the
// ready order h..a.
func pctTieOrder(n int) string {
	chans := make([]chan struct{}, n)
	for i := range chans {
		chans[i] = make(chan struct{})
	}
	got := make([]byte, 0, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(id int) {
			defer wg.Done()
			<-chans[id]
			got = append(got, byte('a'+id))
		}(i)
	}
	synctest.Wait()
	for i := n - 1; i >= 0; i-- {
		close(chans[i])
	}
	wg.Wait()
	return string(got)
}

// TestContractSchedPCT proves the real PCT recipes: the step counter's change
// points demote the running goroutine, the initial priority is above d, and a
// forced tie follows the spawn ordinal. It also proves the whole schedule is a
// pure function of (seed, d, k) across processes.
func TestContractSchedPCT(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:18",
		"hooks/runtime/proc.hook:70",
		"hooks/runtime/proc.hook:135",
		"hooks/runtime/proc.hook:137",
		"hooks/runtime/proc.hook:153",
		"hooks/runtime/proc.hook:155",
	)

	type probe struct {
		policy    uint32
		depth     uint32
		steps     uint32
		points    []uint32
		stepCount uint64
		prio      uint64
		ord       uint64
		order     string
		tie       string
	}
	child := func(seed, policy string, extra map[string]string) probe {
		t.Helper()
		env := map[string]string{
			"OVERLAY_CHILD_PCT": "1",
			"DSTSEED":           seed,
			"DSTSCHED":          policy,
			"GOMAXPROCS":        "1",
			"GODEBUG":           "asyncpreemptoff=1",
		}
		for k, v := range extra {
			env[k] = v
		}
		out := mustChild(t, "TestChildSchedPCT", env, 30*time.Second)
		var p probe
		line := field(t, out, "PCT")
		if _, err := fmt.Sscanf(line, "policy=%d depth=%d steps=%d points=%d step_count=%d prio=%d ord=%d",
			&p.policy, &p.depth, &p.steps, new(uint32), &p.stepCount, &p.prio, &p.ord); err != nil {
			t.Fatalf("bad PCT line %q: %v", line, err)
		}
		if pointText := field(t, out, "POINTS"); pointText != "-" {
			for _, one := range strings.Split(pointText, ",") {
				v, err := strconv.ParseUint(one, 10, 32)
				if err != nil {
					t.Fatalf("bad change point %q", one)
				}
				p.points = append(p.points, uint32(v))
			}
		}
		p.order = field(t, out, "ORDER")
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "TIE ") {
				p.tie = strings.TrimSpace(strings.TrimPrefix(line, "TIE"))
			}
		}
		return p
	}

	// The initial priority is above d, and pct:1 has no change points.
	for _, seed := range []string{"42", "7"} {
		a := child(seed, "pct:1", map[string]string{"DSTPCTSTEPS": "100"})
		if a.policy != 5 || a.depth != 1 || a.steps != 100 {
			t.Fatalf("pct:1 seed %s reported policy=%d depth=%d steps=%d", seed, a.policy, a.depth, a.steps)
		}
		if len(a.points) != 0 {
			t.Fatalf("pct:1 seed %s drew change points %v", seed, a.points)
		}
		if a.prio <= 1 {
			t.Fatalf("pct:1 seed %s initial priority = %d, want > 1 (above d)", seed, a.prio)
		}
		b := child(seed, "pct:1", map[string]string{"DSTPCTSTEPS": "100"})
		if a.order != b.order || a.prio != b.prio || a.ord != b.ord {
			t.Fatalf("pct:1 seed %s moved across processes: %+v vs %+v", seed, a, b)
		}
	}

	// d-1 change points, all inside [1,k], stable across processes.
	for _, tc := range []struct {
		policy, steps string
		wantPoints    int
	}{
		{"pct:2", "50", 1},
		{"pct:3", "50", 2},
	} {
		for _, seed := range []string{"42", "7"} {
			env := map[string]string{"DSTPCTSTEPS": tc.steps}
			a := child(seed, tc.policy, env)
			if a.prio <= uint64(a.depth) {
				t.Fatalf("%s seed %s initial priority = %d, want above d=%d", tc.policy, seed, a.prio, a.depth)
			}
			if len(a.points) != tc.wantPoints {
				t.Fatalf("%s seed %s drew %v, want %d points", tc.policy, seed, a.points, tc.wantPoints)
			}
			for _, p := range a.points {
				if p < 1 || p > 50 {
					t.Fatalf("%s seed %s change point %d outside [1,50]", tc.policy, seed, p)
				}
			}
			b := child(seed, tc.policy, env)
			if a.order != b.order || strings.Join(uintStrings(a.points), ",") != strings.Join(uintStrings(b.points), ",") {
				t.Fatalf("%s seed %s moved across processes: %+v vs %+v", tc.policy, seed, a, b)
			}
		}
	}

	// A change point that fires changes the run-queue order; without the
	// execute hook pct:2 is indistinguishable from pct:1. At least one seed in
	// this fixed set must show the difference. k=20 is inside every run, so
	// each seed applies its drawn point.
	changed := 0
	for seed := 1; seed <= 4; seed++ {
		s := strconv.Itoa(seed)
		one := child(s, "pct:1", map[string]string{"DSTPCTSTEPS": "20"})
		two := child(s, "pct:2", map[string]string{"DSTPCTSTEPS": "20"})
		if one.order != two.order {
			changed++
		}
	}
	if changed == 0 {
		t.Fatal("pct:2 never differed from pct:1 in four seeds: the change points are ignored")
	}

	// A forced priority tie follows spawn order, not ready order.
	tied := child("42", "pct:1", map[string]string{"DSTPCTSTEPS": "100", "DST_PCT_TIE": "1", "OVERLAY_PCT_TIE": "1"})
	if tied.tie != "abcdefgh" {
		t.Fatalf("tied pct order = %q, want spawn order abcdefgh", tied.tie)
	}
}

func uintStrings(in []uint32) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = strconv.FormatUint(uint64(v), 10)
	}
	return out
}
