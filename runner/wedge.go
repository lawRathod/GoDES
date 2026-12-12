package runner

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// Wedge is a stalled run's block: why the run stopped making progress and
// which goroutines are stuck, grouped by simulated node. It is absent from a
// healthy record. The same shape carries a run's teardown leaks in
// Record.TeardownLeaks, with Reason "teardown": the body returned, so those
// goroutines were idle when the bubble closed rather than a stalled world.
type Wedge struct {
	// Reason is "deadlock" (synctest found every goroutine in the bubble
	// durably blocked with no timer while the body was still running),
	// "budget" (the wall budget expired while the bubble was still live), or
	// "teardown" (the body returned and idle goroutines remained).
	Reason string `json:"reason"`
	// Detail is the runtime's own account of the stop, when it has one.
	Detail string `json:"detail,omitempty"`
	// AtMs is the bubble's virtual time, in milliseconds since the bubble
	// opened, when the capture was taken.
	AtMs int64 `json:"at_ms"`
	// Nodes holds the stuck goroutines, node index ascending.
	Nodes []WedgeNode `json:"nodes,omitempty"`
	// Unnamed counts live goroutines in the bubble that the identity table
	// could not name (overflow), so a block never claims a completeness it
	// does not have.
	Unnamed uint64 `json:"unnamed,omitempty"`
	// Note states why a block carries no goroutines.
	Note string `json:"note,omitempty"`
}

// WedgeNode is one simulated node's stuck goroutines. The empty name with
// index 0 is the unlabelled harness.
type WedgeNode struct {
	Node       string           `json:"node,omitempty"`
	Index      uint32           `json:"index"`
	Goroutines []WedgeGoroutine `json:"goroutines"`
}

// WedgeGoroutine is one goroutine in a wedge block.
type WedgeGoroutine struct {
	// Goroutine is the runtime goroutine id. It is deterministic for a run
	// replayed from the same seed.
	Goroutine uint64 `json:"goroutine"`
	// State is "waiting", "runnable", "running" or "syscall" at the capture
	// instant.
	State string `json:"state"`
	// Wait is the runtime wait reason, for example "sync.Mutex.Lock" or
	// "chan receive (durable)".
	Wait string `json:"wait,omitempty"`
	// On is what the goroutine was blocked on, where the wait reason names it:
	// "channel", "select", "mutex", "net", "io", "timer", "waitgroup",
	// "cond", "semaphore", "synctest" or "other".
	On string `json:"on,omitempty"`
	// In is the function whose park it was: runtime.chanrecv,
	// runtime.selectgo, runtime.semacquire1, runtime.netpollblock, ...
	In string `json:"in,omitempty"`
	// BlockedMs is how long the goroutine had been waiting in virtual time.
	// It is 0 for a running or runnable goroutine.
	BlockedMs int64 `json:"blocked_ms"`
	// BlockedAtMs is when the current wait began, in milliseconds since the
	// bubble opened. It is absent for a goroutine that was not waiting.
	BlockedAtMs int64     `json:"blocked_at_ms,omitempty"`
	Spawn       WedgeSite `json:"spawn"`
}

// WedgeSite is the go statement that created a stuck goroutine.
type WedgeSite struct {
	Func string `json:"func,omitempty"`
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
}

// WedgeAtDeadlock returns the block captured at a bubble deadlock, or nil when
// no deadlock was captured since the last reset.
func WedgeAtDeadlock() *Wedge {
	if capture, ok := rtseam.WedgeAtDeadlock(); ok {
		return wedgeFromCapture(capture)
	}
	return nil
}

// WedgeLive captures the currently active bubble from outside it. The budget
// watchdog calls it when the wall clock, not the simulation, ends the run.
func WedgeLive() *Wedge {
	if capture, ok := rtseam.WedgeLive(); ok {
		return wedgeFromCapture(capture)
	}
	return nil
}

// WedgeReset forgets the live wedge table and any captured deadlock block. It
// runs before each arm so one run's block cannot be read as the next one's.
func WedgeReset() { rtseam.WedgeReset() }

func wedgeFromCapture(capture rtseam.WedgeCapture) *Wedge {
	w := &Wedge{
		Reason:  capture.Kind.String(),
		AtMs:    capture.Now.Milliseconds(),
		Unnamed: uint64(capture.Overflow),
	}
	switch capture.Kind {
	case rtseam.WedgeBudget:
		w.Detail = "the wall budget expired while the bubble was still live"
	case rtseam.WedgeDeadlockMainExited:
		// The body returned and only idle goroutines remained. This is the
		// teardown-leak shape, not a stalled world: it is recorded under
		// Record.TeardownLeaks and judged by no_teardown_leak.
		w.Reason = "teardown"
		w.Detail = "the bubble's main goroutine exited while blocked goroutines remained"
	default:
		w.Detail = "every goroutine in the bubble is durably blocked with no timer"
	}
	if len(capture.Rows) == 0 {
		w.Note = "the seam captured no goroutines"
		return w
	}
	byNode := map[uint32][]WedgeGoroutine{}
	for _, row := range capture.Rows {
		g := WedgeGoroutine{
			Goroutine: row.Goroutine,
			State:     rtseam.WedgeStatusName(row.Status),
			Spawn:     wedgeSite(row.SpawnPC),
		}
		// A wait reason and a park site only describe a goroutine that is
		// waiting; a spinner is named by its state and spawn site instead.
		if row.Status == rtseam.WedgeWaiting {
			in := wedgeFunc(row.BlockPC)
			g.Wait = rtseam.WedgeReason(row.Reason)
			g.On = wedgeOn(g.Wait, in)
			g.In = in
			g.BlockedMs = row.Blocked.Milliseconds()
			g.BlockedAtMs = row.BlockedAt.Milliseconds()
		}
		byNode[row.Node] = append(byNode[row.Node], g)
	}
	indexes := make([]uint32, 0, len(byNode))
	for index := range byNode {
		indexes = append(indexes, index)
	}
	sort.Slice(indexes, func(i, j int) bool { return indexes[i] < indexes[j] })
	w.Nodes = make([]WedgeNode, 0, len(indexes))
	for _, index := range indexes {
		rows := byNode[index]
		sort.Slice(rows, func(i, j int) bool { return rows[i].Goroutine < rows[j].Goroutine })
		w.Nodes = append(w.Nodes, WedgeNode{
			Node:       rtseam.NodeNameAt(index),
			Index:      index,
			Goroutines: rows,
		})
	}
	return w
}

// wedgeFallback is the block a run still gets when the seam could not capture
// one: the verdict is never silently skipped just because the detail is
// missing.
func wedgeFallback(reason string) *Wedge {
	w := &Wedge{Reason: reason, Detail: "the run stopped making progress"}
	if rtseam.SeamPresent() {
		w.Note = "the seam captured no goroutines"
	} else {
		w.Note = "this build has no seam, so no per-goroutine identity exists"
	}
	return w
}

// wedgeVerdict is the no_wedge check. A wedge fails the run by default; a
// bench that declares it expects to stall turns the same evidence into NA.
// The check is emitted only when a wedge is detected, so a healthy run's
// checks, fingerprint and record stay byte-identical.
func wedgeVerdict(w *Wedge, expectsStall bool) Verdict {
	summary := wedgeSummary(w)
	if expectsStall {
		return Verdict{
			Name:  "no_wedge",
			State: Na,
			Detail: summary + " — the bench declares that it expects to stall, " +
				"so the wedge is the evidence, not a failure",
		}
	}
	return Verdict{
		Name:   "no_wedge",
		State:  Fail,
		Detail: summary + " — the run stopped making progress and never finished",
	}
}

// deadlockVerdicts judges one captured block by its kind. A teardown block is
// a finished run with idle leftovers; every other kind is a live stall and
// keeps the no_wedge failure (or the bench's declared-stall NA).
func deadlockVerdicts(w *Wedge, expectsStall bool) []Verdict {
	if w != nil && w.Reason == "teardown" {
		return teardownVerdicts(w)
	}
	return []Verdict{wedgeVerdict(w, expectsStall)}
}

// teardownVerdicts judges a block whose reason is "teardown": the bench's body
// returned normally, so the goroutines still parked were idle when the bubble
// closed. That is a leak in a dependency's process-lifetime resources, not a
// run that stopped making progress, so no_wedge passes and the separate
// no_teardown_leak check states the evidence as NA. A live deadlock or a
// budget abort goes through wedgeVerdict and still fails no_wedge.
func teardownVerdicts(w *Wedge) []Verdict {
	summary := wedgeSummary(w)
	return []Verdict{
		{
			Name:   "no_wedge",
			State:  Pass,
			Detail: summary + " — the body returned; this is a teardown leak, not a stalled world",
		},
		{
			Name:  "no_teardown_leak",
			State: Na,
			Detail: summary + " — the goroutines were idle at teardown, and the block keeps their " +
				"state, wait reason, park site and spawn site; a live stall would fail no_wedge",
		},
	}
}

// teardownFallback marks a seam-less block as the teardown shape. A stock
// build has no capture, so the recovered panic names the variant instead.
func teardownFallback(reason string) *Wedge {
	w := wedgeFallback(reason)
	w.Reason = "teardown"
	w.Detail = "the bubble's main goroutine exited while blocked goroutines remained"
	return w
}

// wedgeSummary is the one-line form: what stopped, when, and how much.
func wedgeSummary(w *Wedge) string {
	if w == nil {
		return "no wedge was captured"
	}
	goroutines, nodes := 0, len(w.Nodes)
	for _, n := range w.Nodes {
		goroutines += len(n.Goroutines)
	}
	if goroutines == 0 {
		return fmt.Sprintf("%s at %dms of virtual time, with no named goroutines", w.Reason, w.AtMs)
	}
	return fmt.Sprintf("%s at %dms of virtual time: %d goroutine(s) on %d node(s)",
		w.Reason, w.AtMs, goroutines, nodes)
}

// wedgeOn names what a wait reason says the goroutine is blocked on. The
// runtime reason is the authoritative fact; the park function is the fallback
// for reasons that are too generic to classify.
func wedgeOn(wait, in string) string {
	switch wait {
	case "chan receive", "chan send", "chan receive (durable)", "chan send (durable)",
		"chan receive (nil chan)", "chan send (nil chan)":
		return "channel"
	case "select", "select (durable)", "select (no cases)":
		return "select"
	case "sync.Mutex.Lock", "sync.RWMutex.Lock", "sync.RWMutex.RLock":
		return "mutex"
	case "sync.WaitGroup.Wait", "sync.WaitGroup.Wait (durable)":
		return "waitgroup"
	case "sync.Cond.Wait":
		return "cond"
	case "sleep":
		return "timer"
	case "semacquire":
		return "semaphore"
	case "synctest.Run", "synctest.Wait":
		return "synctest"
	case "IO wait":
		if strings.Contains(in, "netpoll") || strings.Contains(in, "poll.") {
			return "net"
		}
		return "io"
	}
	switch {
	case strings.Contains(in, "chanrecv"), strings.Contains(in, "chansend"):
		return "channel"
	case strings.Contains(in, "selectgo"):
		return "select"
	case strings.Contains(in, "netpoll"):
		return "net"
	case strings.Contains(in, "semacquire"):
		return "semaphore"
	}
	return "other"
}

// wedgeSite resolves a spawn PC to the go statement that created the
// goroutine. File paths are made portable: GOROOT's src prefix and the
// checkout root are stripped, so the same site reads the same in every
// checkout.
func wedgeSite(pc uintptr) WedgeSite {
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return WedgeSite{}
	}
	file, line := fn.FileLine(pc)
	return WedgeSite{Func: fn.Name(), File: wedgeFile(file), Line: line}
}

// wedgeFunc resolves a park PC to the function that called gopark.
func wedgeFunc(pc uintptr) string {
	if pc == 0 {
		return ""
	}
	if fn := runtime.FuncForPC(pc); fn != nil {
		return fn.Name()
	}
	return ""
}

var wedgeRepoRoot = func() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	return filepath.Dir(filepath.Dir(file))
}()

func wedgeFile(file string) string {
	if goroot := runtime.GOROOT(); goroot != "" {
		if rel, ok := strings.CutPrefix(file, filepath.Join(goroot, "src")+string(filepath.Separator)); ok {
			return filepath.ToSlash(rel)
		}
	}
	if wedgeRepoRoot != "" {
		if rel, ok := strings.CutPrefix(file, wedgeRepoRoot+string(filepath.Separator)); ok {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.Base(file)
}
