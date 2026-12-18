---
title: "CLI and environment reference"
linkTitle: "CLI and environment"
description: "Reference for the go tool godes command, its subcommands and flags, the launch environment, fault profiles and sites, the record.json fields, the run line and timeline.ndjson."
type: docs
weight: 1
---

This page is the lookup table for `go tool godes`, the environment the runner reads, the fault
vocabulary, and the record. The source of truth is the CLI in `cmd/godes` and the runner in
`runner/`; where this page and the code disagree, the code wins.

`godes` is a tool of the GoDES module, so `go tool godes` works from anywhere inside the checkout,
or from a module that has `tool github.com/lawRathod/GoDES/cmd/godes` in its `go.mod`.

## 1. Commands

### 1.1 Synopsis

| Command | What it does |
|---|---|
| `godes bench list [--json]` | List the registered benches. `--json` emits the `benchSpec` array. |
| `godes bench run <bench\|dir> [flags] [-- go-test-flags]` | Run one bench, or one cell of it. |
| `godes bench <bench\|dir> [flags]` | Shorthand for `bench run`. |
| `godes bench check <bench\|dir> [--run] [-faults PROFILE] [-- go-test-flags]` | Inspect the declaration, build both arms, and with `--run` run one 60 s cell. |
| `godes bench build [<bench\|dir>] [--full]` | Vet (or with `--full` compile) the bench modules or one bench's two arms. |
| `godes bench determinism <bench\|dir> [-n N] [-seeds LIST] [-run REGEX] [-faults PROFILE] [-budget DUR] [-record DIR]` | Run the same cell in N processes per seed and compare record digests, `SEAMTRACE` streams and `timeline.ndjson` bytes. |
| `godes test <package> [flags] [go test flags]` | Run ordinary `godes.Run` tests with the overlay, tags, one P and a generated `-modfile`. |
| `godes view <record.json\|run dir\|sweep root> [-control <record.json>] [-o out.html] [-axis NAME]` | Write a self-contained run page or sweep atlas. |
| `godes replay <record.json>` | Rerun the exact world one record describes and verify it. |
| `godes shrink <record.json> [-o DIR] [-max-runs N] [-v]` | Reduce a failing armed record's fault schedule. |
| `godes record check [<root>] [--strict]` | Validate every `record.json` under a root. |
| `godes sweep -spec FILE \| -bench B[,B] -seeds RANGE -record ROOT [flags]` | Run a declared sweep. |
| `godes overlay gen [-goroot DIR]` | Regenerate the runtime overlay from a GOROOT. |
| `godes overlay verify` | Regenerate the patch and compare it with the tracked file. |
| `godes xsys copy -version V [-dir DIR] [-check]` | Rebuild or check the tracked `third_party/x-sys` copy. |
| `godes profiles [flags]` | Print every fault profile and its dose. |
| `godes calibrate [-record DIR] [-trials N]` | Measure the CPU ledger's rates on this machine. |
| `godes docs [make-args]` | Run `make docs` from the checkout root (serve the site). |

`godes` with no arguments, or with an unknown command, prints the usage to stderr and exits 2.
`godes help`, `-h` and `--help` print it to stdout and exit 0.

### 1.2 Targets and the checkout

The first argument after `bench run` (or `bench`) is classified in this order:

1. A registered bench name wins, even if a directory of the same name exists.
2. A path that starts with `./`, `../` or `/`, or that names an existing directory, is a package
   directory.
3. Anything else fails with `bench run: unknown bench "..." (try godes bench list, or pass a
   directory such as ./mybench)`.

A path target runs `go test` inside that directory with package `.`. A registered bench whose
directory has its own `go.mod` runs from that directory with package `./...`; otherwise it runs from
the checkout root.

The GoDES checkout that supplies the overlay and the x/sys copy is found in this order:

1. `$GODES_ROOT`, which must be an existing directory.
2. The nearest directory above the current one that holds both `go.mod` and `runner/`.
3. For a path target, `go list -m -f '{{.Dir}}' github.com/lawRathod/GoDES` in the target
   directory; the module must resolve to a checkout (a module-cache path with `@` is refused).

A relative `-pinfile` or `-record` resolves against the current directory for a path target and
against the checkout root for a registered name.

### 1.3 `bench run` flags

| Flag | Value | What it does |
|---|---|---|
| `-seed N` | positive integer | Sets `DSTSEED=N`: one world, replacing the bench's seed list. |
| `-faults PROFILE` | profile name, optionally `@N` | Sets `DSTFAULTS`. A value that is not `""`, `0`, `off`, `false`, `no`, `none` or `quiet` selects the fault build tags. |
| `-sched POLICY` | `fifo`, `seeded`, `lifo`, `priority`, `randprio:K`, `pct:d` | Sets `DSTSCHED`. |
| `-pct-steps N` | positive integer | Sets `DSTPCTSTEPS`, pct:d's k-step budget. Required with `pct:d`; refused otherwise. |
| `-budget DUR` | Go duration | Sets `DSTBUDGET`, the wall-clock limit for one run. |
| `-pin K=V` | repeatable | Sets `DSTPIN`. A later pin for the same knob wins. |
| `-pinfile FILE` | repeatable | Sets `DSTPINFILE`. A missing file exits 6. |
| `-pins` | flag | Sets `DSTPINS=1`: print the bench's pinnable knobs and return. |
| `-arms` | flag | Sets `DSTARMS=1`: print the arm names the profile would run and return. |
| `-record DIR` | directory | Sets `DST_RECORD` (plus tags and overlay digest). One row per arm per seed. |
| `-strict` | flag | Sets `DSTSTRICT=1`: a raw syscall the seam did not virtualise fails the run. |
| `-cover PKG` | package pattern | Adds a coverage arm under `out/cov` (registered name) or the current directory. |
| `--` | separator | Everything after it goes to `go test`. |
| `-h`, `--help` | flag | Print the usage. |

The default test selection is `-run ^TestBench$ -count=1 -v`. A `-run` after `--` overrides it.
`-timeout` is normalised to a fixed-width spelling because its argv width is part of the launch
layout replay reproduces.

`-pin` and `-pinfile` reach only benches whose world runs through `runner.ApplyPins`. Temporal has
its own `TEMPORAL_PINS` parser, so neither flag reaches it.

### 1.4 `godes test`

```text
godes test <package> [godes flags] [go test flags]
```

| Flag | Value | What it does |
|---|---|---|
| `-seed N` | positive integer | Runs one seed (`DSTSEED`). |
| `-faults PROFILE` | profile name | Sets `DSTFAULTS`. |
| `-sched POLICY` | policy | Sets `DSTSCHED`. |
| `-pct-steps N` | positive integer | Sets `DSTPCTSTEPS`. |
| `-budget DUR` | Go duration | Sets `DSTBUDGET`, the wall-clock budget for one seed. |
| `-record DIR` | directory | Writes `record.json`, `trace.events` and `timeline.ndjson` under DIR. |

Everything else is passed to `go test`. `-overlay`, `-modfile` and `-mod` are refused because
`godes test` supplies them. The command must run from inside the module under test.

A module needs GoDES as a requirement (a local `replace` is fine) and

```text
tool github.com/lawRathod/GoDES/cmd/godes
```

in its `go.mod`. `godes test` copies the module's `go.mod` and `go.sum` to a generated
`.godes-*.mod`, adds `replace golang.org/x/sys => <checkout>/third_party/x-sys`, and removes both
when it exits. It never writes the module's files.

A failing seed prints `go tool godes replay <record.json>`. The record lives in a temporary
directory so the replay command works immediately.

### 1.5 `view`, `replay`, `shrink`

`godes view` writes one self-contained HTML page:

| Flag | Meaning |
|---|---|
| `-control PATH` | Draw another run faintly underneath. Only for one run. |
| `-o PATH` | Output file. Default `view.html` beside the record; `atlas.html` for a sweep root. |
| `-axis NAME` | Atlas only: lay out this world key, pin name, `profile` or `faults`. |

A single run page shows per-node swimlanes, CPU and transport, `runnable`, `blocked` by wait reason,
timers, fsyncs, fault/crash/pause shading, the record series and the story panel. A phase portrait
appears when the record has `offered` and `goodput`.

`godes replay` takes exactly one `record.json`, reruns its command once in a fresh process, and
compares the fingerprint and trace digest. It refuses a different toolchain, overlay, x/sys version,
commit or dirty tree before the bubble, and a different binary hash, launch digest or build tag by
name from the rerun's record. A record with no `inputs` block is refused as "predates replay".

`godes shrink` takes one failing armed record:

| Flag | Meaning |
|---|---|
| `-o DIR` | Output directory. Default `<record dir>/shrunk`. |
| `-max-runs N` | Candidate rerun budget. Default 100. |
| `-v` | Report every rejected candidate, not only accepted steps. |

It writes the accepted candidate's own record and `shrink.json`, and `godes replay` reruns the
result. A schedule cannot shrink to zero faults.

### 1.6 `sweep` and `record check`

```text
godes sweep -spec FILE | -bench B[,B] -seeds RANGE -record ROOT [flags]
```

| Flag | Meaning |
|---|---|
| `-spec FILE` | Read the sweep declaration from FILE. |
| `-bench B[,B]` | Registered name(s) or package directories. |
| `-profiles P[,P]` | Fault profiles. `quiet` is added when a fault is named. |
| `-policies P[,P]` | Scheduler policies. Default `fifo`. |
| `-pct-steps N` | pct:d's k-step budget; a spec may state `pct_steps` instead. |
| `-pin K=V` | Force a world knob; repeatable, later wins. |
| `-pinfile FILE` | A named world; repeatable. |
| `-env K=V` | Environment for every cell; repeatable. |
| `-record ROOT` | Record root. |
| `-budget DUR` | Per-run wall budget. |
| `-cell-timeout DUR` | Kill a cell after this wall time. Default 15m. |
| `-run REGEX` | `go test -run` selection. Default `^TestBench$`. |

The spec schema is in [Benchmarks and experiments](../guides/benchmarks-and-experiments.md#the-sweep-spec).

`godes record check [<root>] [--strict]` validates every row under `root` (default `out`). A usable
row needs checks, a fingerprint, and series or an explicit `"samples": "n/a: <reason>"`, and a unit
per series measure. Budget-aborted rows are counted separately; transcript and sweep-driver rows
are known debt, and `--strict` makes any remaining debt exit 2.

### 1.7 `bench check`, `bench build`, `bench determinism`

`bench check` inspects the `runner.Bench` fields, builds the quiet and fault arms, checks the
seam/determinism claims against the build tags, validates existing records under `out/<bench>`, and
with `--run` runs one 60 s cell. It prints `ok`, `warn` or `FAIL` per check.

`bench build` vets the bench modules (or one bench's two arms); `--full` compiles the test binary
instead. `bench determinism` reruns a cell in N separate processes for each seed and compares the
canonical record digest (every field except `runner.VolatileRecordFields`), the `SEAMTRACE`
`events`/`hash` lines and `timeline.ndjson` bytes.

### 1.8 `overlay`, `xsys`, `profiles`, `calibrate`, `docs`

| Command | What it does |
|---|---|
| `godes overlay gen [-goroot DIR]` | Run `mkpatch.py` against GOROOT (default `go env GOROOT`) and write `runtime_overlay/patch/overlay.json`. |
| `godes overlay verify` | Regenerate the patch and compare it with the tracked `goroot-<version>.patch`; fail on any difference. |
| `godes xsys copy -version V [-dir DIR] [-check]` | Rebuild or check the tracked x/sys copy from the module cache or proxy. A new version must already be a bench requirement so its `go.sum` entry exists. |
| `godes profiles` | Print every profile and its dose, in the same order as the profile table below. |
| `godes calibrate [-record DIR] [-trials N]` | Measure syscall, byte and message rates, fit dispatch to an etcd seed-1 run, and print the constants for `internal/seam/cpu.go`. |
| `godes docs` | Run `make docs` from the checkout (Hugo + Hextra dev server). |

### 1.9 Exit codes and messages

| Code | Meaning |
|---|---|
| `0` | Success. A check `FAIL` in a *quiet* arm fails the Go test and exits 1; a `FAIL` in an armed arm is recorded as the finding and does not fail the test by itself. |
| `1` | A run, check, validation or replay failure. |
| `2` | Usage error, or a value the command refuses (for example `pct:d` without `-pct-steps`). |
| `6` | A `-pinfile` does not exist. |
| child's code | A `go test`, `make` or `python3` child exited non-zero; the CLI returns that code. |

Messages worth recognising:

| Message | Cause |
|---|---|
| `bench: unknown bench "x"` | Not a registered name and not a path. |
| `bench run: scheduler policy pct:2 needs -pct-steps N` | pct:d never guesses `k`. |
| `bench run: -pct-steps is only valid with a pct:d scheduler policy` | `-pct-steps` with another policy. |
| `replay: the record cannot be reproduced from this checkout: - toolchain: ...` | Build identity differs; the diff names each value. |
| `replay: ... predates replay inputs` | The record has no `inputs` block. |
| `shrink: ... has no FAIL check` | Only a failing armed record can shrink. |
| `record check: N row(s) are not usable` | At least one row is missing checks, a fingerprint, series or a samples note. |
| `overlay is stale: ...` | The overlay was generated for another toolchain. |
| `xsys: ...` | A bench module requires an x/sys version other than the tracked one, or the copy is not pristine. |

## 2. The launch environment

`godes bench` and `godes test` start the test binary from a closed environment. The child receives:

- a fixed `PATH`;
- the launch-shaping names (`GOTOOLCHAIN`, `GOMAXPROCS`, `GODEBUG`, `GOWORK`, `HOME`, `TMPDIR`,
  `GOCACHE`, `GOMODCACHE`, `GOROOT`, `GOPATH`, and the like);
- the names the bench declared in `Bench.Env`, or the names a one-shot `GODES_ENV_PROBE` run reported
  for `Options.Env`;
- the runner-owned `DST_*` names, including `DSTSEED`, `DSTFAULTS`, `DSTSCHED`, `DSTBUDGET`,
  `DSTPIN`, `DSTFAULTS_RESOLVED` and `DST_RECORD`.

`TERM`, `SSH_*`, `LANG`, `PWD` and an unrecognised `GODES_RUN_*` are not inherited. Two shells with
different unrelated variables therefore start the same pre-bubble heap.

The CLI supplies:

| Variable | Value |
|---|---|
| `GOMAXPROCS` | `1` |
| `GODEBUG` | `asyncpreemptoff=1` |
| `GOMEMLIMIT` | `godes bench` supplies the caller's value, else `2GiB`; `godes test` does not set it. |
| `GOTOOLCHAIN` | the caller's value, else `local` |
| `GOWORK` | `off` |

### 2.1 Runner selectors

| Variable | Meaning |
|---|---|
| `DSTSEED` | The one run seed. Positive decimal; `0` and empty mean "not set". A non-number or a value above `math.MaxInt64` panics. |
| `DSTFAULTS` | A profile name, optionally `@N` to arm only fault index `N`. `1`, `on`, `true`, `yes` mean `adversarial`; `0`, `off`, `false`, `no`, `none`, `quiet` mean quiet. A comma is part of one name, not a list. |
| `DSTSCHED` | A scheduler policy (`fifo`, `seeded`, `lifo`, `priority`, `randprio:K`, `pct:d`). |
| `DSTPCTSTEPS` | pct:d's k-step budget. |
| `DSTBUDGET` | Wall-clock limit for one run; a Go duration. |
| `DSTPIN` | Comma-separated `name=value` pins. A duplicate name, missing `=`, empty name or empty value is refused. |
| `DSTPINFILE` | Comma-separated pin files, applied in order. One `name=value` per line, `#` comments. |
| `DSTPINS` | Any non-empty value turns the bench into a listing of its pinnable knobs and returns. |
| `DSTARMS` | Any non-empty value prints the arm names the profile would run and returns. |
| `DSTWORLDS` | `1`, `1,7,42`, `1-64` or a mix: print each seed's world as `WORLD <bench>@seed<N> <json>` and return. |
| `DSTDOSE` | Multiply every armed magnitude. A positive finite float; 1 is the profile as declared. |
| `DSTANCHOR` | Exactly `drive`: anchor every armed, anchorable window to the runner's drive mark. |
| `DSTRATE` | Replace the rate of every armed fault that carries one. Integer permille 1..1000. |
| `DSTWINDOW` | Replace the window of every armed fault that carries one: `start,end` in ms, `end == 0` open-ended. |
| `DSTSTRICT` | Any non-empty value: a raw syscall the seam did not virtualise fails the run. |
| `DST_RECORD` | Record root. Unset writes nothing. |
| `DST_RECORD_TAGS`, `DST_RECORD_OVERLAY` | Build tags and overlay digest stamped into the row; `godes` sets them with `-record`. |
| `DSTFAULTS_RESOLVED` | A resolved schedule JSON, used by `godes shrink` and replay of a shrunk record. |

### 2.2 Declared environment

A bench or test that reads the host environment must go through `runner.Getenv`/`godes.Getenv` and
declare the name in `Bench.Env`/`Options.Env`. The runner captures the value outside the bubble,
records it in `inputs.env`, and refuses a set variable that was not declared. An undeclared read
inside the bubble fails the run instead of seeing the node's empty environment.

`GODES_EXPERIMENT`, `DSTWINDOW` and the `DST_*` world knobs are captured without a declaration.
Replay removes the ambient `GODES_EXPERIMENT`, every `DST*` name and every declared name, then
restores exactly the recorded values. A bench's declared empty value stays unset.

Bench-specific names:

| Bench | Names |
|---|---|
| Temporal | `TEMPORAL_PINS`, `TEMPORAL_ARRIVAL`, `TEMPORAL_RUN_MS`, `TEMPORAL_DRAIN_MS`, `TEMPORAL_SAMPLE_MS`, `TEMPORAL_STORE_SETTLE_MS`, `TEMPORAL_BUDGET_MS`, `TEMPORAL_ZOMBIE_EXP`, `TEMPORAL_R5_EXPECT`, `TEMPORAL_DUMP_HISTORY`, `TEMPORAL_DUMP_METRICS`, `TEMPORAL_DUMP_OPENERS` |
| kvstore | `KVSTORE_FAULT` (the pin wins) |
| etcd | `GODES_EXPERIMENT` and the `DST_*` world knobs such as `DST_WORKERS`, `DST_AUTOCOMPACT`, `DST_QUEUE`, `DST_STORM_RETRY`, `DST_RETRY`, `DST_ORDER`, `DST_ARRIVAL`, `DST_QUOTA`, `DST_PERIOD`, `DST_KILL_AT_MID` |

`TEMPORAL_PINS` is a comma-separated key list. `layout=multi` starts one Temporal server per service
on six simulated nodes (`temporal-frontend`, `temporal-history`, `temporal-matching`,
`temporal-internal-worker`, `temporal-worker`, `temporal-downstream`); the default single layout uses
`temporal-server` and `temporal-worker`. The embedded SQLite store stays in the harness process in
both layouts. See [the Temporal page](../examples/temporal.md#the-two-layouts).

## 3. Fault profiles, planes and sites

### 3.1 Named profiles

`godes profiles` prints this table from the source. A rate is permille; `2%` is rate 20, `100%` is
rate 1000. A window is virtual milliseconds; an omitted end is open-ended.

| Profile | Dose |
|---|---|
| `quiet` | Nothing armed. |
| `degraded` | `transport.write`/`drop` 2%; `transport.write`/`delay` 100% +5 ms; `machine.timer`/`delay` 100% scale 0.8×; `machine.clock`/`delay` 100% scale 1.5× [2000,4000) ms. |
| `adversarial` | `degraded`, plus `transport.write`/`drop` 100% [1000,3000) ms; `machine.sched`/`drop` key `runq` 0.5% [3000,5000) ms; `machine.rand`/`collapse` 100% [1000,3000) ms; `machine.sched`/`drop` key `sem` 5% [1000,3000) ms. |
| `slowdisk` | `machine.io`/`delay` key `fsync` 100% +200 ms [500,2500) ms. |
| `stalleddisk` | `machine.io`/`delay` key `fsync` 100% +800 ms [500,20000) ms. |
| `lostfsync` | `vfs.disk`/`drop` key `fsync` 100%, count 1. |
| `tornwrite` | `vfs.disk`/`torn` key `write` 100%, count 1. |
| `enospc` | `vfs.disk`/`enospc` key `write` 100%, count 1. |
| `repeater` | `transport.write`/`duplicate` 30% [5000,15000) ms. |
| `latepartition` | `transport.write`/`drop` 100%, anchor `drive`, [0,4000) ms. |
| `lateloss` | `transport.write`/`drop` 2%, anchor `drive`; `machine.timer`/`delay` 100% scale 0.8× from 5000 ms. |
| `slowlink` | `transport.write`/`delay` 20% +500 ms [1000,4000) ms. |
| `turbulent` | `degraded`, plus `transport.write`/`drop` 100% [1000,3000) ms. |
| `loadedhost` | `machine.timer`/`delay` 100% scale 5× [3000,11000) ms. |
| `partition` | `transport.write`/`drop` 100% [5000,9000) ms. |
| `hoststress` | `machine.timer`/`delay` 100% scale 0.8×; `machine.clock`/`delay` 100% scale 1.5× [2000,4000) ms. |
| `earlyloss` | `transport.write`/`drop` 2%; `machine.timer`/`delay` 100% scale 0.8×. |
| `herd` | `machine.clock`/`skew` 100% +250 ms [1000,2000) ms; `machine.rand`/`collapse` 100% [1000,3000) ms. |
| `flakydisk` | `machine.io`/`fail` key `read` 10% [1000,4000) ms. |
| `peerdown` | `transport.write`/`drop` 100%, anchor `drive`, [500,1500) ms; `transport.dial`/`fail` 100%, anchor `drive`, [0,3000) ms. |
| `hiccup` | `transport.write`/`delay` 100% jitter 40 ms [1000,4000) ms. |
| `explatency` | `transport.write`/`delay` 100%, offset 2 ms, jitter 10 ms as the exponential mean (`dist=exp`), whole run. |
| `replayed-transfer` | `message.rpc`/`duplicate` key `timeout-now` 100%, repeat 2; `message.rpc`/`delay` key `timeout-now` 100% +100 ms. |
| `slow-transfer` | `message.rpc`/`delay` key `timeout-now` 100% +400 ms. |

The profiles are `quiet`, `degraded`, `adversarial`, `slowdisk`, `stalleddisk`, `lostfsync`,
`tornwrite`, `enospc`, `repeater`, `latepartition`, `lateloss`, `slowlink`, `turbulent`,
`loadedhost`, `partition`, `hoststress`, `earlyloss`, `herd`, `flakydisk`, `peerdown`, `hiccup`,
`explatency`, `replayed-transfer`, `slow-transfer`, in that order.

### 3.2 Parameterised forms

Two profile names carry their dose in the name:

| Form | Meaning |
|---|---|
| `stale-control:D:O[:L]` | `D` duplicates of `message.rpc` key `timeout-now`, an `O`-ms message delay, and an optional `L`-ms link delay. `D=0` is the no-duplicate control. |
| `iodelay:DOSE:START:END` | A `machine.io`/`delay` of `DOSE` ms on `fsync`, in `[START,END)` ms. |

A profile may also be narrowed with `@N`, which arms only fault index `N` (0-based). An index
outside the profile's fault list is refused.

### 3.3 Planes, sites and kinds

A fault's primitive is independent of the system's name for a failure. The kinds are `delay`,
`drop`, `fail`, `torn`, `enospc`, `duplicate`, `reorder`, `stall`, `skew`, `collapse`, `overload`,
`reset`, `bandwidth`, `crash.process`, `crash.host` and `pause`.

| Site | Serves | Restrictions |
|---|---|---|
| `machine.clock` | The program-visible clock. `Delay`/`Scale` is a rate; `Skew`/`Offset` is a step. | An untargeted clock cannot be slowed (`Scale >= 1000`); a node-targeted clock can. |
| `machine.timer` | Timer and sleep arming. | — |
| `machine.sched` | Goroutine scheduling. | — |
| `machine.io` | Storage and syscall I/O. | — |
| `machine.rand` | Entropy; `collapse` makes sources identical. | — |
| `vfs.disk` | The simulated disk's durability and space boundary. | `drop` on `fsync`/`syncdir`, `torn` and `enospc` on `write`. |
| `node` | One simulated node's process or host. | Only `crash.process`, `crash.host`, `pause`; a `Node`, a finite `End`, `Rate` 1000 and no other magnitude. |
| `transport.dial` | Connection establishment. | May name a `Peer`. |
| `transport.write` | A message on an established connection. | May name a `Peer`; `bandwidth` only here, with `Bandwidth` in bytes/s and `Rate` 1000. |
| `transport.accept` | Listener acceptance. | May name a `Peer`; a declared accept fault is inert in the current transport and is reported as unreached. |
| `transport.conn` | The lifetime of a connection. | Only `reset`, with `Start > 0` and `Rate` 1000. |
| `message.rpc` | Selected message RPCs. | May name a `Peer`. |

A `Node` or `Peer` must be declared before the schedule is built (`Bench.NodeNames`,
`Options.NodeNames`). A `Peer` at a site with no destination is refused.

`Dist` selects a delay's jitter draw: `uniform` (the zero value, spread over `[0,Jitter]`) or `exp`
(an exponential with mean `Jitter`, rounded to whole milliseconds and capped at 20× the mean).
`Dist` is valid only on a `Delay` with `Jitter > 0`.

## 4. The record and the run line

For an overview grouped by the question each block answers, read
[What a run produces](../learn/what-a-run-produces.md).

### 4.1 The `BENCH` line

```text
BENCH <system>@seed<N> arm=<arm> profile=<profile> checks=pass:<n> fail:<n> na:<n> ... [faults=<d>/<r>/<f>] [net=on|absent]
```

`arm` is `quiet`, `armed`, `control`, `quiet-again` or `control-again`. `NA` is no evidence, not a
pass. An armed fault that reached nothing is visible in the fault counts and in `no_plane` or
`unreached`.

### 4.2 Where the record goes

`-record DIR` is a root. Each run lands at:

```text
<root>/<bench>/<exp>/<stamp>-s<seed>/record.json
<root>/<bench>/<exp>/<stamp>-s<seed>/timeline.ndjson
<root>/<bench>/<exp>/<stamp>-s<seed>/trace.events
```

`<exp>` is the bench's `Exp`, or the profile when it declares none. A second run never overwrites
the first: the stamp differs.

### 4.3 Top-level fields

| Field | Meaning |
|---|---|
| `bench`, `seed`, `arm`, `profile`, `exp`, `schema_version` | The run's identity. |
| `outcome` | `ran`, `setup-failed`, `run-failed`, `refused`, `wedged`, `budget-aborted`, `test-failed`, or `not-run` for a sweep-driver row. |
| `phase`, `failure` | Where a failed run stopped, and why. |
| `commit`, `dirty`, `toolchain`, `tags`, `overlay`, `xsys` | Build identity. Replay refuses a different value. |
| `at`, `wall_ms`, `wall_ms_unread` | Real timestamps and wall time. Not part of the fingerprint. |
| `world`, `describe` | The seed-drawn world and its one-line description. |
| `nodes` | Simulated-node table: name, index, identity (hostname, pid, uid/gid, NumCPU, mem bytes, zone, env names). |
| `syscalls` | Raw syscalls the seam did not virtualise, by number, with address-space bookkeeping apart. |
| `pointer` | Present only when the pointer-identity table overflowed; the run's claim is void. |
| `vfs` | The simulated disk: mounted nodes, bypass calls, denied `/proc` reads. |
| `sched` | Policy, `k`/depth/steps/step count/change points, node classes, P count, async preemption, forced. |
| `cpu` | The cost model: rates, per-node busy/idle/util, the 100 ms series, `charged_to_clock`. |
| `horizon_ms` | The virtual length the bench's plan asked for. |
| `pinned` | The names of the pins the world carried. |
| `details` | The bench's own measurement. |
| `deadlines` | Declared deadlines, in ms. |
| `regime` | The regime channel's verdict and per-metric baseline/peak/return detail. |
| `series` | Plot-shaped measures with a `unit` and points. |
| `samples` | `"n/a: <reason>"` when the bench has no series. |
| `phases`, `story` | Viewer windows and the ordered story lanes. |
| `clocks` | Per-node offset, steps and drift, when a clock fault targets a node. |
| `wedge` / `teardown_leaks` | Stuck goroutines on a live deadlock or budget abort, or goroutines left after the body returned. |
| `inputs` | Everything replay reruns: kind, target, working directory, package, test selector, arm, seed, profile, budget, timeout, launch digest, binary hash, strict flag, environment, pins, scheduler, node declarations, trace digest, resolved faults and windows, `shrunk`. |
| `faults` | Declared/reached/fired totals, per-plane rows, `armed`, `targeted`, `no_plane`, `unreached`, `unread`. |
| `checks` | Each check's name, state and detail. |
| `envelope`, `fingerprint`, `fingerprint_control` | The bench's comparison string and its digests. |
| `network` | Link accounting, the 100 ms traffic series and `bypasses`. |

`record check` treats a missing series without a `"samples"` note as malformed. `-strict` only
judges the unvirtualised raw-syscall list; without it, `syscalls` is informational.

## 5. `timeline.ndjson`

One JSON object per line.

- The first line is `meta`: schema `godes.timeline.v1`, bench, seed, arm, profile, the grid width
  (`grid_ms`, normally 100), the span, the node table (`harness` at index 0, then declared nodes),
  and the signals the file carries.
- A `sample` line is one node's grid step. It carries `cpu_busy_ms`, transport `messages`, `bytes`,
  `drops`, `dials`, `resets`, `fsyncs`, `links` detail, `runnable`, `blocked` by wait reason
  (`chan`, `select`, `mutex`, `net`, `timer`, `other`) and `timers_fired`.
- An `event` line carries a fault window, crash, restart, pause or phase boundary, with `at_ms`,
  `kind`, and the site/node/fault it refers to.

The timeline runs to the run's span or 200 s of virtual time, whichever is shorter, and the CPU and
goroutine ledgers keep the same 200 s; `cpu_span_ms` states where CPU evidence ends. A sample's
`runnable` is the maximum over the step, not a point sample: synctest cannot advance virtual time
while a goroutine is runnable. The timeline is outside the fingerprint.
