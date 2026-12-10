//go:build dstseed

package overlaycheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

const recipeCPUClock = "hooks/runtime/synctest.hook:19"

// The clock contracts price only messages and bytes, so every charge is one
// the probe makes by hand: a message is 1ms of CPU, a byte 1ps, and the parks
// the runtime charges on its own cost nothing.
const (
	clockRateMessage = 1_000_000_000 // ps: 1ms
	clockRateByte    = 1             // ps
)

// cpuClockSleep runs one bubble: goroutine A sleeps for sleep while goroutine
// B sleeps for pre (if any) and then charges msgs messages and n bytes. It
// returns how much virtual time A's sleep took, with the CPU clock on or off.
func cpuClockSleep(t *testing.T, clock bool, sleep, pre time.Duration, msgs, n uint64) time.Duration {
	t.Helper()
	dstCPUSetRates(0, 0, clockRateByte, clockRateMessage)
	defer dstCPUSetRates(0, 0, 0, 0)
	dstCPUReset()
	if clock {
		dstCPUClockSet(1)
	}
	defer dstCPUClockSet(0)

	var got time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		woke := make(chan time.Duration, 1)
		go func() {
			time.Sleep(sleep)
			woke <- time.Since(start)
		}()
		go func() {
			if pre > 0 {
				time.Sleep(pre)
			}
			dstCPUChargeSelf(cpuMessage, msgs)
			dstCPUChargeSelf(cpuByte, n)
		}()
		got = <-woke
	})
	return got
}

// TestContractCPUClockWake proves the opt-in clock: A sleeps 10ms while B
// charges CPU. With the ledger only, A wakes at exactly 10ms whatever B
// charged. With the clock on, B's charges queue end to end from the time they
// were charged, and A wakes at max(10ms, the end of that work), never earlier
// than 10ms. Each want is derived by hand from the rates above:
//
//	25 messages at 0ms                end 25ms           -> 25ms
//	 4 messages at 0ms                end  4ms           -> 10ms
//	 8 messages after B sleeps 5ms    end 5+8 = 13ms     -> 13ms
//	 3 messages after B sleeps 1ms    end 1+3 = 4ms      -> 10ms
//	10 messages + 1 byte at 0ms       end 10ms + 1ps     -> 10ms + 1ns (rounded up, never early)
func TestContractCPUClockWake(t *testing.T) {
	declareContract(t, recipeCPUClock)

	const sleep = 10 * time.Millisecond
	cases := []struct {
		pre     time.Duration
		msgs, n uint64
		want    time.Duration
	}{
		{0, 25, 0, 25 * time.Millisecond},
		{0, 4, 0, 10 * time.Millisecond},
		{5 * time.Millisecond, 8, 0, 13 * time.Millisecond},
		{1 * time.Millisecond, 3, 0, 10 * time.Millisecond},
		{0, 10, 1, 10*time.Millisecond + time.Nanosecond},
	}
	for _, c := range cases {
		if got := cpuClockSleep(t, false, sleep, c.pre, c.msgs, c.n); got != sleep {
			t.Errorf("ledger only, B sleeps %v and charges %d msgs + %d bytes: A woke at %v, want exactly %v",
				c.pre, c.msgs, c.n, got, sleep)
		}
		got := cpuClockSleep(t, true, sleep, c.pre, c.msgs, c.n)
		if got < sleep {
			t.Errorf("clock mode woke A at %v, before its %v sleep ended", got, sleep)
		}
		if got != c.want {
			t.Errorf("clock mode, B sleeps %v and charges %d msgs + %d bytes: A woke at %v, want %v",
				c.pre, c.msgs, c.n, got, c.want)
		}
	}
}

type cpuWorkOut struct {
	cpu, trace, clock string
	mode              uint32
	elapsed, total    int64
}

func runCPUWork(t *testing.T, rate, seed, clock string) cpuWorkOut {
	t.Helper()
	env := map[string]string{
		"OVERLAY_CHILD_CPU_RATE": rate,
		"DSTSEED":                seed,
		"GOMAXPROCS":             "1",
		"GODEBUG":                "asyncpreemptoff=1",
	}
	if clock != "" {
		env["DSTCPUCLOCK"] = clock
	}
	out := mustChild(t, "TestChildCPUWork", env, 30*time.Second)
	o := cpuWorkOut{cpu: field(t, out, "CPU"), trace: field(t, out, "TRACE"), clock: field(t, out, "CLOCK")}
	if _, err := fmt.Sscanf(o.clock, "mode=%d elapsed=%d", &o.mode, &o.elapsed); err != nil {
		t.Fatalf("bad CLOCK line %q: %v", o.clock, err)
	}
	if _, err := fmt.Sscanf(o.cpu, "total=%d", &o.total); err != nil {
		t.Fatalf("bad CPU line %q: %v", o.cpu, err)
	}
	return o
}

// TestContractCPUClockAcrossProcesses proves clock mode is a function of the
// seed: DSTCPUCLOCK=1 turns it on at startup, and three processes per seed
// agree on the ledger, the schedule trace and the virtual time the work took.
// The mode must also have moved the clock. The probe is priced at 1e8 (a
// message is 5ms, a syscall 2ms), so each round's charges outlast node 2's
// 1ms sleep: the work's 8ms of sleeps took longer, by no more than the CPU
// charged (plus a nanosecond of rounding per advance, bounded here by 1us).
func TestContractCPUClockAcrossProcesses(t *testing.T) {
	declareContract(t, recipeCPUClock)

	for _, seed := range []string{"42", "7"} {
		first := runCPUWork(t, "100000000", seed, "1")
		if first.mode != 1 {
			t.Fatalf("seed %s: DSTCPUCLOCK=1 left the mode at %d", seed, first.mode)
		}
		const base = int64(8 * time.Millisecond)
		if first.elapsed <= base || first.elapsed > base+first.total/1000+1000 {
			t.Fatalf("seed %s: clock mode took %dns for 8ms of sleeps with %dps charged; want more than 8ms and at most 8ms + the charge",
				seed, first.elapsed, first.total)
		}
		for i := 1; i < 3; i++ {
			again := runCPUWork(t, "100000000", seed, "1")
			if again != first {
				t.Fatalf("seed %s: process %d diverged in clock mode:\n  first: %+v\n  again: %+v", seed, i+1, first, again)
			}
		}
	}
}

// TestContractCPUClockOffNeutral proves the default is the ledger alone: with
// DSTCPUCLOCK unset or 0, a priced run takes the same virtual time as an
// unpriced one (exactly the 8ms of sleeps) and makes the same decisions, so
// charges move neither the clock nor the schedule.
func TestContractCPUClockOffNeutral(t *testing.T) {
	declareContract(t, recipeCPUClock)

	zero := runCPUWork(t, "0", "42", "")
	for _, run := range []struct{ name, rate, clock string }{
		{"priced, unset", "100000", ""},
		{"priced, DSTCPUCLOCK=0", "100000", "0"},
		{"unpriced, DSTCPUCLOCK=0", "0", "0"},
	} {
		o := runCPUWork(t, run.rate, "42", run.clock)
		if o.mode != 0 || o.elapsed != int64(8*time.Millisecond) {
			t.Errorf("%s: CLOCK %s, want mode=0 elapsed=8000000", run.name, o.clock)
		}
		if o.trace != zero.trace {
			t.Errorf("%s: the decision trace moved:\n  unpriced: %s\n  this:     %s", run.name, zero.trace, o.trace)
		}
	}
	if zero.mode != 0 || zero.elapsed != int64(8*time.Millisecond) {
		t.Errorf("unpriced default: CLOCK %s, want mode=0 elapsed=8000000", zero.clock)
	}
}

// TestContractCPUClockRecord runs a probe bench with the cpu.clock pin and
// reads its record: the cpu block states charged_to_clock, and the Drive saw
// the clock move. The Drive charges 30ms of CPU and then sleeps 10ms; with
// every other rate pinned to zero it wakes at exactly 30ms.
func TestContractCPUClockRecord(t *testing.T) {
	declareContract(t, recipeCPUClock)
	t.Cleanup(func() { dstCPUClockSet(0); dstCPUSetRates(0, 0, 0, 0) })

	root := t.TempDir()
	t.Setenv("DST_RECORD", root)
	t.Setenv("DSTPIN", fmt.Sprintf("cpu.clock=1,cpu.dispatch_ps=0,cpu.syscall_ps=0,cpu.byte_ps=0,cpu.message_ps=%d", clockRateMessage))
	var elapsed time.Duration
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "cpuclockprobe",
		Seeds:  []int64{1},
		Budget: 20 * time.Second,
		Build:  func(*testing.T, runner.Env) (*struct{}, error) { return &struct{}{}, nil },
		Drive: func(*testing.T, *struct{}) error {
			start := time.Now()
			dstCPUChargeSelf(cpuMessage, 30)
			time.Sleep(10 * time.Millisecond)
			elapsed = time.Since(start)
			return nil
		},
	})
	if elapsed != 30*time.Millisecond {
		t.Errorf("Drive's 10ms sleep behind 30ms of charged CPU took %v, want 30ms", elapsed)
	}

	var path string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == "record.json" {
			path = p
		}
		return nil
	})
	if path == "" {
		t.Fatalf("probe left no record.json under %s", root)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		CPU *runner.CPU `json:"cpu"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.CPU == nil || !rec.CPU.ChargedToClock || !bytes.Contains(raw, []byte(`"charged_to_clock": true`)) {
		t.Fatalf("the cpu block does not state charged_to_clock: true:\n%s", raw)
	}
}
