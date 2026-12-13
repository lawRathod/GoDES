package kvstore

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/runner"
)

// Checks is this example's invariant set. A check recuses (NA) when its
// evidence is absent; NA is not a pass, and the view reports it as such.
func (s *System) Checks() []runner.Verdict {
	snap := s.snapshot()
	if snap == nil {
		return []runner.Verdict{
			missingEvidence("acked_writes_survive"),
			missingEvidence("single_leader"),
			missingEvidence("requests_resolved"),
			missingEvidence("expired_work_bounded"),
			missingEvidence("goodput_recovers"),
		}
	}
	return []runner.Verdict{
		ackedWritesSurvive(snap),
		singleLeader(snap),
		requestsResolved(snap),
		expiredWorkBounded(snap),
		goodputRecovers(snap),
	}
}

func missingEvidence(name string) runner.Verdict {
	return runner.Verdict{Name: name, State: runner.Na, Detail: "the run ended before its end snapshot, so there is no evidence"}
}

// ackedWritesSurvive is the durability invariant: a write the client saw
// acknowledged is still readable after the disk boundary. Without a crash in
// this arm there is no boundary to judge, so the check recuses.
func ackedWritesSurvive(s *snapshot) runner.Verdict {
	const name = "acked_writes_survive"
	if !s.closed {
		return missingEvidence(name)
	}
	if s.crashes == 0 {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: "this arm had no crash or restart, so there is no durability boundary to judge"}
	}
	if s.verify.Acked == 0 {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: "the client acknowledged no write, so there is nothing to read back"}
	}
	if s.verify.NoLeader {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: fmt.Sprintf("no leader at the end, so %d acknowledged write(s) could not be read back", s.verify.Acked)}
	}
	if len(s.verify.Missing) > 0 {
		return runner.Verdict{Name: name, State: runner.Fail,
			Detail: fmt.Sprintf("acked=%d verified=%d missing=%d: %s",
				s.verify.Acked, s.verify.Verified, len(s.verify.Missing), head(s.verify.Missing))}
	}
	return runner.Verdict{Name: name, State: runner.Pass,
		Detail: fmt.Sprintf("acked=%d verified=%d after %d crash(es) and %d restart(s)",
			s.verify.Acked, s.verify.Verified, s.crashes, s.restarts)}
}

// singleLeader is the lease safety invariant: no two nodes served in
// overlapping leadership intervals. Different terms may follow each other;
// overlapping is the split-brain evidence.
func singleLeader(s *snapshot) runner.Verdict {
	const name = "single_leader"
	if !s.closed {
		return missingEvidence(name)
	}
	if len(s.leadership) == 0 {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: "no node reported leadership, so there is no interval to compare"}
	}
	ls := append([]leadership(nil), s.leadership...)
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].StartNs != ls[j].StartNs {
			return ls[i].StartNs < ls[j].StartNs
		}
		return ls[i].Node < ls[j].Node
	})
	for i := 0; i < len(ls); i++ {
		for j := i + 1; j < len(ls); j++ {
			if ls[i].EndNs != 0 && ls[j].StartNs >= ls[i].EndNs {
				break
			}
			if ls[i].Node == ls[j].Node {
				continue
			}
			return runner.Verdict{Name: name, State: runner.Fail,
				Detail: fmt.Sprintf("two leaders overlap: %s term %d served [%d,%d]ms while %s term %d served [%d,%d]ms",
					ls[i].Node, ls[i].Term, ls[i].StartNs/int64(1e6), ls[i].EndNs/int64(1e6),
					ls[j].Node, ls[j].Term, ls[j].StartNs/int64(1e6), ls[j].EndNs/int64(1e6))}
		}
	}
	return runner.Verdict{Name: name, State: runner.Pass,
		Detail: fmt.Sprintf("%d leadership interval(s), no overlap", len(ls))}
}

// requestsResolved is the no-silent-loss invariant: every offered request has
// exactly one terminal outcome when the run closes. A request with two
// outcomes is the race; a request with none is a lost request.
func requestsResolved(s *snapshot) runner.Verdict {
	const name = "requests_resolved"
	if !s.closed {
		return missingEvidence(name)
	}
	if len(s.client.Reqs) == 0 {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: "the run offered no request, so there is no outcome to judge"}
	}
	var lost, doubled []string
	settled, inFlight := 0, 0
	for _, r := range s.client.Reqs {
		switch {
		case r.Outcomes == 1:
			settled++
		case r.Outcomes == 0 && r.Attempts > 0:
			// The request was offered and has an attempt, but the horizon
			// arrived first. It is in flight (or abandoned at the horizon), not
			// silently lost. A retry storm is exactly this state.
			inFlight++
		case r.Outcomes == 0:
			lost = append(lost, fmt.Sprintf("id=%d attempts=0", r.ID))
		default:
			doubled = append(doubled, fmt.Sprintf("id=%d outcomes=%d", r.ID, r.Outcomes))
		}
	}
	if len(lost) > 0 || len(doubled) > 0 {
		return runner.Verdict{Name: name, State: runner.Fail,
			Detail: fmt.Sprintf("offered=%d settled=%d in_flight=%d doubled=%d lost=%d: %s %s",
				len(s.client.Reqs), settled, inFlight, len(doubled), len(lost), head(doubled), head(lost))}
	}
	return runner.Verdict{Name: name, State: runner.Pass,
		Detail: fmt.Sprintf("offered=%d settled=%d in_flight=%d (ok=%d failed=%d)",
			len(s.client.Reqs), settled, inFlight, s.client.OK, s.client.Failed)}
}

// expiredWorkBound is how many already-expired requests an arm may still put
// through the log. The fixed queue drops them at dequeue; the zombie queue
// applies them, so a burst's stale work is visible as a large count.
const expiredWorkBound = 2

// expiredWorkBounded is the queue invariant: work spent on requests whose
// client deadline has passed stays under a small bound. The recovery half of
// the zombie pattern is goodputRecovers, which is a separate verdict so each
// check names one kind of evidence.
func expiredWorkBounded(s *snapshot) runner.Verdict {
	const name = "expired_work_bounded"
	if !s.closed {
		return missingEvidence(name)
	}
	if !s.cfg.BurstDeclared() {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: "this arm declares no burst, so no offered work could expire"}
	}
	if s.expiredWork > expiredWorkBound {
		return runner.Verdict{Name: name, State: runner.Fail,
			Detail: fmt.Sprintf("expired_work=%d (bound=%d) dropped=%d: the queue applied requests the client had already given up on",
				s.expiredWork, expiredWorkBound, s.expiredDropped)}
	}
	return runner.Verdict{Name: name, State: runner.Pass,
		Detail: fmt.Sprintf("expired_work=%d (bound=%d) dropped=%d", s.expiredWork, expiredWorkBound, s.expiredDropped)}
}

// goodputRecovers is the metastability invariant: after the burst ends, the
// system returns to a useful completion rate. Without a declared burst there
// is no trigger to recover from, so the check recuses.
func goodputRecovers(s *snapshot) runner.Verdict {
	const name = "goodput_recovers"
	if !s.closed {
		return missingEvidence(name)
	}
	if !s.cfg.BurstDeclared() {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: "this arm declares no burst, so there is no trigger to recover from"}
	}
	baseSum, baseN := 0.0, 0
	for _, smp := range s.samples {
		if smp.AtMs >= int64(s.cfg.BurstAtMs) {
			break
		}
		if v, ok := smp.Values["goodput"]; ok {
			baseSum += v
			baseN++
		}
	}
	if baseN < 3 || baseSum <= 0 {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: fmt.Sprintf("only %d pre-burst sample(s) with a positive goodput baseline; the run cannot judge recovery", baseN)}
	}
	baseline := baseSum / float64(baseN)
	start := int64(s.cfg.BurstEndMs() + 2500)
	end := int64(s.cfg.BurstEndMs() + 4500)
	sum, n := 0.0, 0
	for _, smp := range s.samples {
		if smp.AtMs < start || smp.AtMs > end {
			continue
		}
		if v, ok := smp.Values["goodput"]; ok {
			sum += v
			n++
		}
	}
	if n < 3 {
		return runner.Verdict{Name: name, State: runner.Na,
			Detail: fmt.Sprintf("only %d post-burst sample(s); the run cannot judge recovery", n)}
	}
	recovered := sum / float64(n)
	want := 0.5 * baseline
	if recovered >= want {
		return runner.Verdict{Name: name, State: runner.Pass,
			Detail: fmt.Sprintf("goodput recovered: baseline=%.1f recovered=%.1f per 100ms over [%d,%d]ms (want >= %.1f)",
				baseline, recovered, start, end, want)}
	}
	return runner.Verdict{Name: name, State: runner.Fail,
		Detail: fmt.Sprintf("goodput did not recover: baseline=%.1f recovered=%.1f per 100ms over [%d,%d]ms (want >= %.1f); retries=%d",
			baseline, recovered, start, end, want, s.client.Retries)}
}

func head(xs []string) string {
	const show = 4
	if len(xs) <= show {
		return strings.Join(xs, " ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(xs[:show], " "), len(xs)-show)
}
