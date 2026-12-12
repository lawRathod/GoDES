package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// reducer is the shrink search. It owns one immutable target failure signature
// and a current accepted schedule; every operation proposes a smaller schedule
// and replaces the current one only when a full rerun reproduces that failure.
//
// The order is fixed: drop faults (ddmin), clear targets, lower fields, move
// windows, narrow windows. The four outer passes let a change in one dimension
// unlock another (for example a narrowed window can make a fault droppable).
type reducer struct {
	eval   shrinkEvaluator
	seed   int64
	names  []string
	sig    failureSignature
	best   []runner.FaultInput
	bestEv shrinkEvidence

	runs      int
	max       int
	budgetHit bool
	verbose   bool
	out       io.Writer
}

func newReducer(eval shrinkEvaluator, in *runner.Inputs, sig failureSignature, max int, verbose bool, out io.Writer) *reducer {
	names := make([]string, 0, len(in.Nodes))
	for _, n := range in.Nodes {
		names = append(names, n.Name)
	}
	return &reducer{
		eval: eval, seed: in.Seed, names: names, sig: sig,
		best: append([]runner.FaultInput(nil), in.Faults...),
		max:  max, verbose: verbose, out: out,
	}
}

// shrink runs structural minimization first (faults, targets, windows) and the
// numeric dose once, then re-checks the structure: a lowered rate or a narrowed
// window can make a whole fault unnecessary. Keeping the numeric pass out of
// the structural loop stops a six-fault schedule from spending its budget
// re-minimizing rates after every window change.
func (r *reducer) shrink() {
	r.structuralPass()
	if r.lowerFields() && !r.budgetHit {
		r.structuralPass()
	}
}

func (r *reducer) structuralPass() {
	r.dropFaults()
	r.clearTargets()
	r.moveWindows()
	r.narrowWindows()
}

// try is the only place a candidate is judged. Validation failures are free:
// they never reach a process. A rerun that writes no record, or whose record
// fails a different signature, is rejected and its directory removed.
func (r *reducer) try(fs []runner.FaultInput, why string) bool {
	if r.budgetHit {
		return false
	}
	if err := r.validate(fs); err != nil {
		r.note("skip %s: %v", why, err)
		return false
	}
	if r.runs >= r.max {
		r.budgetHit = true
		return false
	}
	r.runs++
	ev, err := r.eval.Eval(fs)
	if err != nil {
		r.note("reject run %d (%s): %v", r.runs, why, err)
		return false
	}
	got, err := ev.signature()
	if err != nil || got.Outcome != r.sig.Outcome || !sameStrings(got.Checks, r.sig.Checks) {
		r.note("reject run %d (%s): fails %s", r.runs, why, signatureText(got, err))
		if ev.Root != "" {
			_ = os.RemoveAll(ev.Root)
		}
		return false
	}
	old := r.bestEv.Root
	r.best = fs
	r.bestEv = ev
	if old != "" && old != ev.Root {
		_ = os.RemoveAll(old)
	}
	fmt.Fprintf(r.out, "shrink: run %d accepted: %s (%d fault(s) left)\n", r.runs, why, len(fs))
	return true
}

func signatureText(s failureSignature, err error) string {
	if err != nil {
		return "a passing or malformed row"
	}
	return s.String()
}

func (r *reducer) note(format string, args ...any) {
	if r.verbose {
		fmt.Fprintf(r.out, "shrink: "+format+"\n", args...)
	}
}

// validate builds the candidate the way the runner will. A schedule that no
// defined refusal allows is never worth a process: it would only produce a
// refused row.
func (r *reducer) validate(fs []runner.FaultInput) error {
	if len(fs) == 0 {
		return fmt.Errorf("an empty schedule is the quiet arm, a different cell")
	}
	co := make([]faults.Fault, len(fs))
	names := append([]string(nil), r.names...)
	for i := range fs {
		f, err := fs[i].Fault()
		if err != nil {
			return fmt.Errorf("fault %d: %w", i, err)
		}
		co[i] = f
		names = append(names, f.Node, f.Peer)
	}
	_, err := faults.NewFor(uint64(r.seed), 0, names, co...)
	return err
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func cloneFaults(fs []runner.FaultInput) []runner.FaultInput {
	return append([]runner.FaultInput(nil), fs...)
}

// dropFaults is ddmin over the fault list: try removing chunks, halve the chunk
// until a removal succeeds, then restart with halves. It removes at least one
// fault per successful call, so the loop always terminates.
func (r *reducer) dropFaults() bool {
	changed := false
	n := 2
	for len(r.best) >= 2 && !r.budgetHit {
		chunks := splitIndices(len(r.best), n)
		reduced := false
		for _, drop := range chunks {
			cand := withoutIndices(r.best, drop)
			if r.try(cand, fmt.Sprintf("drop faults %s", indexText(drop))) {
				reduced, changed = true, true
				break
			}
		}
		if reduced {
			n = 2
			continue
		}
		if n >= len(r.best) {
			break
		}
		n *= 2
		if n > len(r.best) {
			n = len(r.best)
		}
	}
	return changed
}

// splitIndices partitions n elements into k contiguous chunks whose sizes
// differ by at most one. The result is deterministic and covers every index.
func splitIndices(n, k int) [][]int {
	if k < 1 {
		k = 1
	}
	base, extra := n/k, n%k
	out := make([][]int, 0, k)
	at := 0
	for i := 0; i < k; i++ {
		size := base
		if i < extra {
			size++
		}
		chunk := make([]int, size)
		for j := range chunk {
			chunk[j] = at
			at++
		}
		out = append(out, chunk)
	}
	return out
}

func withoutIndices(fs []runner.FaultInput, drop []int) []runner.FaultInput {
	gone := make(map[int]bool, len(drop))
	for _, i := range drop {
		gone[i] = true
	}
	out := make([]runner.FaultInput, 0, len(fs)-len(drop))
	for i, f := range fs {
		if !gone[i] {
			out = append(out, f)
		}
	}
	return out
}

func indexText(ix []int) string {
	parts := make([]string, len(ix))
	for i, v := range ix {
		parts[i] = fmt.Sprint(v + 1)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// clearTargets tries to make a fault apply to every node (drop Node) and every
// peer (drop Peer). The schedule is simpler even when the dose is broader; a
// target that the reproducer does not need is not part of the minimal cause.
func (r *reducer) clearTargets() bool {
	changed := false
	for i := 0; i < len(r.best); i++ {
		if r.best[i].Peer != "" {
			cand := cloneFaults(r.best)
			cand[i].Peer = ""
			if r.try(cand, fmt.Sprintf("clear peer on fault %d", i+1)) {
				changed = true
			}
		}
		if r.best[i].Node != "" {
			cand := cloneFaults(r.best)
			cand[i].Node = ""
			if r.try(cand, fmt.Sprintf("clear node on fault %d", i+1)) {
				changed = true
			}
		}
	}
	return changed
}

// lowerFields reduces every numeric dose one fault at a time. Each field is a
// binary search for the smallest value that still reproduces the failure; the
// current value is the upper bound and is known to fail. It runs once, after
// the structural pass; a success triggers one more structural pass so a fault
// the lower dose made unnecessary can still be dropped.
func (r *reducer) lowerFields() bool {
	changed := false
	for i := 0; i < len(r.best) && !r.budgetHit; i++ {
		if r.lowerRate(i) {
			changed = true
		}
		if r.lowerCount(i) {
			changed = true
		}
		if r.lowerScale(i) {
			changed = true
		}
		if r.lowerOffset(i) {
			changed = true
		}
		if r.lowerJitter(i) {
			changed = true
		}
		if r.lowerRepeat(i) {
			changed = true
		}
		if r.raiseBandwidth(i) {
			changed = true
		}
	}
	return changed
}

// fixedRate reports a fault whose rate is part of its shape, not a dose.
func fixedRate(f runner.FaultInput) bool {
	switch faults.Kind(f.Kind) {
	case faults.Reset, faults.Bandwidth, faults.CrashProcess, faults.CrashHost, faults.Pause:
		return true
	}
	return f.Site == string(faults.SiteClock) && f.Node != ""
}

func (r *reducer) lowerRate(i int) bool {
	f := r.best[i]
	if fixedRate(f) || f.Rate == 0 || f.Rate == 1 {
		return false
	}
	changed := false
	lo, hi := uint64(1), f.Rate
	for lo < hi && !r.budgetHit {
		mid := lo + (hi-lo)/2
		cand := cloneFaults(r.best)
		cand[i].Rate = mid
		if r.try(cand, fmt.Sprintf("lower fault %d rate %d -> %d", i+1, hi, mid)) {
			hi, changed = mid, true
		} else {
			lo = mid + 1
		}
	}
	return changed
}

func (r *reducer) lowerCount(i int) bool {
	f := r.best[i]
	if f.Count <= 1 || fixedRate(f) {
		return false
	}
	changed := false
	lo, hi := uint64(1), f.Count
	for lo < hi && !r.budgetHit {
		mid := lo + (hi-lo)/2
		cand := cloneFaults(r.best)
		cand[i].Count = mid
		if r.try(cand, fmt.Sprintf("lower fault %d count %d -> %d", i+1, hi, mid)) {
			hi, changed = mid, true
		} else {
			lo = mid + 1
		}
	}
	return changed
}

// lowerScale moves a permille scale toward identity (1000). A targeted clock
// drift may not be declared at identity, so its floor is 1001 or 999.
func (r *reducer) lowerScale(i int) bool {
	f := r.best[i]
	scale := f.Scale
	if scale == 0 || scale == 1000 {
		return false
	}
	clockTarget := f.Site == string(faults.SiteClock) && f.Node != ""
	minD := uint64(0)
	if clockTarget {
		minD = 1
	}
	diff := uint64(0)
	sign := int64(1)
	if scale > 1000 {
		diff = scale - 1000
	} else {
		diff = 1000 - scale
		sign = -1
	}
	if diff <= minD {
		return false
	}
	changed := false
	lo, hi := minD, diff
	for lo < hi && !r.budgetHit {
		mid := lo + (hi-lo)/2
		value := uint64(int64(1000) + sign*int64(mid))
		cand := cloneFaults(r.best)
		cand[i].Scale = value
		if r.try(cand, fmt.Sprintf("lower fault %d scale %d -> %d", i+1, scale, value)) {
			hi, changed = mid, true
		} else {
			lo = mid + 1
		}
	}
	return changed
}

// lowerOffset moves an offset delay toward zero. A targeted clock step must
// stay positive; every other magnitude may reach zero (identity).
func (r *reducer) lowerOffset(i int) bool {
	f := r.best[i]
	off, err := parseShrinkDur(f.Offset)
	if err != nil || off <= 0 {
		return false
	}
	min := int64(0)
	if f.Site == string(faults.SiteClock) && f.Node != "" {
		min = 1
	}
	cur := int64(off / time.Millisecond)
	if cur < 1 {
		return false
	}
	changed := false
	lo, hi := min, cur
	for lo < hi && !r.budgetHit {
		mid := lo + (hi-lo)/2
		cand := cloneFaults(r.best)
		cand[i].Offset = shrinkDur(time.Duration(mid) * time.Millisecond)
		if r.try(cand, fmt.Sprintf("lower fault %d offset %dms -> %dms", i+1, hi, mid)) {
			hi, changed = mid, true
		} else {
			lo = mid + 1
		}
	}
	return changed
}

func (r *reducer) lowerJitter(i int) bool {
	f := r.best[i]
	j, err := parseShrinkDur(f.Jitter)
	if err != nil || j <= 0 {
		return false
	}
	cur := int64(j / time.Millisecond)
	if cur < 1 {
		return false
	}
	changed := false
	lo, hi := int64(0), cur
	for lo < hi && !r.budgetHit {
		mid := lo + (hi-lo)/2
		cand := cloneFaults(r.best)
		cand[i].Jitter = shrinkDur(time.Duration(mid) * time.Millisecond)
		if r.try(cand, fmt.Sprintf("lower fault %d jitter %dms -> %dms", i+1, hi, mid)) {
			hi, changed = mid, true
		} else {
			lo = mid + 1
		}
	}
	return changed
}

func (r *reducer) lowerRepeat(i int) bool {
	f := r.best[i]
	if f.Repeat <= 1 || f.Kind != string(faults.Duplicate) {
		return false
	}
	changed := false
	lo, hi := uint64(1), f.Repeat
	for lo < hi && !r.budgetHit {
		mid := lo + (hi-lo)/2
		cand := cloneFaults(r.best)
		cand[i].Repeat = mid
		if r.try(cand, fmt.Sprintf("lower fault %d repeat %d -> %d", i+1, hi, mid)) {
			hi, changed = mid, true
		} else {
			lo = mid + 1
		}
	}
	return changed
}

// raiseBandwidth weakens a bandwidth limit: a higher rate is a smaller dose.
// The search grows by factors of four until a probe passes, then bisects the
// boundary. A link whose rate no run can make fast enough keeps its value.
func (r *reducer) raiseBandwidth(i int) bool {
	f := r.best[i]
	if f.Bandwidth == 0 {
		return false
	}
	changed := false
	cur := f.Bandwidth
	for step := 0; step < 6 && !r.budgetHit; step++ {
		if cur >= 1<<50/4 {
			break
		}
		next := cur * 4
		cand := cloneFaults(r.best)
		cand[i].Bandwidth = next
		if r.try(cand, fmt.Sprintf("raise fault %d bandwidth %d -> %d", i+1, cur, next)) {
			cur, changed = next, true
			continue
		}
		// next passed, so the boundary is in (cur, next). Bisect while the
		// interval is wider than an eighth of the accepted rate.
		for next-cur > cur/8 && !r.budgetHit {
			mid := cur + (next-cur)/2
			if mid == cur || mid == next {
				break
			}
			cand := cloneFaults(r.best)
			cand[i].Bandwidth = mid
			if r.try(cand, fmt.Sprintf("raise fault %d bandwidth %d -> %d", i+1, cur, mid)) {
				cur = mid
			} else {
				next = mid
			}
		}
		break
	}
	return changed
}

// moveWindows moves a closed window as early as the failure allows. The
// duration is unchanged: this only relocates the trigger, and the narrowing
// pass that follows is what makes it smaller.
func (r *reducer) moveWindows() bool {
	changed := false
	for i := 0; i < len(r.best) && !r.budgetHit; i++ {
		f := r.best[i]
		start, err1 := parseShrinkDur(f.Start)
		end, err2 := parseShrinkDur(f.End)
		if err1 != nil || err2 != nil || end == 0 || end <= start {
			continue
		}
		// Only a whole-millisecond window can move by whole milliseconds and
		// stay inside itself; a sub-millisecond declaration is left alone.
		if start%time.Millisecond != 0 || end%time.Millisecond != 0 || start <= 0 {
			continue
		}
		startMs, endMs := int64(start/time.Millisecond), int64(end/time.Millisecond)
		d := endMs - startMs
		// The largest shift earlier than the current start that still fails.
		// Shift 0 (the window at the run's origin) is a real candidate; the
		// current start is not, because it would be no change.
		lo, hi := int64(0), startMs-1
		moved := false
		for lo < hi && !r.budgetHit {
			mid := lo + (hi-lo+1)/2
			cand := cloneFaults(r.best)
			cand[i].Start = shrinkDur(time.Duration(mid) * time.Millisecond)
			cand[i].End = shrinkDur(time.Duration(mid+d) * time.Millisecond)
			if r.try(cand, fmt.Sprintf("move fault %d window earlier to [%d,%d)ms", i+1, mid, mid+d)) {
				lo, moved = mid, true
			} else {
				hi = mid - 1
			}
		}
		if moved {
			changed = true
		}
	}
	return changed
}

// narrowWindows halves a closed window from one end, then from both, until no
// smaller window reproduces the failure at millisecond resolution. Halving
// converges on the instant that matters without assuming where it is.
func (r *reducer) narrowWindows() bool {
	changed := false
	for i := 0; i < len(r.best) && !r.budgetHit; i++ {
		for !r.budgetHit {
			startMs, endMs, ok := shrinkWindowMs(r.best[i])
			if !ok || endMs-startMs <= 1 {
				break
			}
			d := endMs - startMs
			if r.tryWindow(i, startMs+d/2, endMs) {
				changed = true
				continue
			}
			if r.tryWindow(i, startMs, startMs+d/2) {
				changed = true
				continue
			}
			if q := d / 4; q > 0 && r.tryWindow(i, startMs+q, endMs-q) {
				changed = true
				continue
			}
			break
		}
	}
	return changed
}

// shrinkWindowMs returns the whole-millisecond bounds contained in a fault's
// window: the start rounded up and the end rounded down. The record states
// windows in whole milliseconds, so a candidate never relies on a fraction the
// record cannot describe. ok is false for an open or sub-millisecond window.
func shrinkWindowMs(f runner.FaultInput) (startMs, endMs int64, ok bool) {
	start, err1 := parseShrinkDur(f.Start)
	end, err2 := parseShrinkDur(f.End)
	if err1 != nil || err2 != nil || end == 0 || end <= start {
		return 0, 0, false
	}
	startMs = int64(start / time.Millisecond)
	if time.Duration(startMs)*time.Millisecond < start {
		startMs++
	}
	endMs = int64(end / time.Millisecond)
	if endMs-startMs <= 0 {
		return 0, 0, false
	}
	return startMs, endMs, true
}

func (r *reducer) tryWindow(i int, startMs, endMs int64) bool {
	cand := cloneFaults(r.best)
	cand[i].Start = shrinkDur(time.Duration(startMs) * time.Millisecond)
	cand[i].End = shrinkDur(time.Duration(endMs) * time.Millisecond)
	return r.try(cand, fmt.Sprintf("narrow fault %d window to [%d,%d)ms", i+1, startMs, endMs))
}

// parseShrinkDur reads the duration spelling runner.FaultInput uses.
func parseShrinkDur(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

// shrinkDur is the record's exact duration spelling, with zero left out. It
// mirrors runner's own renderer so a shrunk fault round-trips through replay.
func shrinkDur(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return d.String()
}
