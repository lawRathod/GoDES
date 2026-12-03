package tasqueue

import "testing"

func TestEnvelopeIsPermutationBlind(t *testing.T) {
	cfg := Config{Concurrency: 5, MaxRetries: 3, ServiceMs: 1, FailPct: 5, Jobs: 2}
	sys := func(attempts map[string]int, completed, failed, queued []string) *System {
		return &System{cfg: cfg, obs: &Observation{
			Admitted:    []string{"J00000", "J00001"},
			Completed:   completed,
			Failed:      failed,
			QueuedAtEnd: queued,
			Attempts:    attempts,
		}}
	}
	twoJobs := []string{"J00000", "J00001"}

	// The same record with the retry moved to the other job: one identity.
	a := sys(map[string]int{"J00000": 1, "J00001": 2}, twoJobs, nil, nil)
	b := sys(map[string]int{"J00000": 2, "J00001": 1}, twoJobs, nil, nil)
	if a.Envelope() != b.Envelope() {
		t.Fatalf("permuted attempt records produced different identities:\n%s\n---\n%s", a.Envelope(), b.Envelope())
	}

	for _, tc := range []struct {
		name string
		s    *System
	}{
		{"a retry that did not happen", sys(map[string]int{"J00000": 1, "J00001": 1}, twoJobs, nil, nil)},
		{"one more attempt", sys(map[string]int{"J00000": 1, "J00001": 3}, twoJobs, nil, nil)},
		{"a failed instead of completed", sys(map[string]int{"J00000": 1, "J00001": 2}, nil, twoJobs, nil)},
		{"one job still queued", sys(map[string]int{"J00000": 1, "J00001": 2}, []string{"J00000"}, nil, []string{"J00001"})},
		{"a different world", &System{cfg: Config{Jobs: 3}, obs: a.obs}},
	} {
		if tc.s.Envelope() == a.Envelope() {
			t.Errorf("%s: the identity did not move, so the envelope is not witnessing the record", tc.name)
		}
	}
}

func TestEnvelopeWithoutRecordIsTheWorldAlone(t *testing.T) {
	s := &System{cfg: Config{Concurrency: 3, Jobs: 5}}
	if got, want := s.Envelope(), "world "+s.cfg.String()+"\n"; got != want {
		t.Fatalf("envelope without a record = %q, want %q", got, want)
	}
}
