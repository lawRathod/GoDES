package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePins(t *testing.T) {
	cases := []struct {
		spec string
		want []Pin
		err  string
	}{
		{spec: "", want: nil},
		{spec: "puts=50", want: []Pin{{"puts", "50"}}},
		{spec: "puts=50,every_ms=1", want: []Pin{{"puts", "50"}, {"every_ms", "1"}}},
		{spec: " puts = 50 ", want: []Pin{{"puts", "50"}}},
		{spec: "puts=50,", want: []Pin{{"puts", "50"}}},

		{spec: "puts", err: "not name=value"},
		{spec: "=50", err: "no knob name"},
		{spec: "puts=", err: "no value"},
		{spec: "puts=5,puts=20", err: "appears twice"},
	}
	for _, c := range cases {
		got, err := ParsePins(c.spec)
		if c.err != "" {
			if err == nil {
				t.Errorf("ParsePins(%q) = %v, want an error containing %q", c.spec, got, c.err)
			} else if !contains(err.Error(), c.err) {
				t.Errorf("ParsePins(%q) error = %q, want it to mention %q", c.spec, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParsePins(%q): unexpected error %v", c.spec, err)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("ParsePins(%q) = %v, want %v", c.spec, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("ParsePins(%q)[%d] = %v, want %v", c.spec, i, got[i], c.want[i])
			}
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// world is a stand-in for a bench's config: the same shape (exported scalar fields) the real ones have.
type world struct {
	Puts     int
	EveryMs  int
	Mode     string
	Restarts []string // not pinnable: a command line cannot carry a slice
	hidden   int
}

// TestApplyPinsSetsOnlyTheNamedKnob is the property the whole mechanism rests on: a pin replaces one value and
// leaves the rest of the drawn world alone.
func TestApplyPinsSetsOnlyTheNamedKnob(t *testing.T) {
	drawn := world{Puts: 50, EveryMs: 1, Mode: "burst"}
	w := drawn
	t.Setenv("DSTPIN", "puts=7")
	applied, err := ApplyPins(&w)
	if err != nil {
		t.Fatalf("ApplyPins: %v", err)
	}
	if len(applied) != 1 || applied[0] != "puts" {
		t.Fatalf("applied = %v, want [puts]", applied)
	}
	if w.Puts != 7 {
		t.Fatalf("Puts = %d, want 7", w.Puts)
	}
	if w.EveryMs != drawn.EveryMs || w.Mode != drawn.Mode {
		t.Fatalf("the pin moved another knob: %+v", w)
	}
	if err := VerifyPins(&w); err != nil {
		t.Fatalf("VerifyPins after ApplyPins: %v", err)
	}
}

// TestVerifyPinsCatchesABenchThatIgnoresThem: before this gate, a bench that never applied its pins still wrote
// `pinned=` on the row -- a claim the build did not honour, which is the class that produces a wrong green.
func TestVerifyPinsCatchesABenchThatIgnoresThem(t *testing.T) {
	w := world{Puts: 50} // nothing applied
	t.Setenv("DSTPIN", "puts=7")
	err := VerifyPins(&w)
	if err == nil {
		t.Fatal("VerifyPins accepted a world that does not carry the declared pin")
	}
	if !contains(err.Error(), "does not apply") {
		t.Fatalf("the refusal must name the cause, got %q", err)
	}
}

// TestPinnableOmitsWhatACLIICannotCarry: a slice (a restart list, a nested config) is not a knob, and offering
// it would be a pin that can never work.
func TestPinnableOmitsWhatACLIICannotCarry(t *testing.T) {
	got := Pinnable(world{})
	want := []string{"puts", "every_ms", "mode"}
	if len(got) != len(want) {
		t.Fatalf("Pinnable = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Pinnable = %v, want %v", got, want)
		}
	}
}

func TestPinFileIsTheWorldAndDSTPINOverridesIt(t *testing.T) {
	path := writeTemp(t, "# the world\nputs=50\n\nevery_ms=1   \n")

	t.Run("file only", func(t *testing.T) {
		t.Setenv("DSTPINFILE", path)
		t.Setenv("DSTPIN", "")
		got, err := Pins()
		if err != nil {
			t.Fatalf("Pins: %v", err)
		}
		if want := []Pin{{"puts", "50"}, {"every_ms", "1"}}; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("Pins = %v, want %v", got, want)
		}
		w := world{}
		if _, err := ApplyPins(&w); err != nil {
			t.Fatalf("ApplyPins: %v", err)
		}
		if w.Puts != 50 || w.EveryMs != 1 {
			t.Fatalf("file pins did not reach the world: %+v", w)
		}
	})

	t.Run("DSTPIN overrides the file and keeps its position", func(t *testing.T) {
		t.Setenv("DSTPINFILE", path)
		t.Setenv("DSTPIN", "every_ms=9,puts=7")
		got, err := Pins()
		if err != nil {
			t.Fatalf("Pins: %v", err)
		}
		if len(got) != 2 || got[0] != (Pin{"puts", "7"}) || got[1] != (Pin{"every_ms", "9"}) {
			t.Fatalf("Pins = %v, want the file's order with the command line's values", got)
		}
	})

	t.Run("a knob twice in one file is refused", func(t *testing.T) {
		t.Setenv("DSTPINFILE", writeTemp(t, "puts=50\nputs=20\n"))
		t.Setenv("DSTPIN", "")
		if _, err := Pins(); err == nil || !contains(err.Error(), "appears twice") {
			t.Fatalf("want a duplicate refusal, got %v", err)
		}
	})

	t.Run("a missing file is refused, not an empty pin set", func(t *testing.T) {
		t.Setenv("DSTPINFILE", filepath.Join(t.TempDir(), "absent.pins"))
		t.Setenv("DSTPIN", "")
		err := error(nil)
		if _, err = Pins(); err == nil || !contains(err.Error(), "absent.pins") {
			t.Fatalf("want a refusal naming the file, got %v", err)
		}
	})
}

func writeTemp(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "world.pins")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// TestApplyPinsRefusesUnknownAndIllTyped pins the two refusals that make the surface trustworthy.
func TestApplyPinsRefusesUnknownAndIllTyped(t *testing.T) {
	for _, spec := range []string{"putz=1", "puts=abc", "mode="} {
		w := world{}
		t.Setenv("DSTPIN", spec)
		if _, err := ApplyPins(&w); err == nil {
			t.Errorf("ApplyPins accepted %q", spec)
		}
	}
}
