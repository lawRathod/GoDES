package asynq

import (
	"strings"
	"testing"

	asynq "github.com/hibiken/asynq"

	"github.com/lawRathod/GoDES/spotlight/runner"
)

// TestEveryCheckHasAFailingControl is the gate that a check is a measurement rather than an assertion.
func TestEveryCheckHasAFailingControl(t *testing.T) {
	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "no_task_lost",
			token:   "task-0001",
			healthy: noTaskLost([]string{"task-0000"}, map[string]int{"task-0000": 1}),
			broken: noTaskLost([]string{"task-0000", "task-0001"},
				map[string]int{"task-0000": 1}),
		},
		{
			name:    "no_duplicate_execution",
			token:   "x2",
			healthy: noDuplicateExecution(map[string]int{"task-0000": 1}),
			broken:  noDuplicateExecution(map[string]int{"task-0000": 2}),
		},
		{
			name:    "queue_quiesced",
			token:   "still held at end",
			healthy: queueQuiesced(&asynq.QueueInfo{}),
			broken:  queueQuiesced(&asynq.QueueInfo{Pending: 1}),
		},
		{
			name:    "system_accounting",
			token:   "processed 1 of 2",
			healthy: systemAccounting(&asynq.QueueInfo{ProcessedTotal: 2}, 2),
			broken:  systemAccounting(&asynq.QueueInfo{ProcessedTotal: 1}, 2),
		},
	}

	const wantChecks = 4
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
		if c.healthy.State != runner.Pass {
			t.Errorf("%s: want PASS on the healthy input, got %s (%s)", c.name, c.healthy.State, c.healthy.Detail)
		}
	}
}
