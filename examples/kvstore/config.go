package kvstore

import (
	"fmt"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

// NodeCount is fixed: three nodes are the smallest cluster that tolerates one
// failure, and the point of this example is a small, readable system.
const NodeCount = 3

// Names are the simulated nodes. The order is also the peer order everywhere,
// so two runs that draw the same world send the same RPCs in the same order.
var Names = [NodeCount]string{"n1", "n2", "n3"}

// Addrs are the simulated addresses. They are simulated loopback endpoints:
// the seam gives each node its own listener, and a crash releases the address
// so a restart can bind it again.
var Addrs = [NodeCount]string{"127.0.0.1:7101", "127.0.0.1:7102", "127.0.0.1:7103"}

// Config is the world this example runs. Every knob is a pin.
//
// The defaults are deliberately small: one seed first brings the cluster up,
// offers a few hundred writes, and finishes in well under a second of wall
// time. A demo cell that wants a burst sets burst_requests.
type Config struct {
	// HorizonMs bounds the drive. Checks run after it, and the runner's budget
	// is a real-time guard.
	HorizonMs int
	// RatePerSec is the baseline offered load. Arrivals are an exponential
	// process with this mean rate.
	RatePerSec int
	// OfferUntilMs stops new arrivals; the remaining time drains retries.
	OfferUntilMs int
	// BurstAtMs and BurstForMs place an extra burst of BurstRequests in the
	// same open-loop stream. BurstRequests=0 means this arm has no burst and
	// the goodput recovery check recuses.
	BurstAtMs     int
	BurstForMs    int
	BurstRequests int
	// ServiceMs is the store's service time for one apply. It is the
	// capacity limit the burst is measured against.
	ServiceMs int
	// ApplyQueue is the bounded apply queue. A request that finds it full is
	// refused at once, which is the admission point a retry storm hammers.
	ApplyQueue int
	// ApplyWorkers is the fixed number of apply workers that drain ApplyQueue.
	ApplyWorkers int
	// SLOMs is the useful-completion bound: a success slower than this is a
	// completion, not goodput. A retry storm consumes capacity with stale
	// attempts, so its completions arrive late and its goodput collapses even
	// while the server stays busy.
	SLOMs int
	// AttemptTimeoutMs is how long one attempt waits for a reply, and
	// RequestTTLMs is how long a request may keep retrying before it is a
	// terminal failure. The TTL is what guarantees every offered request
	// eventually has an outcome.
	AttemptTimeoutMs int
	RequestTTLMs     int
	// RetryBaseMs is the first backoff. The fixed system doubles it per
	// attempt, up to RetryCapMs, and adds seeded jitter. With
	// bug_retry_backoff=1 the delay is zero.
	RetryBaseMs int
	RetryCapMs  int
	// MaxInFlightAttempts is the client's worker count: the number of requests
	// whose attempts can be in flight at once.
	MaxInFlightAttempts int
	// StormWrites, with bug_retry_backoff=1, is the planted bug's fire-and-forget
	// retry flood: one goroutine re-presents unique writes with no backoff and
	// no cap while the normal client keeps offering. It is 0 in the fixed arm.
	StormWrites int
	// StormPerBurst makes the flood proportional to the burst: the threshold
	// sweep varies burst_requests and the retry load grows with it.
	StormPerBurst int
	// StormEveryMs paces that flood; 1ms is a tight retry loop with a
	// scheduler yield, not a wait for a reply.
	StormEveryMs int
	// HedgeMs launches a second attempt while the first is still in flight.
	// It is 0 (one attempt at a time) for every cell except the race cell,
	// which needs two possible finishers for the same request.
	HedgeMs int

	// The lease. HeartbeatMs is the leader's heartbeat period, LeaseMs is how
	// long the leader may serve after its last majority ack, and ElectionMs is
	// how long a follower waits before campaigning.
	HeartbeatMs int
	LeaseMs     int
	ElectionMs  int

	// Fault selects the node-fault cell: "none", "crash" or "clock".
	// It is read before the world starts, because the runner installs the
	// schedule before Build. A pin wins over KVSTORE_FAULT.
	Fault string
	// ClockOffsetMs is the forward step applied to n2 by fault=clock.
	ClockOffsetMs int
	// CrashAtMs and CrashForMs place the crash.host window on every node.
	CrashAtMs  int
	CrashForMs int

	// The five planted bugs. Each is off by default, so an unpinned run is
	// the fixed control.
	BugDirFsync     bool
	BugLeaseClock   bool
	BugRetryBackoff bool
	BugRace         bool
	// BugQueueZombie makes the apply workers keep expired requests instead of
	// dropping them at dequeue, so a burst's stale work consumes capacity.
	BugQueueZombie bool
}

// SampleConfig draws this seed's world and applies the pins. The world is
// intentionally a fixed shape; the seed still selects the arrival schedule,
// the election jitter, the client backoff jitter and the scheduler stream.
func SampleConfig(runSeed int64) Config {
	c := Config{
		HorizonMs:           30000,
		RatePerSec:          20,
		OfferUntilMs:        20000,
		BurstAtMs:           8000,
		BurstForMs:          2000,
		BurstRequests:       0,
		ServiceMs:           10,
		ApplyQueue:          16,
		ApplyWorkers:        1,
		SLOMs:               100,
		AttemptTimeoutMs:    100,
		RequestTTLMs:        2000,
		RetryBaseMs:         500,
		RetryCapMs:          4000,
		MaxInFlightAttempts: 32,
		StormWrites:         0,
		StormPerBurst:       0,
		StormEveryMs:        1,
		HedgeMs:             0,
		HeartbeatMs:         40,
		LeaseMs:             200,
		ElectionMs:          400,
		Fault:               "none",
		ClockOffsetMs:       600,
		CrashAtMs:           2000,
		CrashForMs:          400,
	}
	// Pins force one knob while the rest of the world stays the seed's draw.
	// ApplyPins is called inside the bubble too (Build calls SampleConfig); it
	// answers from the runner's pre-bubble snapshot there.
	_, _ = runner.ApplyPins(&c)
	c.applyBugDefaults()
	return c
}

// applyBugDefaults makes each bug pin the whole switch. The retry bug's storm
// has no separate pin: with the bug on, the flood scales with the burst (60
// stale writes per burst request) unless the cell pins a size of its own. The
// race bug's workload is one hedged attempt 5ms behind the first; a clean run
// with the same hedge passes. Neither default touches a run with the bug off.
// A cell that changes the config in code calls this after its change.
func (c *Config) applyBugDefaults() {
	if c.BugRetryBackoff && c.StormWrites == 0 && c.StormPerBurst == 0 {
		c.StormPerBurst = 60
	}
	// The race cell uses two simultaneous attempts (HedgeMs == 0 means launch
	// both at once when the bug is armed); a clean run with the same workload
	// is TestBenchRaceClean.
	// The zombie queue needs enough client pressure to keep the queue fed:
	// more workers and a short retry delay are the workload that exposes it,
	// not a second bug switch. A cell may override either knob.
	if c.BugQueueZombie {
		if c.MaxInFlightAttempts == 32 {
			c.MaxInFlightAttempts = 256
		}
		if c.RetryBaseMs == 500 {
			c.RetryBaseMs = 10
		}
	}
}

// Validate refuses a world the checks cannot judge. It is deliberately strict:
// a demo cell that names a zero horizon or a negative TTL would otherwise
// produce a row whose evidence is a timeout, not the system.
func (c Config) Validate() error {
	switch {
	case c.HorizonMs <= 0:
		return fmt.Errorf("horizon_ms must be positive")
	case c.RatePerSec <= 0:
		return fmt.Errorf("rate_per_sec must be positive")
	case c.OfferUntilMs <= 0 || c.OfferUntilMs >= c.HorizonMs:
		return fmt.Errorf("offer_until_ms must be in (0, horizon_ms)")
	case c.BurstRequests < 0 || c.BurstForMs < 0 || c.BurstAtMs < 0:
		return fmt.Errorf("burst knobs must not be negative")
	case c.BurstRequests > 0 && (c.BurstForMs == 0 || c.BurstAtMs == 0):
		return fmt.Errorf("a burst needs burst_at_ms and burst_for_ms")
	case c.ServiceMs < 0 || c.AttemptTimeoutMs <= 0 || c.RequestTTLMs <= 0:
		return fmt.Errorf("service_ms must be >= 0 and the timeout/ttl positive")
	case c.ApplyQueue <= 0:
		return fmt.Errorf("apply_queue must be positive")
	case c.ApplyWorkers <= 0:
		return fmt.Errorf("apply_workers must be positive")
	case c.SLOMs <= 0:
		return fmt.Errorf("slo_ms must be positive")
	case c.RetryBaseMs < 0 || c.RetryCapMs < 0:
		return fmt.Errorf("retry knobs must not be negative")
	case c.MaxInFlightAttempts <= 0:
		return fmt.Errorf("max_in_flight_attempts must be positive")
	case c.StormWrites < 0 || c.StormPerBurst < 0 || c.StormEveryMs <= 0:
		return fmt.Errorf("storm_writes must not be negative and storm_every_ms must be positive")
	case c.HedgeMs < 0:
		return fmt.Errorf("hedge_ms must not be negative")
	case c.HeartbeatMs <= 0 || c.LeaseMs <= 0 || c.ElectionMs <= 0:
		return fmt.Errorf("heartbeat_ms, lease_ms and election_ms must be positive")
	case c.LeaseMs >= c.ElectionMs:
		return fmt.Errorf("lease_ms must be below election_ms, or a follower could campaign while the leader still serves")
	case c.Fault != "none" && c.Fault != "crash" && c.Fault != "clock":
		return fmt.Errorf("fault must be none, crash or clock, not %q", c.Fault)
	case c.Fault == "crash" && (c.CrashAtMs < 0 || c.CrashForMs <= 0):
		return fmt.Errorf("fault=crash needs crash_at_ms and crash_for_ms")
	case c.Fault == "clock" && c.ClockOffsetMs <= 0:
		return fmt.Errorf("fault=clock needs a positive clock_offset_ms")
	}
	return nil
}

// BurstDeclared reports whether this arm has a burst whose recovery can be
// judged. A request count without a window is refused by Validate.
func (c Config) BurstDeclared() bool { return c.BurstRequests > 0 }

// BurstEndMs is the end of the declared burst, or 0 when there is none.
func (c Config) BurstEndMs() int {
	if !c.BurstDeclared() {
		return 0
	}
	return c.BurstAtMs + c.BurstForMs
}

// BurstPhase is the viewer's named interval. godes view shades it and labels
// the remainder "stuck" when goodput is still zero there.
func (c Config) BurstPhase() runner.Phase {
	if !c.BurstDeclared() {
		return runner.Phase{}
	}
	return runner.Phase{Name: "burst", StartMs: int64(c.BurstAtMs), EndMs: int64(c.BurstEndMs())}
}

// RetryDelay is the fixed system's backoff: exponential from RetryBaseMs with
// full seeded jitter, capped at RetryCapMs. The buggy arm returns zero.
func (c Config) RetryDelay(attempt int, rng seedFloat) time.Duration {
	if c.BugRetryBackoff {
		return 0
	}
	d := c.RetryBaseMs
	for i := 1; i < attempt && d < c.RetryCapMs; i++ {
		d *= 2
	}
	if d > c.RetryCapMs {
		d = c.RetryCapMs
	}
	if d <= 0 {
		return 0
	}
	// Full jitter: [0, d). The seeded draw makes the schedule replayable.
	return time.Duration(float64(d) * rng() * float64(time.Millisecond))
}

// seedFloat is the one draw the backoff needs, named so the config stays
// independent of the RNG implementation.
type seedFloat func() float64

// String is the compact world label on the run's line and in details.
func (c Config) String() string {
	bugs := c.bugs()
	return fmt.Sprintf("nodes=%d rate=%d/s offer=%dms horizon=%dms burst=%d@%dms/%dms service=%dms queue=%d/%dw slo=%dms ttl=%dms retry=%dms bugs=%s fault=%s",
		NodeCount, c.RatePerSec, c.OfferUntilMs, c.HorizonMs, c.BurstRequests, c.BurstAtMs, c.BurstForMs,
		c.ServiceMs, c.ApplyQueue, c.ApplyWorkers, c.SLOMs, c.RequestTTLMs, c.RetryBaseMs, bugs, c.Fault)
}

func (c Config) bugs() string {
	var on []string
	if c.BugDirFsync {
		on = append(on, "dirfsync")
	}
	if c.BugLeaseClock {
		on = append(on, "leaseclock")
	}
	if c.BugRetryBackoff {
		on = append(on, "nobackoff")
	}
	if c.BugRace {
		on = append(on, "race")
	}
	if c.BugQueueZombie {
		on = append(on, "queuezombie")
	}
	if len(on) == 0 {
		return "off"
	}
	return strings.Join(on, "+")
}
