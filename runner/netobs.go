package runner

import (
	"sort"
	"sync"

	"github.com/lawRathod/GoDES/net/fake"
)

// The transport plane's own account of a run: what each link carried, how that moved over virtual time, and whether any socket escaped the simulation.
const (
	netBucketMs   = 100
	netMaxBuckets = 600
)

// netObserver is a fake.TransportObserver and a fake.DropObserver over one run.
type netObserver struct {
	// now is virtual milliseconds since run entry. It is the seam's own clock closure, so the series
	// shares the fault windows' origin.
	now func() int64

	mu    sync.Mutex
	links map[string]*netLink
	names []string
	// series is indexed by bucket, and `folded` counts the writes that fell past the last bucket.
	series [netMaxBuckets]netBucketCounters
	folded int64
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
}

// netBucketCounters is one interval of the series.
type netBucketCounters struct {
	messages int64
	maxQueue int64
}

func newNetObserver(now func() int64) *netObserver {
	return &netObserver{now: now, links: map[string]*netLink{}}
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
	b := o.bucket()
	o.mu.Lock()
	l := o.linkFor(w.Conn, w.Peer)
	l.messages++
	l.bytes += int64(w.Len)
	if int64(w.Queued) > l.maxQueue {
		l.maxQueue = int64(w.Queued)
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
	o.mu.Lock()
	o.linkFor(d.Conn, d.Peer).drops++
	o.mu.Unlock()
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
