package etcd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lawRathod/GoDES/runner"
)

func (s *System) Checks() []runner.Verdict {
	if s.obs == nil {
		na := "no record: the run never reached its measurement point"
		return []runner.Verdict{
			{Name: "all_arrivals_placed", State: runner.Na, Detail: na},
			{Name: "no_write_loss", State: runner.Na, Detail: na},
			{Name: "revision_monotone", State: runner.Na, Detail: na},
			{Name: "leader_stable", State: runner.Na, Detail: na},
			{Name: "applied_caught_up", State: runner.Na, Detail: na},
			{Name: "store_healthy", State: runner.Na, Detail: na},
			{Name: "no_alarm", State: runner.Na, Detail: na},
		}
	}
	return []runner.Verdict{
		allArrivalsPlaced(s.obs.Offered, s.obs.Declared),
		noWriteLoss(s.obs),
		revisionMonotone(s.obs),
		leaderStable(s.obs),
		appliedCaughtUp(s.obs),
		storeHealthy(s.obs),
		noAlarm(s.obs),
	}
}

// allArrivalsPlaced: the run wrote every key it declared. A write the run could not issue never became
// an entity, so it is invisible to every other check here.
func allArrivalsPlaced(offered, declared int) runner.Verdict {
	if offered == declared {
		return runner.Verdict{Name: "all_arrivals_placed", State: runner.Pass,
			Detail: fmt.Sprintf("%d of %d writes placed", offered, declared)}
	}
	return runner.Verdict{Name: "all_arrivals_placed", State: runner.Fail,
		Detail: fmt.Sprintf("%d of %d writes could not be placed", declared-offered, declared)}
}

// clientBudgetAccounted: every arrival the open-loop client issued has exactly one terminal
// account -- acknowledged inside the client deadline (goodput), acknowledged too late to be
// goodput (late), still queued or otherwise abandoned when the horizon stopped the load, or
// refused by the bounded queue (shed). Without that identity, offered and goodput are two
// unrelated counters and the phase portrait built from them would be a claim about arithmetic
// that was never checked.
func clientBudgetAccounted(offered, goodput, late, abandoned, shed int64) runner.Verdict {
	accounted := goodput + late + abandoned + shed
	if offered != accounted {
		return runner.Verdict{Name: "client_budget_accounted", State: runner.Fail,
			Detail: fmt.Sprintf("%d of %d arrivals are unaccounted (goodput %d + late %d + abandoned %d + shed %d = %d)",
				offered-accounted, offered, goodput, late, abandoned, shed, accounted)}
	}
	return runner.Verdict{Name: "client_budget_accounted", State: runner.Pass,
		Detail: fmt.Sprintf("%d arrivals: %d acknowledged within the deadline, %d late, %d abandoned at the horizon, %d shed",
			offered, goodput, late, abandoned, shed)}
}

// noWriteLoss: every key the run wrote reads back with the value it wrote. This is the end-to-end
// check, and it reads the NODE's store rather than any count the bench kept.
func noWriteLoss(obs *Observation) runner.Verdict {
	if len(obs.Missing) > 0 {
		return runner.Verdict{Name: "no_write_loss", State: runner.Fail,
			Detail: fmt.Sprintf("%d written key(s) did not read back: %s", len(obs.Missing), names(obs.Missing))}
	}
	var wrong []string
	for key, want := range obs.Want {
		got, ok := obs.Got[key]
		if !ok || got != want {
			wrong = append(wrong, key)
		}
	}
	if len(wrong) > 0 {
		sort.Strings(wrong)
		return runner.Verdict{Name: "no_write_loss", State: runner.Fail,
			Detail: fmt.Sprintf("%d key(s) read back a different value: %s", len(wrong), names(wrong))}
	}
	return runner.Verdict{Name: "no_write_loss", State: runner.Pass,
		Detail: fmt.Sprintf("all %d written key(s) read back exactly", len(obs.Keys))}
}

// revisionMonotone: the node's revision never goes backwards.
func revisionMonotone(obs *Observation) runner.Verdict {
	if len(obs.Revisions) < 2 {
		return runner.Verdict{Name: "revision_monotone", State: runner.Na,
			Detail: "fewer than 2 writes recorded, so a backwards revision is unobservable"}
	}
	prev := obs.Revisions[0]
	for i, rev := range obs.Revisions[1:] {
		if rev < prev {
			return runner.Verdict{Name: "revision_monotone", State: runner.Fail,
				Detail: fmt.Sprintf("revision went backwards at write %d: %d -> %d", i+1, prev, rev)}
		}
		prev = rev
	}
	return runner.Verdict{Name: "revision_monotone", State: runner.Pass,
		Detail: fmt.Sprintf("%d writes, revisions %d..%d", len(obs.Revisions), obs.Revisions[0], prev)}
}

// leaderStable: the node reports the same leader throughout.
func leaderStable(obs *Observation) runner.Verdict {
	if len(obs.Samples) < 2 {
		return runner.Verdict{Name: "leader_stable", State: runner.Na,
			Detail: "fewer than 2 status samples, so a leader change is unobservable"}
	}
	first := obs.Samples[0].Leader
	for i, s := range obs.Samples[1:] {
		if s.Leader != first {
			return runner.Verdict{Name: "leader_stable", State: runner.Fail,
				Detail: fmt.Sprintf("leader changed at sample %d: %d -> %d", i+1, first, s.Leader)}
		}
	}
	if first == 0 {
		return runner.Verdict{Name: "leader_stable", State: runner.Fail,
			Detail: "the node reported no leader in any of its samples"}
	}
	return runner.Verdict{Name: "leader_stable", State: runner.Pass,
		Detail: fmt.Sprintf("%d samples, leader %d throughout", len(obs.Samples), first)}
}

// appliedCaughtUp: the node applied everything its raft log had accepted by the end of the run.
func appliedCaughtUp(obs *Observation) runner.Verdict {
	if !obs.StatusRead {
		return runner.Verdict{Name: "applied_caught_up", State: runner.Na,
			Detail: "the node's own status could not be read, so its raft position is unobservable"}
	}
	if obs.RaftAppliedIndex < obs.RaftIndex {
		return runner.Verdict{Name: "applied_caught_up", State: runner.Fail,
			Detail: fmt.Sprintf("raft index %d accepted, %d applied: %d committed entr(ies) unapplied at the end",
				obs.RaftIndex, obs.RaftAppliedIndex, obs.RaftIndex-obs.RaftAppliedIndex)}
	}
	return runner.Verdict{Name: "applied_caught_up", State: runner.Pass,
		Detail: fmt.Sprintf("raft index %d, applied %d", obs.RaftIndex, obs.RaftAppliedIndex)}
}

// storeHealthy: the node answered every read the run made of it.
func storeHealthy(obs *Observation) runner.Verdict {
	if len(obs.StatusErrs) == 0 {
		return runner.Verdict{Name: "store_healthy", State: runner.Pass,
			Detail: fmt.Sprintf("%d read(s), every one answered", len(obs.Samples)+len(obs.Keys))}
	}
	return runner.Verdict{Name: "store_healthy", State: runner.Fail,
		Detail: fmt.Sprintf("%d read(s) failed: %s", len(obs.StatusErrs), names(obs.StatusErrs))}
}

// noAlarm: the node raised no alarm of its own.
func noAlarm(obs *Observation) runner.Verdict {
	if !obs.AlarmRead {
		return runner.Verdict{Name: "no_alarm", State: runner.Na,
			Detail: "the node's alarm list could not be read, so an alarm is unobservable"}
	}
	if len(obs.Alarms) > 0 {
		return runner.Verdict{Name: "no_alarm", State: runner.Fail,
			Detail: fmt.Sprintf("the node raised %d alarm(s): %s", len(obs.Alarms), names(obs.Alarms))}
	}
	return runner.Verdict{Name: "no_alarm", State: runner.Pass,
		Detail: "the node's alarm store is empty"}
}

// names renders at most the first few entities, so a failure names its evidence without a dump.
func names(xs []string) string {
	sorted := append([]string(nil), xs...)
	sort.Strings(sorted)
	const show = 5
	head := sorted
	suffix := ""
	if len(sorted) > show {
		head = sorted[:show]
		suffix = fmt.Sprintf(" (+%d more)", len(sorted)-show)
	}
	return "[" + strings.Join(head, " ") + "]" + suffix
}

// partitionReached is the directed partition's dose check. A link that was reached is not a
// partition: the fault must also have dropped a message. Requiring the dose keeps a shrink
// from keeping a 0.1% fault whose window never reached a single write, which is the shape
// fault_delivered_the_dose exists to reject too.
func partitionReached(reached int, fired uint64) runner.Verdict {
	if reached != 2 {
		return runner.Verdict{Name: "fault_partition_reached", State: runner.Fail,
			Detail: fmt.Sprintf("%d of 2 directed links reached, %d message(s) dropped", reached, fired)}
	}
	if fired == 0 {
		return runner.Verdict{Name: "fault_partition_reached", State: runner.Fail,
			Detail: "2 of 2 directed links reached, 0 message(s) dropped: the links were reached but no message was dropped"}
	}
	return runner.Verdict{Name: "fault_partition_reached", State: runner.Pass,
		Detail: fmt.Sprintf("%d of 2 directed links reached, %d message(s) dropped", reached, fired)}
}
