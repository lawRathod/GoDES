//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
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

// TestContractSchedPCT proves the PCT-style policy: its order is a pure
// function of (seed, K) -- identical across three processes -- it moves when K
// moves at the pinned seed 42, and it is not the fifo order there.
func TestContractSchedPCT(t *testing.T) {
	declareContract(t,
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
			policy := "pct:" + k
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
		t.Fatalf("pct:2 and pct:5 agree at the pinned seed 42: %s", orders["42/2"])
	}
	for _, k := range []string{"2", "5"} {
		if orders["42/"+k] == readyOrder {
			t.Fatalf("pct:%s at seed 42 is the fifo order %s", k, readyOrder)
		}
	}
	if _, fifo := child("42", "fifo"); fifo != readyOrder {
		t.Fatalf("fifo at seed 42 ran %s, want %s", fifo, readyOrder)
	}
}

// TestContractSchedPCTInvalid proves pct fails closed: no K, an empty, zero,
// too large or non-numeric K stops the process instead of running fifo.
func TestContractSchedPCTInvalid(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:18")

	for _, v := range []string{"pct", "pct:", "pct:0", "pct:255", "pct:99999999999", "pct:x", "pct:3x", "pct3"} {
		out, err := runTestBinary(t, "TestChildSchedState", map[string]string{
			"OVERLAY_CHILD_SCHED": "1",
			"DSTSEED":             "42",
			"DSTSCHED":            v,
			"GOMAXPROCS":          "1",
			"GODEBUG":             "asyncpreemptoff=1",
		}, 30*time.Second)
		if err == nil {
			t.Fatalf("DSTSCHED=%s was accepted:\n%s", v, out)
		}
		if !strings.Contains(out, "DSTSCHED") {
			t.Fatalf("DSTSCHED=%s failed for the wrong reason:\n%s", v, out)
		}
	}
	// The bounds themselves are accepted.
	for _, v := range []string{"pct:1", "pct:254"} {
		out := mustChild(t, "TestChildSchedState", map[string]string{
			"OVERLAY_CHILD_SCHED": "1",
			"DSTSEED":             "42",
			"DSTSCHED":            v,
			"GOMAXPROCS":          "1",
			"GODEBUG":             "asyncpreemptoff=1",
		}, 30*time.Second)
		if !strings.HasPrefix(field(t, out, "SCHED"), "policy=4 ") {
			t.Fatalf("DSTSCHED=%s did not select pct:\n%s", v, out)
		}
	}
}
