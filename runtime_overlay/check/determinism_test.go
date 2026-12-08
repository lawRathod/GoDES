//go:build dstseed

package overlaycheck

import (
	crand "crypto/rand"
	"crypto/sha256"
	"fmt"
	mrand "math/rand"
	"os"
	"runtime"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// probeDigests is one child process's canonical result for every probe.
func probeDigests(t *testing.T, seed uint64) map[string]string {
	out := map[string]string{}
	digestOf := func(parts ...string) string {
		sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
		return fmt.Sprintf("%x", sum[:8])
	}

	dstSetSeed(seed)
	out["select"] = fmt.Sprintf("%08x", selectSignature())

	dstSetSeed(seed)
	out["runq"] = digestOf(runqSignature(16))

	// Overflow exercises runqputslow and runqputbatch at one P.
	dstSetSeed(seed)
	out["shuffle"] = digestOf(runqSignature(300))

	dstSetSeed(seed)
	out["mathrand"] = digestOf(fmt.Sprintf("%d", mrand.Int63()), fmt.Sprintf("%d", mrand.New(mrand.NewSource(1)).Int63()))

	dstSetSeed(seed)
	cb := make([]byte, 32)
	if _, err := crand.Read(cb); err != nil {
		panic(err)
	}
	out["cryptorand"] = digestOf(fmt.Sprintf("%x", cb))

	// Timer heap order: sixteen timers with the same deadline.
	dstSetSeed(seed)
	var timerOrder []byte
	synctest.Test(t, func(t *testing.T) {
		ch := make(chan int, 16)
		for i := 0; i < 16; i++ {
			i := i
			time.AfterFunc(time.Second, func() { ch <- i })
		}
		for i := 0; i < 16; i++ {
			timerOrder = append(timerOrder, byte('a'+<-ch))
		}
	})
	out["timer"] = digestOf(string(timerOrder))

	dstSetSeed(seed)
	actor := actorIdentity()
	out["addr"] = digestOf(fmt.Sprintf("%016x", actor),
		fmt.Sprintf("%016x", decisionValue(actor, 3, 0)),
		fmt.Sprintf("%016x", decisionValue(actor, 1, 0)))

	// Trace hash over a fixed spawn/park/wake workload.
	dstSetSeed(seed)
	dstTraceReset()
	dstTraceEnable(1)
	synctest.Test(t, func(t *testing.T) {
		ch := make(chan struct{})
		go func() { <-ch }()
		synctest.Wait()
		close(ch)
	})
	events, hash := dstTraceStats()
	dstTraceEnable(0)
	out["trace"] = digestOf(fmt.Sprintf("%d", events), fmt.Sprintf("%016x", hash))
	return out
}

func TestDeterminismChild(t *testing.T) {
	if os.Getenv("OVERLAY_DET_CHILD") != "1" {
		t.Skip("child probe")
	}
	values := probeDigests(t, dstSeedValue())
	if os.Getenv("DSTDET_NOISE") == "1" {
		// Deliberate nondeterminism for the driver's negative control: one
		// probe value depends on the process, not on the schedule.
		values["select"] += fmt.Sprintf("-noise%08d", os.Getpid())
	}
	for name, value := range values {
		fmt.Printf("DIGEST %s %s\n", name, value)
	}
}

// TestCrossProcessDeterminism runs each probe in 3 fresh processes for each of
// 3 seeds, in both run-queue policies. Every probe must agree within a seed;
// seed-sensitive probes must differ across seeds. DSTDET_NOISE=1 makes the
// select probe deliberately nondeterministic, which this test must reject.
func TestCrossProcessDeterminism(t *testing.T) {
	seeds := []string{"42", "7", "1234"}
	modes := []struct {
		name   string
		fifo   string
		probes []string
	}{
		// Map iteration has its own cross-process contract below
		// (TestContractMapHashCrossProcess): the runtime hash key and the
		// iterator offsets both follow DSTSEED, so map order is reproducible
		// across processes.
		{"fifo", "1", []string{"select", "runq", "shuffle", "mathrand", "cryptorand", "timer", "addr", "trace"}},
		{"seeded", "0", []string{"select", "runq", "shuffle", "mathrand", "cryptorand", "timer", "addr", "trace"}},
	}

	for _, mode := range modes {
		// observed[probe][seed] = one digest per process
		observed := map[string]map[string][]string{}
		for _, seed := range seeds {
			for proc := 0; proc < 3; proc++ {
				env := map[string]string{
					"OVERLAY_DET_CHILD": "1",
					"DSTSEED":           seed,
					"DSTSCHED_FIFO":     mode.fifo,
					"GOMAXPROCS":        "1",
					"GODEBUG":           "asyncpreemptoff=1",
				}
				if noise := os.Getenv("DSTDET_NOISE"); noise != "" {
					env["DSTDET_NOISE"] = noise
				}
				out := mustChild(t, "TestDeterminismChild", env, 60*time.Second)
				values := map[string]string{}
				for _, line := range strings.Split(out, "\n") {
					fields := strings.Fields(line)
					if len(fields) == 3 && fields[0] == "DIGEST" {
						values[fields[1]] = fields[2]
					}
				}
				for _, probe := range mode.probes {
					v, ok := values[probe]
					if !ok {
						t.Fatalf("%s seed %s process %d: no digest for probe %s\n%s", mode.name, seed, proc, probe, out)
					}
					if observed[probe] == nil {
						observed[probe] = map[string][]string{}
					}
					observed[probe][seed] = append(observed[probe][seed], v)
				}
			}
		}

		for _, probe := range mode.probes {
			if err := compareProbe(probe, seeds, observed[probe], probe != "runq" || mode.fifo == "0"); err != nil {
				t.Errorf("mode %s: %v", mode.name, err)
			}
		}
	}
}

// compareProbe enforces the two halves of the determinism claim: one digest per
// seed, and (for seed-sensitive probes) distinct digests across seeds. It is a
// pure function so the negative control can test it without subprocesses.
func compareProbe(name string, seeds []string, perSeed map[string][]string, seedSensitive bool) error {
	for _, seed := range seeds {
		values := perSeed[seed]
		if len(values) < 2 {
			return fmt.Errorf("probe %s seed %s: only %d process result(s)", name, seed, len(values))
		}
		sort.Strings(values)
		for i := 1; i < len(values); i++ {
			if values[i] != values[0] {
				return fmt.Errorf("probe %s seed %s is nondeterministic across processes: %v", name, seed, values)
			}
		}
	}
	if !seedSensitive {
		var first, firstSeed string
		for _, seed := range seeds {
			v := perSeed[seed][0]
			if first == "" {
				first, firstSeed = v, seed
			} else if v != first {
				return fmt.Errorf("probe %s should be invariant but seed %s gave %s and seed %s gave %s", name, firstSeed, first, seed, v)
			}
		}
		return nil
	}
	seen := map[string]string{}
	for _, seed := range seeds {
		v := perSeed[seed][0]
		if other, ok := seen[v]; ok {
			return fmt.Errorf("probe %s does not react to the seed: seeds %s and %s both gave %s", name, other, seed, v)
		}
		seen[v] = seed
	}
	return nil
}

// mapOrderSignature builds int- and string-keyed maps, grows them, and records
// iteration order. Both the process-wide hash key (which places keys in
// buckets) and the per-iterator start offsets come from DSTSEED, so the whole
// string is a function of the seed.
func mapOrderSignature() string {
	var b strings.Builder

	ints := make(map[int]int, 1024)
	for i := 0; i < 1024; i++ {
		ints[i*7919] = i
	}
	for k := range ints {
		fmt.Fprintf(&b, "i%d,", k)
	}
	b.WriteByte('|')

	strs := make(map[string]int, 512)
	for i := 0; i < 512; i++ {
		// 53 bytes takes memhash past its 48-byte multi-block path.
		strs[fmt.Sprintf("%048d-%04d", i*2654435761, i)] = i
	}
	for k := range strs {
		b.WriteString(k)
		b.WriteByte(',')
	}
	b.WriteByte('|')

	// Delete a third, then grow: tombstones and a rehash after the first
	// iteration must not change the order two processes produce.
	for i := 0; i < 1024; i += 3 {
		delete(ints, i*7919)
	}
	for i := 1024; i < 2048; i++ {
		ints[1<<40+i*104729] = i
	}
	for k := range ints {
		fmt.Fprintf(&b, "g%d,", k)
	}
	return b.String()
}

func TestChildMapOrder(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_MAPORDER") != "1" {
		t.Skip("child probe")
	}
	runtime.GOMAXPROCS(1)
	dstSetSeed(dstSeedValue())
	fmt.Printf("MAPORDER %s\n", digest(mapOrderSignature()))
	fmt.Printf("AES %d\n", boolInt(dstMapAESProbe()))
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// TestContractMapHashCrossProcess proves the process-wide map hash key is
// derived from DSTSEED. The same probe runs in three fresh processes for three
// seeds; within a seed the order must agree, and across seeds it must differ.
// The first leg accepts whichever hash the host provides, AES or fallback. The
// second leg turns AES off so hashkey, not aeskeysched, places the keys.
func TestContractMapHashCrossProcess(t *testing.T) {
	declareContract(t,
		"hooks/runtime/proc.hook:99",
		"hooks/runtime/proc.hook:104",
		"hooks/runtime/rand.hook:48",
	)

	seeds := []string{"42", "7", "1234"}
	modes := []struct {
		name    string
		godebug string
		wantAES string // "" accepts whichever hash the host provides
	}{
		{"host", "asyncpreemptoff=1", ""},
		{"fallback", "asyncpreemptoff=1,cpu.aes=off", "0"},
	}

	for _, mode := range modes {
		perSeed := map[string][]string{}
		for _, seed := range seeds {
			for proc := 0; proc < 3; proc++ {
				out := mustChild(t, "TestChildMapOrder", map[string]string{
					"OVERLAY_CHILD_MAPORDER": "1",
					"DSTSEED":                seed,
					"GOMAXPROCS":             "1",
					"GODEBUG":                mode.godebug,
				}, 60*time.Second)
				if aes := field(t, out, "AES"); mode.wantAES != "" && aes != mode.wantAES {
					t.Fatalf("mode %s seed %s process %d: AES=%s, want %s\n%s",
						mode.name, seed, proc, aes, mode.wantAES, out)
				}
				perSeed[seed] = append(perSeed[seed], field(t, out, "MAPORDER"))
			}
		}
		if err := compareProbe("map", seeds, perSeed, true); err != nil {
			t.Errorf("mode %s: %v", mode.name, err)
		}
	}
}

// TestDeterminismNegativeControl feeds compareProbe a probe that disagrees with
// itself, proving the driver rejects noise rather than only accepting quiet.
func TestDeterminismNegativeControl(t *testing.T) {
	seeds := []string{"42", "7"}
	err := compareProbe("noisy", seeds, map[string][]string{
		"42": {"aaaa", "bbbb"},
		"7":  {"cccc", "cccc"},
	}, true)
	if err == nil || !strings.Contains(err.Error(), "nondeterministic") {
		t.Fatalf("compareProbe accepted a nondeterministic probe: %v", err)
	}
	err = compareProbe("flat", seeds, map[string][]string{
		"42": {"same", "same"},
		"7":  {"same", "same"},
	}, true)
	if err == nil || !strings.Contains(err.Error(), "does not react to the seed") {
		t.Fatalf("compareProbe accepted a seed-insensitive probe: %v", err)
	}
}
