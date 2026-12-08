# spotlight — the bench standard

> **Looking for the thesis experiments?** Start at [`THESIS.md`](THESIS.md): the map from each
> thesis claim to its bench, test and pins. [`../EXPERIMENTS.md`](../EXPERIMENTS.md) has the full
> one-command-per-cell catalogue; [`../REPRODUCTION-REPORT.md`](../REPRODUCTION-REPORT.md) has the
> re-run results.

`spotlight/` hosts real systems inside the simulator: nats, etcd, raft, tasqueue, temporal and
asynq. A dormant cockroach bench shows a system GoDES cannot host. Each is a **declaration plus one experiment**, not a test suite. The executable
contract is `runner.Bench[S]` in [`spotlight/runner/bench.go`](runner/bench.go); if this document and
that struct disagree, the struct wins.

This file is the **standard**, not a status report. A bench's current conformance is what
`make bench-check` prints, plus the two facts it cannot see (a `doc.go` that states its limits, and
checks that have failing controls) — so nothing here goes stale.

```
make bench-list                 # which benches exist, and the tags each arm builds
make bench-check BENCH=raft     # what this bench declares, and whether its build honours it
make bench-build                # does every bench compile in its own mode
```

## 0. What is graded, and what is not

A system under test is allowed to be hostile: it may be real-time only, keep process-global state,
own its scheduler, need a pinned toolchain, or wedge until a fault is applied. **None of that is a
bench defect.** A bench that hosts a badly-behaved system and says so is ideal.

What is graded is whether the bench, under the author's control:

1. **declares** the system's character completely,
2. **honours** every declaration in the build it actually runs,
3. makes each claim **falsifiable** — a check that can fail, a fault that can be shown to fire,
   an identity that can be compared,
4. leaves evidence a reader can **attribute** to a mechanism, and
5. states in its own doc what it promises and what it does not.

So the failure mode this standard exists to catch is not "the target misbehaved". It is "the bench
knew something about the target and did not write it down, or wrote it down and the build ignored
it". The second is worse, because the row still prints green.

## Part I — the eight dimensions the bench owns

### D1 Complete

**Met when:** every `runner.Bench` field is either set, or deliberately nil with the reason stated in
the bench's own doc or a one-line comment.

Required (the runner refuses without them): `Budget`, `Build`, `Drive`. Every bench here also sets
`Name`, `Seeds`, `Checks`, `Stop`, `Describe`, `World`, `Details`.

**Why:** every unset field is a default the runner substituted for a decision the author should have
made — and the defaults are conservative, so an unset field is a claim the bench silently did not
make. `Exp` empty is correct only when the experiment *is* the arm.

### D2 Honest

**Met when:** a declaration never exceeds what the build can honour.

| declaration | honoured only if |
|---|---|
| `RequiresNet` | the quiet arm carries `dstnet`/`dstseam`, and the target really crosses sockets through the seam — an inert seam reports transport faults as "declared, never reached" |
| `Determinism` | the arm carries the **full** overlay (`dstseam`); on `dstnet` the gate is skipped and the row still reads green |
| (clock) | not a declaration: there is no `RealTime` field. A bench that cannot close a bubble is disqualified, not downgraded — see the bubble requisite |
| `OneBubblePerProcess` | the pair and the gate come from joining two runs on `(bench, seed)`, as `go tool godes bench` runs them |
| `Faults` | the fault arm's tags include `dstfault` |

**Why:** D2 is the only dimension whose failure produces a *wrong* green.

### D3 Legal and reachable world

**Met when:** the config space is legal by construction, and every mechanism a check depends on is
reachable at the run's own size.

- `World(seed)` is a pure function of the seed, so a cell that never came up is still a row and the
  space can be enumerated (`DSTWORLDS`).
- A value is **derived** rather than drawn independently when a combination would be invalid. raft
  derives `LeaseMs ≤ HeartbeatMs` and clips `CommitMs` against `ElectionMs` because raft refuses
  the invalid order; a space whose cells fail bring-up for reasons that are not the system's is a
  broken space, not a finding.
- Every declared mechanism is reachable: raft derives its snapshot threshold from the command count,
  because a threshold above the workload means the snapshot path is never taken and its one
  invariant can only ever recuse. nats recorded the same trap with a sync timer sitting minutes
  above a scenario measured in milliseconds.

### D4 Attributable

**Met when:** the evidence can be assigned to a mechanism rather than to "something happened".

- armed vs control distinguishes the fault from the workload, and the run line reports
  `faults/transport/machine` as `declared/reached/fired` per plane;
- a quiet cell cannot produce a fault claim, and an armed cell in which the mechanism never fired
  says so instead of passing;
- one generic experiment judges any config, branching on whether the world was *supposed* to make
  progress. One test per finding is the anti-pattern.

### D5 Falsifiable checks

**Met when:**

1. a check **recuses** (`NA`) when its evidence is absent rather than reporting `ok` — raft on a
   one-node seed reads `pass:5 na:4`, and the four recusals are the point;
2. every check has a **failing control** in the bench's `checks_test.go`: a world in which it must
   fire. A check that has only ever returned `ok` is not yet a check;
3. the `Detail` is actionable — what was observed, and what a reader would need to chase.

### D6 Reproducible

**Met when:** the bench's own code is deterministic, and its identity is stable.

- the `coding-guideline` audit applies to the bench as much as to core: no wall clock, no map
  iteration, no `select`, no goroutines or sync primitives, saturating `SimTime` arithmetic, timers
  from the simulation's clock;
- `Envelope` holds only what the bench promises — nothing from the clock, nothing from
  `Env.RunDir`, nothing the system may vary on an honest repeat. raft had to drop leader identity
  (calm repeats legitimately elect different leaders, and the first version of that gate flapped on
  first use); nats had to declare delivery order insignificant before its digest could gate;
- where `Determinism` is claimed, the second arm must produce identical evidence — the gate is a
  gate, not an axis.

An empty `Envelope` is legal and is a weaker gate: the fingerprint covers only the check names and states, so two runs that broke the same check
differently look identical.

### D7 Observable

**Met when:** the record surfaces carry the bench's own measurements, and the regime channel is fed
from state that already exists.

The row has **two tiers**, and where a measurement lives decides who can read it:

| tier | what it is | who reads it |
|---|---|---|
| **common** | identity, world, checks, faults, `network`, and `series` — the same shape in every bench | any generic reader: `scripts/corpus.py`, a dashboard, a figure. It never opens a bench's `Details` |
| **bench** | `Details`, plus any sidecar a bench writes into `Env.RunDir` | a human, or that bench's own script — never a generic reader |
| **the bridge** | the bench declares `Samples` + `Units`; the runner transposes them into the row's `series` | both |

The rule that draws the line: **if a number should ever appear in a table or a plot, it is a sample.**
Everything else is `Details`. A bench does not have to write a viewer or a parser to be readable — it
has to put the plot-shaped numbers in the tier the runner already writes.

| surface | met when |
|---|---|
| `Samples` | reads points the run already visits — never a new timer, never a new goroutine (the rule applied to state); the same slice feeds the state and the row's `series` |
| `Units` | every measure `Samples` reports has a unit — `count`, `count/ms`, `ms`, `bytes`, `%`, `ratio`, or `0/1` for an indicator. Empty means **undeclared**, which is not dimensionless and not a bare count |
| `series` (written by the runner, `schema_version: 1`) | one entry per sampled measure, every point carrying `at_ms`; no implicit grid, no invented zero for an absent measure |
| `Phases` | the named intervals a reader aligns two runs on. The runner derives the armed fault windows itself; a bench adds its own (`Bench.Phases`) when its episode is not a fault window — a workload window, the instant a worker died, a recovery release. Without them a cross-cell chart can only use `at_ms`, which no two cells share |
| `Details` | the bench's own observation, not a restatement of the verdicts — and nothing a generic reader would need to plot |
| `Deadlines` | the **effective** timeouts, so a sweep can aim at thresholds; a raw config `0` is not a deadline |
| `Tolerance` | set whenever the scalar's unit *is* the event: raft's `leaders` moves by exactly 1, and the runner's one-unit default band swallowed the finding until the bench declared its own |
| `PushWindow` | set when the push is not a fault window (a workload phase, a restart) |
| `Monitor` | the system's own detector, where one exists |

Nil `Samples` is honest only when the system has no state worth a baseline; an unfed channel is not
a quiet one. A bench that samples but declares no `Units` is the inverse and just as bad: it writes a
series nobody can label, and `make bench-check` warns for it.

### D8 Documented and hygienic

**Met when:**

- the bench has a `doc.go` stating the determinism it actually offers (bit-exact vs envelope, and
  why), which mechanism each recorded finding is attributed to, how to run it (`go tool godes bench`, not a
  bare `go test`, and why), and **what it does not claim**;
- it runs with `go tool godes bench <dir>`; a row in the `cmd/godes` table (one table; no second copy)
  is needed only when it requires other build tags or a pinned toolchain;
- it has its own `go.mod` only if it needs its own dependency tree, and **no `replace` to a local
  fork unless the bench sets the seam that fork adds** — a seam nothing sets is dead weight, and a
  fork behind it is pure cost (this is why the raft fork was removed);
- `make bench-check` reports no `FAIL`, and ideally no `warn`.

## Part II — facts about the target, which are declared and never graded

These are the system's, not the author's. The bench must **state** them; stating them well is what
makes a bench with a hostile target ideal.

| target fact | how the bench states it | seen in |
|---|---|---|
| cannot be hosted in a bubble | it **skips** with the reason, and the standard disqualifies it until it can (there is no real-time mode to hide in) | cockroach (dormant) |
| refuses a simulated socket at accept, so the bench patches the target | a one-hunk patch under the bench's own `patch/`, applied by `apply.sh`, pinned by a test, refused by `go tool godes bench` when missing | etcd |
| process-global state that adopts the first bubble | `OneBubblePerProcess: true`; pair joined across runs | nats |
| the transport pump needs virtual time to drain | `Settle` | temporal |
| scheduler is the system's own, so only envelope determinism is available | a `doc.go` that says so | raft, nats |
| only a pinned toolchain can build it | the `toolchain` column in the `cmd/godes` table | cockroach (dormant) |
| the target wedges under a fault | a budget abort that names the run, and a recorded finding | all faulted benches |

## Part III — how to compare a bench with the standard

Grade each dimension `met` / `partial` / `not met`, and record **which** evidence says so:

| dimension | evidence |
|---|---|
| D1 | `make bench-check`: the `runner`/`world`/`planes`/`record` lines |
| D2 | `make bench-check`: `vet quiet`, `vet fault`, `net seam`, `determinism`, `faults` |
| D3 | `World` set (space enumerable); the config derives rather than draws; no bring-up failure in a quiet sweep |
| D4 | `make bench-check BENCH=x ARGS="--run -faults <profile>"`: the `faults/transport/machine` counts |
| D5 | `checks_test.go` exists; a `NA` appears honestly in a cell where that evidence is absent |
| D6 | `Envelope` set; `arm=quiet` and `arm=quiet-again` agree |
| D7 | `Samples`, `Units`, `Tolerance`, `Deadlines`, `Details` set (or nil with a reason); a `REGIME` line that is fed; and in a recorded row, `schema_version` ≥ 1 with one `series` entry per sampled measure |
| D8 | `doc.go` exists and names its limits; `make bench-check` shows no `FAIL`/`warn` |

A bench is **ideal** when every dimension is met, or is deliberately and visibly not applicable.
Partial credit is a real state: a bench that cannot claim `Determinism` because of a real-time
target is ideal on D2 while a bench that claims it on the wrong arm is not.

## Anti-patterns, each one observed here

| anti-pattern | what it costs |
|---|---|
| a bench with its own lifecycle, bubble or timer | drifts from the runner; two clocks in one run |
| `Determinism` on a `dstnet` arm | the gate is skipped and the row still prints green |
| a seam installed over a system with no sockets | transport faults read "declared, never reached" |
| a fork whose seam no config sets | a local module to maintain, buying nothing |
| a check with no failing control | it can only ever return `ok` |
| a fault arm that was never compiled | compiles identically to a correct one; only the faulted cell finds out |
| a threshold or timeout above the run's own size | the mechanism under test is never reached and its invariant recuses forever |
| per-finding tests instead of one generic experiment | the bench grows a test per discovery and stops being config-driven |
| a `doc.go` that still describes a seam that was removed | the next reader maintains a fork for a reason that no longer exists |
| a measurement that lives only in `Details` | no generic reader can plot it, so every bench needs its own script again — which is what `scripts/corpus.py` exists to end |
| a series with no `at_ms`, or an implicit grid (`values[int(at/1000)]`) | only the Go source knows what the x-axis is; nothing outside it can plot the run |
| a measure written without a declared unit | a reader cannot tell ms from µs, and the axis is labelled with nothing |
| a check script that scans for a field the runner deleted | it reports an "unset declaration" nobody can make, and infers a fact (`clock virtual`) about a bench that skips |
| a target patch nothing compiles (the module's `replace` is missing) | the patch is in the tree, `vet` is clean, and the binary still does what the patch was supposed to change |
| a bench's acceptance test pinning the target's REFUSAL as a law of nature | a fixable limit gets frozen into a test, and the bench reads conformant while it cannot run |
| `FAIL run` with an empty detail because the message's prefix changed | the one line that would name the cause is the line that is dropped |

## The bubble requisite

**A bench runs in a `synctest` bubble. There is no real-time mode, and none may be declared** —
`runner.Bench` has no such field. The bubble gives virtual time and quiescence, and the runtime overlay pins which runnable
goroutine goes next; together they make a cell reproducible; a bench that cannot close a bubble (a target that keeps background
goroutines parked, e.g. Temporal's internal frontend clients) is **disqualified until it can**,
and it skips with that reason rather than measuring the machine clock and reporting it as the system.
Today: raft, nats, tasqueue, asynq, temporal and etcd comply. The dormant cockroach bench skips
(it keeps goroutines parked that teardown cannot reach). etcd complied on 2026-10-29, once its listener wrappers
would serve a simulated connection and mutex waits counted as idle inside a bubble.
