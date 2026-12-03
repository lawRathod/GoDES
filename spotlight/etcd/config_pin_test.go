package etcd

import (
	"strings"
	"testing"
)

// TestPinsReplaceOneDrawAndLeaveTheRest is the property that makes pinning safe: a pin must replace exactly one knob's draw.
func TestPinsReplaceOneDrawAndLeaveTheRest(t *testing.T) {
	const seed = 7
	drawn := SampleConfig(seed) // no DSTPIN in the test environment

	t.Run("same seed, one knob pinned", func(t *testing.T) {
		t.Setenv("DSTPIN", "puts=37")
		pinned := SampleConfig(seed)
		if pinned.Puts != 37 {
			t.Fatalf("puts pin not applied: Puts=%d, want 37", pinned.Puts)
		}
		if pinned.ValueBytes != drawn.ValueBytes || pinned.EveryMs != drawn.EveryMs ||
			pinned.TickMs != drawn.TickMs || pinned.ElectionMs != drawn.ElectionMs ||
			pinned.SnapshotCount != drawn.SnapshotCount {
			t.Fatalf("the pin moved another knob:\n drawn  %+v\n pinned %+v", drawn, pinned)
		}
		// IDENTITY: the pin must reach String(), because that string is the bench's Envelope.
		if !strings.Contains(pinned.String(), "pinned=puts") {
			t.Fatalf("String() does not name the pin, so a pinned run could fingerprint like a drawn one: %q", pinned.String())
		}
		if drawn.String() == pinned.String() {
			t.Fatalf("a drawn world and a pinned world render identically: %q", pinned.String())
		}
	})

	t.Run("values outside the draw set are allowed", func(t *testing.T) {
		t.Setenv("DSTPIN", "quota_bytes=524288,autocompact=periodic:2s")
		c := SampleConfig(seed)
		if c.QuotaBytes != 524288 || c.AutoCompactRetention != "2s" || c.AutoCompactMode != "periodic" {
			t.Fatalf("experiment-only knobs not pinned: %+v", c)
		}
		if got := c.String(); !strings.Contains(got, "quota_bytes=524288") || !strings.Contains(got, "autocompact=periodic:2s") {
			t.Fatalf("pins missing from identity: %q", got)
		}
	})

	t.Run("unknown knob is refused, not ignored", func(t *testing.T) {
		t.Setenv("DSTPIN", "putz=50")
		c := SampleConfig(seed)
		if c.pinErr == "" {
			t.Fatal("an unknown pin was accepted: a typo'd knob would report 'the knob does not matter' about a knob that was never set")
		}
		if !strings.Contains(c.pinErr, "putz") || !strings.Contains(c.pinErr, "puts") {
			t.Fatalf("the refusal must name the bad knob and the known ones, got %q", c.pinErr)
		}
	})

	t.Run("an illegal pin pair is refused with the reason", func(t *testing.T) {
		// etcd refuses election < 5x tick (embed/config.go:1003); the pin must say so rather than fail bring-up.
		t.Setenv("DSTPIN", "tick_ms=100,election_ms=200")
		c := SampleConfig(seed)
		if !strings.Contains(c.pinErr, "5x tick_ms") {
			t.Fatalf("want a refusal naming 5x tick_ms, got %q", c.pinErr)
		}
	})
}
