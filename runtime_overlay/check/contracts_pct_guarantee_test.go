//go:build dstseed

package overlaycheck

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// This file is not part of the mutation-gated contract suite: it runs one
// process per seed, so it is a dedicated target (`make check-pct-guarantee`)
// rather than a test every omitted recipe pays for.

// TestChildPCTGuarantee runs the small ordering program under one policy and
// seed and prints whether its bug fired.
//
// The program is three workers, `rounds` rounds each, with two phases per
// round separated by a yield. Its trace uses two bytes per worker: a=w0p1,
// b=w0p2, c=w1p1, d=w1p2, e=w2p1, f=w2p2.
//
//	depth-1 bug: the first action is not w0's (a). A random permutation can
//	             put another worker first; fifo's spawn order cannot.
//	depth-2 bug: the trace contains c,b: w1's first phase immediately
//	             followed by w0's second phase. That needs w0 above w1 and a
//	             change point that demotes w1 between its phases. With no
//	             change point w1 either runs both phases (pct:1) or yields in
//	             round-robin (fifo), and c is followed by e or d, never b.
func TestChildPCTGuarantee(t *testing.T) {
	if os.Getenv("PCT_GUARANTEE_CHILD") != "1" {
		t.Skip("guarantee child probe")
	}
	program := os.Getenv("PCT_PROGRAM")
	rounds, err := strconv.Atoi(os.Getenv("PCT_ROUNDS"))
	if err != nil || rounds < 1 {
		t.Fatalf("PCT_ROUNDS=%q", os.Getenv("PCT_ROUNDS"))
	}
	trace := ""
	synctest.Test(t, func(t *testing.T) { trace = pctGuaranteeTrace(rounds) })
	hit := false
	switch program {
	case "depth1":
		hit = trace[0] != 'a'
	case "depth2":
		hit = depth2Hit(trace)
	default:
		t.Fatalf("PCT_PROGRAM=%q", program)
	}
	fmt.Printf("HIT %d\n", boolInt(hit))
	fmt.Printf("TRACE %s\n", trace)
}

// depth2Hit reports whether the first worker's phase 1 was interrupted by
// another worker's phase 2. The first worker is the one with the highest
// initial priority. Under pct:1 it runs phase 1 then phase 2 with no
// interruption; under fifo (spawn order a,b,c) the first worker's phase 2
// follows the other first phases, still before any other phase 2. Only a
// change point that demotes it between its phases lets another phase 2 run
// first, which is the two-constraint ordering bug.
func depth2Hit(trace string) bool {
	if len(trace) == 0 {
		return false
	}
	id := int(trace[0]-'a') / 2
	p1 := byte('a' + id*2)
	p2 := p1 + 1
	for i := 0; i < len(trace); i++ {
		if trace[i] != p1 {
			continue
		}
		var seenP1 [3]bool
		for j := i + 1; j < len(trace); j++ {
			c := trace[j]
			if c == p2 {
				break
			}
			other := int(c-'a') / 2
			if other == id {
				continue
			}
			if (c-'a')%2 == 0 {
				seenP1[other] = true
			} else if seenP1[other] {
				return true
			}
		}
	}
	return false
}

func pctGuaranteeTrace(rounds int) string {
	trace := make([]byte, 0, 6*rounds)
	var wg sync.WaitGroup
	wg.Add(3)
	for id := 0; id < 3; id++ {
		go func(id int) {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				trace = append(trace, byte('a'+id*2))
				runtime.Gosched()
				trace = append(trace, byte('a'+id*2+1))
				runtime.Gosched()
			}
		}(id)
	}
	wg.Wait()
	return string(trace)
}

// TestPCTGuarantee measures the empirical hit rate of the two programs over
// many seeds and checks it against the theorem's bound 1/(n*k^(d-1)), derived
// here from n, k and d, not from the scheduler's code. It also checks that
// fifo and pct:1 miss the depth-2 bug, which is what makes d meaningful.
func TestPCTGuarantee(t *testing.T) {
	if os.Getenv("PCT_GUARANTEE") != "1" {
		t.Skip("set PCT_GUARANTEE=1 (make check-pct-guarantee)")
	}
	const (
		n      = 3 // workers
		k      = 60
		rounds = 10
	)
	runs := 200
	if v := os.Getenv("PCT_RUNS"); v != "" {
		nr, err := strconv.Atoi(v)
		if err != nil || nr < 2 {
			t.Fatalf("PCT_RUNS=%q: want an integer >= 2", v)
		}
		runs = nr
	}
	type result struct {
		name    string
		policy  string
		program string
		hits    int
		bound   float64
	}
	run := func(policy, program string, depth int) result {
		t.Helper()
		env := map[string]string{
			"PCT_GUARANTEE_CHILD": "1",
			"PCT_PROGRAM":         program,
			"PCT_ROUNDS":          strconv.Itoa(rounds),
			"DSTSCHED":            policy,
			"GOMAXPROCS":          "1",
			"GODEBUG":             "asyncpreemptoff=1",
		}
		if strings.HasPrefix(policy, "pct:") {
			env["DSTPCTSTEPS"] = strconv.Itoa(k)
		}
		hits := 0
		for i := 0; i < runs; i++ {
			env["DSTSEED"] = strconv.Itoa(i + 1)
			out, err := runTestBinary(t, "TestChildPCTGuarantee", env, 30*time.Second)
			if err != nil {
				t.Fatalf("%s %s seed %d: %v\n%s", policy, program, i+1, err, tail(out, 8))
			}
			if field(t, out, "HIT") == "1" {
				hits++
			}
		}
		bound := 1 / (float64(n) * math.Pow(float64(k), float64(depth-1)))
		return result{name: policy + "/" + program, policy: policy, program: program, hits: hits, bound: bound}
	}

	results := []result{
		run("fifo", "depth1", 1),
		run("pct:1", "depth1", 1),
		run("pct:2", "depth1", 1),
		run("fifo", "depth2", 2),
		run("pct:1", "depth2", 2),
		run("pct:2", "depth2", 2),
	}

	lower := func(r result) float64 { return wilsonLower(r.hits, runs, 2.576) }
	for _, r := range results {
		t.Logf("%-18s hits=%3d/%d rate=%.4f bound=%.6f wilson99_low=%.4f",
			r.name, r.hits, runs, float64(r.hits)/float64(runs), r.bound, lower(r))
	}

	// fifo runs spawn order: w0 first (depth-1 safe) and round-robin (depth-2
	// safe).
	for _, r := range results {
		if r.policy == "fifo" && r.hits != 0 {
			t.Errorf("%s: fifo found the bug %d times, want 0", r.name, r.hits)
		}
	}
	// pct:1 is a random permutation with no demotion: it finds the depth-1
	// ordering bug (at least 1/n) but cannot split a worker's two phases, so
	// it never finds the depth-2 bug.
	if r := results[1]; lower(r) < r.bound {
		t.Errorf("%s: wilson lower bound %.4f < theoretical %.4f", r.name, lower(r), r.bound)
	}
	if r := results[4]; r.hits != 0 {
		t.Errorf("%s: pct:1 found the depth-2 bug %d times, want 0", r.name, r.hits)
	}
	// pct:2 finds the depth-1 bug at least as often as pct:1, and finds the
	// depth-2 bug at or above the theorem's bound.
	for _, ix := range []int{2, 5} {
		r := results[ix]
		if lower(r) < r.bound {
			t.Errorf("%s: wilson lower bound %.4f < theoretical %.4f", r.name, lower(r), r.bound)
		}
	}
	if results[5].hits <= results[4].hits {
		t.Errorf("pct:2 depth-2 hits %d did not exceed pct:1's %d", results[5].hits, results[4].hits)
	}
}

// wilsonLower is the one-sided Wilson score lower bound for a binomial
// proportion. It is derived here, not taken from the scheduler.
func wilsonLower(hits, n int, z float64) float64 {
	if n == 0 {
		return 0
	}
	p := float64(hits) / float64(n)
	den := 1 + z*z/float64(n)
	centre := p + z*z/(2*float64(n))
	margin := z * math.Sqrt(p*(1-p)/float64(n)+z*z/(4*float64(n)*float64(n)))
	return (centre - margin) / den
}

// tail returns the last n lines of s, for a child failure message.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
