//go:build dstseed

package overlaycheck

import (
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/json"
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

// probeGoldenFile pins every probe's digest for every seed and scheduling mode
// the cross-process driver runs. The values are a function of the seeded
// runtime, not of the host or the toolchain: go1.27.3 and go1.27.4 produce the
// same table. A change here is a change in the instrument, so it must be made
// on purpose and reviewed as a diff.
const (
	probeGoldenPath    = "determinism_goldens.json"
	probeGoldenComment = "Expected digests for the cross-process determinism driver in determinism_test.go. " +
		"Regenerate on purpose with `make goldens` from the repository root, then review the diff. " +
		"Both supported toolchains (go1.27.3 and go1.27.4) produce this same table."
)

type probeGoldenFile struct {
	Comment string            `json:"comment"`
	Goldens map[string]string `json:"goldens"`
}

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
		sched  string
		probes []string
	}{
		// Map iteration has its own cross-process contract below
		// (TestContractMapHashCrossProcess): the runtime hash key and the
		// iterator offsets both follow DSTSEED, so map order is reproducible
		// across processes.
		{"fifo", "fifo", []string{"select", "runq", "shuffle", "mathrand", "cryptorand", "timer", "addr", "trace"}},
		{"seeded", "seeded", []string{"select", "runq", "shuffle", "mathrand", "cryptorand", "timer", "addr", "trace"}},
	}

	// got[mode/seed/probe] = the digest every process agreed on. It becomes the
	// committed table under DSTGOLDEN_UPDATE and is compared with it otherwise.
	got := map[string]string{}
	for _, mode := range modes {
		// observed[probe][seed] = one digest per process
		observed := map[string]map[string][]string{}
		for _, seed := range seeds {
			for proc := 0; proc < 3; proc++ {
				env := map[string]string{
					"OVERLAY_DET_CHILD": "1",
					"DSTSEED":           seed,
					"DSTSCHED":          mode.sched,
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
			if err := compareProbe(probe, seeds, observed[probe], probe != "runq" || mode.sched != "fifo"); err != nil {
				t.Errorf("mode %s: %v", mode.name, err)
			}
			for _, seed := range seeds {
				key := probeGoldenKey(mode.name, seed, probe)
				if got[key] != "" && got[key] != observed[probe][seed][0] {
					t.Fatalf("probe %s produced two digests in this run: %s and %s", key, got[key], observed[probe][seed][0])
				}
				got[key] = observed[probe][seed][0]
			}
		}
	}
	// Map iteration order is pinned too. TestContractMapHashCrossProcess
	// proves the runtime hash key follows DSTSEED; this records the actual
	// digests in both hash modes, so a change that moves every process the
	// same way still fails.
	mapModes := []struct {
		name    string
		godebug string
		wantAES string // "" accepts whichever hash the host provides
	}{
		{"host", "asyncpreemptoff=1", ""},
		{"fallback", "asyncpreemptoff=1,cpu.aes=off", "0"},
	}
	for _, mode := range mapModes {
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
					t.Fatalf("map mode %s seed %s process %d: AES=%s, want %s\n%s",
						mode.name, seed, proc, aes, mode.wantAES, out)
				}
				perSeed[seed] = append(perSeed[seed], field(t, out, "MAPORDER"))
			}
		}
		if err := compareProbe("maphash/"+mode.name, seeds, perSeed, true); err != nil {
			t.Errorf("map mode %s: %v", mode.name, err)
		}
		for _, seed := range seeds {
			key := "maphash/" + mode.name + "/" + seed
			if got[key] != "" && got[key] != perSeed[seed][0] {
				t.Fatalf("probe %s produced two digests in this run: %s and %s", key, got[key], perSeed[seed][0])
			}
			got[key] = perSeed[seed][0]
		}
	}
	checkProbeGoldens(t, got)
}

// probeGoldenKey names one expected value: scheduling mode, seed, probe.
func probeGoldenKey(mode, seed, probe string) string { return mode + "/" + seed + "/" + probe }

// checkProbeGoldens compares this run with the committed table, or rewrites it
// when DSTGOLDEN_UPDATE=1. The comparison is a pure function so its failing
// directions have unit tests of their own.
func checkProbeGoldens(t *testing.T, got map[string]string) {
	t.Helper()
	if os.Getenv("DSTGOLDEN_UPDATE") == "1" {
		if os.Getenv("DSTDET_NOISE") != "" {
			t.Fatalf("refusing to write probe goldens with DSTDET_NOISE set: the values are deliberately noisy")
		}
		if t.Failed() {
			t.Fatalf("refusing to write probe goldens after a failed determinism comparison")
		}
		if len(got) == 0 {
			t.Fatalf("refusing to write empty probe goldens")
		}
		b, err := json.MarshalIndent(probeGoldenFile{Comment: probeGoldenComment, Goldens: got}, "", "  ")
		if err != nil {
			t.Fatalf("encoding %s: %v", probeGoldenPath, err)
		}
		if err := os.WriteFile(probeGoldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatalf("writing %s: %v", probeGoldenPath, err)
		}
		t.Logf("wrote %d probe digests to %s", len(got), probeGoldenPath)
		return
	}

	b, err := os.ReadFile(probeGoldenPath)
	if err != nil {
		t.Fatalf("reading %s: %v (regenerate with `make goldens` from the repository root)", probeGoldenPath, err)
	}
	var want probeGoldenFile
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatalf("decoding %s: %v (regenerate with `make goldens` from the repository root)", probeGoldenPath, err)
	}
	for _, msg := range compareProbeGoldens(want.Goldens, got) {
		t.Error(msg)
	}
}

// compareProbeGoldens reports every digest that changed, every expected value
// the driver no longer produced, and every new value it produced. It returns
// human-readable messages, each naming the mode, seed and probe.
func compareProbeGoldens(want, got map[string]string) []string {
	var keys []string
	for k := range want {
		keys = append(keys, k)
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []string
	for _, key := range keys {
		w, ok := want[key]
		g, have := got[key]
		switch {
		case !have:
			out = append(out, fmt.Sprintf("probe %s: the driver no longer produces this digest (golden %s); remove the entry with `make goldens` or restore the probe", key, w))
		case !ok:
			out = append(out, fmt.Sprintf("probe %s: no golden is committed for digest %s; if this probe is intended, add it with `make goldens`", key, g))
		case w != g:
			out = append(out, fmt.Sprintf("probe %s changed: got %s, golden %s; if intended, run `make goldens` from the repository root and review the diff", key, g, w))
		}
	}
	return out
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
		"hooks/runtime/proc.hook:116",
		"hooks/runtime/proc.hook:121",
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

// TestProbeGoldenComparisonRejectsBothDirections is the goldens check's own
// failing control: a changed digest, a missing entry and a stale entry must
// each be reported, and an identical table must not be.
func TestProbeGoldenComparisonRejectsBothDirections(t *testing.T) {
	want := map[string]string{
		"fifo/42/select": "aaaa",
		"fifo/42/runq":   "bbbb",
	}
	got := map[string]string{
		"fifo/42/select": "cccc",
	}
	msgs := strings.Join(compareProbeGoldens(want, got), "\n")
	for _, wantSub := range []string{"probe fifo/42/select changed", "probe fifo/42/runq"} {
		if !strings.Contains(msgs, wantSub) {
			t.Errorf("comparison missed %q in:\n%s", wantSub, msgs)
		}
	}
	if !strings.Contains(msgs, "make goldens") {
		t.Errorf("failure messages do not name the regeneration command:\n%s", msgs)
	}

	got["fifo/42/runq"] = "bbbb"
	got["fifo/7/timer"] = "dddd"
	msgs = strings.Join(compareProbeGoldens(want, got), "\n")
	if !strings.Contains(msgs, "probe fifo/7/timer: no golden") {
		t.Errorf("comparison did not report a new probe/seed value:\n%s", msgs)
	}
	if strings.Contains(msgs, "fifo/42/runq") {
		t.Errorf("comparison reported a matching entry:\n%s", msgs)
	}

	if msgs := compareProbeGoldens(want, want); len(msgs) != 0 {
		t.Errorf("comparison rejected an identical table: %v", msgs)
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
