package asynq

import (
	"fmt"
	"testing"
	"time"
)

func TestEnvelopeIsPermutationBlind(t *testing.T) {
	const passes = 20
	ids := []string{"task-0000", "task-0001", "task-0002"}
	world := Config{Concurrency: 2, Tasks: len(ids), Retries: 0}

	var ref string
	for i := 0; i < passes; i++ {
		executed := make(map[string]int, len(ids))
		enqueued := make([]string, 0, len(ids))
		for j := range ids {
			id := ids[(i+j)%len(ids)]
			executed[id] = 1
			enqueued = append(enqueued, id)
		}
		s := &System{
			cfg:      world,
			addr:     fmt.Sprintf("127.0.0.1:%d", 40000+i), // an ephemeral port, one per run
			runStart: time.Unix(0, 0).Add(time.Duration(i) * time.Hour),
			enqueued: enqueued,
			executed: executed,
		}
		got := s.Envelope()
		if i == 0 {
			ref = got
			continue
		}
		if got != ref {
			t.Fatalf("pass %d rendered a different identity:\ngot  %s\nwant %s", i, got, ref)
		}
	}

	// The counts are the content: one task executed twice is a different run.
	twice := &System{cfg: world, enqueued: ids, executed: map[string]int{"task-0000": 1, "task-0001": 2, "task-0002": 1}}
	if twice.Envelope() == ref {
		t.Fatalf("a duplicate execution did not change the identity: %s", ref)
	}
}

// TestEnvelopeWithoutAQueueIsTheBenchCounts: a run whose queue cannot be read still has an identity, and
// it is the counts it does have rather than a zero standing in for the missing reading.
func TestEnvelopeWithoutAQueueIsTheBenchCounts(t *testing.T) {
	s := &System{cfg: Config{Concurrency: 1, Tasks: 1}, enqueued: []string{"task-0000"},
		executed: map[string]int{"task-0000": 1}}
	const want = "world concurrency=1 tasks=1 retries=0\noffered 1 executed 1\nruns 1x1\n"
	if got := s.Envelope(); got != want {
		t.Fatalf("identity without a queue:\ngot  %q\nwant %q", got, want)
	}
}
