//go:build dstseed && faultcheck

package overlaycheck

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestFaultDeadlineNeverArmsAPastSleep is the certificate for an invariant the deadline hook broke: a sleep's deadline must always be STRICTLY IN THE FUTURE.
func TestFaultDeadlineNeverArmsAPastSleep(t *testing.T) {
	installFaults(t)
	synctest.Test(t, func(t *testing.T) {
		// The kill: a 1ns sleep, which the permille scale truncates to zero.
		time.Sleep(time.Nanosecond)
		// And an ordinary one after it, so the run also proves the hook did not merely survive
		// the corner: a scaled sleep must still take SOME positive virtual time.
		start := time.Now()
		time.Sleep(3 * time.Millisecond)
		if elapsed := time.Since(start); elapsed <= 0 {
			t.Fatalf("a scaled sleep of 3ms took %v, want > 0", elapsed)
		}
	})

	_, _, deadlinePermille, _, _, _ := dstFaultCfg()
	_, _, fired := dstFaultStats()
	if deadlinePermille == 0 || fired == 0 {
		t.Fatalf("no deadline fault fired (permille=%d fired=%d), so nothing was scaled: run this arm with DSTDEADLINE=0:0:800",
			deadlinePermille, fired)
	}
	t.Logf("deadline_permille=%d fired=%d", deadlinePermille, fired)
}
