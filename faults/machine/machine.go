package machine

import (
	"fmt"
	"strings"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/faults"
)

// Slot-kind indices: the patched runtime's dstFaultKind* constants.
const (
	kindClock        = 1
	kindDeadline     = 2
	kindLostWake     = 3
	kindStrand       = 4
	kindTimerDrop    = 5
	kindSeedCollapse = 6
	kindClockSkew    = 7
)

// maxSlots mirrors the runtime's window capacity. More declared faults than the machine plane can
// hold is an error, never a silent truncation.
const maxSlots = 16

// slot mirrors the patched runtime's dstFaultSlot field for field. Every field is uint64 so the
// two sides cannot disagree about padding: a linknamed call carries a memory layout, not a type.
type slot struct {
	kind     uint64
	startMs  uint64
	endMs    uint64
	scale    uint64 // magnitude permille, or the share of decisions for a selective kind
	nameHash uint64 // faults.CoinName(site, kind, key)
}

// machineSite reports whether a site belongs to this plane at all.
func machineSite(s faults.Site) bool {
	switch s {
	case faults.SiteClock, faults.SiteTimer, faults.SiteSched, faults.SiteRand, faults.SiteIO:
		return true
	default:
		return false
	}
}

// site maps one declared fault onto the machine site the runtime implements.
func site(f faults.Fault) (kind uint64, err error) {
	if f.Jitter != 0 {
		return 0, fmt.Errorf("machine: %s at %s declares Jitter=%d, which only the transport draws "+
			"(a machine-site delay is a window transform; see faults.Fault.Jitter)", f.Kind, f.Site, f.Jitter)
	}
	if f.Anchor != "" {
		return 0, fmt.Errorf("machine: %s at %s declares anchor %q, but the machine plane does not "+
			"resolve anchors (only the transport does): express the window with Start/End",
			f.Kind, f.Site, f.Anchor)
	}
	switch {
	case f.Site == faults.SiteClock && f.Kind == faults.Delay:
		return kindClock, nil
	case f.Site == faults.SiteClock && f.Kind == faults.Skew:
		if f.Scale != 0 {
			return 0, fmt.Errorf("machine: clock skew declares Scale=%d, but skew is an Offset "+
				"(the scale would be ignored); use Offset only", f.Scale)
		}
		if f.Offset <= 0 {
			return 0, fmt.Errorf("machine: clock skew declares Offset=%d, which is no jump at all; "+
				"a forward offset > 0 is the whole mechanism", f.Offset)
		}
		return kindClockSkew, nil
	case f.Site == faults.SiteTimer && f.Kind == faults.Delay:
		return kindDeadline, nil
	case f.Site == faults.SiteTimer && f.Kind == faults.Drop:
		return kindTimerDrop, nil
	case f.Site == faults.SiteRand && f.Kind == faults.Collapse:
		return kindSeedCollapse, nil
	// Stranded goroutine and lost wakeup are both drop at machine.sched; the key the runtime can
	// produce for free is the site's own name, which is what tells them apart.
	case f.Site == faults.SiteSched && f.Kind == faults.Drop && f.Key == "runq":
		return kindStrand, nil
	case f.Site == faults.SiteSched && f.Kind == faults.Drop && f.Key == "sem":
		return kindLostWake, nil
	default:
		return 0, fmt.Errorf("machine: the machine plane has no mechanism for %s at %s (key %q)",
			f.Kind, f.Site, f.Key)
	}
}

// slotMagnitude says how the machine plane reads a fault's magnitude into the slot's single scale field.
func slotMagnitude(f faults.Fault) uint64 {
	if f.Kind == faults.Delay {
		if f.Scale == 0 {
			return 1000 // identity
		}
		return f.Scale
	}
	if f.Kind == faults.Skew {
		// Milliseconds, not a permille. The runtime converts it with its own ms->ns constant.
		return uint64(f.Offset.Int64())
	}
	return f.Rate
}

// Options are what the machine plane needs from its caller beyond the schedule.
type Options struct {
	Sleep func(core.SimTime)
}

func Install(s *faults.Schedule) (bool, error) { return InstallWith(s, Options{}) }

// InstallWith is Install with the machine plane's options: today, how a Delay waits.
func InstallWith(s *faults.Schedule, opts Options) (bool, error) {
	if s == nil {
		return uninstall(), nil
	}
	// The run's evidence names the schedule it ran under; a bench that declared its own is not a
	// profile, and saying so is what keeps the line honest.
	installedProfile = "declared"
	// A fresh registration is a fresh engagement record, for the io site's counters as much as the
	// runtime's (which dstFaultRegister resets itself).
	ioReached.Store(0)
	ioFired.Store(0)
	ioArmed.Store(0) // re-armed by ioFaultsFor when the schedule has io faults
	// The I/O site is realised by a registered action rather than by a slot: it can call back
	// into Go, wait on the clock and return errors, which a scheduler site cannot.
	io, err := ioFaultsFor(s, opts)
	if err != nil {
		return false, err
	}
	declared := s.Faults()
	var slots [maxSlots]slot
	n := uint32(0)
	for _, f := range declared {
		if !machineSite(f.Site) || f.Site == faults.SiteIO {
			continue // another plane's site, the I/O action's, or one only the bench can honour
		}
		kind, err := site(f)
		if err != nil {
			return false, err
		}
		slots[n] = slot{
			kind:     kind,
			startMs:  uint64(f.Start.Int64()),
			endMs:    uint64(f.End.Int64()),
			scale:    slotMagnitude(f),
			nameHash: faults.CoinName(f.Site, f.Kind, f.Key),
		}
		n++
	}
	if n == 0 && io == nil {
		return true, nil
	}
	if !install(&slots, n, s.Seed(), s.Actor(), faults.CoinFrom) {
		return false, nil
	}
	if io != nil {
		ioInstall(io.action)
	}
	return true, nil
}

func InstallFromEnv(getenv func(string) string) (bool, error) {
	return InstallFromEnvWith(getenv, Options{})
}

// InstallFromEnvWith is InstallFromEnv with the machine plane's options.
func InstallFromEnvWith(getenv func(string) string, opts Options) (bool, error) {
	profile := strings.TrimSpace(getenv("DSTFAULTS"))
	if profile == "" {
		profile = faults.DefaultProfile
	}
	installedProfile = profile
	fs, err := faults.ProfileFromEnv(getenv)
	if err != nil {
		return false, err
	}
	explicit, err := faults.FromEnv(getenv)
	if err != nil {
		return false, err
	}
	fs = append(fs, explicit...)
	seed, err := faults.SeedFromEnv(getenv)
	if err != nil {
		return false, err
	}
	actor, err := faults.ActorFromEnv(getenv)
	if err != nil {
		return false, err
	}
	if len(fs) == 0 && seed == 0 && actor == 0 {
		return uninstall(), nil
	}
	s, err := faults.New(seed, 0, fs...)
	if err != nil {
		return false, err
	}
	s.SetActor(actor)
	return InstallWith(s, opts)
}

// Uninstall disarms the machine plane, returning the runtime to the identity. A stock build has
// nothing to disarm and reports false.
func Uninstall() bool {
	ioInstall(nil)
	return uninstall()
}

var installedProfile = faults.DefaultProfile

// Stats is the machine plane's engagement record: how many faults are armed, how many had their window observed open, and how many decisions they took.
func Owns(site faults.Site) bool {
	switch site {
	case faults.SiteClock, faults.SiteTimer, faults.SiteSched, faults.SiteRand, faults.SiteIO:
		return true
	}
	return false
}

// Stats is the plane's engagement record, runtime slots AND the I/O action's own decisions: an io
// fault has no slot, so folding the two is the only way a verdict can see whether it bit.
func Stats() (armed, reached, fired uint64) {
	a, r, f := stats()
	ir, ifr := ioEngagement()
	return a + ioArmedCount(), r + ir, f + ifr
}

func Report() string {
	armed, reached, fired := Stats()
	if armed == 0 && reached == 0 && fired == 0 {
		return ""
	}
	return fmt.Sprintf("FAULTSTATS profile=%s armed=%d reached=%d fired=%d",
		installedProfile, armed, reached, fired)
}
