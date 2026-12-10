package seam

import (
	"testing"
	"time"
)

// stubCost answers a fixed cost per kind and records what it was asked, so the test can compare the
// seam's account with the model's own answers.
type stubCost struct {
	perKind map[FileOp]time.Duration
	seen    []FileCall
	draws   []float64
}

func (s *stubCost) Cost(c FileCall, draw float64) time.Duration {
	s.seen = append(s.seen, c)
	s.draws = append(s.draws, draw)
	return s.perKind[c.Kind]
}

func (s *stubCost) Name() string { return "stub" }

// TestNilFileCostIsExactIdentity: with no model declared nothing is charged, nothing is counted, and
// the account stays empty. This is the "unset means identity" half of the contract.
func TestNilFileCostIsExactIdentity(t *testing.T) {
	r := Build(Config{})
	defer r.SetFileCost(nil)
	if ms := fileCharge(3, 3, 4096, 42, false); ms != 0 {
		t.Fatalf("charged %dms with no model declared, want 0", ms)
	}
	if got := r.FileIOStats(); !got.Empty() {
		t.Fatalf("account not empty with no model: %+v", got)
	}
}

// TestFileCostAccountingMatchesTheModel: what the record reports is the sum of what the handler
// returned, per kind, and the same sequence of calls gives the same totals.
func TestFileCostAccountingMatchesTheModel(t *testing.T) {
	stub := &stubCost{perKind: map[FileOp]time.Duration{
		FileRead: 2 * time.Millisecond, FileWrite: 3 * time.Millisecond, FileFsync: 11 * time.Millisecond,
	}}
	r := Build(Config{FileCost: stub})
	defer r.SetFileCost(nil)
	r.ResetFileIO()

	var total int64
	// runtimeOp is the runtime's wire code for a kind, which is what the hooks pass.
	runtimeOp := map[FileOp]uint32{FileRead: 1, FileWrite: 3, FileFsync: 5}
	for _, c := range []struct {
		op   FileOp
		fd   uint32
		n    uint32
		cost time.Duration
	}{
		// The runtime's op codes: 1 read, 2 pread, 3 write, 4 pwrite, 5 fsync.
		{FileWrite, 7, 100, 3 * time.Millisecond}, {FileWrite, 7, 100, 3 * time.Millisecond},
		{FileFsync, 7, 0, 11 * time.Millisecond},
		{FileRead, 7, 50, 2 * time.Millisecond},
	} {
		got := fileCharge(runtimeOp[c.op], c.fd, c.n, 0x1234, false)
		if got != c.cost.Milliseconds() {
			t.Fatalf("%s charged %dms, model says %dms", c.op, got, c.cost.Milliseconds())
		}
		total += c.cost.Milliseconds()
	}
	stats := r.FileIOStats()
	if stats.Write.Calls != 2 || stats.Write.ChargedMs != 6 {
		t.Errorf("write account = %+v, want 2 calls / 6 ms", stats.Write)
	}
	if stats.Fsync.Calls != 1 || stats.Fsync.ChargedMs != 11 {
		t.Errorf("fsync account = %+v, want 1 call / 11 ms", stats.Fsync)
	}
	if stats.Read.Calls != 1 || stats.Read.ChargedMs != 2 {
		t.Errorf("read account = %+v, want 1 call / 2 ms", stats.Read)
	}
	if sum := stats.Read.ChargedMs + stats.Write.ChargedMs + stats.Fsync.ChargedMs; sum != total {
		t.Errorf("recorded total %dms, model answered %dms", sum, total)
	}
	// The fsync must see how much was unsynced when it arrived: 200 bytes, cleared afterwards.
	if got := stub.seen[2].Unsynced; got != 200 {
		t.Errorf("fsync saw Unsynced=%d, want 200", got)
	}
	if got := stub.seen[3].Unsynced; got != 0 {
		t.Errorf("read after fsync saw Unsynced=%d, want 0", got)
	}
	// The draw is normalised into [0,1) whatever the runtime hands over.
	for i, d := range stub.draws {
		if d < 0 || d >= 1 {
			t.Errorf("draw %d = %v, want [0,1)", i, d)
		}
	}
}

// resettingCost is a model with per-run attribution: its own account must be cleared by the same
// per-arm reset that clears the seam's counters.
type resettingCost struct {
	stubCost
	resets int
}

func (r *resettingCost) ResetFileCost() { r.resets++ }

// TestResetFileIOAsksTheModelToReset: the per-arm reset is not only the seam's own account; a
// model with per-run state is cleared through FileCostReset, while a stateless model is untouched.
func TestResetFileIOAsksTheModelToReset(t *testing.T) {
	c := &resettingCost{stubCost: stubCost{perKind: map[FileOp]time.Duration{FileWrite: time.Millisecond}}}
	r := Build(Config{FileCost: c})
	defer r.SetFileCost(nil)
	if ms := fileCharge(3, 7, 10, 0, false); ms != 1 {
		t.Fatalf("write charged %dms, want 1", ms)
	}
	r.ResetFileIO()
	if c.resets != 1 {
		t.Fatalf("model reset %d time(s), want 1", c.resets)
	}
	if got := r.FileIOStats(); !got.Empty() {
		t.Fatalf("seam account after reset = %+v, want empty", got)
	}

	// A model without the optional interface stays the pure function it was.
	plain := &stubCost{perKind: map[FileOp]time.Duration{FileWrite: time.Millisecond}}
	rf := Build(Config{FileCost: plain})
	defer rf.SetFileCost(nil)
	rf.ResetFileIO()
}
