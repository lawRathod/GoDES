package nats

import (
	"fmt"
	"sort"

	"github.com/nats-io/nats.go"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

func (s *System) Checks() []runner.Verdict {
	var out []runner.Verdict
	published, delivered, acked := s.snapshot()
	out = append(out, clientVisibleRefusal(s.refusedCount()))
	out = append(out, noMessageLost(published, delivered))
	out = append(out, noUnsolicitedDuplicateAck(published, acked, delivered))
	out = append(out, noOverDelivery(delivered, s.cfg.MaxDeliver))

	// The system's own reading. If it cannot be taken, no answer is available about what the server
	// believes, so the checks that need it recuse themselves rather than reporting a pass on nothing.
	ci, cerr := s.js.ConsumerInfo(streamName, consumerName)
	si, serr := s.js.StreamInfo(streamName)
	if cerr != nil || serr != nil {
		why := fmt.Sprintf("the server's own state could not be read: consumer=%v stream=%v", cerr, serr)
		for _, name := range []string{"consumer_drained", "ack_pending_bounded", "no_accepted_write_lost", "indeterminate_write"} {
			out = append(out, runner.Verdict{Name: name, State: runner.Na, Detail: why})
		}
		return out
	}
	out = append(out,
		consumerDrained(ci, len(delivered)),
		ackPendingBounded(ci, s.cfg.MaxAckPending),
		noAcceptedWriteLost(si, len(published)),
		indeterminateWrite(si, len(published)),
	)
	return out
}

// clientVisibleRefusal: the stream refused a publish and the CLIENT WAS TOLD.
func clientVisibleRefusal(refused []string) runner.Verdict {
	if len(refused) == 0 {
		return runner.Verdict{Name: "client_visible_refusal", State: runner.Pass}
	}
	return runner.Verdict{
		Name:  "client_visible_refusal",
		State: runner.Fail,
		Detail: fmt.Sprintf("the stream refused %d publish(es) and told the client: %s -- the app may retry, and "+
			"a retry can duplicate a write that was stored anyway", len(refused), sample(refused)),
	}
}

// noMessageLost: every message the stream accepted was delivered to the consumer at least once.
func noMessageLost(published []string, delivered map[string]int) runner.Verdict {
	// Nothing was published, so "every published message was delivered" has no subject. It is vacuously true
	// and useless as evidence, and a reader must not read PASS as "the delivery path was exercised and held".
	if len(published) == 0 {
		return runner.Verdict{Name: "no_message_lost", State: runner.Na,
			Detail: "nothing was published, so delivery had no subject"}
	}
	var missing []string
	for _, id := range published {
		if delivered[id] == 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return runner.Verdict{Name: "no_message_lost", State: runner.Pass}
	}
	return runner.Verdict{
		Name:   "no_message_lost",
		State:  runner.Fail,
		Detail: fmt.Sprintf("accepted and never delivered: %d %s", len(missing), sample(missing)),
	}
}

// noUnsolicitedDuplicateAck: the consumer acked a sequence more times than it was DELIVERED that sequence.
func noUnsolicitedDuplicateAck(published []string, acked, delivered map[string]int) runner.Verdict {
	var twice []string
	for _, id := range published {
		if acked[id] > delivered[id] {
			twice = append(twice, fmt.Sprintf("%s x%d for %d deliveries", id, acked[id], delivered[id]))
		}
	}
	if len(twice) == 0 {
		return runner.Verdict{Name: "no_unsolicited_duplicate_ack", State: runner.Pass}
	}
	return runner.Verdict{
		Name:   "no_unsolicited_duplicate_ack",
		State:  runner.Fail,
		Detail: fmt.Sprintf("acked more often than delivered: %d %s", len(twice), sample(twice)),
	}
}

// noOverDelivery: the server never delivered a message more times than the consumer's cap allows.
func noOverDelivery(delivered map[string]int, maxDeliver int) runner.Verdict {
	if len(delivered) == 0 {
		return runner.Verdict{Name: "no_over_delivery", State: runner.Na,
			Detail: "nothing was delivered, so no delivery could exceed the cap"}
	}
	var over []string
	for id, n := range delivered {
		if n > maxDeliver {
			over = append(over, fmt.Sprintf("%s x%d", id, n))
		}
	}
	if len(over) == 0 {
		return runner.Verdict{Name: "no_over_delivery", State: runner.Pass}
	}
	sort.Strings(over)
	return runner.Verdict{
		Name:   "no_over_delivery",
		State:  runner.Fail,
		Detail: fmt.Sprintf("delivered past the declared cap of %d: %d %s", maxDeliver, len(over), sample(over)),
	}
}

// ackPendingBounded: the consumer never held more unacknowledged deliveries than the run declared it should.
func ackPendingBounded(ci *nats.ConsumerInfo, maxAckPending int) runner.Verdict {
	if ci.NumAckPending <= maxAckPending {
		return runner.Verdict{Name: "ack_pending_bounded", State: runner.Pass}
	}
	return runner.Verdict{
		Name:  "ack_pending_bounded",
		State: runner.Fail,
		Detail: fmt.Sprintf("the consumer held %d unacknowledged, past the declared bound of %d",
			ci.NumAckPending, maxAckPending),
	}
}

func consumerDrained(ci *nats.ConsumerInfo, deliveredCount int) runner.Verdict {
	// A consumer that was never handed anything reports pending=0 and passes, which says nothing about the
	// system. The test table had exactly this entry as its "healthy" case, which is the vacuity in one line.
	if deliveredCount == 0 {
		return runner.Verdict{Name: "consumer_drained", State: runner.Na,
			Detail: "the consumer was never delivered anything, so drained describes an empty set"}
	}
	if ci.NumPending == 0 && ci.NumAckPending == 0 {
		return runner.Verdict{Name: "consumer_drained", State: runner.Pass}
	}
	return runner.Verdict{
		Name:  "consumer_drained",
		State: runner.Fail,
		Detail: fmt.Sprintf("still held at end: pending=%d ack_pending=%d redelivered=%d",
			ci.NumPending, ci.NumAckPending, ci.NumRedelivered),
	}
}

// noAcceptedWriteLost: the stream holds at least as many messages as the client counted as accepted.
func noAcceptedWriteLost(si *nats.StreamInfo, published int) runner.Verdict {
	if si.State.Msgs >= uint64(published) {
		return runner.Verdict{Name: "no_accepted_write_lost", State: runner.Pass}
	}
	return runner.Verdict{
		Name:   "no_accepted_write_lost",
		State:  runner.Fail,
		Detail: fmt.Sprintf("the stream holds %d of %d accepted publishes: %d accepted write(s) are missing", si.State.Msgs, published, uint64(published)-si.State.Msgs),
	}
}

// indeterminateWrite: the stream holds MORE than the client counted as accepted, i.e.
func indeterminateWrite(si *nats.StreamInfo, published int) runner.Verdict {
	if si.State.Msgs <= uint64(published) {
		return runner.Verdict{Name: "indeterminate_write", State: runner.Pass}
	}
	return runner.Verdict{
		Name:  "indeterminate_write",
		State: runner.Fail,
		Detail: fmt.Sprintf("the stream holds %d for %d accepted publishes: %d write(s) the client was told had "+
			"failed were stored anyway -- an app that retries them duplicates, unless it sets Nats-Msg-Id",
			si.State.Msgs, published, si.State.Msgs-uint64(published)),
	}
}

// snapshot copies the records so the checks read one consistent view.
func (s *System) snapshot() (published []string, delivered, acked map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	published = append([]string(nil), s.published...)
	delivered = make(map[string]int, len(s.delivered))
	for k, v := range s.delivered {
		delivered[k] = v
	}
	acked = make(map[string]int, len(s.acked))
	for k, v := range s.acked {
		acked[k] = v
	}
	return published, delivered, acked
}

// refusedCount copies the refused publish attempts.
func (s *System) refusedCount() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.refused...)
}

// sample renders at most the first few entities, so a failure names its evidence without a dump.
func sample(xs []string) string {
	sort.Strings(xs)
	const show = 5
	head := xs
	suffix := ""
	if len(xs) > show {
		head = xs[:show]
		suffix = fmt.Sprintf(" (+%d more)", len(xs)-show)
	}
	out := "["
	for i, x := range head {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out + "]" + suffix
}
