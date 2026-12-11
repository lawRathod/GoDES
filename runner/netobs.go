package runner

import (
	"sort"
	"sync"

	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/fake"
)

// The transport plane's own account of a run: what each link carried, how that moved over virtual time, and whether any socket escaped the simulation.
const (
	netBucketMs   = 100
	netMaxBuckets = 600
	// timelineMaxBuckets is the timeline's own cap: 200 s at 100 ms, enough
	// for the shipped 180 s showcase and its teardown. The record's network
	// series keeps its 600 buckets; only the viewer-facing timeline may run
	// longer.
	timelineMaxBuckets = 2000
)

// netObserver is a fake.TransportObserver, fake.DropObserver, fake.DialObserver
// and fake.ResetObserver over one run. Everything it records is bucketed on the
// run's 100ms virtual grid when the event happens, so the timeline needs no
// sampler and schedules nothing.
type netObserver struct {
	// now is virtual milliseconds since run entry. It is the seam's own clock closure, so the series
	// shares the fault windows' origin.
	now func() int64

	mu    sync.Mutex
	links map[string]*netLink
	names []string
	// series is indexed by bucket, and `folded` counts the writes that fell past the last bucket.
	series [netMaxBuckets]netBucketCounters
	// dial and reset series are sparse per node: a bucket with no connect churn
	// holds no map, and the build sorts names before writing.
	dialSeries  [timelineMaxBuckets]map[string]int64
	resetSeries [timelineMaxBuckets]map[string]int64
	folded      int64
	// lastTimelineBucket is the last bucket any timeline event landed in, so
	// a run longer than the record's 600-bucket series still has a span.
	lastTimelineBucket int
}

// netLink is one link's counters: a labelled endpoint pair.
type netLink struct {
	messages int64
	bytes    int64
	drops    int64
	maxQueue int64
	delayed  int64
	latSum   int64
	latMax   int64
	// node is the simulated node that first wrote on this link, "" for the
	// harness. A delivery-side drop or a reset keeps the link's own node, so a
	// timeline can attribute the event to the lane that caused it.
	node    string
	buckets map[int]*netLinkBucket
}

// netLinkBucket is one link's counters in one 100ms interval.
type netLinkBucket struct {
	messages int64
	bytes    int64
	drops    int64
	maxQueue int64
	resets   int64
}

// netBucketCounters is one interval of the series.
type netBucketCounters struct {
	messages int64
	maxQueue int64
}

func newNetObserver(now func() int64) *netObserver {
	return &netObserver{now: now, links: map[string]*netLink{}}
}

// linkBucket returns the link's counters for b, creating the sparse row on
// first use. The caller holds the lock.
func (l *netLink) bucketFor(b int) *netLinkBucket {
	if l.buckets == nil {
		l.buckets = map[int]*netLinkBucket{}
	}
	bc := l.buckets[b]
	if bc == nil {
		bc = &netLinkBucket{}
		l.buckets[b] = bc
	}
	return bc
}

// addNode counts one event against a node in a sparse per-bucket map. The
// caller holds the lock.
func addNode(series *[timelineMaxBuckets]map[string]int64, b int, node string) {
	if series[b] == nil {
		series[b] = map[string]int64{}
	}
	series[b][node]++
}

// linkFor returns (creating on first sight) the counters for a labelled pair. The caller holds the lock.
func (o *netObserver) linkFor(conn, peer string) *netLink {
	key := conn + " -> " + peer
	if l, ok := o.links[key]; ok {
		return l
	}
	l := &netLink{}
	o.links[key] = l
	o.names = append(o.names, key)
	return l
}

// timelineBucket is the viewer's busier slot for now: 180 s at 100 ms. It is
// separate from the record's 600-bucket series, so extending the timeline does
// not change record.json or its fingerprint.
func (o *netObserver) timelineBucket() int {
	ms := o.now()
	if ms < 0 {
		ms = 0
	}
	b := int(ms / netBucketMs)
	if b >= timelineMaxBuckets {
		b = timelineMaxBuckets - 1
	}
	if b > o.lastTimelineBucket {
		o.lastTimelineBucket = b
	}
	return b
}

// bucket is the series slot for now. A run beyond the cap folds into the last bucket, which the record
// reports rather than hiding.
func (o *netObserver) bucket() int {
	ms := o.now()
	if ms < 0 {
		ms = 0
	}
	b := int(ms / netBucketMs)
	if b >= netMaxBuckets {
		return netMaxBuckets - 1
	}
	return b
}

// OnWrite implements fake.TransportObserver.
func (o *netObserver) OnWrite(w fake.WriteObs) {
	tb := o.timelineBucket()
	b := o.bucket()
	o.mu.Lock()
	l := o.linkFor(w.Conn, w.Peer)
	if l.node == "" {
		l.node = rtseam.NodeName()
	}
	l.messages++
	l.bytes += int64(w.Len)
	if int64(w.Queued) > l.maxQueue {
		l.maxQueue = int64(w.Queued)
	}
	lb := l.bucketFor(tb)
	lb.messages++
	lb.bytes += int64(w.Len)
	if int64(w.Queued) > lb.maxQueue {
		lb.maxQueue = int64(w.Queued)
	}
	o.series[b].messages++
	if int64(w.Queued) > o.series[b].maxQueue {
		o.series[b].maxQueue = int64(w.Queued)
	}
	if b == netMaxBuckets-1 && o.now() >= netMaxBuckets*netBucketMs {
		o.folded++
	}
	o.mu.Unlock()
}

// OnDrop implements fake.DropObserver.
func (o *netObserver) MaxLatencyMs() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	var worst int64
	for _, l := range o.links {
		if l.latMax > worst {
			worst = l.latMax
		}
	}
	return worst
}

// OnLatency accumulates the delivery latency a link applied. Observation-only, like the other two.
func (o *netObserver) OnLatency(l fake.LatencyObs) {
	o.mu.Lock()
	defer o.mu.Unlock()
	acc := o.linkFor(l.Conn, l.Peer)
	acc.delayed++
	acc.latSum += l.DelayMs
	if l.DelayMs > acc.latMax {
		acc.latMax = l.DelayMs
	}
}

func (o *netObserver) OnDrop(d fake.DropObs) {
	b := o.timelineBucket()
	o.mu.Lock()
	l := o.linkFor(d.Conn, d.Peer)
	l.drops++
	l.bucketFor(b).drops++
	o.mu.Unlock()
}

// OnDial implements fake.DialObserver: one count per connect attempt, in the
// dialing node's lane.
func (o *netObserver) OnDial(d fake.DialObs) {
	b := o.timelineBucket()
	o.mu.Lock()
	addNode(&o.dialSeries, b, d.Node)
	o.mu.Unlock()
}

// OnReset implements fake.ResetObserver: one count per reset pair, in the
// resetting endpoint's lane, and in the link's own row.
func (o *netObserver) OnReset(r fake.ResetObs) {
	b := o.timelineBucket()
	o.mu.Lock()
	l := o.linkForFrom(r.Link)
	if l.node == "" {
		l.node = r.From
	}
	l.bucketFor(b).resets++
	addNode(&o.resetSeries, b, r.From)
	o.mu.Unlock()
}

// linkForFrom returns the counters for a reset's "<conn> -> <peer>" label,
// creating them if the reset arrived before any write was observed.
func (o *netObserver) linkForFrom(label string) *netLink {
	if l, ok := o.links[label]; ok {
		return l
	}
	l := &netLink{}
	o.links[label] = l
	o.names = append(o.names, label)
	return l
}

// Snapshot renders the account, with the seam's escaped addresses. It allocates freely: it runs once,
// after the run, when the hot path is over.
func (o *netObserver) Snapshot(bypasses []string) *Network {
	o.mu.Lock()
	defer o.mu.Unlock()

	names := append([]string(nil), o.names...)
	sort.Strings(names)
	links := make([]LinkStat, 0, len(names))
	for _, k := range names {
		l := o.links[k]
		links = append(links, LinkStat{
			Link: k, Messages: l.messages, Bytes: l.bytes, Drops: l.drops, MaxQueue: l.maxQueue,
			Delayed: l.delayed, LatencyMsSum: l.latSum, LatencyMsMax: l.latMax,
		})
	}

	// The series is trimmed to the last non-empty bucket: trailing zeros are the run's silence after its
	// work ended, and they carry no information.
	last := -1
	for i := range o.series {
		if o.series[i].messages > 0 || o.series[i].maxQueue > 0 {
			last = i
		}
	}
	var series []Bucket
	for i := 0; i <= last; i++ {
		series = append(series, Bucket{
			AtMs: int64(i * netBucketMs), Messages: o.series[i].messages, MaxQueue: o.series[i].maxQueue,
		})
	}

	return &Network{Links: links, Series: series, Bypasses: len(bypasses), Folded: o.folded}
}
