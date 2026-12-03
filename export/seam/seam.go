package export

import (
	"fmt"
	"io"
	"os"
	"sort"
)

// seamTraceBuf is the runtime buffer's event capacity (mkpatch.py dstTraceBuf).
const seamTraceBuf = 262144

// SeamPresent reports whether this binary carries the probe at all: true in a dstseam build, false in a stock build.
func SeamPresent() bool { present, _ := SeamState(); return present }

// SeamCoverage returns the number of seam draws made by goroutines that carry a per-goroutine identity (stamped) and by those that do not (unstamped).
func SeamCoverage() (stamped, unstamped uint64) { return seamCoverage() }

// SeamLockReset zeroes the lock-acquisition counters.
func SeamLockReset() { seamLockReset() }

// SeamLockEnable turns the lock counters on (true) or off (false).
func SeamLockEnable(on bool) {
	if on {
		seamLockEnable(1)
		return
	}
	seamLockEnable(0)
}

func SeamLockTotals() (try, contended, blocked uint64) {
	return seamLockTotal(1), seamLockTotal(2), seamLockTotal(3)
}

// SeamLockWrite writes the lock report: a total line, then one line per lock that saw contention, busiest first.
func SeamLockWrite(w io.Writer) (int, error) {
	type row struct {
		addr               uintptr
		try, cont, blocked uint32
	}
	var rows []row
	for i := uint32(0); i < seamLockCap(); i++ {
		addr, try, cont, blocked := seamLockAt(i)
		if addr == 0 {
			continue
		}
		rows = append(rows, row{addr, try, cont, blocked})
	}
	sort.Slice(rows, func(i, j int) bool {
		wi := int(rows[i].try) + int(rows[i].cont) + int(rows[i].blocked)
		wj := int(rows[j].try) + int(rows[j].cont) + int(rows[j].blocked)
		if wi != wj {
			return wi > wj
		}
		return rows[i].addr < rows[j].addr
	})
	try, cont, blocked := SeamLockTotals()
	if _, err := fmt.Fprintf(w, "LOCKTOTAL try=%d cont=%d block=%d locks=%d\n",
		try, cont, blocked, len(rows)); err != nil {
		return 0, err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(w, "LOCK addr=%#x try=%d cont=%d block=%d\n",
			r.addr, r.try, r.cont, r.blocked); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// SeamIOReset zeroes the durability counter.
func SeamIOReset() { seamIOReset() }

// SeamIORead is the number of durability operations (fsync/fdatasync) the process has issued since SeamIOReset: every one that reaches the seam, armed or not.
func SeamIORead() uint64 { return seamIORead() }

func SeamTrapRead() uint64 { return seamTrapRead() }

// SeamFileCostArmed reports whether the runtime holds a registered file-cost model. It exists so a
// bench can distinguish "the charge is zero" from "the charge never got installed".
func SeamFileCostArmed() bool { return seamFileCostArmed() }

// SeamNetSkips is the number of net calls that were NOT simulated because the calling goroutine was already inside the seam's net hook -- i.e.
func SeamNetSkips() uint64 { return seamNetSkips() }

func SeamIOWrite(w io.Writer) (int, error) {
	if _, err := fmt.Fprintf(w, "SEAMIO fsyncs=%d\n", SeamIORead()); err != nil {
		return 0, err
	}
	return 1, nil
}

func SeamReachReset() { seamReachReset() }

// SeamReachEnable turns reach counting on (true) or off (false).
func SeamReachEnable(on bool) {
	if on {
		seamReachEnable(1)
		return
	}
	seamReachEnable(0)
}

func SeamReachWrite(w io.Writer) (int, error) {
	type siteAgg struct {
		actors uint64
		draws  uint64
	}
	agg := make(map[uint32]*siteAgg)
	var total uint64
	for i := uint32(0); i < seamReachCap(); i++ {
		actor, site, count := seamReachAt(i)
		if count == 0 || actor == 0 {
			continue
		}
		a := agg[site]
		if a == nil {
			a = &siteAgg{}
			agg[site] = a
		}
		a.actors++
		a.draws += uint64(count)
		total += uint64(count)
	}
	sites := make([]uint32, 0, len(agg))
	for s := range agg {
		sites = append(sites, s)
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i] < sites[j] })
	if _, err := fmt.Fprintf(w, "REACH total_draws=%d sites=%d overflow=%d\n",
		total, len(sites), seamReachOverflow()); err != nil {
		return 0, err
	}
	for _, s := range sites {
		if _, err := fmt.Fprintf(w, "REACH site=%d actors=%d draws=%d\n",
			s, agg[s].actors, agg[s].draws); err != nil {
			return 0, err
		}
	}
	return len(sites), nil
}

const (
	seamGateReach uint64 = 1 << iota
	seamGateLocks
	seamGateIdent
	seamGateEsc
	seamGateTrace
)

const seamGateReplayShift = 8

func SeamFeatureWrite(w io.Writer) (int, error) {
	if !SeamPresent() {
		return 0, nil
	}
	m := seamGateMask()
	bit := func(b uint64) int {
		if m&b != 0 {
			return 1
		}
		return 0
	}
	return fmt.Fprintf(w, "SEAMFEAT seed=%d reach=%d locks=%d ident=%d esc=%d trace=%d replay=%d sweep=%d replay_over=%d\n",
		seamSeedValue(), bit(seamGateReach), bit(seamGateLocks), bit(seamGateIdent),
		bit(seamGateEsc), bit(seamGateTrace), (m>>seamGateReplayShift)&3,
		seamSwitchDelayK(), seamReplayOverflow())
}

func SeamIdentReset() { seamIdentReset() }

// SeamIdentEnable turns the identity table on (true) or off (false). On is the
// runtime default (DSTIDENT=0 switches it off).
func SeamIdentEnable(on bool) {
	if on {
		seamIdentEnable(1)
		return
	}
	seamIdentEnable(0)
}

func SeamIdentWrite(w io.Writer) (int, error) {
	n := 0
	for i := uint32(0); i < seamIdentCap(); i++ {
		actor, parent, spawnPC, blockPC, live := seamIdentAt(i)
		if live == 0 {
			continue
		}
		if _, err := fmt.Fprintf(w, "IDENT actor=%#x parent=%#x spawn=%#x block=%#x\n",
			actor, parent, spawnPC, blockPC); err != nil {
			return n, err
		}
		n++
	}
	if _, err := fmt.Fprintf(w, "IDENT live=%d table=%d overflow=%d\n",
		seamIdentLive(), seamIdentCap(), seamIdentOverflow()); err != nil {
		return n, err
	}
	return n, nil
}

// SeamEscapeReset zeroes the escape counter.
func SeamEscapeReset() { seamEscapeReset() }

// SeamEscapeEnable turns the escape counter on (true) or off (false). On is the
// runtime default (DSTESC=0 switches it off).
func SeamEscapeEnable(on bool) {
	if on {
		seamEscapeEnable(1)
		return
	}
	seamEscapeEnable(0)
}

// SeamEscapeWrite writes the blocking syscalls the run made while a bubble was in scope, by caller PC:  ESCAPE total=N pcs=N overflow=N ESCAPE pc=0x...
func SeamEscapeWrite(w io.Writer) (int, error) {
	n := 0
	for i := uint32(0); i < seamEscapeCap(); i++ {
		pc, count := seamEscapeAt(i)
		if count == 0 {
			continue
		}
		if _, err := fmt.Fprintf(w, "ESCAPE pc=%#x count=%d\n", pc, count); err != nil {
			return n, err
		}
		n++
	}
	if _, err := fmt.Fprintf(w, "ESCAPE total=%d pcs=%d overflow=%d\n",
		seamEscapeTotal(), seamEscapeCap(), seamEscapeOverflow()); err != nil {
		return n, err
	}
	return n, nil
}

// SeamTraceReset zeroes the trace's event count and hash.
func SeamTraceReset() { seamTraceReset() }

// SeamTraceEnable turns the schedule trace on for this process.
func SeamTraceEnable() { seamTraceEnable() }

// SeamTraceStats returns the recorded event count and the order-sensitive hash over every recorded event.
func SeamTraceStats() (events, hash uint64) { return seamTraceStats() }

func SeamTraceWrite(w io.Writer) (uint64, error) {
	events, _ := seamTraceStats()
	n := events
	if n > seamTraceBuf {
		// Only the first seamTraceBuf events were stored verbatim; the hash
		// above still covers all of them.
		n = seamTraceBuf
	}
	for i := uint64(0); i < n; i++ {
		kind, actor, goid, parent := seamTraceAt(i)
		if _, err := fmt.Fprintf(w, "EV %d kind=%d actor=%d goid=%d parent=%d\n",
			i, kind, actor, goid, parent); err != nil {
			return i, err
		}
	}
	return n, nil
}

// SeamTraceDump writes SeamTraceWrite to a new file at path.
func SeamTraceDump(path string) error {
	if !SeamPresent() {
		return fmt.Errorf("schedule trace requested but this binary carries no seam probe (build the overlay arm)")
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := SeamTraceWrite(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
