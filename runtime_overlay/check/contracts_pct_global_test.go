//go:build dstseed

package overlaycheck

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// TestChildSchedPCTGlobal releases 300 parked pct goroutines at once, so the
// local run queue overflows into the global one, and prints every goroutine's
// initial priority and the order they ran in.
func TestChildSchedPCTGlobal(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_PCT_GLOBAL") != "1" {
		t.Skip("child probe")
	}
	synctest.Test(t, func(t *testing.T) {
		const n = 300
		type rec struct {
			id        int
			prio, ord uint64
		}
		recs := make([]rec, n)
		gates := make([]chan struct{}, n)
		got := make([]int, 0, n)
		var wg sync.WaitGroup
		wg.Add(n)
		for i := 0; i < n; i++ {
			gates[i] = make(chan struct{})
			go func(id int) {
				defer wg.Done()
				prio, ord := dstPrioProbe()
				recs[id] = rec{id: id, prio: prio, ord: ord}
				<-gates[id]
				got = append(got, id)
			}(i)
		}
		synctest.Wait()
		for i := 0; i < n; i++ {
			close(gates[i])
		}
		wg.Wait()
		for _, r := range recs {
			fmt.Printf("PRIO %d %d %d\n", r.id, r.prio, r.ord)
		}
		fmt.Printf("ORDER")
		for _, id := range got {
			fmt.Printf(" %d", id)
		}
		fmt.Println()
	})
}

// TestContractSchedPCTGlobal proves the fairness branch does not bypass pct's
// priority pick when a local-queue overflow moved part of the runnable set to
// the global queue. The expected order is derived from the goroutines' printed
// initial priorities (descending, spawn ordinal on a tie), not from the pick.
func TestContractSchedPCTGlobal(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:157")

	out := mustChild(t, "TestChildSchedPCTGlobal", map[string]string{
		"OVERLAY_CHILD_PCT_GLOBAL": "1",
		"DSTSEED":                  "42",
		"DSTSCHED":                 "pct:1",
		"DSTPCTSTEPS":              "1000",
		"GOMAXPROCS":               "1",
		"GODEBUG":                  "asyncpreemptoff=1",
	}, 30*time.Second)
	const n = 300
	type rec struct {
		prio, ord uint64
	}
	recs := make([]rec, n)
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "PRIO ") {
			continue
		}
		var id int
		var r rec
		if _, err := fmt.Sscanf(line, "PRIO %d %d %d", &id, &r.prio, &r.ord); err != nil || id < 0 || id >= n {
			t.Fatalf("bad PRIO line %q: %v", line, err)
		}
		recs[id] = r
	}
	fields := strings.Fields(field(t, out, "ORDER"))
	if len(fields) != n {
		t.Fatalf("ORDER has %d ids, want %d", len(fields), n)
	}
	got := make([]int, n)
	for i, f := range fields {
		v, err := strconv.Atoi(f)
		if err != nil {
			t.Fatalf("bad ORDER id %q", f)
		}
		got[i] = v
	}
	want := make([]int, n)
	for i := range want {
		want[i] = i
	}
	sort.SliceStable(want, func(i, j int) bool {
		a, b := recs[want[i]], recs[want[j]]
		if a.prio != b.prio {
			return a.prio > b.prio
		}
		return a.ord < b.ord
	})
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pct global order[%d] = %d, want %d (priority order violated)", i, got[i], want[i])
		}
	}
}
