---
description: "A primer on discrete-event simulation (clock, event list, processes, resources, random streams, replications) mapped to the GoDES core API, with a compiled example and a list of what GoDES does not do."
---

# A DES primer

A discrete-event simulation (DES) runs a model without waiting for real time. The model has state, a
clock, and a list of events, each with a time and a handler. The simulator takes the earliest event,
moves the clock to its time, and runs the handler; between events nothing moves.

GoDES uses this idea in two places. In `core/` you write the events and handlers. In a bench, a real
Go service runs inside a `testing/synctest` bubble whose virtual clock supplies the jumps. This page
gives the background and maps each idea to both paths; it is not an API manual, and `make docs-api`
serves the API reference.

## 1. What a discrete-event simulation is

A DES is a loop over a future event list:

1. Find the event with the smallest timestamp.
2. Set the clock to it.
3. Run its handler; the handler may change state and schedule more events.
4. Repeat until the stopping rule says stop.

<svg viewBox="0 0 760 190" width="100%" role="img" aria-labelledby="des-loop-title" style="max-width:760px;display:block;margin:1rem auto">
  <title id="des-loop-title">The DES loop: take the next event, advance the clock, run the handler, schedule new events, or stop.</title>
  <defs><marker id="des-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0 L10,5 L0,10 z" fill="currentColor"/></marker></defs>
  <g fill="none" stroke="currentColor" stroke-width="1.5">
    <rect x="10" y="30" width="160" height="50" rx="6"/><rect x="215" y="30" width="130" height="50" rx="6"/>
    <rect x="390" y="30" width="150" height="50" rx="6"/><rect x="585" y="30" width="150" height="50" rx="6"/>
    <path d="M170 55 H215" marker-end="url(#des-arrow)"/><path d="M345 55 H390" marker-end="url(#des-arrow)"/><path d="M540 55 H585" marker-end="url(#des-arrow)"/>
    <path d="M620 80 V125 H90 V80" marker-end="url(#des-arrow)"/><path d="M700 80 V150" marker-end="url(#des-arrow)"/>
  </g>
  <g fill="currentColor" font-size="13" text-anchor="middle" font-family="inherit">
    <text x="90" y="60">future event list</text><text x="280" y="60">next event</text>
    <text x="465" y="60">advance clock</text><text x="660" y="60">run handler</text>
    <text x="355" y="118">schedule new events</text><text x="750" y="170" text-anchor="end">stop when empty</text>
  </g>
</svg>

The state is piecewise constant. If nothing is scheduled for the next hour, the clock moves an hour
in one step. Cost is proportional to events and handler work, not simulated duration. Event order
comes from timestamps and a tie rule, not an OS scheduler or a network, so a fixed seed, a fixed
tie rule, and no other nondeterministic input give the same run. GoDES uses integer ticks and
leaves the unit to the modeler.

## 2. The pieces

**Clock.** `core.SimTime` is an `int64` of abstract ticks. `Now()` returns it; `ScheduleAt(t, fn)`
is absolute, `ScheduleIn(d, fn)` is relative, and `RunUntil(t)` runs events at or below `t`.
Arithmetic saturates, negative times clamp to zero, and the engine never assigns a unit to a tick.

**Future event list and ties.** The heap is ordered by `(at, seq)`, where `seq` is scheduling
order. At each step the scheduler collects all events at the earliest time and asks a
`FrontierPolicy` which one runs first. `core.FIFOPolicy` compares `(ComponentID, TaskID, Seq)`; for
plain callbacks that is insertion order. `core.SeededRandomPolicy` chooses deterministically from
its own `Seed` with a private PCG stream.

**Events and handlers.** A handler is `core.Event`, `func(*core.Simulation)`. `ScheduleAtEx` and
`ScheduleInEx` add `ScheduleOptions` (task ID, kind, component ID, name). `Cancel(handle)` skips an
event only before it is popped. `Step()` runs one event, `Run()` drains the queue, `RunUntil(t)`
bounds it, and `Advance(d)` runs to a relative horizon. There is no event cap, so a handler that
reschedules itself at zero delay loops forever. Do not call `Run` or `Step` from a handler.

**Entities and processes.** An entity is any Go value; there is no entity base type. A process is
a coroutine: `process.New(sim, body)` then `Start()`. `Env.Wait(d)`, `WaitUntil(t)`, and `Yield()`
suspend the body by scheduling its continuation; local variables survive, and it is not an OS
goroutine. There is no blocking acquire or external stop, so the body ends when it returns.
`core/task` offers `Timeout`, `Retry`, and `Periodic` with a `Cancel` handle.

**Resources and queues.** `resource.Resource` has a positive capacity and a FIFO waiter queue.
`Acquire(fn)` grants now or queues; `Release()` hands the slot to the oldest waiter;
`AcquireOrTimeout(d, onGrant, onTimeout)` bounds only the queue wait, not work after the grant.
`TryAcquire`, `Used`, `Free`, `Waits`, `Granted`, and `Contention` are available. `Container` and
`Store` are FIFO too; none supports priorities or exposes the `Resource` waiter count.

**Randomness.** A seed selects a pseudorandom sequence; distributions map uniforms to values.
`sim.RNG()` is the root; `sim.Substream(name)` derives a cached stream from the seed and name with
FNV-1a, and `core.NewSubstreamRNG(root, name)` does the same without a simulation. Adding draws to
one named stream leaves others unchanged but shifts that stream's later draws, so keep names
stable. `core/dists` covers the common families; most take a `dists.Source`.

**Stopping rules.** Stop on a fixed time, event count, empty list, or state predicate, fixed before
the run and independent of the quantity being estimated. `core` has `Run`, `RunUntil`, and `Step`,
but no event cap. A bench's `Drive` decides when the workload is done; `Budget` is a wall-clock
guard; `Horizon` is recorded but not enforced.

## 3. Running experiments

**Warm-up.** The start is transient: empty queues, cold caches. Discard a warm-up period, or start
from a representative state; `core` has no automatic warm-up, so run to a time, reset collectors,
then measure. `observe.Monitor`'s baseline windows are not a general facility.

**Run length.** Cover the slowest process and collect enough observations for the tail you report.
A p99 needs enough completions; a rare failure needs enough opportunities. Fix the horizon in
advance; "run until it looks settled" biases the result.

**Replications and seeds.** One run is one sample; replications run the same model with different
seeds. In `core`, make a fresh `Simulation` per seed; same-named streams with the same draw order
give common random numbers. A bench uses `Bench.Seeds` or `-seed` (fallback 42). A bench seed also
draws the world through `World(seed)`, so a seed sweep is not one fixed world unless the world is
pinned.

**Confidence intervals.** `observe.Stats.ConfidenceInterval(alpha)` is a t-based interval for the
mean; `BatchMeans(samples, batches, confidence)` handles autocorrelated samples; `WilsonInterval`
handles proportions. Nothing aggregates per-run means, chooses batch counts, or corrects for
multiple comparisons. A CI over raw latency assumes an independence a queueing run usually lacks.

**Output measures.** Throughput is completions divided by simulated time; latency is completion
minus creation, reported as percentiles as well as a mean; utilization is time-average busy
capacity divided by capacity; queue length is time-average waiters, not the count when an event
fires. `observe.Stats` gives mean, sample SD, min, max, CI, and percentile (only with
`KeepValues: true`). `Resource.Used` and `Store.Len` are instantaneous, and time-weighted
utilization and queue length are model code.

**Verification and validation.** Verification is "built as intended": invariants, conservation,
edge cases, determinism. Validation is "the right model": comparison with real measurements,
sensitivity, face validity. GoDES tests, `simtest.AssertDeterministic`, and bench `Checks` are
verification; `PASS`/`FAIL`/`NA` are evidence states, `NA` is a recusal, not a pass, and there is
no automatic validation, calibration, or formal proof.

**Common mistakes.**

- Ties: same-time order can change state; choose a policy and test sensitivity.
- Units: `SimTime` has no unit; `NewExponential`'s comment says events/second but the code uses
  `1/rate` in your unit, and `AcquireOrTimeout` names `timeoutMs` but schedules ticks.
- Real-time dependencies: `time.Now`, `time.Sleep`, goroutines, sockets, global `math/rand`, map
  iteration. A bench covers timers and scheduling; a socket is simulated only through `net/seam`,
  and an external process is not.
- Sampling a queue only at event times overweights busy periods; integrate over time.
- Use named substreams rather than one root stream, and repeat instead of reporting one seed.

## 4. How GoDES covers it

| DES idea | `core` | bench |
|---|---|---|
| clock | `SimTime`, `Now`, `ScheduleAt`/`ScheduleIn`, `Step`, `Run`, `RunUntil` | `testing/synctest`: virtual `time` jumps to the next timer when every goroutine is durably blocked |
| event order | heap keyed by `(at, seq)`; `FrontierPolicy`; `FIFOPolicy` key `(ComponentID, TaskID, Seq)`; `SeededRandomPolicy` | runtime overlay orders goroutines that become runnable together by `(actor, site, ordinal)` from the seed |
| handler | `core.Event func(*Simulation)`; `ScheduleAtEx` metadata; `Cancel` | your service code, run through `Build`, `Drive`, `Checks`, `Details`, `Stop` |
| process | `process.New`, `Start`, `Env.Wait`/`WaitUntil`/`Yield` | real goroutines inside the bubble |
| resource and queue | `resource.Resource`, `Container`, `Store`; `Acquire`, `AcquireOrTimeout`, `Release` | your service's own queues; GoDES does not replace them |
| request | `request.Request` lifecycle, attempts, latency | your request path, reported through `Samples` or `Details` |
| task | `task.Manager`: `Timeout`, `Retry`, `Periodic`, `Cancel` | timers in the bubble; `time.After` and `time.Sleep` are virtual |
| component | `component.Registry`, `Add`, `Dispatch` | `runner.Bench` fields and the runner's lifecycle |
| randomness | `sim.RNG`, `sim.Substream(name)`, `core.NewSubstreamRNG`, `dists` | `World(seed)` with named substreams; overlay decisions use the seed |
| replication | a fresh `Simulation` per seed | `Bench.Seeds`, `-seed`; one seed draws one world |
| output | `observe.Stats`, `BatchMeans`, `WilsonInterval`, resource counters | `Checks`, `Samples` to `Series`, `record.json` |
| stopping | empty queue, `RunUntil`, or your predicate | `Drive`; required wall-clock `Budget`; `Horizon` is recorded, not enforced |

On the bench path, `synctest.Test` puts the service in a bubble. Its clock starts at midnight UTC on
2000-01-01 and advances only when every goroutine is durably blocked, so a long timeout costs no
wall time. `synctest` does not choose which runnable goroutine goes first; the runtime overlay does,
as a pure function of seed, spawn path, decision site, and visit count. `go tool godes bench` adds
the overlay, sets `GOMAXPROCS=1` and `GODEBUG=asyncpreemptoff=1`, and runs the bench's `TestBench`,
which calls `runner.Run`. With
`-record`, each run writes `record.json` under `<root>/<bench>/<exp>/<stamp>-s<seed>/`; without it,
nothing is written. [How GoDES works](how-it-works.md) covers the lifecycle; the
[CLI reference](../reference/cli.md) lists flags and variables.

## 5. A compiled example

The program uses only `core`. It schedules three events out of order, two at the same time, and
compares two named substreams. The scratch-module setup is in [Model a service](../get-started/model.md)
(replace `core` and `simtest` with the checkout); `NewSimulation`'s error is always nil here, so
the example discards it.

```go
package main

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
)

func arrivals(noise int) []uint64 {
	sim, _ := core.NewSimulation(7, core.FIFOPolicy{})
	a, b := sim.Substream("arrivals"), sim.Substream("service")
	var out []uint64
	for i := 0; i < 3; i++ {
		out = append(out, uint64(a.Int64N(1000)))
		for j := 0; j < noise; j++ {
			b.Int64N(1000)
		}
	}
	return out
}

func main() {
	sim, _ := core.NewSimulation(7, core.FIFOPolicy{})
	schedule := func(t core.SimTime, label string) {
		sim.ScheduleAt(t, func(s *core.Simulation) {
			fmt.Println(s.Now(), label)
		})
	}
	schedule(30, "third")
	schedule(10, "first")
	schedule(20, "second")
	schedule(40, "tie 1")
	schedule(40, "tie 2")
	sim.Run()
	a0, a4 := arrivals(0), arrivals(4)
	fmt.Println("arrivals, 0 service draws:", a0)
	fmt.Println("arrivals, 4 service draws:", a4)
	fmt.Println("same arrivals:", fmt.Sprint(a0) == fmt.Sprint(a4))
}
```

Run `go run .`; the output from this checkout is:

```text
t=10 first
t=20 second
t=30 third
t=40 tie 1
t=40 tie 2
arrivals, 0 service draws: [82 46 323]
arrivals, 4 service draws: [82 46 323]
same arrivals: true
```

The first three events were scheduled at 30, 10, and 20 but ran at 10, 20, and 30 because each
handler prints `s.Now()`. The two events at 40 were scheduled in order, and `FIFOPolicy` selected
them in insertion order for plain callbacks; with a component or explicit task ID, the full key
could select the other one.

`arrivals` builds a fresh simulation with the same seed in both calls. The second call draws four
service values per arrival, yet the arrivals are `[82 46 323]` in both cases: a draw in one named
stream did not renumber another. Draw extra values from `arrivals` and its later values move. The
numbers are a fingerprint of this program, not a distribution.

## 6. What GoDES does not do

- **It does not design the experiment for you.** There is no automatic warm-up, run length,
  replication count, or steady-state detector; `observe` has intervals, but you choose the samples.
- **It does not instrument every queue.** `Resource` exposes used slots, waits, grants, and
  contention, not queued waiters; time-averaged queue length and utilization are model code.
- **It has no priorities, preemption, or blocking acquire.** Resource, container, and store queues
  are FIFO; a process waits on time, not on an acquire, and a running handler cannot be interrupted.
  `task` cancellation only skips an event before it is popped.
- **It does not run events in parallel.** One event loop drives the model. Scheduling from several
  goroutines is serialized, but their order is not fixed; do not run two loops or call `Run`/`Step`
  from a handler.
- **It does not validate a model.** Checks, `simtest`, and tests verify implementation and
  repeatability; they do not prove that the model matches a real system.
- **It does not make every service hostable, or reproduce every schedule.** A bench needs a
  `synctest`-compatible Go service, one process, `GOMAXPROCS=1`, no async preemption, and the pinned
  overlay; real sockets, subprocesses, external goroutines, or wall clocks need a seam. The teardown
  tail and wall-clock fields (`at`, `wall_ms`) are not reproduced, and a determinism claim covers
  checks and envelope, not every measurement in `series`.
- **It does not produce production rates.** A simulated result belongs to the model or bench world.

Links for the next step: [Path 1, model a service](../get-started/model.md) and its
[example](../examples/model.md); [Path 2, run a real service](../get-started/bench.md); the
[internals](how-it-works.md) and [architecture](architecture.md); the [limits](limits.md); and the
[CLI reference](../reference/cli.md).
