# spotlight/tasqueue

One project under the spotlight: the **real Tasqueue server** — `github.com/kalbhor/tasqueue/v2`,
SQLite-free, with its own in-memory broker and results backend — running inside a
`testing/synctest` bubble, driven by a seed-drawn arrival stream.

The package doc is [`doc.go`](doc.go). This file is the reader's tour: what the bench declares,
how to run it, which arms reproduce which recorded finding, and what it does not claim.

## Layout

```
config.go        Config (the drawn world), Pins (the finding arms), Origin, the sampler
system.go        Build / Offer / Drive / Stop, the observation, the run's identity
workload.go      the handler every arrival runs, and the two pinned variants
checks.go        the ten checks, and the canonical list they must match
observation.go   the per-ID record every check reads, and the wrappers that fill it
bench_test.go    TestBench (drawn arm) + TestBenchFinding (pinned arm)
panic_test.go    the panic arm, as a subprocess
config_test.go   the pin parser, the origin derivation, the deadline-draw guard
checks_test.go   a failing control for every check, and the canonical-list gate
doc.go           the package doc: what this bench is and what it does not claim
```

There is no `configs/` directory, no per-experiment test file and no orchestrating shell script: a
seed draws the world, and a finding's world is a **pin** (§ Arms). One `runner.Run` per arm.

## Running

```sh
# the drawn arm: seed 1, quiet, with the quiet/quiet-again determinism gate
./scripts/bench.sh tasqueue

# another drawn world
./scripts/bench.sh tasqueue -seed 24

# a FINDING arm: every axis fixed by TQ_PINS, in its own experiment directory
TQ_PINS=steps=2,save=0,timeout_ms=0,drain_ms=2000 \
  ./scripts/bench.sh tasqueue -- -run '^TestBenchFinding$'

# the panic arm (a subprocess: the process dies before a check can run)
go test -run '^TestHandlerPanicKillsTheProcess$' ./spotlight/tasqueue/

# what the bench declares, and whether the build honours it
./scripts/bench_check.sh tasqueue --run
```

`TestBenchFinding` **skips when `TQ_PINS` is unset** (and says so): a finding arm is a claim about a
world the caller chose, and an arm that silently ran the drawn world would report a verdict about a
situation it never created. A malformed pin is an error, not a skip.

The pins: `steps=N` (chain length, ≥2), `save=true|false` (the handler persists a result),
`unroutable=N` (the first N arrivals name a task nobody registered), `timeout_ms=N` (the per-attempt
deadline, `0` = none), `drain_ms=N` (the drain bound, for arms that can never quiesce). An unknown or unparsable pin is refused with the list of what
exists — a pin that silently did not apply would make the world's identity a lie. `panic` is
deliberately not a pin: a key that kills the process must not be one typo away from a sweep, so
only `panic_test.go`'s child builds that world.

## The world

`SampleConfig(seed)` draws one named RNG substream per knob, so inserting a knob cannot renumber the
draws after it:

| knob | drawn from | meaning |
|---|---|---|
| `Concurrency` | 1, 3, 5 | workers (`TaskOpts.Concurrency`) |
| `MaxRetries` | 0, 1, 3 | retry cap: a job runs at most `MaxRetries+1` attempts |
| `ServiceMs` | 1, 5, 50 | handler service time per attempt, virtual |
| `TimeoutMs` | 0, 2, 3 | per-attempt deadline; 0 = none |
| `FailPct` | 0, 5 | per-attempt failure rate, coin drawn at handler ENTRY |
| `Jobs` | 20, 50, 100 | arrivals |
| `EveryMs` | 0, 1, 10 | arrival pacing; 0 = burst at t=0 |

`TimeoutMs` is drawn **below** the service times on purpose. It used to be `{0, 100, 500}` against
service `{1, 5, 50}`: the deadline was always later than the sleep, so `WithDeadline` could never
fire and the whole deadline axis was decorative (measured 2026-10-30: no drawn seed expired a
deadline). The drawn values are never *equal* to a service time, because a handler finishing at the
same virtual instant as its deadline is a `select` between two ready channels — a coin flip in the
record. `TestDrawnDeadlineCanFire` guards both halves.

The structural choices are not drawn and not knobs: the broker and the results backend are
Tasqueue's in-memory pair, always — the real library code with nothing standing in behind it. The
consequence is stated in the run line rather than implied: this bench has **no transport plane**
(`net=absent`), because nothing in-process dials.

## The checks

Ten, and the split that matters is between what the bench saw and what the SYSTEM reported —
neither reading can see the other's failure.

| check | reads | owed |
|---|---|---|
| `accounting` | the broker's OWN run-end contents vs the admitted set | always |
| `all_arrivals_placed` | the driver's own count vs the world's declared jobs | always |
| `no_vanished` | admitted jobs in no bucket at all | only at quiescence |
| `no_double_terminal` | the terminal-write SEQUENCE (lazily, after the drain) | always |
| `no_duplicate_completion` | a second success write for one job | always |
| `completed_entered` | a success row against the handler entries counted | always |
| `retry_budget` | observed attempts vs `MaxRetries+1` | always |
| `chain_advances` | every step whose PREDECESSOR SUCCEEDED reaches a terminal row | only on a chain arm |
| `unroutable_task_resolved` | a handlerless job is terminal or still queued | only on an unroutable arm |
| `quiesced` | every job the SERVER ADMITTED reached a terminal row | always |

The two mechanism claims are the README-era rule `expect.engaged` bought with one `if` each: a claim
owed on every run would print PASS on worlds whose mechanism never fired, which is vacuity.
`quiesced` targets what the server ACCEPTED rather than what the driver declared, because a chain whose
first step failed legitimately never spawns a successor — waiting for the declared steps would report a
healthy chain as unfinished (measured at seed 7). `checkNames` in
`checks.go` is the single canonical list — `Checks()` must produce it in order, and
`checks_test.go` compares its control list against it, so a check cannot ship without a failing
control.

`retry_budget` is a **regression guard, not a detector** of an attempt overlapping its own retry:
the overlap keeps the attempt count at `MaxRetries+1` (measured: 4 concurrent executions of one job
at `max_retries=3`), so a count-based check passes while the executions are simultaneous. An earlier
comment in this package claimed the opposite; it was wrong and is withdrawn.

## Arms — reproducing a recorded finding

Each row is one `TestBenchFinding` run, and the pin is the whole difference. The verdicts below were
measured on the overlay (`dstseam`) at seeds 1, 7 and 24, two processes each, 2026-10-30, and the same
reds reproduce on the stock build.

| arm | `TQ_PINS` | claim under test | measured (seeds 1, 7, 24) |
|---|---|---|---|
| drawn | *(none)* | nothing mechanism-specific | `pass:8 na:2`, quiesced |
| chain | `steps=2,save=0,timeout_ms=0,drain_ms=2000` | `chain_advances` | **FAIL** on all three: `owed=100 terminal=0 admitted=100 — 100 step(s) admitted but not terminal`; also `accounting`, `quiesced` |
| chain-saved | `steps=2,save=1,timeout_ms=0` | `chain_advances` | **PASS** on all three: `pass:9 na:1`, every step resolved, quiesced — the converse control |
| unroutable | `unroutable=1,timeout_ms=0,drain_ms=2000` | `unroutable_task_resolved` | **FAIL** on all three: job in NO bucket `(dispatched=true handler_entries=0 queued_at_end=false)`; also `accounting`, `quiesced` |
| overlap | `timeout_ms=2,drain_ms=2000` | none — read the record | `inflight_max=4`, `attempts 4x100`, `success=0 failed=100` at seed 6 (a deadline below the service time) |
| panic | subprocess | process survival | **FAIL by construction**: `exit=2`, stack names `execJob()`; the evidence file is `out/tasqueue/panic/evidence.log` |

The two arms of each pair differ in exactly one pin, so the mechanism — not the shape — carries the
verdict. A `FAIL` here is the finding reproduced, and `go test` exiting non-zero is the correct
signal for a red probe; a red arm coming back green is what a regression would look like.

`timeout_ms=0` is pinned for a reason measured on this bench: the drawn deadline can be shorter than
the service time, and an attempt that never returns `nil` never reaches the mechanism an arm is asking
about. At seed 7 (2 ms deadline, 50 ms handler) every root failed, so the chain arm reported a green
`chain_advances` — a true statement about a world in which no step ever succeeded. An arm that needs a
successful step pins the deadline away rather than hoping the seed draws none.

The red arms cannot quiesce by construction (a stranded step never reaches a terminal row), so
`drain_ms=2000` bounds the wait: the record is read at that point, and `quiesced` FAIL is the second
honest signal that the run never finished.

The overlap row carries **no claim on purpose**, and that is the shape this bench wants more of: the mechanism
is a load-amplification factor (`retries+1` executions of one job in flight at once) that a per-job attempt
counter cannot see, so the harness records the number and the analysis reads it. `Observation.InFlightMax` is
generic — the recorder counts handler entries and exits for any target — and it rides in the envelope beside the
attempt histogram, so the determinism gate covers it. Nothing about Tasqueue is hard-coded to get it.

Not banked yet, and named rather than forgotten: the `GetChain` re-append, the cancelled callback
context, the in-memory results double-ID, the redis `ZRem 1`, the empty group that reports `successful`.

## Findings worth not re-learning

**No shim is needed for the clock.** Tasqueue's default `realClock` is
`time.Now`, and synctest already fakes `time.Now` for every goroutine in the
bubble. The older bubble passed a "virtual" clock that returned `time.Now`;
removing it changes nothing (measured: identical digest and elapsed).

**The digest only sees which IDs are terminal.** With `max_retries: 1` and
`fail_p: 0.1`, retries happen but every job still completes, so *every seed
produces the same digest* — a seed sweep that proves nothing. With
`max_retries: 0` the partition moves and seeds differ. Attempt counts and spawn
events are invisible until the harness records per-ID observations.

**`Server.Start` never returns on the NATS broker.** `process` waits on the work
channel alone — `work, ok := <-w; if !ok { return }`, with no `ctx.Done()` case —
so `Start` returns only if the broker closes that channel. The in-memory broker
does (`defer close(work)`); nats-js returns from `Consume` on `ctx.Done()` without
closing it. The shutdown contract is therefore implicit and nats-js violates it.
The harness bounds the wait and reports `shutdown_hang` instead of hanging.

**A saturated queue wedges the whole server.** `inmembrok.Enqueue` signals
backpressure by blocking (`ch <- msg`, cap 100, no `select` on `ctx`). With one
worker, a failed attempt's `retryJob` re-enqueue blocks on a full queue — and the
only goroutine that could drain it is that same worker. Permanent deadlock. The
stall is the finding, not a config to fix; `insane` is the positive control.

**Blocking is only diagnosable when it is *durable*.** synctest panics with
"all goroutines in bubble are blocked" only when the bubble alone could unblock
it. Measured with identical blocking code: a channel created *inside* the bubble
panics immediately; a channel created *outside* hangs until the test timeout. So
nothing inside the bubble may block on anything reachable from outside — which
is why `Progress` is plain memory and never a channel.

**The wall budget is real time and must be.** A wedged bubble never advances
virtual time, so the run's own virtual bound cannot end it. `Drive` runs a real
timer outside the bubble; on expiry it prints the last snapshot and exits,
because nothing inside a hung bubble can be reached.

**Two submodule quirks the harness absorbs.** Tasqueue's handler type is
unexported, so the harness returns an unnamed func type (only such a type is
assignable). And the in-memory results backend returns leading empty strings
alongside real IDs, so every count filters empties.

**A chain advances only if the previous step saved a result — the code returns
`ErrNotFound` where the docs promise `nil`.** `execJob` reads the previous job's
result with `s.GetResult(ctx, msg.ID)` and returns on any error
(`Tasqueue/server.go:461-463`), but `Meta.PrevJobResult` is documented as *"nil
if the previous job doesn't set the results on JobCtx"*
(`Tasqueue/jobs.go:58-59`). A handler that never calls `JobCtx.Save` is therefore
not a legal chain step after all: the chain stops at step 1, the successor is
never enqueued, and — because the `return` happens before `statusDone` — the step
that *succeeded* is never recorded terminal. It stays `processing` forever, the
terminal partition stays empty, `GetChain` never returns a terminal status, and
the only trace is a server-side log line (`could not execute job error="result
not found"`). `chain-2` + `TestChain` is the red probe; `TestChainSaved` is the
converse control (same chain, handler only additionally `Save`s) and drains. The
fix is to treat `ErrNotFound` from that read as "no result" instead of an error.

**A per-attempt `Timeout` does not serialize attempts: the retry overlaps the
attempt it abandoned.** `execJob` runs the handler on its own goroutine and
returns the moment `jctx` is done (`Tasqueue/server.go:395-411`); it calls
`cancelFunc()` but never joins the handler, and `retryJob` re-enqueues
immediately. A handler that does not poll its context — `time.Sleep`, an
uncontextualized call, CPU work — keeps running while the next attempt starts.
With `concurrency: 1` and `max_retries: 3` and a 2 ms deadline against 100 ms of
service, the bench measures **4 concurrent executions of a single job**. The
retry budget cannot see this (attempts are still `MaxRetries+1`), so the
concurrency is tracked in the workload: `deadline-overlap` + `TestTimeoutOverlap`
emits `attempt_serial` false. The same block also leaks the `context.WithCancel`
child it discards when a deadline is set, since that first `cancelFunc` is
overwritten and never called.

**`GetChain` is a read that mutates the record it returns.** `GetChain`
(`Tasqueue/chains.go:96-129`) starts every call at the stored `c.JobID`, appends
every `Done` job it walks past to `c.PrevJobs`, and writes the mutated
`ChainMessage` back — but it never advances `c.JobID` past the step it advanced
from. So each poll of a running chain re-walks from the root and re-appends it:
`PrevJobs` goes `[step1] → [step1, step1] → [step1, step1, step1]`, and `JobID`
stays on step 1 while step 2 runs. The 1-line fix is `c.JobID = nextJobID` before
the `goto`. `chain-poll` + `TestChainPoll` emits `chain_prev_jobs_unique` false;
the chain itself drains (all 10 jobs terminal), so the run is healthy and the
defect is purely in the read record.

**Every terminal lifecycle callback gets a cancelled context.** `execJob` calls
`cancelFunc()` in the select that receives the attempt's result
(`Tasqueue/server.go:406`, `:412`) and only then invokes `RetryingCB` (`:425`),
`FailedCB` (`:430`) and `SuccessCB` (`:452`) with the same `JobCtx`. Only
`ProcessingCB` (`:396`), which runs before the handler, sees a live context.
`JobCtx` embeds its context and exposes `Save`, so a callback that persists its
result is the documented use — and on `results/redis` that `Save` hands a
cancelled context to go-redis and returns `context.Canceled`. `callbacks` +
`TestCallbackContext` emits `callback_ctx_live` false with the asymmetric detail
(`processing` live, the other three dead).

**A panicking handler kills the whole process.** `execJob` runs the handler with
no `recover` (`Tasqueue/server.go:399-401`), so one bad job takes the worker pool,
the broker consumer and every other in-flight job with it, and the retry policy
never sees an attempt to retry. This is the one probe that cannot emit an
`INVARIANT` line — the process is gone before a check can run — so the signal is
the oracle's `exec FAIL (panic)` and the stack: `panic` + `TestHandlerPanic`.

**A job for an unregistered task is popped and destroyed.** `RegisterTask` puts every task
on `DefaultQueue` unless the task names a queue, and `Consume` subscribes to the queue, not
to a per-task subject — so a worker pops messages for tasks it has no handler for. `process`
then does `s.getHandler(msg.Job.Task)` and, on the error, logs and `continue`s
(`Tasqueue/server.go:354-358`) **before** `statusProcessing`, with no retry, no failure
write and no requeue. The message is already off the broker, so the job is gone: its stored
status stays `queued` forever, it is in neither terminal set, and the client is told work is
queued that will never run. This is the default multi-task deployment shape, not an exotic
one. `unknown-task` + `TestUnknownTask` emits `unknown_task_terminal` false, with the job's
own evidence in the detail (`dispatched=true handler_entries=0 queued_at_end=false`). The
same drop shape applies to a message that fails to decode.

## Not done yet

- **Spawn edges and completion order** are unrecorded, so a chain's own structure (which step
  stalled, in what order) is read through the declared IDs, not through spawn edges. That is enough
  for `chain_advances` and not enough for a fan-out claim.
- **`group`** is the remaining unexercised shape. `GetGroup` is reachable from an experiment, but
  the group-only state is the stored `GroupMessage`, whose known failure modes are minor (an empty
  group reports `successful`). No fake success at the group level has been demonstrated, so no
  detector was written.
- **`restart`** needs a hook: "at t = N, cancel `Start` and rebuild on the same broker and results".
- **Terminal state on a cut.** `no_vanished` needs a quiescent point. Observing the in-transit set
  directly (a counter of messages inside the pipeline) would make it owed at a cut too.
- **A storage dimension.** `results/nats-js` is a stub — `SetSuccess`, `SetFailed`, `GetSuccess` and
  `GetFailed` all return "method not implemented" — so it cannot answer a single question this
  harness asks. Redis results need a `Dialer` pass-through plus a RESP server.
- **Networked backends.** NATS and redis are unreachable from a bubble: only
  `brokers/nats-js.NewWithConn` exposes an injection seam.
- **The drawn overlay arm is the default for the determinism gate.** Under `-stock` the ordering is
  unpinned, so a saturating run's stopping point is not reproducible; the runner says the claim is
  unhonourable rather than gating on it.
