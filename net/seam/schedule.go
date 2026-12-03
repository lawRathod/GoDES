package seam

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/net/fake"
)

type schedulePolicy struct {
	view faults.Sampler
	// dial is the same schedule seen at the dial site: a refusal is declared there, and the sampler is a
	// (schedule, site) pair, so the two views are two cheap structs over one schedule.
	dial faults.Sampler
	now  func() core.SimTime
	// nominal is the latency the schedule scales. Nil when the bench declared no base latency,
	// in which case only Delay's offset contributes.
	nominal fake.NetworkPolicy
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
	for _, f := range sched.Faults() {
		_, err := transportSite(f)
		if err == nil {
			transportFaults++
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
		view:    sched.At(faults.SiteWrite),
		dial:    sched.At(faults.SiteDial),
		now:     clock,
		nominal: cfg.Policy,
	}
}

func (p *schedulePolicy) Latency(src, dst string, payload []byte) core.SimTime {
	if p == nil {
		return 0
	}
	m, ok := p.view.Magnitude(p.now(), key(dst))
	if !ok {
		return 0
	}
	out := m.Offset.Add(m.Jitter.Int64())
	if m.Scale != 0 && m.Scale != 1000 && p.nominal != nil {
		nominal := p.nominal.Latency(src, dst, payload)
		out = out.Add(nominal.Int64() * int64(m.Scale) / 1000)
	}
	return out
}

// ShouldDrop reports whether this message is lost.
func (p *schedulePolicy) ShouldDrop(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	_, ok := p.view.HitKind(p.now(), key(dst), faults.Drop)
	return ok
}

// ShouldFail reports whether this connect attempt is refused: the same per-kind question, at the DIAL site where the fault is declared.
func (p *schedulePolicy) ShouldFail(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	_, ok := p.dial.HitKind(p.now(), key(dst), faults.Fail)
	return ok
}

// ShouldDuplicate reports whether this message is delivered a second time.
func (p *schedulePolicy) ShouldDuplicate(src, dst string, payload []byte) bool {
	if p == nil {
		return false
	}
	_, ok := p.view.HitKind(p.now(), key(dst), faults.Duplicate)
	return ok
}

// PrewarmRNGs is a no-op: a schedule's draws are pure hashes of their address, so there is no
// substream whose creation order could depend on when the first fault arrives.
func (p *schedulePolicy) PrewarmRNGs() {}

// key is the draw's key: the message's destination. A fault's own Key selector can narrow it
// further, but the destination is what makes two links independent.
func key(dst string) string { return dst }
