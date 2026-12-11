package runner

import (
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/net/seam"
)

func noPins(t *testing.T) {
	t.Helper()
	t.Setenv("DSTPIN", "")
	t.Setenv("DSTPINFILE", "")
}

func fsyncCall(node string) seam.FileCall {
	return seam.FileCall{Kind: seam.FileFsync, Path: "vfs:" + node + "/member/wal/0000000000000000-0000000000000000.wal"}
}

// TestFsyncMeanOffIsIdentity is the golden gate: with no pin, the bench's model is installed
// untouched, so a run that does not ask for the latency cannot move.
func TestFsyncMeanOffIsIdentity(t *testing.T) {
	noPins(t)
	base := FixedFileCost{Fsync: 7 * time.Millisecond, JitterPct: 10}
	got, err := fileCostFor(base, 1)
	if err != nil {
		t.Fatalf("fileCostFor: %v", err)
	}
	if got != seam.FileCost(base) {
		t.Fatalf("fileCostFor without a pin = %#v, want the bench's model unchanged", got)
	}
	if got, err := fileCostFor(nil, 1); err != nil || got != nil {
		t.Fatalf("fileCostFor(nil) = (%v, %v), want (nil, nil)", got, err)
	}
	// An explicit 0 is the same as absent.
	t.Setenv("DSTPIN", "vfs.fsync_mean_ms=0")
	if got, err := fileCostFor(base, 1); err != nil || got != seam.FileCost(base) {
		t.Fatalf("fileCostFor with mean=0 = (%v, %v), want the bench's model unchanged", got, err)
	}
}

// TestFsyncMeanIsExponential checks the model's contract: fsyncs only, a mean near the pin, and
// a draw per call rather than a flat charge.
func TestFsyncMeanIsExponential(t *testing.T) {
	noPins(t)
	t.Setenv("DSTPIN", "vfs.fsync_mean_ms=20")
	got, err := fileCostFor(nil, 1)
	if err != nil {
		t.Fatalf("fileCostFor: %v", err)
	}
	if got == nil {
		t.Fatal("fileCostFor with a pin returned no model")
	}
	m, ok := got.(*expFsync)
	if !ok {
		t.Fatalf("fileCostFor = %T, want *expFsync", got)
	}
	if !strings.Contains(m.Name(), "mean=20ms") {
		t.Errorf("Name() = %q, want the pinned mean", m.Name())
	}
	const draws = 2000
	var sum time.Duration
	nonzero := 0
	for i := 0; i < draws; i++ {
		d := m.Cost(fsyncCall("m0"), 0.5)
		if d < 0 {
			t.Fatalf("fsync %d cost %v, want non-negative", i, d)
		}
		if d > 0 {
			nonzero++
		}
		sum += d
	}
	mean := sum / draws
	if mean < 16*time.Millisecond || mean > 24*time.Millisecond {
		t.Errorf("mean fsync cost = %v over %d draws, want about 20ms", mean, draws)
	}
	if nonzero < draws*9/10 {
		t.Errorf("only %d of %d fsyncs cost anything; want a spread, not a mostly-zero charge", nonzero, draws)
	}

	// The exponential replaces the flat fsync; read and write keep the declared model.
	base := FixedFileCost{Read: 3 * time.Millisecond, Write: 4 * time.Millisecond, Fsync: 100 * time.Millisecond}
	m.base = base
	if d := m.Cost(seam.FileCall{Kind: seam.FileRead}, 0.5); d != 3*time.Millisecond {
		t.Errorf("read cost = %v, want the base model's 3ms", d)
	}
	if d := m.Cost(seam.FileCall{Kind: seam.FileWrite}, 0.5); d != 4*time.Millisecond {
		t.Errorf("write cost = %v, want the base model's 4ms", d)
	}
	if d := m.Cost(fsyncCall("m0"), 0.5); d == 100*time.Millisecond {
		t.Errorf("fsync cost = %v, want the exponential to replace the base's flat fsync", d)
	}
}

// TestFsyncMeanStreamsAreSeededAndPerNode is the determinism claim: the same seed replays every
// node's sequence, and two nodes do not share one stream.
func TestFsyncMeanStreamsAreSeededAndPerNode(t *testing.T) {
	noPins(t)
	t.Setenv("DSTPIN", "vfs.fsync_mean_ms=20")
	a, err := fileCostFor(nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fileCostFor(nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	c, err := fileCostFor(nil, 8)
	if err != nil {
		t.Fatal(err)
	}
	var otherNode, otherSeed bool
	for i := 0; i < 20; i++ {
		da := a.Cost(fsyncCall("m0"), 0.5)
		db := b.Cost(fsyncCall("m0"), 0.5)
		dc := a.Cost(fsyncCall("m1"), 0.5)
		d7 := c.Cost(fsyncCall("m0"), 0.5)
		if da != db {
			t.Fatalf("draw %d: two models at seed 7 disagree (%v vs %v)", i, da, db)
		}
		if da != dc {
			otherNode = true
		}
		if da != d7 {
			otherSeed = true
		}
	}
	if !otherNode {
		t.Error("m0 and m1 produced the same 20 draws: the per-node substreams are not separate")
	}
	if !otherSeed {
		t.Error("seed 7 and seed 8 produced the same 20 draws: the stream is not seeded")
	}

	// A descriptor the disk did not open has no node and must still charge.
	if d := a.Cost(seam.FileCall{Kind: seam.FileFsync, Path: "/proc/self/fd/9"}, 0.5); d < 0 {
		t.Fatalf("fsync on an unnamed descriptor cost %v", d)
	}

	// ResetFileCost rewinds the stream: a fresh arm sees the same sequence as the first one.
	fresh, err := fileCostFor(nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	first := fresh.Cost(fsyncCall("m0"), 0.5)
	am := a.(*expFsync)
	am.ResetFileCost()
	if again := am.Cost(fsyncCall("m0"), 0.5); again != first {
		t.Errorf("after ResetFileCost = %v, want the first draw %v", again, first)
	}
}

func TestFsyncMeanRefusesBadPins(t *testing.T) {
	noPins(t)
	for _, spec := range []string{
		"vfs.fsync_mean_ms=-1",
		"vfs.fsync_mean_ms=fast",
		"vfs.fsync_other_ms=5",
	} {
		t.Setenv("DSTPIN", spec)
		if _, err := fileCostFor(nil, 1); err == nil {
			t.Errorf("pin %q was accepted, want a refusal", spec)
		}
	}
}

func TestFsyncMeanIsARunnerPinNotAWorldKnob(t *testing.T) {
	noPins(t)
	t.Setenv("DSTPIN", "vfs.fsync_mean_ms=20,puts=3")
	if !isRunnerPin(fsyncMeanPin) {
		t.Fatalf("%s is not classified as a runner pin", fsyncMeanPin)
	}
	ps, err := Pins()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Name != "puts" {
		t.Fatalf("Pins() = %v, want only the world pin puts", ps)
	}
}
