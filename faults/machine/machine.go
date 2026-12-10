package machine

import (
	"fmt"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/faults"
	seam "github.com/lawRathod/GoDES/internal/seam"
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

// maxSlots and slot are the runtime's window capacity and layout, owned by
// internal/seam: this package keeps no linkname of its own.
const maxSlots = seam.MaxFaultSlots

type slot = seam.FaultSlot

// Window is one machine-slot fault with the slot it occupies. It is what lets
// the record report armed/reached/fired for a targeted fault from the runtime's
// own per-window counters rather than a copy.
type Window struct {
	Fault faults.Fault
	Slot  int
}

var installedWindows []Window

// SlotSite reports whether a site is served by a runtime slot: a machine site
// other than machine.io, which is an action of its own.
func SlotSite(site faults.Site) bool { return machineSite(site) && site != faults.SiteIO }

// WindowStats is one slot's engagement as the runtime counted it. The order is
// declaration order, and only SlotSite faults are present.
func WindowStats() []Window {
	out := make([]Window, len(installedWindows))
	copy(out, installedWindows)
	return out
}

// ReachedFired reads one installed window's runtime counters.
func (w Window) ReachedFired() (reached bool, fired uint64) {
	return seam.FaultWindowStats(uint32(w.Slot))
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
		return 0, fmt.Errorf("machine: %s at %s declares Jitter=%v, which only the transport draws "+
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
			return 0, fmt.Errorf("machine: clock skew declares Offset=%v, which is no jump at all; "+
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
		return uint64(f.Offset.Milliseconds())
	}
	return f.Rate
}

// Options are what the machine plane needs from its caller beyond the schedule.
type Options struct {
	Sleep func(time.Duration)
}

func Install(s *faults.Schedule) (bool, error) { return InstallWith(s, Options{}) }

// InstallWith is Install with the machine plane's options: today, how a Delay waits.
func InstallWith(s *faults.Schedule, opts Options) (bool, error) {
	if s == nil {
		installedWindows = nil
		return seam.UninstallFaults(), nil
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
	installedWindows = installedWindows[:0]
	for _, f := range declared {
		if !machineSite(f.Site) || f.Site == faults.SiteIO {
			continue // another plane's site, the I/O action's, or one only the bench can honour
		}
		kind, err := site(f)
		if err != nil {
			installedWindows = nil
			return false, err
		}
		nodeHash := uint64(0)
		if f.Node != "" {
			nodeHash = faults.NodeHash(f.Node)
		}
		slots[n] = slot{
			Kind:     kind,
			StartMs:  uint64(f.Start.Milliseconds()),
			EndMs:    uint64(f.End.Milliseconds()),
			Scale:    slotMagnitude(f),
			NameHash: faults.CoinName(f.Site, f.Kind, f.Key),
			NodeHash: nodeHash,
		}
		installedWindows = append(installedWindows, Window{Fault: f, Slot: int(n)})
		n++
	}
	if n == 0 && io == nil {
		installedWindows = nil
		seam.UninstallFaults()
		return true, nil
	}
	if !seam.InstallFaults(&slots, n, s.Seed(), s.Actor(), faults.CoinFrom) {
		return false, nil
	}
	if io != nil {
		seam.RegisterFaultIO(io.action)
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
		return seam.UninstallFaults(), nil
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
	seam.RegisterFaultIO(nil)
	return seam.UninstallFaults()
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
	a, r, f := seam.FaultStats()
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
