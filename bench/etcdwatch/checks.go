package etcdwatch

import (
	"fmt"

	"github.com/lawRathod/GoDES/runner"
)

// Details is the bench's own reading of what the workload did.
type Details struct {
	Seed        int64  `json:"seed"`
	FaultMode   string `json:"fault_mode"`
	Config      string `json:"config"`
	BuildMs     int64  `json:"build_ms"`
	ArmMs       int64  `json:"arm_ms"`
	MaxLagRevs  int64  `json:"max_lag_revisions"`
	HealLagRevs int64  `json:"heal_lag_revisions"`
	PutAttempts int64  `json:"puts_attempted"`
	PutsOK      int64  `json:"puts_ok"`
	PutsFailed  int64  `json:"puts_failed"`
	Sessions    int64  `json:"watch_sessions"`
	GetErrors   int64  `json:"watch_get_errors"`
	Events      int64  `json:"watch_events"`
	Progress    int64  `json:"progress_notifications"`
	MemberMoves int64  `json:"watch_member_changes"`
	Canceled    int64  `json:"watch_canceled"`
	WatchErrors int64  `json:"watch_errors"`
}

// Details returns the run's counters at the moment the runner asks.
func (s *System) Details() Details {
	return Details{
		Seed:        s.seed,
		FaultMode:   s.cfg.FaultMode,
		Config:      s.cfg.String(),
		BuildMs:     s.buildMs,
		ArmMs:       s.armMs,
		MaxLagRevs:  s.maxLag,
		HealLagRevs: s.healLag,
		PutAttempts: s.putsAttempted.Load(),
		PutsOK:      s.putsOK.Load(),
		PutsFailed:  s.putsFailed.Load(),
		Sessions:    s.watchSessions.Load(),
		GetErrors:   s.watchGetErrs.Load(),
		Events:      s.watchEvents.Load(),
		Progress:    s.progressNotes.Load(),
		MemberMoves: s.memberChanges.Load(),
		Canceled:    s.watchCanceled.Load(),
		WatchErrors: s.watchErrors.Load(),
	}
}

// Checks are this bench's ordinary runner checks. The watch properties are
// the Antithesis SDK assertions in workload.go, which become
// "property: <id>" checks in the record.
func (s *System) Checks() []runner.Verdict {
	if !s.ran {
		na := "the run never reached its measurement point"
		return []runner.Verdict{
			{Name: "puts_placed", State: runner.Na, Detail: na},
			{Name: "watch_events_observed", State: runner.Na, Detail: na},
			{Name: "progress_notifications_observed", State: runner.Na, Detail: na},
		}
	}
	puts, ok, failed := s.putsAttempted.Load(), s.putsOK.Load(), s.putsFailed.Load()
	events := s.watchEvents.Load()
	progress := s.progressNotes.Load()
	return []runner.Verdict{
		check("puts_placed", ok > 0, fmt.Sprintf("%d of %d puts acknowledged (%d failed)", ok, puts, failed)),
		check("watch_events_observed", events > 0, fmt.Sprintf("%d watch event(s) observed", events)),
		check("progress_notifications_observed", progress > 0, fmt.Sprintf("%d progress notification(s) observed", progress)),
	}
}

func check(name string, ok bool, detail string) runner.Verdict {
	state := runner.Fail
	if ok {
		state = runner.Pass
	}
	return runner.Verdict{Name: name, State: state, Detail: detail}
}

// Describe names the world and, once it has run, what it did.
func (s *System) Describe() string {
	out := fmt.Sprintf("faults=%s %s", s.cfg.FaultMode, s.cfg.String())
	if !s.ran {
		return out
	}
	return fmt.Sprintf("%s puts=%d/%d events=%d progress=%d member_changes=%d sessions=%d",
		out, s.putsOK.Load(), s.putsAttempted.Load(), s.watchEvents.Load(),
		s.progressNotes.Load(), s.memberChanges.Load(), s.watchSessions.Load())
}

// Envelope states the world's identity.
func (s *System) Envelope() string {
	return fmt.Sprintf("etcdwatch 3 members + client, faults=%s %s", s.cfg.FaultMode, s.cfg.String())
}
