package seam

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/fake"
)

type schedulePolicy struct {
	view faults.Sampler
	// dial is the same schedule seen at the dial site: a refusal or a dropped SYN is
	// declared there, and the sampler is a (schedule, site) pair, so the two views are
	// two cheap structs over one schedule.
	dial faults.Sampler
	// conn is the connection lifetime, where a reset is declared.
	conn faults.Sampler
	now  func() time.Duration
	// nominal is the latency the schedule scales. Nil when the bench declared no base latency,
	// in which case only Delay's offset contributes.
	nominal fake.NetworkPolicy
	// targeted is true when the schedule has a transport fault that names a node.
	// Only then does the policy read the calling goroutine's node name; an
	// untargeted profile is unchanged.
	targeted bool
	// The new questions are asked only when a fault declares them, so an
	// untargeted run asks no extra question and its decisions count is unchanged.
	hasReset     bool
	hasBandwidth bool
	hasDialDrop  bool
}

// transportSite maps a declared fault onto the transport site it belongs to. As with the machine
// plane, the mapping is the adapter's job, and an unmappable fault is an error.
func transportSite(f faults.Fault) (faults.Site, error) {
	switch f.Site {
	case faults.SiteConn:
		if f.Kind == faults.Reset {
			return f.Site, nil
		}
		return "", fmt.Errorf("seam: %s at %s is not a connection event (%s is)", f.Kind, f.Site, faults.Reset)
	case faults.SiteWrite:
		switch f.Kind {
		case faults.Delay, faults.Drop, faults.Duplicate, faults.Bandwidth:
			return f.Site, nil
		default:
			return "", fmt.Errorf("seam: %s is not expressible on the transport at %s "+
				"(delay, drop, duplicate and bandwidth are the link's)", f.Kind, f.Site)
		}
	case faults.SiteDial:
		switch f.Kind {
		case faults.Delay, faults.Drop, faults.Duplicate:
			return f.Site, nil
		case faults.Fail:
			return f.Site, nil
		default:
			return "", fmt.Errorf("seam: %s is not expressible on the transport at %s "+
				"(delay, drop, duplicate and dial-refusal are)", f.Kind, f.Site)
		}
	case faults.SiteAccept:
		switch f.Kind {
		case faults.Delay, faults.Drop, faults.Duplicate:
			return f.Site, nil
		default:
			return "", fmt.Errorf("seam: %s is not expressible on the transport at %s "+
				"(delay, drop and duplicate are)", f.Kind, f.Site)
		}
	default:
		return "", errNotTransportSite
	}
}

// errNotTransportSite means "another plane's business", which is not an error: one schedule is
// shared by every plane, so each honours its own sites and leaves the rest alone.
var errNotTransportSite = errors.New("seam: not a transport site")

// newSchedulePolicy validates the schedule's transport-facing faults and returns the policy the dialer will consult.
func newSchedulePolicy(cfg Config) *schedulePolicy {
	sched := cfg.Schedule
	if sched == nil {
		return nil
	}
	var offending []string
	transportFaults := 0
	targeted := false
	hasReset, hasBandwidth, hasDialDrop := false, false, false
	for _, f := range sched.Faults() {
		_, err := transportSite(f)
		if err == nil {
			transportFaults++
			if f.Node != "" || f.Peer != "" {
				targeted = true
			}
			switch {
			case f.Site == faults.SiteConn && f.Kind == faults.Reset:
				hasReset = true
			case f.Kind == faults.Bandwidth:
				hasBandwidth = true
			case f.Site == faults.SiteDial && f.Kind == faults.Drop && (f.Node != "" || f.Peer != ""):
				// The dial half of a directed partition. An untargeted drop at
				// the dial site has no direction and is left as inert as it was.
				hasDialDrop = true
			}
		} else if !errors.Is(err, errNotTransportSite) {
			offending = append(offending, err.Error())
		}
	}
	if len(offending) > 0 {
		sort.Strings(offending)
		panic("seam: schedule has faults the transport cannot honour: " + strings.Join(offending, "; "))
	}
	if transportFaults == 0 {
		return nil
	}
	clock := cfg.Clock
	if clock == nil {
		clock = defaultClock()
	}
	return &schedulePolicy{
		view:         sched.At(faults.SiteWrite),
		dial:         sched.At(faults.SiteDial),
		conn:         sched.At(faults.SiteConn),
		now:          clock,
		nominal:      cfg.Policy,
		targeted:     targeted,
		hasReset:     hasReset,
		hasBandwidth: hasBandwidth,
		hasDialDrop:  hasDialDrop,
	}
}

// route names the event's ends for a targeted window when a caller has only
// the transport's labels: the calling goroutine's node is the sender, and the
// destination label is the peer. The dialer and FakeConn use the Link methods
// below, which carry the endpoints' real nodes, so a link fault resolves the
// destination from the listener's owner even on a host:port bench.
func (p *schedulePolicy) route(dst string) (from, to string) {
	if !p.targeted {
		return "", ""
	}
	return rtseam.NodeName(), dst
}

func (p *schedulePolicy) Latency(src, dst string, payload []byte) time.Duration {
	if p == nil {
		return 0
	}
	from, to := p.route(dst)
	return p.latency(fake.Link{Src: src, Dst: dst, From: from, To: to}, payload)
}

// LatencyLink is the latency for one message with its endpoints' nodes.
func (p *schedulePolicy) LatencyLink(l fake.Link, payload []byte) time.Duration {
	if p == nil {
		return 0
	}
	return p.latency(l, payload)
}

func (p *schedulePolicy) latency(l fake.Link, payload []byte) time.Duration {
	m, ok := p.view.MagnitudeFrom(p.now(), key(l.Dst), l.From, l.To)
	if !ok {
		return 0
	}
	out := m.Offset + m.Jitter
	if m.Scale != 0 && m.Scale != 1000 && p.nominal != nil {
		nominal := p.nominal.Latency(l.Src, l.Dst, payload)
		out += time.Duration(nominal.Milliseconds()*int64(m.Scale)/1000) * time.Millisecond
	}
	return out
}

// ShouldDrop reports whether this message is lost.
func (p *schedulePolicy) ShouldDrop(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	from, to := p.route(dst)
	return p.shouldDrop(fake.Link{Src: src, Dst: dst, From: from, To: to})
}

// ShouldDropLink reports whether this message is lost, with its link's nodes.
func (p *schedulePolicy) ShouldDropLink(l fake.Link, payload []byte) bool {
	if p == nil {
		return false
	}
	return p.shouldDrop(l)
}

func (p *schedulePolicy) shouldDrop(l fake.Link) bool {
	_, ok := p.view.HitKindFrom(p.now(), key(l.Dst), faults.Drop, l.From, l.To)
	return ok
}

// ShouldFail reports whether this connect attempt is refused: the same per-kind question, at the DIAL site where the fault is declared.
func (p *schedulePolicy) ShouldFail(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	from, to := p.route(dst)
	return p.shouldFail(fake.Link{Src: src, Dst: dst, From: from, To: to})
}

// ShouldFailLink is the refusal question with the dial's real nodes: the
// dialing goroutine and the listener's owner.
func (p *schedulePolicy) ShouldFailLink(l fake.Link, payload []byte) bool {
	if p == nil {
		return false
	}
	return p.shouldFail(l)
}

func (p *schedulePolicy) shouldFail(l fake.Link) bool {
	_, ok := p.dial.HitKindFrom(p.now(), key(l.Dst), faults.Fail, l.From, l.To)
	return ok
}

// ShouldBlackhole reports whether this connect's SYN is dropped: a Drop at the
// dial site. The dial then times out instead of being refused, which is what a
// peer sees when a link is partitioned rather than closed.
func (p *schedulePolicy) ShouldBlackhole(l fake.Link, payload []byte) bool {
	if p == nil || !p.hasDialDrop {
		return false
	}
	_, ok := p.dial.HitKindFrom(p.now(), key(l.Dst), faults.Drop, l.From, l.To)
	return ok
}

// ShouldDuplicate reports whether this message is delivered a second time.
func (p *schedulePolicy) ShouldDuplicate(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	from, to := p.route(dst)
	return p.shouldDuplicate(fake.Link{Src: src, Dst: dst, From: from, To: to})
}

// ShouldDuplicateLink is the duplication question with the link's nodes.
func (p *schedulePolicy) ShouldDuplicateLink(l fake.Link, payload []byte) bool {
	if p == nil {
		return false
	}
	return p.shouldDuplicate(l)
}

func (p *schedulePolicy) shouldDuplicate(l fake.Link) bool {
	_, ok := p.view.HitKindFrom(p.now(), key(l.Dst), faults.Duplicate, l.From, l.To)
	return ok
}

// NextReset returns the delay to the next reset instant on this link. A
// schedule with no reset window answers without asking the schedule, so an
// untargeted run's decisions count does not move.
func (p *schedulePolicy) NextReset(l fake.Link) (time.Duration, bool) {
	if p == nil || !p.hasReset {
		return 0, false
	}
	now := p.now()
	at, ok := p.conn.NextResetFrom(now, key(l.Dst), l.From, l.To)
	if !ok {
		return 0, false
	}
	return max(at-now, 0), true
}

// Reset records the reset instant that has arrived, and reports whether it
// takes this link.
func (p *schedulePolicy) Reset(l fake.Link) bool {
	if p == nil || !p.hasReset {
		return false
	}
	_, ok := p.conn.FireResetFrom(p.now(), key(l.Dst), l.From, l.To)
	return ok
}

// LinkRate is the bytes-per-second limit a bandwidth window declares for this
// link, or 0 when none is open. A schedule with no bandwidth fault answers
// without asking the schedule.
func (p *schedulePolicy) LinkRate(l fake.Link) uint64 {
	if p == nil || !p.hasBandwidth {
		return 0
	}
	bps, ok := p.view.BandwidthFrom(p.now(), key(l.Dst), l.From, l.To)
	if !ok {
		return 0
	}
	return bps
}

// PrewarmRNGs is a no-op: a schedule's draws are pure hashes of their address, so there is no
// substream whose creation order could depend on when the first fault arrives.
func (p *schedulePolicy) PrewarmRNGs() {}

// key is the draw's key: the message's destination. A fault's own Key selector can narrow it
// further, but the destination is what makes two links independent.
func key(dst string) string { return dst }
