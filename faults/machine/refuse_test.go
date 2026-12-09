package machine

import (
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

func TestUnimplementedPrimitivesAreRefused(t *testing.T) {
	cases := []struct {
		name  string
		fault faults.Fault
		want  string
	}{
		{
			name:  "stall has no machine mechanism",
			fault: faults.Fault{Site: faults.SiteSched, Kind: faults.Stall, Rate: 1000},
			want:  "stall",
		},
		{
			name: "reorder has no machine mechanism",
			// A MACHINE site on purpose: a reorder declared at transport.write is the transport
			// plane's business and the machine plane must leave it alone rather than refuse it.
			fault: faults.Fault{Site: faults.SiteSched, Kind: faults.Reorder, Rate: 1000},
			want:  "reorder",
		},
		{
			name:  "overload needs capacity accounting",
			fault: faults.Fault{Site: faults.SiteIO, Kind: faults.Overload, Rate: 100},
			want:  "overload",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := faults.New(0, 0, c.fault)
			if err != nil {
				t.Fatalf("the vocabulary refused the declaration outright: %v", err)
			}
			_, err = Install(s)
			if err == nil {
				t.Fatalf("%s was accepted; an unimplemented primitive must be refused", c.fault.Kind)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error naming %q, got %v", c.want, err)
			}
		})
	}

	// And the positive control: a Delay at machine.io is refused without a way to wait, for the
	// same reason -- it would be armed and inject nothing.
	s, err := faults.New(0, 0, faults.Fault{
		Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Install(s); err == nil {
		t.Fatal("a Delay with no way to wait was accepted")
	} else if !strings.Contains(err.Error(), "Sleep") {
		t.Fatalf("want an error naming Options.Sleep, got %v", err)
	}
	// With a way to wait it is accepted up to the install, which reports false on a stock build.
	if _, err := InstallWith(s, Options{Sleep: func(time.Duration) {}}); err != nil {
		t.Fatalf("a Delay with a sleep was refused: %v", err)
	}
}

func TestClockSkewIsMappedAndStrict(t *testing.T) {
	// Mapping: accepted, and on a stock build that means "no patched runtime", not an error.
	s, err := faults.New(0, 0, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Skew, Rate: 1000, Offset: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("the vocabulary refused a well-formed skew: %v", err)
	}
	if ok, err := Install(s); err != nil {
		t.Fatalf("a skew with an offset was refused by the machine plane: %v", err)
	} else if ok {
		t.Log("patched runtime present: the skew was installed, which is the stronger arm")
	}

	// Strict refusals. Both are refused at Install (site()'s rules), which is before any slot is
	// registered, so the vocabulary's own validation is not what catches them.
	cases := []struct {
		name  string
		fault faults.Fault
		want  string
	}{
		{
			name:  "a skew with a Scale would have that Scale dropped",
			fault: faults.Fault{Site: faults.SiteClock, Kind: faults.Skew, Rate: 1000, Offset: 250 * time.Millisecond, Scale: 2000},
			want:  "Scale",
		},
		{
			name:  "a skew with no offset is no jump",
			fault: faults.Fault{Site: faults.SiteClock, Kind: faults.Skew, Rate: 1000},
			want:  "Offset",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := faults.New(0, 0, c.fault)
			if err != nil {
				t.Fatalf("the vocabulary refused the declaration outright: %v", err)
			}
			if _, err := Install(s); err == nil {
				t.Fatalf("accepted; %s", c.name)
			} else if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error naming %q, got %v", c.want, err)
			}
		})
	}
}
