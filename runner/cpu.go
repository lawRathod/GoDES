package runner

import (
	"fmt"
	"strconv"
	"strings"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// cpuPinPrefix names the runner-owned pins that set the CPU model's rates for
// one run: cpu.dispatch_ps, cpu.syscall_ps, cpu.byte_ps and cpu.message_ps,
// and cpu.clock, the opt-in mode where charged CPU also advances virtual time.
// They are not world knobs, so Pins leaves them out and a bench never sees
// them.
const cpuPinPrefix = "cpu."

// cpuClockPin is the runner pin for the CPU clock: 1 on, 0 off. Without it the
// runtime keeps its startup mode (DSTCPUCLOCK, off by default).
const cpuClockPin = "cpu.clock"

func isRunnerPin(name string) bool {
	return strings.HasPrefix(name, cpuPinPrefix) || name == fsyncMeanPin
}

// CPUModelBlock is the record's statement of the rates a run was priced with,
// and where they came from: "calibrated" (the committed constants) or
// "pinned" (at least one cpu.* pin replaced one).
type CPUModelBlock struct {
	rtseam.CPUModel
	Source string `json:"source"`
}

// CPU is the record's CPU ledger block.
//
// Busy is modelled, not measured: each node is charged rate x count for the
// work the seam saw it do. util_pct is busy / (the node's declared NumCPU x
// horizon), so 100 means every declared CPU was busy for the whole run. idle
// is the rest of that capacity; a negative idle says the model asked a node
// for more CPU than it declared.
type CPU struct {
	Model CPUModelBlock `json:"model"`
	// HorizonMs is the virtual span the ledger covers: from the bubble's
	// start to the end of the arm's teardown.
	HorizonMs int64        `json:"horizon_ms"`
	Nodes     []CPUNodeRow `json:"nodes"`
	// UnattributedMs is busy charged to goroutines in the bubble that no node
	// owns (node 0, the harness), including any node past the ledger's table.
	UnattributedMs float64 `json:"unattributed_ms"`
	// Unattributed is the counts behind UnattributedMs.
	Unattributed CPUCounts `json:"unattributed"`
	// FoldedNodesMs is the part of UnattributedMs that came from a node index
	// past the ledger's fixed table.
	FoldedNodesMs float64 `json:"folded_nodes_ms,omitempty"`
	// TotalMs is the runtime's own running total: the node rows plus
	// UnattributedMs must add up to it.
	TotalMs float64   `json:"total_ms"`
	Series  CPUSeries `json:"series"`
	// ChargedToClock says the run's charges also advanced the bubble's
	// virtual time (DSTCPUCLOCK=1 or the cpu.clock pin). Omitted when false,
	// the default, so a ledger-only record is unchanged.
	ChargedToClock bool `json:"charged_to_clock,omitempty"`
}

// CPUNodeRow is one declared node's share.
type CPUNodeRow struct {
	Node        string  `json:"node"`
	NumCPU      int     `json:"num_cpu"`
	BusyMs      float64 `json:"busy_ms"`
	IdleMs      float64 `json:"idle_ms"`
	UtilPct     float64 `json:"util_pct"`
	Dispatches  uint64  `json:"dispatches"`
	Syscalls    uint64  `json:"syscalls"`
	Bytes       uint64  `json:"bytes"`
	Messages    uint64  `json:"messages"`
	MaxRunnable uint32  `json:"max_runnable"`
}

// CPUCounts is how many units of each class a row was charged.
type CPUCounts struct {
	Dispatches uint64 `json:"dispatches"`
	Syscalls   uint64 `json:"syscalls"`
	Bytes      uint64 `json:"bytes"`
	Messages   uint64 `json:"messages"`
}

// CPUSeries is busy per node per BucketMs of virtual time, from the bubble's
// start. FoldedMs is busy charged after the ledger's last bucket.
type CPUSeries struct {
	BucketMs int64          `json:"bucket_ms"`
	FoldedMs float64        `json:"folded_ms,omitempty"`
	Nodes    []CPUSeriesRow `json:"nodes"`
}

// CPUSeriesRow is one node's series.
type CPUSeriesRow struct {
	Node   string    `json:"node"`
	BusyMs []float64 `json:"busy_ms"`
}

// cpuRatePins maps each runner pin onto the model field it sets.
var cpuRatePins = []struct {
	name string
	set  func(*rtseam.CPUModel, uint64)
}{
	{"cpu.dispatch_ps", func(m *rtseam.CPUModel, v uint64) { m.DispatchPs = v }},
	{"cpu.syscall_ps", func(m *rtseam.CPUModel, v uint64) { m.SyscallPs = v }},
	{"cpu.byte_ps", func(m *rtseam.CPUModel, v uint64) { m.BytePs = v }},
	{"cpu.message_ps", func(m *rtseam.CPUModel, v uint64) { m.MessagePs = v }},
}

// cpuModel is this run's rates: the calibrated constants, with any cpu.* pin
// on top. An unknown cpu.* name or a value that is not a non-negative integer
// is an error, never a silent default.
func cpuModel() (CPUModelBlock, error) {
	block := CPUModelBlock{CPUModel: rtseam.CalibratedCPUModel(), Source: "calibrated"}
	ps, err := allPins()
	if err != nil {
		return block, err
	}
	for _, p := range ps {
		// cpuModel owns only the cpu.* namespace. The other runner-owned pins (vfs.*) are
		// read by their own model, not priced here.
		if !strings.HasPrefix(p.Name, cpuPinPrefix) || p.Name == cpuClockPin {
			continue
		}
		found := false
		for _, r := range cpuRatePins {
			if r.name != p.Name {
				continue
			}
			v, err := strconv.ParseUint(p.Value, 10, 64)
			if err != nil {
				return block, fmt.Errorf("runner: pin %s=%q is not a non-negative integer (picoseconds per unit)", p.Name, p.Value)
			}
			r.set(&block.CPUModel, v)
			block.Source = "pinned"
			found = true
		}
		if !found {
			names := make([]string, 0, len(cpuRatePins)+1)
			for _, r := range cpuRatePins {
				names = append(names, r.name)
			}
			names = append(names, cpuClockPin)
			return block, fmt.Errorf("runner: unknown CPU pin %q (have %s)", p.Name, strings.Join(names, ", "))
		}
	}
	return block, nil
}

// cpuClock reads the cpu.clock pin: whether it was given, and its value. Any
// value other than 0 or 1 is an error.
func cpuClock() (set, on bool, err error) {
	ps, err := allPins()
	if err != nil {
		return false, false, err
	}
	for _, p := range ps {
		if p.Name != cpuClockPin {
			continue
		}
		switch p.Value {
		case "0":
			set, on = true, false
		case "1":
			set, on = true, true
		default:
			return false, false, fmt.Errorf("runner: pin %s=%q must be 0 or 1", p.Name, p.Value)
		}
	}
	return set, on, nil
}

// applyCPUModel installs this run's rates and, when pinned, the CPU clock
// mode. A stock build has no ledger, so a pinned rate or clock there is
// refused rather than recorded as if it applied.
func applyCPUModel() error {
	block, err := cpuModel()
	if err != nil {
		return err
	}
	set, on, err := cpuClock()
	if err != nil {
		return err
	}
	if !rtseam.SetCPUModel(block.CPUModel) && (block.Source == "pinned" || set) {
		return fmt.Errorf("runner: a cpu.* pin needs the runtime seam: run with -tags dstseam and the overlay")
	}
	if set {
		rtseam.SetCPUClock(on)
	}
	return nil
}

// psToMs converts the ledger's picoseconds to the record's milliseconds.
func psToMs(ps int64) float64 { return float64(ps) / 1e9 }

// cpuBlock builds the record's block from the ledger, the declared nodes and
// the virtual span the ledger covered. Nil in a stock build.
func cpuBlock(horizonMs int64) *CPU {
	l, ok := rtseam.CPUSnapshot()
	if !ok {
		return nil
	}
	model, err := cpuModel()
	if err != nil {
		model = CPUModelBlock{Source: "unread: " + err.Error()}
	}
	// The rates the runtime actually used are the record's fact; the source
	// says where they came from.
	model.CPUModel = l.Model
	out := &CPU{
		Model:     model,
		HorizonMs: horizonMs,
		Nodes:     []CPUNodeRow{},
		Series:    CPUSeries{BucketMs: l.BucketNs / 1e6, Nodes: []CPUSeriesRow{}},
		// The runtime's mode is the record's fact, wherever it was set.
		ChargedToClock: rtseam.CPUClock(),
	}
	buckets := 0
	if l.BucketNs > 0 {
		buckets = int((horizonMs*1e6 + l.BucketNs - 1) / l.BucketNs)
	}
	for _, n := range rtseam.Nodes() {
		row := CPUNodeRow{Node: n.Name, NumCPU: n.NumCPU}
		var ln rtseam.CPUNode
		if int(n.Index) < len(l.Nodes) {
			ln = l.Nodes[n.Index]
		}
		capacity := int64(n.NumCPU) * horizonMs * 1e9
		row.BusyMs = psToMs(int64(ln.BusyPs))
		row.IdleMs = psToMs(capacity - int64(ln.BusyPs))
		if capacity > 0 {
			row.UtilPct = float64(ln.BusyPs) / float64(capacity) * 100
		}
		row.Dispatches, row.Syscalls, row.Bytes, row.Messages = ln.Dispatches, ln.Syscalls, ln.Bytes, ln.Messages
		row.MaxRunnable = ln.MaxRunnable
		out.Nodes = append(out.Nodes, row)

		// The series runs to the horizon, or further when a charge landed after
		// it (the arm's last teardown), and never past the ledger's last bucket.
		length := buckets
		for b := len(ln.Series) - 1; b >= length; b-- {
			if ln.Series[b] != 0 {
				length = b + 1
				break
			}
		}
		series := make([]float64, min(length, l.Buckets))
		for b := range series {
			if b < len(ln.Series) {
				series[b] = psToMs(int64(ln.Series[b]))
			}
		}
		out.Series.Nodes = append(out.Series.Nodes, CPUSeriesRow{Node: n.Name, BusyMs: series})
	}
	// Every row the table holds beyond the declared nodes is the unattributed
	// share: node 0, and a node index past the table, which row 0 carries.
	var unattributed uint64
	for i, ln := range l.Nodes {
		declared := i > 0 && i <= len(out.Nodes)
		if !declared {
			unattributed += ln.BusyPs
			u := &out.Unattributed
			u.Dispatches += ln.Dispatches
			u.Syscalls += ln.Syscalls
			u.Bytes += ln.Bytes
			u.Messages += ln.Messages
		}
	}
	out.UnattributedMs = psToMs(int64(unattributed))
	out.FoldedNodesMs = psToMs(int64(l.FoldedNodePs))
	out.TotalMs = psToMs(int64(l.TotalPs))
	out.Series.FoldedMs = psToMs(int64(l.FoldedPs))
	return out
}
