package faults

import (
	"strconv"
	"strings"

	"github.com/lawRathod/GoDES/core"
)

const (
	// ProfileQuiet declares nothing. It is what a bench with recorded digests pins, so that
	// "the faults are available" never becomes "the faults are silently on".
	ProfileQuiet = "quiet"
	// ProfileDegraded is pressure a healthy system absorbs: loss, added latency, squeezed
	// timeouts, a clock leap, and one window where scheduling is disturbed.
	ProfileDegraded = "degraded"
	// ProfileAdversarial adds compounding shapes: a partition that heals, synchronised retries,
	// and a window of dropped scheduling decisions.
	ProfileAdversarial      = "adversarial"
	ProfileSlowDisk         = "slowdisk"
	ProfileStalledDisk      = "stalleddisk"
	ProfileRepeater         = "repeater"
	ProfileSlowLink         = "slowlink"
	ProfileTurbulent        = "turbulent"
	ProfileLoadedHost       = "loadedhost"
	ProfilePartition        = "partition"
	ProfileLatePartition    = "latepartition"
	ProfileLateLoss         = "lateloss"
	ProfileHostStress       = "hoststress"
	ProfileEarlyLoss        = "earlyloss"
	ProfileHerd             = "herd"
	ProfileFlakyDisk        = "flakydisk"
	ProfilePeerDown         = "peerdown"
	ProfileHiccup           = "hiccup"
	ProfileReplayedTransfer = "replayed-transfer"
	ProfileSlowTransfer     = "slow-transfer"
)

// DefaultProfile is what a runner arms when the environment names nothing: `quiet`.
const DefaultProfile = ProfileQuiet

// Profile returns the faults a named profile declares, and whether the name is known. An unknown
// name is not silently empty: the caller reports it.
func Profile(name string) ([]Fault, bool) {
	if rest, ok := strings.CutPrefix(name, "stale-control:"); ok {
		parts := strings.Split(rest, ":")
		if len(parts) < 2 || len(parts) > 3 {
			return nil, false
		}
		dups, err1 := strconv.Atoi(parts[0])
		offset, err2 := strconv.Atoi(parts[1])
		link := 0
		var err3 error
		if len(parts) == 3 {
			link, err3 = strconv.Atoi(parts[2])
		}
		if err1 != nil || err2 != nil || err3 != nil || dups < 0 || offset < 0 || link < 0 {
			return nil, false
		}
		linkFaults := []Fault{}
		if link > 0 {
			linkFaults = append(linkFaults, Fault{Site: SiteWrite, Kind: Delay, Rate: 1000, Offset: core.SimTime(link), Anchor: "drive"})
		}
		repeat := uint64(dups) + 1
		if dups == 0 {
			// 0 duplicates is the identity: no Duplicate is declared at all, so the cell is a control
			// with a fully armed schedule -- which is what makes "0 duplicates" comparable to the rest.
			return append([]Fault{
				{Site: SiteMessage, Kind: Delay, Rate: 1000, Offset: core.SimTime(offset), Key: "timeout-now"},
			}, linkFaults...), true
		}
		return append([]Fault{
			{Site: SiteMessage, Kind: Duplicate, Rate: 1000, Repeat: repeat, Key: "timeout-now"},
			{Site: SiteMessage, Kind: Delay, Rate: 1000, Offset: core.SimTime(offset), Key: "timeout-now"},
		}, linkFaults...), true
	}

	if rest, ok := strings.CutPrefix(name, "iodelay:"); ok {
		parts := strings.Split(rest, ":")
		if len(parts) != 3 {
			return nil, false
		}
		dose, err1 := strconv.Atoi(parts[0])
		start, err2 := strconv.Atoi(parts[1])
		end, err3 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || err3 != nil || dose < 0 || start < 0 || end <= start {
			return nil, false
		}
		return []Fault{{Site: SiteIO, Kind: Delay, Key: "fsync", Rate: 1000, Offset: core.SimTime(dose),
			Start: core.SimTime(start), End: core.SimTime(end)}}, true
	}

	switch name {
	case ProfileQuiet, "none":
		return nil, true
	case ProfileDegraded:
		return []Fault{
			{Site: SiteWrite, Kind: Drop, Rate: 20},
			// 5ms added each way: enough to expose a timeout that was tuned too tightly.
			{Site: SiteWrite, Kind: Delay, Rate: 1000, Offset: 5},
			// Timeouts squeeze by 20% while the dependencies are slow.
			{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 800},
			// One clock leap per run window, which herds every timer that was waiting on it.
			{Site: SiteClock, Kind: Delay, Rate: 1000, Scale: 1500, Start: 2000, End: 4000},
		}, true
	case ProfileRepeater:
		return []Fault{
			{Site: SiteWrite, Kind: Duplicate, Rate: 300, Start: 5000, End: 15000},
		}, true
	case ProfileStalledDisk:
		return []Fault{
			{Site: SiteIO, Kind: Delay, Key: "fsync", Rate: 1000, Offset: 800, Start: 500, End: 20000},
		}, true
	case ProfileSlowDisk:
		return []Fault{
			{Site: SiteIO, Kind: Delay, Key: "fsync", Rate: 1000, Offset: 200, Start: 500, End: 2500},
		}, true
	case ProfileSlowLink:
		return []Fault{
			{Site: SiteWrite, Kind: Delay, Rate: 200, Offset: 500, Start: 1000, End: 4000},
		}, true
	case ProfileTurbulent:
		base, _ := Profile(ProfileDegraded)
		return append(base, Fault{
			// The partition, exactly as `adversarial` declares it.
			Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 1000, End: 3000,
		}), true
	case ProfileLoadedHost:
		return []Fault{
			{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 5000, Start: 3000, End: 11000},
		}, true
	case ProfileLateLoss:
		return []Fault{
			{Site: SiteWrite, Kind: Drop, Rate: 20, Anchor: "drive"},
			{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 800, Start: 5000},
		}, true
	case ProfileLatePartition:
		return []Fault{
			{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 0, End: 4000, Anchor: "drive"},
		}, true
	case ProfilePartition:
		return []Fault{
			{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 5000, End: 9000},
		}, true
	case ProfileHostStress:
		return []Fault{
			// Every armed deadline arrives 20% early: timeouts fire sooner than the workload expects.
			{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 800},
			{Site: SiteClock, Kind: Delay, Rate: 1000, Scale: 1500, Start: 2000, End: 4000},
		}, true
	case ProfileEarlyLoss:
		return []Fault{
			{Site: SiteWrite, Kind: Drop, Rate: 20},
			{Site: SiteTimer, Kind: Delay, Rate: 1000, Scale: 800},
		}, true
	case ProfileAdversarial:
		base, _ := Profile(ProfileDegraded)
		extra := []Fault{
			// A partition with a heal edge: the link is gone from 1s to 3s, then back.
			{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 1000, End: 3000},
			{Site: SiteSched, Kind: Drop, Key: "runq", Rate: 5, Start: 3000, End: 5000},
			// Independent jitter sources become one, so backoff stops spreading retries out.
			{Site: SiteRand, Kind: Collapse, Rate: 1000, Start: 1000, End: 3000},
			// Lost wakeups during the same window: waits that never complete.
			{Site: SiteSched, Kind: Drop, Key: "sem", Rate: 50, Start: 1000, End: 3000},
		}
		return append(base, extra...), true
	case ProfileHerd:
		return []Fault{
			{Site: SiteClock, Kind: Skew, Rate: 1000, Offset: 250, Start: 1000, End: 2000},
			{Site: SiteRand, Kind: Collapse, Rate: 1000, Start: 1000, End: 3000},
		}, true
	case ProfileFlakyDisk:
		return []Fault{
			{Site: SiteIO, Kind: Fail, Key: "read", Rate: 100, Start: 1000, End: 4000},
		}, true
	case ProfilePeerDown:
		return []Fault{
			// The link dies once the world is up, so the client has a reason to dial again.
			{Site: SiteWrite, Kind: Drop, Rate: 1000, Start: 500, End: 1500, Anchor: "drive"},
			// Every reconnect attempt is refused until drive+3000: the peer is not there. Refused rather
			// than dropped on purpose -- this arm exercises the client's connect-error path.
			{Site: SiteDial, Kind: Fail, Rate: 1000, Start: 0, End: 3000, Anchor: "drive"},
		}, true
	case ProfileReplayedTransfer:
		return []Fault{
			// Replay the RPC exactly once per call, and deliver the copy 100ms later, after the
			// target has had time to win the election the first call started.
			{Site: SiteMessage, Kind: Duplicate, Rate: 1000, Repeat: 2, Key: "timeout-now"},
			{Site: SiteMessage, Kind: Delay, Rate: 1000, Offset: 100, Key: "timeout-now"},
		}, true
	case ProfileSlowTransfer:
		return []Fault{
			{Site: SiteMessage, Kind: Delay, Rate: 1000, Offset: 400, Key: "timeout-now"},
		}, true
	case ProfileHiccup:
		return []Fault{
			{Site: SiteWrite, Kind: Delay, Rate: 1000, Jitter: 40, Start: 1000, End: 4000},
		}, true
	default:
		return nil, false
	}
}

// Profiles lists the profile names, for an error message that says what exists.
func Profiles() []string {
	return []string{ProfileQuiet, ProfileDegraded, ProfileAdversarial, ProfileSlowDisk, ProfileStalledDisk, ProfileRepeater, ProfileLatePartition, ProfileLateLoss, ProfileSlowLink,
		ProfileTurbulent, ProfileLoadedHost, ProfilePartition, ProfileHostStress, ProfileEarlyLoss,
		ProfileHerd, ProfileFlakyDisk, ProfilePeerDown, ProfileHiccup, ProfileReplayedTransfer, ProfileSlowTransfer}
}

// ProfileFromEnv reads DSTFAULTS: a comma-separated list of profile names.
func ProfileFromEnv(getenv func(string) string) ([]Fault, error) {
	if getenv == nil {
		return nil, nil
	}
	raw := strings.TrimSpace(getenv("DSTFAULTS"))
	if raw == "" {
		return nil, nil
	}
	var out []Fault
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		fs, ok := Profile(name)
		if !ok {
			return nil, &UnknownProfileError{Name: name}
		}
		out = append(out, fs...)
	}
	return out, nil
}

// UnknownProfileError names the profile that was not recognised, and what does exist.
type UnknownProfileError struct{ Name string }

func (e *UnknownProfileError) Error() string {
	return "faults: unknown profile " + e.Name + " (DSTFAULTS; want one of " +
		strings.Join(Profiles(), ", ") + ")"
}
