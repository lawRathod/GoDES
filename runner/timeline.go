package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
)

// TimelineFileName is the per-run timeline beside record.json.
const TimelineFileName = "timeline.ndjson"

// timelineSchema names the line format. A reader that does not know it can say
// so rather than guessing at fields.
const timelineSchema = "godes.timeline.v1"

// The timeline is one NDJSON line per grid step per node, plus a meta line and
// event lines. Every sample is filled from data the seam already records at the
// moment the event happens: the CPU ledger, the transport observer, the disk's
// sync hook. Nothing samples the bubble, so no goroutine, timer or scheduling
// decision is added and the SEAMTRACE stream and fingerprint do not move.

// timelineMeta is the first line: the run's identity, its node table and the
// signals this file carries.
type timelineMeta struct {
	Type    string `json:"type"`
	Schema  string `json:"schema"`
	Bench   string `json:"bench"`
	Seed    int64  `json:"seed"`
	Arm     string `json:"arm"`
	Profile string `json:"profile"`
	GridMs  int64  `json:"grid_ms"`
	SpanMs  int64  `json:"span_ms"`
	// CPUSpanMs is where the CPU ledger's evidence ends when the run outlives
	// its 200 s table. Omitted when the ledger covers the whole span.
	CPUSpanMs int64          `json:"cpu_span_ms,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
	Nodes     []timelineNode `json:"nodes"`
	Signals   []string       `json:"signals"`
}

// timelineNode is one lane.
type timelineNode struct {
	Name  string `json:"name"`
	Index uint32 `json:"index"`
}

// timelineSample is one node's grid step.
type timelineSample struct {
	Type      string         `json:"type"`
	AtMs      int64          `json:"at_ms"`
	Node      string         `json:"node"`
	NodeIndex uint32         `json:"node_index"`
	CPUBusyMs float64        `json:"cpu_busy_ms"`
	Messages  int64          `json:"messages,omitempty"`
	Bytes     int64          `json:"bytes,omitempty"`
	Drops     int64          `json:"drops,omitempty"`
	Dials     int64          `json:"dials,omitempty"`
	Resets    int64          `json:"resets,omitempty"`
	Fsyncs    int64          `json:"fsyncs,omitempty"`
	Links     []timelineLink `json:"links,omitempty"`
	// Runnable is the most goroutines in _Grunnable in the step: the run
	// queue's depth. It is a maximum, not a point sample, because synctest
	// cannot advance virtual time while a goroutine is runnable.
	Runnable uint32 `json:"runnable,omitempty"`
	// Blocked is the node's goroutines in _Gwaiting at the end of the step,
	// by wait reason. Omitted when all categories are zero.
	Blocked *timelineBlocked `json:"blocked,omitempty"`
	// TimersFired is how many bubble timers fired in the step, counted on the
	// node that armed them.
	TimersFired uint32 `json:"timers_fired,omitempty"`
}

// timelineBlocked is the wait-reason breakdown of a node's blocked goroutines.
type timelineBlocked struct {
	Chan   uint32 `json:"chan,omitempty"`
	Select uint32 `json:"select,omitempty"`
	Mutex  uint32 `json:"mutex,omitempty"`
	Net    uint32 `json:"net,omitempty"`
	Timer  uint32 `json:"timer,omitempty"`
	Other  uint32 `json:"other,omitempty"`
}

// timelineLink is one link's share of a node's step. It is present only when
// the link moved something in that interval.
type timelineLink struct {
	Link     string `json:"link"`
	Messages int64  `json:"messages,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	Drops    int64  `json:"drops,omitempty"`
	MaxQueue int64  `json:"max_queue,omitempty"`
	Resets   int64  `json:"resets,omitempty"`
}

// timelineEvent is a fault window, a crash, a restart, a pause or a bench
// phase. Begin events carry EndMs when the window has an end, so a reader can
// shade the interval from one line; the matching end line is emitted too.
type timelineEvent struct {
	Type  string `json:"type"`
	AtMs  int64  `json:"at_ms"`
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
	Site  string `json:"site,omitempty"`
	Fault string `json:"fault,omitempty"`
	Node  string `json:"node,omitempty"`
	EndMs int64  `json:"end_ms,omitempty"`
}

// buildTimeline assembles the whole file from the run's finished evidence. It
// is called once, after the bubble, so allocating and sorting here cannot move
// the run.
func buildTimeline(r Record, netObs *netObserver, disk *armDisk, ledger rtseam.CPULedger, sched rtseam.SchedLedger) ([]byte, error) {
	nodes := timelineNodes(r.Nodes)
	buckets, spanMs, truncated := timelineSpan(r, netObs, disk, ledger, sched)

	signals := timelineSignals(netObs, disk, ledger, sched)
	cpuSpanMs := int64(0)
	if ledger.BucketNs > 0 && ledger.Buckets > 0 {
		cpuSpanMs = min(spanMs, int64(ledger.Buckets)*ledger.BucketNs/1e6)
	}
	if cpuSpanMs >= spanMs {
		cpuSpanMs = 0
	}
	var buf bytes.Buffer
	meta := timelineMeta{
		Type:      "meta",
		Schema:    timelineSchema,
		Bench:     r.Bench,
		Seed:      r.Seed,
		Arm:       r.Arm,
		Profile:   r.Profile,
		GridMs:    netBucketMs,
		SpanMs:    spanMs,
		CPUSpanMs: cpuSpanMs,
		Truncated: truncated,
		Nodes:     nodes,
		Signals:   signals,
	}
	if err := writeTimelineLine(&buf, meta); err != nil {
		return nil, err
	}

	syncs := disk.syncSeries()
	schedByNode := make(map[uint32]*rtseam.SchedNode, len(sched.Nodes))
	for i := range sched.Nodes {
		schedByNode[sched.Nodes[i].Index] = &sched.Nodes[i]
	}
	for b := 0; b < buckets; b++ {
		at := int64(b * netBucketMs)
		for _, n := range nodes {
			s := timelineSample{
				Type:      "sample",
				AtMs:      at,
				Node:      n.Name,
				NodeIndex: n.Index,
				CPUBusyMs: busyAt(ledger, n.Index, b),
				Fsyncs:    at64(syncs[syncKey(n)], b),
			}
			if schedNode := schedByNode[n.Index]; schedNode != nil {
				s.Runnable, s.Blocked, s.TimersFired = schedAt(schedNode, b)
			}
			if netObs != nil {
				netObs.fillSample(&s, b, n.Name, n.Index)
			}
			if err := writeTimelineLine(&buf, s); err != nil {
				return nil, err
			}
		}
	}

	for _, e := range append(timelineEvents(r.Phases), sdkTimelineEvents(r.Antithesis)...) {
		if err := writeTimelineLine(&buf, e); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// writeTimelineLine writes one compact JSON object and a newline. Compact and
// struct-ordered, so two processes that ran a seed produce the same bytes.
func writeTimelineLine(buf *bytes.Buffer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("runner: encoding timeline: %w", err)
	}
	buf.Write(b)
	buf.WriteByte('\n')
	return nil
}

// timelineNodes is the record's node table with the implicit harness first.
// Index 0 is the unlabelled goroutines (the bench's own client, for example),
// and the seam's CPU ledger keeps a row for it, so a timeline that omits it
// would lose the work that drove the run. A run that declared no nodes is just
// the harness.
func timelineNodes(nodes []NodeRecord) []timelineNode {
	out := []timelineNode{{Name: "harness", Index: 0}}
	for _, n := range nodes {
		if n.Index == 0 {
			continue
		}
		out = append(out, timelineNode{Name: n.Name, Index: n.Index})
	}
	return out
}

// timelineSpan is the grid length: the longest evidence the run left, capped
// at 200 s of 100 ms buckets. The cap is stated, never silently applied.
func timelineSpan(r Record, netObs *netObserver, disk *armDisk, ledger rtseam.CPULedger, sched rtseam.SchedLedger) (buckets int, spanMs int64, truncated bool) {
	// The ledger's slice is its fixed capacity, not the run's length. The
	// virtual span is what the runner measured, extended by the last bucket
	// any node actually used.
	if r.CPU != nil {
		spanMs = r.CPU.HorizonMs
	}
	if r.HorizonMs > spanMs {
		spanMs = r.HorizonMs
	}
	for _, n := range ledger.Nodes {
		for i := len(n.Series) - 1; i >= 0; i-- {
			if n.Series[i] != 0 {
				if int64(i+1)*netBucketMs > spanMs {
					spanMs = int64(i+1) * netBucketMs
				}
				break
			}
		}
	}
	for _, p := range r.Phases {
		if p.EndMs > spanMs {
			spanMs = p.EndMs
		}
		if p.StartMs > spanMs {
			spanMs = p.StartMs
		}
	}
	if netObs != nil {
		if end := int64(netObs.lastTimelineBucket+1) * netBucketMs; end > spanMs {
			spanMs = end
		}
	}
	if disk != nil {
		for _, s := range disk.syncSeries() {
			if int64(len(s))*netBucketMs > spanMs {
				spanMs = int64(len(s)) * netBucketMs
			}
		}
	}
	if sched.BucketNs > 0 {
		for _, n := range sched.Nodes {
			if end := int64(n.LastBucket+1) * (sched.BucketNs / 1e6); end > spanMs {
				spanMs = end
			}
		}
	}
	buckets = int((spanMs + netBucketMs - 1) / netBucketMs)
	if buckets < 1 {
		buckets = 1
	}
	if buckets > timelineMaxBuckets {
		buckets, spanMs, truncated = timelineMaxBuckets, timelineMaxBuckets*netBucketMs, true
	}
	return buckets, spanMs, truncated
}

// timelineSignals lists the signals the file actually carries, so a viewer
// does not draw an empty lane for a plane the bench never installed.
func timelineSignals(netObs *netObserver, disk *armDisk, ledger rtseam.CPULedger, sched rtseam.SchedLedger) []string {
	var out []string
	for _, n := range ledger.Nodes {
		if n.BusyPs > 0 {
			out = append(out, "cpu_busy")
			break
		}
	}
	if netObs != nil {
		netObs.mu.Lock()
		var messages, drops, dials, resets bool
		for _, l := range netObs.links {
			if l.messages > 0 {
				messages = true
			}
			if l.drops > 0 {
				drops = true
			}
		}
		for i := range netObs.dialSeries {
			if len(netObs.dialSeries[i]) > 0 {
				dials = true
			}
			if len(netObs.resetSeries[i]) > 0 {
				resets = true
			}
		}
		netObs.mu.Unlock()
		if messages {
			out = append(out, "messages", "bytes")
		}
		if drops {
			out = append(out, "drops")
		}
		if dials {
			out = append(out, "dials")
		}
		if resets {
			out = append(out, "resets")
		}
	}
	if disk != nil {
		disk.syncMu.Lock()
		if len(disk.syncs) > 0 {
			out = append(out, "fsync")
		}
		disk.syncMu.Unlock()
	}
	var runnable, blocked, timers bool
	for _, n := range sched.Nodes {
		for _, v := range n.Runnable {
			if v > 0 {
				runnable = true
				break
			}
		}
		for _, w := range n.Wait {
			for _, v := range w {
				if v > 0 {
					blocked = true
				}
			}
		}
		for _, v := range n.Timers {
			if v > 0 {
				timers = true
			}
		}
	}
	if runnable {
		out = append(out, "runnable")
	}
	if blocked {
		out = append(out, "blocked")
	}
	if timers {
		out = append(out, "timers")
	}
	return out
}

// schedAt carries one node's goroutine evidence to bucket b. The wait counts
// carry past the node's last stamped bucket: a goroutine still blocked when
// nothing else happened stays blocked. Runnable and timer counts do not carry:
// one is a per-bucket maximum, the other a count of fires in the bucket.
func schedAt(n *rtseam.SchedNode, b int) (runnable uint32, blocked *timelineBlocked, timers uint32) {
	if b < len(n.Runnable) {
		runnable = n.Runnable[b]
		timers = n.Timers[b]
	}
	if len(n.Wait) == 0 {
		return runnable, nil, timers
	}
	i := b
	if i >= len(n.Wait) {
		i = len(n.Wait) - 1
	}
	w := n.Wait[i]
	v := timelineBlocked{Chan: w[rtseam.WaitChan], Select: w[rtseam.WaitSelect], Mutex: w[rtseam.WaitMutex],
		Net: w[rtseam.WaitNet], Timer: w[rtseam.WaitTimer], Other: w[rtseam.WaitOther]}
	if v != (timelineBlocked{}) {
		blocked = &v
	}
	return runnable, blocked, timers
}

// busyAt is one node's modelled CPU busy in bucket b, in milliseconds. The
// ledger stores picoseconds per bucket; a node past the fixed table is zero.
func busyAt(l rtseam.CPULedger, index uint32, b int) float64 {
	if int(index) >= len(l.Nodes) {
		return 0
	}
	s := l.Nodes[index].Series
	if b >= len(s) {
		return 0
	}
	return float64(s[b]) / 1e9
}

func at64(s []int64, b int) int64 {
	if b >= len(s) {
		return 0
	}
	return s[b]
}

// syncKey is the disk lane's key: the harness has no node name and its mount
// is keyed by the empty string.
func syncKey(n timelineNode) string {
	if n.Index == 0 {
		return ""
	}
	return n.Name
}

// fillSample adds one bucket's transport totals and its per-link detail to a
// node's sample. The observer's lock covers the whole read, so the file is a
// consistent view of the finished run.
func (o *netObserver) fillSample(s *timelineSample, b int, node string, index uint32) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if m := o.dialSeries[b]; m != nil {
		s.Dials = m[nodeNameFor(index, node)]
	}
	if m := o.resetSeries[b]; m != nil {
		s.Resets = m[nodeNameFor(index, node)]
	}
	names := make([]string, 0, len(o.links))
	for name := range o.links {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		l := o.links[name]
		if !linkOnLane(l.node, node, index) {
			continue
		}
		bc := l.buckets[b]
		if bc == nil {
			continue
		}
		s.Messages += bc.messages
		s.Bytes += bc.bytes
		s.Drops += bc.drops
		s.Links = append(s.Links, timelineLink{
			Link: name, Messages: bc.messages, Bytes: bc.bytes, Drops: bc.drops,
			MaxQueue: bc.maxQueue, Resets: bc.resets,
		})
	}
}

// nodeNameFor is the observer's key for a lane: the runtime stamps "" on the
// unlabelled harness, while a timeline names that lane "harness".
func nodeNameFor(index uint32, name string) string {
	if index == 0 {
		return ""
	}
	return name
}

// linkOnLane reports whether a link's sender belongs to a timeline lane.
func linkOnLane(linkNode, lane string, index uint32) bool {
	if index == 0 {
		return linkNode == ""
	}
	return linkNode == lane
}

// timelineEvents turns the record's phases into start and end lines. A crash
// window's end is a restart and a pause's end is a resume; every other phase is
// named as the record states it.
func timelineEvents(phases []Phase) []timelineEvent {
	var out []timelineEvent
	for _, p := range phases {
		site, fault := phaseSite(p.Name)
		beginKind, endKind := "phase.begin", "phase.end"
		if site != "" {
			beginKind, endKind = "fault.begin", "fault.end"
			switch fault {
			case "crash.process", "crash.host":
				beginKind, endKind = "crash", "restart"
			case "pause":
				beginKind, endKind = "pause", "resume"
			}
		}
		begin := timelineEvent{
			Type: "event", AtMs: p.StartMs, Kind: beginKind, Name: p.Name, Site: site, Fault: fault,
		}
		if p.EndMs > p.StartMs {
			begin.EndMs = p.EndMs
		}
		out = append(out, begin)
		if p.EndMs > p.StartMs {
			out = append(out, timelineEvent{
				Type: "event", AtMs: p.EndMs, Kind: endKind, Name: p.Name, Site: site, Fault: fault,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AtMs != out[j].AtMs {
			return out[i].AtMs < out[j].AtMs
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// phaseSite splits a runner phase name, "fault/<site>/<kind>", into its parts.
// A bench-declared phase has no site.
func phaseSite(name string) (site, fault string) {
	if !strings.HasPrefix(name, "fault/") {
		return "", ""
	}
	parts := strings.SplitN(name, "/", 3)
	if len(parts) != 3 {
		return "", ""
	}
	return parts[1], parts[2]
}
