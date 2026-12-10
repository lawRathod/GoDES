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
	// dial is the same schedule seen at the dial site: a refusal is declared there, and the sampler is a
	// (schedule, site) pair, so the two views are two cheap structs over one schedule.
	dial faults.Sampler
	now  func() time.Duration
	// nominal is the latency the schedule scales. Nil when the bench declared no base latency,
	// in which case only Delay's offset contributes.
	nominal fake.NetworkPolicy
	// targeted is true when the schedule has a transport fault that names a node.
	// Only then does the policy read the calling goroutine's node name; an
	// untargeted profile is unchanged.
	targeted bool
}

// transportSite maps a declared fault onto the transport site it belongs to. As with the machine
// plane, the mapping is the adapter's job, and an unmappable fault is an error.
func transportSite(f faults.Fault) (faults.Site, error) {
	switch f.Site {
	case faults.SiteWrite, faults.SiteDial, faults.SiteAccept:
		switch f.Kind {
		case faults.Delay, faults.Drop, faults.Duplicate:
			return f.Site, nil
		case faults.Fail:
			if f.Site == faults.SiteDial {
				return f.Site, nil
			}
			return "", fmt.Errorf("seam: %s at %s is not expressible on the transport "+
				"(a refusal is a dial event; delay, drop and duplicate are the link's)", f.Kind, f.Site)
		default:
			return "", fmt.Errorf("seam: %s is not expressible on the transport yet "+
				"(delay, drop, duplicate and dial-refusal are); reorder is not expressible yet", f.Kind)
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
	for _, f := range sched.Faults() {
		_, err := transportSite(f)
		if err == nil {
			transportFaults++
			if f.Node != "" || f.Peer != "" {
				targeted = true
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
		view:     sched.At(faults.SiteWrite),
		dial:     sched.At(faults.SiteDial),
		now:      clock,
		nominal:  cfg.Policy,
		targeted: targeted,
	}
}

// route names the event's ends for a targeted window: the calling goroutine's
// node is the sender, and the transport's own destination label is the peer. A
// fake transport whose endpoint labels are node names therefore targets by node
// directly; a bench that listens on host:port adds the address-to-node mapping
// with the directed-partition work, where the transport first needs it.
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
	m, ok := p.view.MagnitudeFrom(p.now(), key(dst), from, to)
	if !ok {
		return 0
	}
	out := m.Offset + m.Jitter
	if m.Scale != 0 && m.Scale != 1000 && p.nominal != nil {
		nominal := p.nominal.Latency(src, dst, payload)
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
	_, ok := p.view.HitKindFrom(p.now(), key(dst), faults.Drop, from, to)
	return ok
}

// ShouldFail reports whether this connect attempt is refused: the same per-kind question, at the DIAL site where the fault is declared.
func (p *schedulePolicy) ShouldFail(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	from, to := p.route(dst)
	_, ok := p.dial.HitKindFrom(p.now(), key(dst), faults.Fail, from, to)
	return ok
}

// ShouldDuplicate reports whether this message is delivered a second time.
func (p *schedulePolicy) ShouldDuplicate(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	from, to := p.route(dst)
	_, ok := p.view.HitKindFrom(p.now(), key(dst), faults.Duplicate, from, to)
	return ok
}

// PrewarmRNGs is a no-op: a schedule's draws are pure hashes of their address, so there is no
// substream whose creation order could depend on when the first fault arrives.
func (p *schedulePolicy) PrewarmRNGs() {}

// key is the draw's key: the message's destination. A fault's own Key selector can narrow it
// further, but the destination is what makes two links independent.
func key(dst string) string { return dst }
