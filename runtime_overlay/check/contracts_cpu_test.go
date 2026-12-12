//go:build dstseed

package overlaycheck

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/net/fake"
	"github.com/lawRathod/GoDES/runner"
)

const (
	recipeCPUPark   = "hooks/runtime/proc.hook:149"
	recipeCPUStatus = "hooks/runtime/proc.hook:151"
)

// The rates every CPU contract prices with, in picoseconds per unit. They are
// deliberately unlike the calibrated constants, and each is a different order
// of magnitude, so a class charged at the wrong rate shows in the total.
const (
	cpuRateDispatch = 1_000
	cpuRateSyscall  = 20_000
	cpuRateByte     = 3
	cpuRateMessage  = 500_000
)

type cpuRow struct {
	busy, dispatches, syscalls, bytes, messages uint64
	maxRunnable                                 uint32
}

func cpuNode(i uint32) cpuRow {
	var r cpuRow
	r.busy, r.dispatches, r.syscalls, r.bytes, r.messages, r.maxRunnable = dstCPUNodeAt(i)
	return r
}

// TestContractCPUCountsTimesRates proves the ledger charges each class at its
// rate, to the charging goroutine's node and to the goroutine itself. The
// expected numbers are derived by hand from the probe:
//
// node 5 parks 3 times receiving on an unbuffered channel and once more
// waiting for release (4 dispatches), makes 2 raw getpid calls (2 syscalls),
// and charges 1000 bytes and 4 messages the way the net seam does:
//
//	4*1000 + 2*20000 + 1000*3 + 4*500000 = 2_047_000 ps
//
// node 7 writes and reads 64 bytes of a file through the file seam, one pwrite
// and one pread, then writes a newline to stdout, which pays its syscall but
// no bytes (3 syscalls, 128 bytes, no park):
//
//	3*20000 + 128*3 = 60_384 ps
func TestContractCPUCountsTimesRates(t *testing.T) {
	declareContract(t, recipeCPUPark)

	f, err := os.CreateTemp(t.TempDir(), "cpu")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	dstCPUSetRates(cpuRateDispatch, cpuRateSyscall, cpuRateByte, cpuRateMessage)
	defer dstCPUSetRates(0, 0, 0, 0)
	dstCPUReset()

	synctest.Test(t, func(t *testing.T) {
		ch := make(chan struct{})
		release := make(chan struct{})
		// A failed check must not leave node 5 parked: a bubble that ends
		// with a blocked goroutine crashes the binary, and the contracts
		// after this one would never run.
		defer close(release)
		done := make(chan uint64, 1)
		go func() {
			dstNodeSet(5)
			for i := 0; i < 3; i++ {
				<-ch
			}
			syscall.RawSyscall(syscall.SYS_GETPID, 0, 0, 0)
			syscall.RawSyscall(syscall.SYS_GETPID, 0, 0, 0)
			dstCPUChargeSelf(cpuByte, 1000)
			dstCPUChargeSelf(cpuMessage, 4)
			done <- dstActor()
			<-release
		}()
		go func() {
			dstNodeSet(7)
			buf := make([]byte, 64)
			if _, err := f.WriteAt(buf, 0); err != nil {
				t.Errorf("write: %v", err)
			}
			if _, err := f.ReadAt(buf, 0); err != nil {
				t.Errorf("read: %v", err)
			}
			// A console write pays its syscall but no bytes.
			if _, err := os.Stdout.Write([]byte("\n")); err != nil {
				t.Errorf("console: %v", err)
			}
		}()
		for i := 0; i < 3; i++ {
			synctest.Wait()
			ch <- struct{}{}
		}
		actor := <-done
		synctest.Wait() // node 5 is parked on release: its fourth dispatch is charged

		const want5 = 4*cpuRateDispatch + 2*cpuRateSyscall + 1000*cpuRateByte + 4*cpuRateMessage
		if want5 != 2_047_000 {
			t.Fatalf("hand derivation drifted: %d", want5)
		}
		n5 := cpuNode(5)
		if n5.dispatches != 4 || n5.syscalls != 2 || n5.bytes != 1000 || n5.messages != 4 {
			t.Fatalf("node 5 counts = %+v, want dispatches 4, syscalls 2, bytes 1000, messages 4", n5)
		}
		if n5.busy != want5 {
			t.Fatalf("node 5 busy = %d ps, want %d (counts x rates)", n5.busy, want5)
		}

		const want7 = 3*cpuRateSyscall + 128*cpuRateByte
		n7 := cpuNode(7)
		if n7.dispatches != 0 || n7.syscalls != 3 || n7.bytes != 128 || n7.messages != 0 {
			t.Fatalf("node 7 counts = %+v, want syscalls 3 (pwrite, pread, the console write), bytes 128", n7)
		}
		if n7.busy != want7 {
			t.Fatalf("node 7 busy = %d ps, want %d", n7.busy, want7)
		}

		// The per-goroutine ledger: node 5 has one goroutine, so its row is
		// the node's whole busy.
		found := false
		for i := uint32(0); i < dstIdentCapN(); i++ {
			a, busy, live := dstCPUGoroutineAt(i)
			if live != 0 && a == actor {
				found = true
				if busy != want5 {
					t.Fatalf("goroutine row busy = %d ps, want node 5's %d", busy, want5)
				}
			}
		}
		if !found {
			t.Fatalf("no live goroutine row for actor %#x", actor)
		}

		// The runtime's own total is the sum of every row.
		total, _, _ := dstCPUTotals()
		var sum uint64
		for i := uint32(0); i < 64; i++ {
			sum += cpuNode(i).busy
		}
		if total != sum {
			t.Fatalf("total = %d ps, rows sum to %d", total, sum)
		}
		if n0 := cpuNode(0); n0.dispatches == 0 || total != n0.busy+want5+want7 {
			t.Fatalf("node 0 = %+v, total %d: the harness's own parks must be the unattributed rest", n0, total)
		}
	})
}

// TestContractCPUMaxRunnable proves the ledger tracks how many of a node's
// goroutines are runnable at once. Node 6 starts three goroutines without
// yielding, so all three are runnable together, and then parks. Under fifo
// the first one readies the spawner again before it exits, which makes three
// runnable once more (the spawner and the two that have not run), never four:
// the maximum is 3.
func TestContractCPUMaxRunnable(t *testing.T) {
	declareContract(t, recipeCPUStatus, "hooks/runtime/proc.hook:131")

	dstCPUReset()
	synctest.Test(t, func(t *testing.T) {
		got := make(chan struct{}, 3)
		finished := make(chan struct{})
		go func() {
			dstNodeSet(6)
			for i := 0; i < 3; i++ {
				go func() { got <- struct{}{} }()
			}
			for i := 0; i < 3; i++ {
				<-got
			}
			close(finished)
		}()
		<-finished
		if n6 := cpuNode(6); n6.maxRunnable != 3 {
			t.Fatalf("node 6 max_runnable = %d, want 3", n6.maxRunnable)
		}
	})
}

// TestChildCPUWork is the zero-rate probe: two nodes ping-pong, make raw
// syscalls and charge net-seam units, with the schedule trace on. It prints
// the ledger and the trace so the parent can compare a priced run with an
// unpriced one. CLOCK is the clock mode the runtime started in (DSTCPUCLOCK)
// and the virtual time the bubble's work took: node 2 sleeps 1ms eight times
// in sequence, so with the mode off it is exactly 8ms at any rate.
func TestChildCPUWork(t *testing.T) {
	rate := os.Getenv("OVERLAY_CHILD_CPU_RATE")
	if rate == "" {
		t.Skip("child probe")
	}
	r, err := strconv.ParseUint(rate, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	dstCPUSetRates(r, 20*r, r/100, 50*r)
	dstCPUReset()
	dstTraceEnable(1)
	dstTraceReset()
	order := ""
	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		defer func() { elapsed = time.Since(start) }()
		ping, pong := make(chan int), make(chan int)
		out := make(chan string, 16)
		go func() {
			dstNodeSet(1)
			for i := 0; i < 8; i++ {
				ping <- i
				<-pong
				syscall.RawSyscall(syscall.SYS_GETPID, 0, 0, 0)
				out <- fmt.Sprintf("a%d", i)
			}
			close(ping)
		}()
		go func() {
			dstNodeSet(2)
			for i := range ping {
				dstCPUChargeSelf(cpuByte, uint64(100*i))
				dstCPUChargeSelf(cpuMessage, 1)
				time.Sleep(time.Millisecond)
				out <- fmt.Sprintf("b%d", i)
				pong <- i
			}
		}()
		for i := 0; i < 16; i++ {
			order += <-out
		}
	})
	events, hash := dstTraceStats()
	dstTraceEnable(0)
	total, _, _ := dstCPUTotals()
	var dispatches uint64
	for i := uint32(0); i < 64; i++ {
		dispatches += cpuNode(i).dispatches
	}
	fmt.Printf("CPU total=%d dispatches=%d n1=%d n2=%d\n", total, dispatches, cpuNode(1).busy, cpuNode(2).busy)
	fmt.Printf("TRACE events=%d hash=%016x order=%s\n", events, hash, order)
	fmt.Printf("CLOCK mode=%d elapsed=%d\n", dstCPUClockMode(), elapsed.Nanoseconds())
}

// TestContractCPUZeroRatesNeutral proves pricing is not a decision: with every
// rate zero the ledger is empty but still counts, and the schedule trace (each
// spawn, ready and park, in order) is identical to a run priced at real rates.
func TestContractCPUZeroRatesNeutral(t *testing.T) {
	declareContract(t, recipeCPUPark)

	run := func(rate string) (cpu, trace string) {
		t.Helper()
		out := mustChild(t, "TestChildCPUWork", map[string]string{
			"OVERLAY_CHILD_CPU_RATE": rate,
			"DSTSEED":                "42",
			"GOMAXPROCS":             "1",
			"GODEBUG":                "asyncpreemptoff=1",
		}, 30*time.Second)
		return field(t, out, "CPU"), field(t, out, "TRACE")
	}
	zeroCPU, zeroTrace := run("0")
	pricedCPU, pricedTrace := run("100000")

	var total, dispatches, n1, n2 uint64
	if _, err := fmt.Sscanf(zeroCPU, "total=%d dispatches=%d n1=%d n2=%d", &total, &dispatches, &n1, &n2); err != nil {
		t.Fatalf("bad CPU line %q: %v", zeroCPU, err)
	}
	if total != 0 || n1 != 0 || n2 != 0 {
		t.Fatalf("zero rates charged busy: %s", zeroCPU)
	}
	if dispatches == 0 {
		t.Fatalf("zero rates counted no dispatches: the ledger did not see the parks: %s", zeroCPU)
	}
	var ptotal, pdispatches, pn1, pn2 uint64
	if _, err := fmt.Sscanf(pricedCPU, "total=%d dispatches=%d n1=%d n2=%d", &ptotal, &pdispatches, &pn1, &pn2); err != nil {
		t.Fatalf("bad CPU line %q: %v", pricedCPU, err)
	}
	if ptotal == 0 || pn1 == 0 || pn2 == 0 {
		t.Fatalf("priced run charged nothing: %s", pricedCPU)
	}
	if pdispatches != dispatches {
		t.Fatalf("pricing changed the dispatch count: %d vs %d", pdispatches, dispatches)
	}
	if zeroTrace != pricedTrace {
		t.Fatalf("pricing changed the decision trace:\n  zero:   %s\n  priced: %s", zeroTrace, pricedTrace)
	}
}

// TestContractCPURecord runs a probe bench through the runner with pinned
// rates and reads the cpu block of its record.json. Node alpha (2 CPUs) parks
// in five sleeps, makes three getpid calls and reads 100 bytes of one message;
// node beta (4 CPUs) writes the 100 bytes. The block must state the pinned
// model, price every node at counts x rates, close busy + idle on NumCPU x
// horizon, add the nodes and the unattributed row up to the total, and tell
// the two nodes apart.
func TestContractCPURecord(t *testing.T) {
	declareContract(t, recipeCPUPark, "hooks/runtime/proc.hook:131")

	root := t.TempDir()
	t.Setenv("DST_RECORD", root)
	t.Setenv("DSTPIN", fmt.Sprintf("cpu.dispatch_ps=%d,cpu.syscall_ps=%d,cpu.byte_ps=%d,cpu.message_ps=%d",
		cpuRateDispatch, cpuRateSyscall, cpuRateByte, cpuRateMessage))
	runner.Run(t, runner.Bench[*struct{}]{
		Name:   "cpuprobe",
		Seeds:  []int64{1},
		Budget: 20 * time.Second,
		Build:  func(*testing.T, runner.Env) (*struct{}, error) { return &struct{}{}, nil },
		Drive: func(*testing.T, *struct{}) error {
			a, b := fake.NewFakeConnPair("alpha:1", "beta:1", time.Millisecond)
			done := make(chan error, 2)
			// The check build carries internal/seam's dstseam half, so
			// WithNodeOptions must be what labels each goroutine: alpha 1,
			// beta 2. A regression there sends both rows to the harness.
			runner.WithNodeOptions("alpha", runner.NodeOptions{NumCPU: 2}, func() {
				go func() {
					for i := 0; i < 5; i++ {
						time.Sleep(10 * time.Millisecond)
					}
					for i := 0; i < 3; i++ {
						syscall.RawSyscall(syscall.SYS_GETPID, 0, 0, 0)
					}
					buf := make([]byte, 100)
					_, err := io.ReadFull(a, buf)
					done <- err
				}()
			})
			runner.WithNodeOptions("beta", runner.NodeOptions{NumCPU: 4}, func() {
				go func() {
					_, err := b.Write(make([]byte, 100))
					done <- err
				}()
			})
			for i := 0; i < 2; i++ {
				if err := <-done; err != nil {
					return err
				}
			}
			time.Sleep(500 * time.Millisecond)
			_ = a.Close()
			return nil
		},
	})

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
	c := rec.CPU
	if c == nil {
		t.Fatalf("record has no cpu block:\n%s", raw)
	}
	// The CPU clock is off by default, and its field is omitted when off so
	// a ledger-only record is unchanged.
	if c.ChargedToClock || strings.Contains(string(raw), "charged_to_clock") {
		t.Fatalf("a default run's record states charged_to_clock:\n%s", raw)
	}
	if c.Model.Source != "pinned" || c.Model.DispatchPs != cpuRateDispatch || c.Model.SyscallPs != cpuRateSyscall ||
		c.Model.BytePs != cpuRateByte || c.Model.MessagePs != cpuRateMessage {
		t.Fatalf("model = %+v, want the pinned rates", c.Model)
	}
	if c.HorizonMs < 550 {
		t.Fatalf("horizon_ms = %d, want at least the 550 ms the probe slept", c.HorizonMs)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }
	rows := map[string]runner.CPUNodeRow{}
	sum := c.UnattributedMs
	for _, n := range c.Nodes {
		rows[n.Node] = n
		sum += n.BusyMs
		priced := float64(n.Dispatches*cpuRateDispatch+n.Syscalls*cpuRateSyscall+
			n.Bytes*cpuRateByte+n.Messages*cpuRateMessage) / 1e9
		if !near(n.BusyMs, priced) {
			t.Errorf("node %s busy_ms = %v, counts x rates = %v", n.Node, n.BusyMs, priced)
		}
		capacity := float64(n.NumCPU) * float64(c.HorizonMs)
		if !near(n.BusyMs+n.IdleMs, capacity) {
			t.Errorf("node %s busy %v + idle %v != num_cpu %d x horizon %d", n.Node, n.BusyMs, n.IdleMs, n.NumCPU, c.HorizonMs)
		}
		if !near(n.UtilPct, n.BusyMs/capacity*100) {
			t.Errorf("node %s util_pct = %v, want busy / capacity = %v", n.Node, n.UtilPct, n.BusyMs/capacity*100)
		}
	}
	u := c.Unattributed
	if priced := float64(u.Dispatches*cpuRateDispatch+u.Syscalls*cpuRateSyscall+
		u.Bytes*cpuRateByte+u.Messages*cpuRateMessage) / 1e9; !near(c.UnattributedMs, priced) || u.Dispatches == 0 {
		t.Errorf("unattributed_ms = %v with counts %+v, counts x rates = %v", c.UnattributedMs, u, priced)
	}
	if !near(sum, c.TotalMs) {
		t.Errorf("nodes + unattributed = %v, total_ms = %v", sum, c.TotalMs)
	}
	alpha, beta := rows["alpha"], rows["beta"]
	if alpha.NumCPU != 2 || beta.NumCPU != 4 {
		t.Fatalf("num_cpu alpha=%d beta=%d, want 2 and 4", alpha.NumCPU, beta.NumCPU)
	}
	if alpha.Dispatches < 5 || alpha.Syscalls != 3 || alpha.Bytes != 100 || alpha.Messages != 1 {
		t.Errorf("alpha = %+v, want at least 5 dispatches, 3 syscalls, 100 bytes read, 1 message", alpha)
	}
	if beta.Bytes != 100 || beta.Messages != 0 {
		t.Errorf("beta = %+v, want 100 bytes written and no message received", beta)
	}
	if alpha.BusyMs == beta.BusyMs {
		t.Errorf("alpha and beta did different work but both have busy %v ms", alpha.BusyMs)
	}
	for _, s := range c.Series.Nodes {
		var total float64
		for _, v := range s.BusyMs {
			total += v
		}
		if !near(total, rows[s.Node].BusyMs) {
			t.Errorf("node %s series sums to %v, busy_ms is %v", s.Node, total, rows[s.Node].BusyMs)
		}
	}
	if c.Series.BucketMs != 100 {
		t.Errorf("series bucket_ms = %d, want 100", c.Series.BucketMs)
	}
}
