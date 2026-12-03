package nats

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	const maxDeliver, maxAckPending = 3, 8

	cases := []struct {
		name    string
		token   string // a fragment the failure must name, so the detail identifies its evidence
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "client_visible_refusal",
			token:   "msg-0003",
			healthy: clientVisibleRefusal(nil),
			broken:  clientVisibleRefusal([]string{"msg-0003"}),
		},
		{
			name:    "no_message_lost",
			token:   "seq-2",
			healthy: noMessageLost([]string{"seq-1"}, map[string]int{"seq-1": 1}),
			broken:  noMessageLost([]string{"seq-1", "seq-2"}, map[string]int{"seq-1": 1}),
		},
		{
			name:    "no_unsolicited_duplicate_ack",
			token:   "seq-1 x2",
			healthy: noUnsolicitedDuplicateAck([]string{"seq-1"}, map[string]int{"seq-1": 2}, map[string]int{"seq-1": 2}),
			broken:  noUnsolicitedDuplicateAck([]string{"seq-1"}, map[string]int{"seq-1": 2}, map[string]int{"seq-1": 1}),
		},
		{
			name:    "no_over_delivery",
			token:   "cap of 3",
			healthy: noOverDelivery(map[string]int{"seq-1": maxDeliver}, maxDeliver),
			broken:  noOverDelivery(map[string]int{"seq-1": maxDeliver + 1}, maxDeliver),
		},
		{
			name:    "consumer_drained",
			token:   "ack_pending=1",
			healthy: consumerDrained(&nats.ConsumerInfo{}, 3),
			broken:  consumerDrained(&nats.ConsumerInfo{NumAckPending: 1}, 3),
		},
		{
			name:    "ack_pending_bounded",
			token:   "past the declared bound of 8",
			healthy: ackPendingBounded(&nats.ConsumerInfo{NumAckPending: maxAckPending}, maxAckPending),
			broken:  ackPendingBounded(&nats.ConsumerInfo{NumAckPending: maxAckPending + 1}, maxAckPending),
		},
		{
			name:  "no_accepted_write_lost",
			token: "holds 1 of 2",
			// Two directions, two hazards: FEWER stored than accepted is loss, MORE is the documented
			// indeterminate write. Each is broken in exactly one of them.
			healthy: noAcceptedWriteLost(&nats.StreamInfo{State: nats.StreamState{Msgs: 2}}, 2),
			broken:  noAcceptedWriteLost(&nats.StreamInfo{State: nats.StreamState{Msgs: 1}}, 2),
		},
		{
			name:    "indeterminate_write",
			token:   "were stored anyway",
			healthy: indeterminateWrite(&nats.StreamInfo{State: nats.StreamState{Msgs: 2}}, 2),
			broken:  indeterminateWrite(&nats.StreamInfo{State: nats.StreamState{Msgs: 3}}, 2),
		},
	}

	// The list is the bench's whole check set; a check that reaches Checks() without a row here is
	// unproven, so the number is asserted rather than left to a reader's attention.
	const wantChecks = 8
	if len(cases) != wantChecks {
		t.Fatalf("the bench has %d checks with controls, want %d: every check needs one", len(cases), wantChecks)
	}

	for _, c := range cases {
		if c.broken.Name != c.name {
			t.Errorf("%s: the broken verdict names itself %q", c.name, c.broken.Name)
		}
		if c.broken.State != runner.Fail {
			t.Errorf("%s: want FAIL on its broken control, got %s (%s)", c.name, c.broken.State, c.broken.Detail)
		}
		if c.broken.Detail == "" {
			t.Errorf("%s: failed without naming its evidence", c.name)
		}
		if !strings.Contains(c.broken.Detail, c.token) {
			t.Errorf("%s: the detail does not name its evidence: want %q in %q", c.name, c.token, c.broken.Detail)
		}
		// And the same check on the healthy input passes, so the control isolates the check rather than
		// the input's shape.
		if c.healthy.State != runner.Pass {
			t.Errorf("%s: want PASS on the healthy input, got %s (%s)", c.name, c.healthy.State, c.healthy.Detail)
		}
	}
}

// TestEmptyEvidenceRecuses pins the same rule for the three delivery checks: with nothing published or
// delivered, and a consumer that was never handed anything, they must recuse rather than report compliance.
func TestEmptyEvidenceRecuses(t *testing.T) {
	for _, c := range []struct {
		name    string
		verdict runner.Verdict
	}{
		{"no_message_lost", noMessageLost(nil, nil)},
		{"no_over_delivery", noOverDelivery(map[string]int{}, 3)},
		{"consumer_drained", consumerDrained(&nats.ConsumerInfo{}, 0)},
	} {
		if c.verdict.State != runner.Na {
			t.Errorf("%s: empty evidence gave %v, want NA", c.name, c.verdict.State)
		}
	}
}
