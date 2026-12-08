---
description: "Path 1: build a discrete-event model of a service (retries against a limited-capacity server) on the GoDES core engine, step by step, and run it with go run ./examples/retry-storm."
---

# Path 1: model a service

A model describes events, processes and resources on a virtual clock. Nothing sleeps and there are
no sockets, so a five-second scenario costs milliseconds and a run is a pure function of its seed.
Use it for a mechanism that fits on a page: arrivals, capacity, queues, timeouts, retries. For your
service's own code, model a sketch and run the real binary with [Path 2](bench.md); a model knows
only what you put in it ([Limits](../learn/limits.md), [DES primer](../learn/des-primer.md)).

The tutorial builds
[`examples/retry-storm/main.go`](https://github.com/lawRathod/GoDES/blob/main/examples/retry-storm/main.go)
in six pieces: a client sends requests to a server with three slots, a 600 ms slowdown makes
service four times slower, attempts time out and retry, and started work keeps every slot busy for
another 400 ms. It ends with 251 requests, 219 ok and 32 failed; [the example
page](../examples/model.md) has the whole program and output. Run it from the checkout root with
`go run ./examples/retry-storm` (Go 1.27.3; [Install and check](install.md)); no scratch module is needed.

## 1. Virtual time and events

From `main`:

```go
	sim, err = core.NewSimulation(seed, core.FIFOPolicy{})
```

`NewSimulation` returns a clock at 0 and an empty event heap. `ScheduleIn(d, fn)` pushes a callback
at `Now()+d`; `RunUntil(5000)` pops events in time order and sets the clock to each one. In
`begin`, the service completion is scheduled the same way: `s.ScheduleIn(serviceMs(s.Now()), ...)`.
Same-tick events run in insertion order under `FIFOPolicy`, so a completion due exactly at a
deadline finds the client gone and is counted as abandoned.

## 2. A process that waits

The arrival generator is the only coroutine. From `main`:

```go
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
```

`process.New(sim, body)` turns a straight-line body into a process. `e.Wait(ms)` suspends it and
schedules the continuation at `Now()+ms`; other events run while it is suspended, so a waiting
process blocks nothing. The loop has the same shape as SimPy's `yield env.timeout(...)`. `Wait`
takes `int64` ticks, so the sample is rounded up with `math.Ceil`.

## 3. A resource

`resource.NewResource(sim, capacity)` is a FIFO semaphore; here it has three slots. From `begin`:

```go
	server.AcquireOrTimeout(attemptTimeout,
		func(s *core.Simulation) { // a slot was granted
			account(s.Now().Int64())
			queued--
			used++
			s.ScheduleIn(serviceMs(s.Now()), func(s *core.Simulation) {
```

`AcquireOrTimeout` grants a slot immediately or queues the callbacks; when the wait reaches the
timeout it removes the waiter and calls the timeout callback, so no service is done. `Release`
frees a slot or hands it to the oldest waiter. A resource is callback-shaped: there is no blocking
acquire that `process.Env` can wait on, so attempts are state machines driven by events.

## 4. Randomness with named substreams

From `main`:

```go
	// One named substream per draw site; neither stream can renumber the other.
	arrivals = dists.NewExponential(1/arrivalMean, 0).WithProvider(
		&dists.RandomFromFunc{Float64: sim.Substream("arrivals").Float64},
		dists.NewDrawSite("arrivals"))
	service = dists.NewLognormal(math.Log(serviceMedian), serviceSigma,
		dists.FuncSource(sim.Substream("service").Float64))
```

The seed is an argument, not a global. `sim.Substream(name)` derives an independent stream from
`(seed, name)` with FNV-1a. Arrivals draw only from `"arrivals"` and service only from `"service"`,
so adding a draw to one cannot renumber the other; a new random detail leaves the arrival schedule
of earlier runs alone. The exponential needs a provider to reach a named substream, and the
constructor's numeric seed is unused when one is set; `RandomFromFunc` ignores the draw site. The
lognormal takes a `dists.Source` directly.

## 5. Retries and timeouts

Each request gets two attempts. From `begin`:

```go
	// One deadline per attempt, covering both queue wait and service time.
	sim.ScheduleIn(attemptTimeout, func(s *core.Simulation) {
		if !a.done {
			a.done = true
			giveUp(a, s.Now())
		}
	})
```

Service finishing first releases the slot; the deadline firing makes the client give up; a queue
wait that reaches the deadline removes the waiter. From `giveUp`:

```go
	if a.n == maxAttempts {
		failed++
		return
	}
	p.retries++
	retries++
	sim.ScheduleIn(retryBackoff, func(*core.Simulation) {
		begin(a.req, a.n+1, a.created)
	})
```

The completion callback in `begin` is what keeps the server busy: if `a.done` is already set, the
work still holds its slot and is counted as abandoned. The client stopped waiting, the server keeps
working, and the retry adds another attempt to the same queue. `core/task` has `Timeout`, `Retry`
and `Periodic` helpers if you want handles to cancel; `core/request` models a request's lifecycle
as data. This example keeps raw timers so the flow stays visible.

## 6. Measuring

From `main`:

```go
	latency = observe.NewStats(observe.StatsConfig{KeepValues: true})
```

`observe.Stats` collects one latency per successful request. `Percentile` needs the stored values;
without `KeepValues` it panics. Latency starts at request creation, not attempt start, so it can
exceed the 150 ms per-attempt budget. The window table is exact, not sampled; from `account`,
every state change charges the time since the last one:

```go
		p.busy += float64(used) * float64(end-lastMs)
		p.queue += float64(queued) * float64(end-lastMs)
```

`busy%` is slot-ms divided by `capacity × window ms`; `queue` is the time-average number of
waiters; `Contention` is the fraction of acquisitions that had to queue. The window bounds are
constants at the top of the program, and the labels are generated from them.

## The run

```console
$ go run ./examples/retry-storm
window        busy%  queue  timeout  retry  abandoned
    0- 3000     76   0.54        0      0          0
 3000- 3600    100  13.69       50     31          9
 3600- 4000    100   6.23       17      4          8
 4000- 5000     63   0.15        0      0          0

requests=251 ok=219 failed=32 in-flight=0
```

The slowdown ends at 3600 ms, but the 3600–4000 window is still 100% busy: retries and started
work outlive the fault. [The example page](../examples/model.md) reads every column.

## Start your own

To keep the program outside the checkout, make a module and point it at your local GoDES:

```sh
export REPO=$HOME/GoDES        # your checkout
mkdir -p ~/godes-model && cd ~/godes-model
go mod init model
go mod edit -require=github.com/lawRathod/GoDES/core@v0.0.0
go mod edit -require=github.com/lawRathod/GoDES@v0.0.0
go mod edit -replace=github.com/lawRathod/GoDES/core="$REPO/core"
go mod edit -replace=github.com/lawRathod/GoDES="$REPO"
go mod edit -replace=github.com/lawRathod/GoDES/simtest="$REPO/simtest"
```

Copy `examples/retry-storm/main.go` into that directory as `main.go` and run `go run .`; it prints
the same bytes. The `simtest` replace keeps `go mod tidy` working, because `core`'s tests import
it. A scratch module needs both `core` and the root module because `observe` lives in the root
module.

## Model or real service?

| You need to know… | Model with `core` | Host the real service |
|---|---|---|
| whether a retry or timeout policy amplifies a transient | cheap, exact, many seeds | possible, slower to build |
| how your service's goroutines, locks or protocol behave | no | yes, that is the point |
| the shape of a queueing curve before writing code | yes | no |
| the exact behavior of etcd or Temporal | no | yes |

- If the mechanism fits on a page — arrivals, capacity, timeouts, retries, queues — model it and
  repeat it across seeds.
- If the question is about the service's implementation or a real protocol, host it with
  [`spotlight/runner`](bench.md) and read the [example bench](../examples/bench.md). The model is
  a lead, the bench the test; [How GoDES works](../learn/how-it-works.md) covers the shared
  clock, and [Limits](../learn/limits.md) says what a model run does not claim.
