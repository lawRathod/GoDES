// Command retry-storm models retrying clients against a server with three
// slots that slows down for 600 ms. Each request gets two attempts with a
// 150 ms deadline; a slot is held while the server works, even after the
// client gives up. The run ends at 5000 model ms and reports four windows:
// before the slowdown, during it, just after it, and settled.
//
// Run it from the repository root:
//
//	go run ./examples/retry-storm
//
// The output is a pure function of the seed constant: two runs produce
// identical bytes.
package main

import (
	"fmt"
	"math"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/core/dists"
	"github.com/lawRathod/GoDES/core/process"
	"github.com/lawRathod/GoDES/core/resource"
	"github.com/lawRathod/GoDES/observe"
)

const (
	seed           = 7
	runFor         = 5000 // sim ms; arrivals and measurement stop here
	arrivalMean    = 20.0 // ms between requests
	capacity       = 3
	serviceMedian  = 40.0 // ms
	serviceSigma   = 0.3
	attemptTimeout = 150 // ms, one attempt's budget
	maxAttempts    = 2
	retryBackoff   = 10 // ms
	slowStart      = 3000
	slowEnd        = 3600
	afterEnd       = 4000 // end of the window just after the slowdown
	slowFactor     = 4.0
)

// The four reporting windows: before, during, just after, and settled.
var bounds = [...]int64{0, slowStart, slowEnd, afterEnd, runFor}

type stat struct {
	timeouts, retries, abandoned uint64
	busy, queue                  float64 // slot-ms, request-ms
}

var (
	sim             *core.Simulation
	server          *resource.Resource
	arrivals        *dists.ExponentialDistribution
	service         *dists.LognormalDistribution
	latency         *observe.Stats
	phases          [4]stat
	lastMs          int64
	used, queued    int
	requests, ok    uint64
	failed, retries uint64
)

type attempt struct {
	req     int
	n       int
	created core.SimTime
	done    bool // the client has a response or has given up
}

func phase(t core.SimTime) int {
	for i := 1; i < len(bounds); i++ {
		if t.Int64() < bounds[i] {
			return i - 1
		}
	}
	return len(bounds) - 2
}

// account charges the slot-time and queue-time since the last change.
func account(now int64) {
	if now > runFor {
		now = runFor
	}
	for lastMs < now {
		i := phase(core.SimTime(lastMs))
		end := bounds[i+1]
		if end > now {
			end = now
		}
		p := &phases[i]
		p.busy += float64(used) * float64(end-lastMs)
		p.queue += float64(queued) * float64(end-lastMs)
		lastMs = end
	}
}

func serviceMs(at core.SimTime) int64 {
	ms := service.Sample()
	if at.Int64() >= slowStart && at.Int64() < slowEnd {
		ms *= slowFactor
	}
	return int64(math.Ceil(math.Max(1, ms)))
}

// giveUp ends one attempt from the client's side and schedules a retry.
func giveUp(a *attempt, now core.SimTime) {
	p := &phases[phase(now)]
	p.timeouts++
	if a.n == maxAttempts {
		failed++
		return
	}
	p.retries++
	retries++
	sim.ScheduleIn(retryBackoff, func(*core.Simulation) {
		begin(a.req, a.n+1, a.created)
	})
}

// begin sends one attempt. A slot is held only while the server works on it.
func begin(req, n int, created core.SimTime) {
	account(sim.Now().Int64())
	queued++
	a := &attempt{req: req, n: n, created: created}

	// One deadline per attempt, covering both queue wait and service time.
	sim.ScheduleIn(attemptTimeout, func(s *core.Simulation) {
		if !a.done {
			a.done = true
			giveUp(a, s.Now())
		}
	})

	server.AcquireOrTimeout(attemptTimeout,
		func(s *core.Simulation) { // a slot was granted
			account(s.Now().Int64())
			queued--
			used++
			s.ScheduleIn(serviceMs(s.Now()), func(s *core.Simulation) {
				account(s.Now().Int64())
				used--
				server.Release()
				if a.done { // the client left; the work still ran
					phases[phase(s.Now())].abandoned++
					return
				}
				a.done = true
				ok++
				latency.Push(float64(s.Now().Int64() - created.Int64()))
			})
		},
		func(s *core.Simulation) { // the queue wait alone hit the deadline
			account(s.Now().Int64())
			queued--
			if !a.done {
				a.done = true
				giveUp(a, s.Now())
			}
		})
}

func main() {
	var err error
	sim, err = core.NewSimulation(seed, core.FIFOPolicy{})
	if err != nil {
		panic(err)
	}
	server = resource.NewResource(sim, capacity)
	latency = observe.NewStats(observe.StatsConfig{KeepValues: true})

	// One named substream per draw site; neither stream can renumber the other.
	arrivals = dists.NewExponential(1/arrivalMean, 0).WithProvider(
		&dists.RandomFromFunc{Float64: sim.Substream("arrivals").Float64},
		dists.NewDrawSite("arrivals"))
	service = dists.NewLognormal(math.Log(serviceMedian), serviceSigma,
		dists.FuncSource(sim.Substream("service").Float64))

	gen := process.New(sim, func(e *process.Env) {
		for req := 0; ; req++ {
			e.Wait(int64(math.Ceil(arrivals.Sample())))
			if e.Now() >= runFor {
				return
			}
			requests++
			begin(req, 1, e.Now())
		}
	})
	gen.Start()
	sim.RunUntil(runFor)
	account(runFor)

	fmt.Println("window        busy%  queue  timeout  retry  abandoned")
	var timeouts, abandoned uint64
	var busy float64
	for i, p := range phases {
		timeouts += p.timeouts
		abandoned += p.abandoned
		busy += p.busy
		dur := float64(bounds[i+1] - bounds[i])
		fmt.Printf("%5d-%5d %6.0f %6.2f %8d %6d %10d\n",
			bounds[i], bounds[i+1], 100*p.busy/(float64(capacity)*dur),
			p.queue/dur, p.timeouts, p.retries, p.abandoned)
	}
	fmt.Printf("\nrequests=%d ok=%d failed=%d in-flight=%d\n",
		requests, ok, failed, requests-ok-failed)
	fmt.Printf("retries=%d timeouts=%d abandoned=%d\n", retries, timeouts, abandoned)
	fmt.Printf("latency ms: mean=%.1f p50=%.0f p95=%.0f max=%.0f\n",
		latency.Mean(), latency.Percentile(50), latency.Percentile(95), latency.Max())
	fmt.Printf("server: capacity=%d contention=%.2f busy=%.0f%%\n",
		server.Capacity(), server.Contention(), 100*busy/float64(runFor*capacity))
}
