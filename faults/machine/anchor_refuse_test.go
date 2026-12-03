package machine

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/faults"
)

// An anchored window is the transport's feature; this plane's slots are absolute windows from the run's origin.
func TestAnchoredMachineFaultIsRefused(t *testing.T) {
	for _, site := range []faults.Site{
		faults.SiteSched, faults.SiteTimer, faults.SiteClock, faults.SiteRand,
	} {
		_, err := machineSiteKindForTest(t, faults.Fault{
			Site: site, Kind: faults.Drop, Rate: 1, Anchor: "world-up",
		})
		if err == nil {
			t.Fatalf("%s: an anchored machine fault was accepted; it would fire from Start while the "+
				"bench waits for a mark", site)
		}
		if !strings.Contains(err.Error(), "does not resolve anchors") ||
			!strings.Contains(err.Error(), "Start/End") {
			t.Fatalf("%s: refusal does not say what to do instead: %v", site, err)
		}
	}
	// And the same declaration with no anchor is still fine: only the unsatisfiable case is refused.
	if _, err := machineSiteKindForTest(t, faults.Fault{
		Site: faults.SiteSched, Kind: faults.Drop, Rate: 1, Key: "runq",
	}); err != nil {
		t.Fatalf("an unanchored machine fault must still be accepted: %v", err)
	}
}

// machineSiteKindForTest calls the plane's mapping for a fault, which is where the refusal lives.
func machineSiteKindForTest(t *testing.T, f faults.Fault) (uint64, error) {
	t.Helper()
	return site(f)
}
