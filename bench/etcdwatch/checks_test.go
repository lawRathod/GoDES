package etcdwatch

import (
	"strings"
	"testing"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// TestChecksFire proves every ordinary runner check is a measurement: a
// healthy world passes it and a broken input fails it with its evidence.
// The watch properties are Antithesis SDK assertions and are proved by the
// v3.6.1 and v3.6.2 arms, not here.
func TestChecksFire(t *testing.T) {
	healthy := func() *System {
		s := &System{ran: true}
		s.putsAttempted.Store(5)
		s.putsOK.Store(5)
		s.watchEvents.Store(10)
		s.progressNotes.Store(2)
		return s
	}
	verdict := func(s *System, name string) runner.Verdict {
		for _, v := range s.Checks() {
			if v.Name == name {
				return v
			}
		}
		t.Fatalf("check %s missing from %v", name, s.Checks())
		return runner.Verdict{}
	}

	for _, v := range healthy().Checks() {
		if v.State != runner.Pass {
			t.Errorf("%s on a healthy world = %s (%s), want PASS", v.Name, v.State, v.Detail)
		}
		if v.Detail == "" {
			t.Errorf("%s passed without naming its evidence", v.Name)
		}
	}

	cases := []struct {
		name    string
		breakIt func(*System)
		token   string
	}{
		{
			name:    "puts_placed",
			breakIt: func(s *System) { s.putsAttempted.Store(5); s.putsOK.Store(0) },
			token:   "0 of 5 puts acknowledged",
		},
		{
			name:    "watch_events_observed",
			breakIt: func(s *System) { s.watchEvents.Store(0) },
			token:   "0 watch event(s) observed",
		},
		{
			name:    "progress_notifications_observed",
			breakIt: func(s *System) { s.progressNotes.Store(0) },
			token:   "0 progress notification(s) observed",
		},
	}
	const wantChecks = 3
	if got := len(healthy().Checks()); got != wantChecks {
		t.Fatalf("the bench has %d ordinary checks, want %d: every check needs a failing control", got, wantChecks)
	}
	for _, tc := range cases {
		s := healthy()
		tc.breakIt(s)
		v := verdict(s, tc.name)
		if v.State != runner.Fail {
			t.Errorf("%s broken = %s (%s), want FAIL", tc.name, v.State, v.Detail)
		}
		if !strings.Contains(v.Detail, tc.token) {
			t.Errorf("%s detail %q does not name its evidence %q", tc.name, v.Detail, tc.token)
		}
	}

	for _, v := range (&System{}).Checks() {
		if v.State != runner.Na {
			t.Errorf("%s on a run that never measured = %s (%s), want NA", v.Name, v.State, v.Detail)
		}
	}
}

// TestFaultScheduleSelects pins the command-line selector to the node-targeted
// faults it declares. The handoff arm must lower both directions of the
// follower's peer links and reset client connections; pause must be a node
// pause of the follower.
func TestFaultScheduleSelects(t *testing.T) {
	cfg := defaultConfig()

	quiet, err := faultSchedule(Config{FaultMode: "quiet"})
	if err != nil || len(quiet) != 0 {
		t.Fatalf("quiet faults = %d, %v; want none", len(quiet), err)
	}

	handoff, err := faultSchedule(Config{FaultMode: "handoff", ArmAtMs: cfg.ArmAtMs, BlackholeMs: cfg.BlackholeMs})
	if err != nil {
		t.Fatalf("handoff: %v", err)
	}
	var droppedOut, droppedIn, resets int
	for _, f := range handoff {
		switch {
		case f.Site == faults.SiteWrite && f.Kind == faults.Drop && f.Node == FollowMember:
			droppedOut++
		case f.Site == faults.SiteWrite && f.Kind == faults.Drop && f.Peer == FollowMember:
			droppedIn++
		case f.Site == faults.SiteConn && f.Kind == faults.Reset && f.Node == ClientNode:
			resets++
		default:
			t.Errorf("unexpected handoff fault: %+v", f)
		}
	}
	if droppedOut != len(MemberNodes)-1 || droppedIn != len(MemberNodes)-1 {
		t.Errorf("handoff directed drops = %d out / %d in, want %d each", droppedOut, droppedIn, len(MemberNodes)-1)
	}
	if resets == 0 {
		t.Error("handoff armed no client connection resets")
	}

	pause, err := faultSchedule(Config{FaultMode: "pause", ArmAtMs: cfg.ArmAtMs, BlackholeMs: cfg.BlackholeMs})
	if err != nil || len(pause) != 1 {
		t.Fatalf("pause faults = %d, %v; want one", len(pause), err)
	}
	if pause[0].Site != faults.SiteNode || pause[0].Kind != faults.Pause || pause[0].Node != FollowMember {
		t.Errorf("pause fault = %+v, want a node pause on %s", pause[0], FollowMember)
	}

	if _, err := faultSchedule(Config{FaultMode: "bogus"}); err == nil {
		t.Error("an unknown fault selector was accepted")
	}
}
