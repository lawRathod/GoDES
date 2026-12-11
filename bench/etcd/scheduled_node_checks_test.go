//go:build dstseam

package etcd

import (
	"strings"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// TestScheduledChecksHaveFailingControls is the gate that each scheduled node
// check is a measurement. The broken input is the smallest change that should
// fail the check, and the detail must name it.
func TestScheduledChecksHaveFailingControls(t *testing.T) {
	schedule := func(fire bool) *faults.Schedule {
		s, err := faults.NewFor(1, 0, []string{"m0"}, faults.Fault{
			Site: faults.SiteNode, Kind: faults.CrashHost, Node: "m0",
			Rate: 1000, Start: time.Millisecond, End: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		if fire {
			s.MarkNodeFired(0)
		}
		return s
	}
	healthy := scheduledDetails{
		LeaderBefore: "m0", LeaderAfter: "m1", TermBefore: 3, TermAfter: 4,
		AckedBefore: 6, AckedDuring: 6, Kept: 12,
		OldLeaderRejoined: true, OldLeaderSteppedDown: true, OldLeaderReports: 2,
	}
	brokenLeader := healthy
	brokenLeader.LeaderAfter = "m0"
	brokenTwins := healthy
	brokenTwins.Twins = []string{"term 4: m1, m2"}
	brokenKeys := healthy
	brokenKeys.Kept = 11
	brokenKeys.Lost = []string{"proof/scheduled/during/00"}
	brokenRejoin := healthy
	brokenRejoin.OldLeaderRejoined = false
	brokenStep := healthy
	brokenStep.OldLeaderSteppedDown = false

	total := healthy.AckedBefore + healthy.AckedDuring
	cases := []struct {
		name    string
		token   string
		healthy runner.Verdict
		broken  runner.Verdict
	}{
		{
			name:    "node_window_reached",
			token:   "did not reach",
			healthy: scheduledWindowVerdict(schedule(true), faults.CrashHost, 100),
			broken:  scheduledWindowVerdict(schedule(false), faults.CrashHost, 100),
		},
		{
			name:    "leader_changed",
			token:   "m0 term 3 -> m0",
			healthy: scheduledLeaderChanged(healthy),
			broken:  scheduledLeaderChanged(brokenLeader),
		},
		{
			name:    "no_two_leaders_same_term",
			token:   "twins=[term 4",
			healthy: scheduledNoTwoLeaders(healthy),
			broken:  scheduledNoTwoLeaders(brokenTwins),
		},
		{
			name:    "acked_keys_kept",
			token:   "key(s) lost",
			healthy: scheduledKeysKept(healthy, total),
			broken:  scheduledKeysKept(brokenKeys, total),
		},
		{
			name:    "old_leader_rejoined",
			token:   "did not restart",
			healthy: scheduledOldLeaderRejoined(healthy),
			broken:  scheduledOldLeaderRejoined(brokenRejoin),
		},
		{
			name:    "old_leader_stepped_down",
			token:   "still reports leader",
			healthy: scheduledOldLeaderSteppedDown(healthy),
			broken:  scheduledOldLeaderSteppedDown(brokenStep),
		},
	}
	for _, c := range cases {
		if c.healthy.Name != c.name || c.healthy.State != runner.Pass {
			t.Errorf("%s: healthy control = %+v, want a PASS under that name", c.name, c.healthy)
		}
		if c.broken.Name != c.name {
			t.Errorf("%s: broken control names itself %q", c.name, c.broken.Name)
		}
		if c.broken.State != runner.Fail {
			t.Errorf("%s: broken control = %s, want FAIL", c.name, c.broken.State)
		}
		if !strings.Contains(c.broken.Detail, c.token) {
			t.Errorf("%s: broken detail does not name its evidence: want %q in %q", c.name, c.token, c.broken.Detail)
		}
	}
}
