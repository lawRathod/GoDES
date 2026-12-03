//go:build dstseed

package overlaycheck

import (
	"fmt"
	"testing"
	"testing/synctest"
)

// Mirror of the runtime's dstGate* bits (../_seam/base.go).
const (
	gateReach uint64 = 1 << iota
	gateLocks
	gateIdent
	gateEsc
	gateTrace
)

// gateReplayShift is where the three-state replay mode sits, above the flags.
const gateReplayShift = 8

// TestFeatureGates prints the runtime's instrument gates, so check.sh can assert both the defaults and that each gate switches exactly what it names.
func TestFeatureGates(t *testing.T) {
	setGOMAX(t)

	synctest.Test(t, func(t *testing.T) {
		m := dstGateMask()
		bit := func(b uint64) int {
			if m&b != 0 {
				return 1
			}
			return 0
		}
		fmt.Printf("GATES seed=%d reach=%d locks=%d ident=%d esc=%d trace=%d replay=%d sweep=%d replay_over=%d\n",
			dstSeedValue(), bit(gateReach), bit(gateLocks), bit(gateIdent), bit(gateEsc),
			bit(gateTrace), (m>>gateReplayShift)&3, dstSwitchDelayK(), dstReplayOverflow())
	})
}
