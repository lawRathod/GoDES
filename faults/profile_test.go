package faults

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestExpLatencyProfileIsAWholeRunExponentialSpread pins the profile's shape:
// every link write, for the whole run, draws its extra delay from an
// exponential whose mean is the declared Jitter.
func TestExpLatencyProfileIsAWholeRunExponentialSpread(t *testing.T) {
	fs, ok := Profile(ProfileExpLatency)
	if !ok {
		t.Fatalf("Profile(%q) is not advertised by Profile", ProfileExpLatency)
	}
	if len(fs) != 1 {
		t.Fatalf("%s declares %d faults, want 1: %+v", ProfileExpLatency, len(fs), fs)
	}
	f := fs[0]
	if f.Site != SiteWrite || f.Kind != Delay || f.Rate != 1000 {
		t.Fatalf("%s = %s/%s rate %d, want every transport.write delay", ProfileExpLatency, f.Site, f.Kind, f.Rate)
	}
	if f.Start != 0 || f.End != 0 {
		t.Fatalf("%s window [%v,%v) is not the whole run", ProfileExpLatency, f.Start, f.End)
	}
	if f.Offset <= 0 || f.Jitter <= 0 || f.Dist != DistExp {
		t.Fatalf("%s = base %v, mean %v, dist %s; want a positive base, a positive exponential mean",
			ProfileExpLatency, f.Offset, f.Jitter, f.Dist)
	}
	if err := f.Validate(); err != nil {
		t.Fatalf("%s does not validate: %v", ProfileExpLatency, err)
	}
}

// TestProfilesAreValid: a profile is data like any other declaration, so every entry must pass the same fail-closed validation.
func TestProfilesAreValid(t *testing.T) {
	for _, name := range Profiles() {
		fs, ok := Profile(name)
		if !ok {
			t.Fatalf("Profiles() advertises %q but Profile() rejects it", name)
		}
		for i, f := range fs {
			if err := f.Validate(); err != nil {
				t.Fatalf("profile %s fault %d (%s at %s): %v", name, i, f.Kind, f.Site, err)
			}
		}
	}
	// The default must be a real profile, not a typo that resolves to nothing.
	if _, ok := Profile(DefaultProfile); !ok {
		t.Fatalf("default profile %q does not exist", DefaultProfile)
	}
}

// TestEveryProfileFaultHasAHealEdgeExceptTheAmbientOnes: a window that never closes measures degradation, and metastability is the release as much as the push.
func TestEveryProfileFaultHasAHealEdgeExceptTheAmbientOnes(t *testing.T) {
	for _, name := range []string{ProfileDegraded, ProfileAdversarial,
		ProfileHerd, ProfileFlakyDisk, ProfilePeerDown} {
		fs, _ := Profile(name)
		for _, f := range fs {
			if f.Start > 0 && f.End == 0 {
				t.Fatalf("profile %s: %s at %s opens at %d and never heals",
					name, f.Kind, f.Site, f.Start)
			}
		}
	}
}

// mechanism names one thing a plane can actually inject.
type mechanism struct {
	site Site
	kind Kind
	key  string
}

// implementedMechanisms is the vocabulary the MACHINE and TRANSPORT planes actually honour, and it is the input to the reachability test below.
var implementedMechanisms = []mechanism{
	// machine, the runtime hooks (faults/machine's slot kinds)
	{SiteClock, Delay, ""},    // dilation: the advance is scaled
	{SiteClock, Skew, ""},     // jump: an interval of advances is skipped
	{SiteTimer, Delay, ""},    // every deadline scaled
	{SiteTimer, Drop, ""},     // a deadline deferred to maxWhen -- "this timeout was lost"
	{SiteSched, Drop, "runq"}, // a goroutine stranded, permanently
	{SiteSched, Drop, "sem"},  // a lost wakeup, permanently
	{SiteRand, Collapse, ""},  // independent jitter sources become one
	{SiteIO, Delay, ""},       // the device is slow
	{SiteIO, Fail, ""},        // the device returns an error
	// the simulated disk, served by the VFS plane
	{SiteDisk, Drop, "fsync"},    // the fsync is lost: success, nothing committed
	{SiteDisk, Torn, "write"},    // the write applies only its prefix
	{SiteDisk, NoSpace, "write"}, // the write is refused with ENOSPC
	// transport, the seam's policy (net/seam's schedulePolicy; dial/accept share the link policy with
	// write for delay/drop/duplicate, which is why one triple covers all three sites)
	{SiteWrite, Delay, ""},
	{SiteWrite, Drop, ""},
	{SiteWrite, Duplicate, ""},
	{SiteDial, Fail, ""}, // the connection is refused: the peer is not there
}

// notProfileable names the mechanisms a plane implements that NO profile should declare, each with its reason.
var notProfileable = map[mechanism]string{
	{SiteTimer, Drop, ""}: "a dropped timer is deferred to maxWhen (~11 days) and the hook is process-wide, " +
		"so the timers it can defer include the harness's own: the transport's delivery chain, the runner's " +
		"budget watchdog, the test framework's timeout alarm. Measured on tasqueue seed 2 at a 5% rate: the " +
		"run wedged with no row and no budget abort; at 1 permille nothing fired at all. Reachable by a bench " +
		"that declares it, never as a shared dose. The long note beside the " +
		"absent ProfileLostTimeout in profile.go is the record.",
}

func TestEveryImplementedMechanismIsReachableFromAProfile(t *testing.T) {
	anyKey := map[[2]any]string{}   // site+kind -> the first profile that declares it
	exact := map[mechanism]string{} // the full triple
	for _, name := range Profiles() {
		fs, _ := Profile(name)
		for _, f := range fs {
			m := mechanism{f.Site, f.Kind, f.Key}
			if _, ok := exact[m]; !ok {
				exact[m] = name
			}
			k := [2]any{f.Site, f.Kind}
			if _, ok := anyKey[k]; !ok {
				anyKey[k] = name
			}
		}
	}
	where := func(m mechanism) string {
		if m.key == "" {
			return anyKey[[2]any{m.site, m.kind}]
		}
		return exact[m]
	}
	for _, m := range implementedMechanisms {
		if _, exempt := notProfileable[m]; exempt {
			continue
		}
		if where(m) == "" {
			t.Errorf("%s/%s (key %q) is implemented by a plane and declared by no profile: "+
				"a bench cannot name it, so add it to one, or exempt it with a reason", m.site, m.kind, m.key)
		}
	}
	for m, why := range notProfileable {
		if why == "" {
			t.Errorf("the exemption for %s/%s carries no reason", m.site, m.kind)
		}
		if w := where(m); w != "" {
			t.Errorf("stale exemption: %s/%s (key %q) is declared by profile %s, so it is nameable "+
				"after all", m.site, m.kind, m.key, w)
		}
	}
}

// TestProfileFromEnv: the selector is a name list, the default is a real profile, and a typo is
// an error rather than a silent identity.
func TestProfileFromEnv(t *testing.T) {
	quiet, err := ProfileFromEnv(env(map[string]string{"DSTFAULTS": "quiet"}))
	if err != nil || len(quiet) != 0 {
		t.Fatalf("quiet: want no faults, got %d err=%v", len(quiet), err)
	}
	def, err := ProfileFromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(def) != 0 {
		t.Fatalf("unset DSTFAULTS must declare nothing, got %d faults", len(def))
	}
	if _, err := ProfileFromEnv(env(map[string]string{"DSTFAULTS": "degraded,quiet"})); err != nil {
		t.Fatalf("a list of profiles was rejected: %v", err)
	}
	_, err = ProfileFromEnv(env(map[string]string{"DSTFAULTS": "degradd"}))
	var unknown *UnknownProfileError
	if !errors.As(err, &unknown) {
		t.Fatalf("a typo must name itself, got %v", err)
	}
	if !strings.Contains(err.Error(), ProfileDegraded) {
		t.Fatalf("the error must list what exists, got %v", err)
	}
}

// TestReplayedTransferProfile pins the message-site profile: two faults at SiteMessage, one Duplicate (the replay decision) and one Delay (the +100ms offset).
func TestReplayedTransferProfile(t *testing.T) {
	fs, ok := Profile(ProfileReplayedTransfer)
	if !ok {
		t.Fatalf("Profile(%q) not found", ProfileReplayedTransfer)
	}
	if len(fs) != 2 {
		t.Fatalf("profile has %d faults, want 2", len(fs))
	}
	sched, err := New(1, 0, fs...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	view := sched.At(SiteMessage)
	if _, hit := view.HitKind(0, "timeout-now", Duplicate); !hit {
		t.Error("Duplicate at SiteMessage/timeout-now did not fire at t0")
	}
	m, ok := view.Magnitude(0, "timeout-now")
	if !ok {
		t.Fatal("Magnitude at SiteMessage/timeout-now did not fire")
	}
	if got := m.Offset.Milliseconds(); got != 100 {
		t.Errorf("replay offset = %dms, want 100", got)
	}
	cov := sched.Coverage()
	if len(cov) != 2 || cov[0].Fired == 0 || cov[1].Fired == 0 {
		t.Errorf("coverage after the two questions: %+v", cov)
	}
}

func TestIODelayFamily(t *testing.T) {
	fs, ok := Profile("iodelay:100:2000:3000")
	if !ok || len(fs) != 1 {
		t.Fatalf("Profile(iodelay:100:2000:3000) = %v, %v; want one fault", fs, ok)
	}
	f := fs[0]
	if f.Site != SiteIO || f.Kind != Delay || f.Key != "fsync" || f.Rate != 1000 ||
		f.Offset != 100*time.Millisecond || f.Start != 2000*time.Millisecond || f.End != 3000*time.Millisecond {
		t.Fatalf("fault = %+v; want io/delay fsync rate1000 offset100 [2000,3000)", f)
	}
	for _, bad := range []string{"iodelay:100:2000", "iodelay::-1:2000:3000", "iodelay:100:3000:2000", "iodelay:100:2000:3000:1"} {
		if _, ok := Profile(bad); ok {
			t.Errorf("Profile(%q) accepted a malformed window", bad)
		}
	}
}
