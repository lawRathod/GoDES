---
title: "Writing good benches"
description: "How to write a runner.Bench: the executable contract, the fields that decide the world, workload, checks, series and record, the evidence checklist, and how a bench differs from a godes.Run test."
type: docs
weight: 4
---

A bench points GoDES at a Go service and declares what to build, how to drive it, what to check and
what to record. The executable contract is `runner.Bench[S]` in
[`runner/bench.go`](https://github.com/lawRathod/GoDES/blob/main/runner/bench.go). If this page and
the code disagree, the code wins.

If you only have a Go test and no declared world, use [`godes.Run`](../get-started/bench.md)
instead. A bench adds the world the seed draws, series, phases and a story panel for the viewer.

## Where a bench lives

A bench lives next to the service it drives, usually in its own module or package. `go tool godes
bench <dir>` runs a package with a `TestBench` in this checkout or any other module. The registered
names (`cockroach`, `etcd`, `kvstore`, `temporal`, `temporal-faults`) are just the benches built
into this repository; see `go tool godes bench list`.

```sh
go tool godes bench ./path/to/bench -seed 1
go tool godes bench ./path/to/bench -seed 1 -faults degraded -record out/mine
```

`go tool godes bench` supplies the overlay and the tags the arm needs. A bare `go test` is not the
same build, and a run without the overlay cannot make the replay claim.

A bench only works when the service can run in one `synctest` bubble: `Build` starts it, `Stop`
makes every goroutine leave, and sockets cross the simulated transport. A subprocess, a host clock
or a runtime the bubble cannot close is a blocker; [Limits](limits.md) lists what that excludes.

## The contract

```go
type Bench[S any] struct {
	Name   string
	Seeds  []int64
	Budget time.Duration

	Build func(t *testing.T, e runner.Env) (S, error)
	Drive func(t *testing.T, s S) error
	Stop  func(t *testing.T, s S)

	Checks  func(s S) []runner.Verdict
	World   func(seed int64) any
	Details func(s S) any
	Samples func(s S) []runner.Sample
}
```

`runner.Run` refuses a bench with no `Budget`, `Build` or `Drive`. Every other field is a decision:
set it, or leave it nil and say why in the package doc.

| Field | What it decides |
|---|---|
| `Name` | The label in the run line and record. |
| `Seeds` | The worlds. Empty means seed 42. `-seed` replaces the list. |
| `Budget` | Wall-clock limit for one seed. A wedged bubble cannot advance virtual time, so only a real timer ends it. |
| `Profile` / `Faults` | The fault profile chosen in code. `-faults` still wins. |
| `Sched` / `NodePriority` / `PCTDepth` / `PCTSteps` | The scheduler policy and its table or budget. `-sched` still wins. |
| `NodeNames` / `NodeFaults` | The names a node- or peer-targeted fault may use, and the faults declared on top of the profile. |
| `NodeControl` | How a scheduled `crash.process`/`crash.host` stops and starts each node. A pause needs none. |
| `Env` | Host environment names the bench reads before `Run`. Their values are captured, recorded and restored by replay. |
| `RequiresNet` | The bench uses sockets, so a build without the transport seam is refused. |
| `Determinism` | Repeat the arm and compare fingerprints. |
| `OneBubblePerProcess` | The target keeps process-global state, so the pair and determinism check are joined across runs. |
| `World` | The pure, seed-to-JSON world description recorded in `world` and used by `-pins`. |
| `Build` / `Drive` / `Stop` | Start the system, ask it to work, and make every goroutine leave. |
| `Checks` | The invariants, read while the system is still up. |
| `Details` | The bench's own measurement. |
| `Samples` / `Units` / `SamplesNote` | The plot-shaped series with a unit per measure, or a stated reason there are none. |
| `Phases` / `PushWindow` / `Tolerance` | Windows the viewer shades and the regime channel judges. |
| `Story` | The ordered lanes the viewer's compact panel shows. |
| `Deadlines` | The declared deadlines a reader compares against. |
| `Envelope` | The comparison-shaped summary the fingerprint digests. |
| `Describe` | The one-line world description in the run line. |
| `Horizon` / `Settle` | The virtual length the plan asks for, and how long to settle before stopping. |
| `ExpectsStall` | The world is meant to stop making progress; a detected wedge is then `NA`, not a failure. |

## The evidence checklist

Treat these as a design checklist, not a score. A dimension can be deliberately not applicable, but
the bench's package doc should say why.

| Dimension | Question | What to watch for |
|---|---|---|
| **Complete** | Is every field set, or deliberately nil with a reason? | A default silently substitutes for a decision. |
| **Honest** | Does the build carry the tags and overlay the declaration needs? | A `RequiresNet` claim on a build without the transport seam. |
| **Legal world** | Is every combination legal by construction? | A pin combination that can only recuse. |
| **Attributable** | Can the result be assigned to a mechanism? | The fault never fired but the row is green. |
| **Falsifiable** | Does every check have a failing control? | A check that has only ever returned `PASS`. |
| **Reproducible** | Is the bench deterministic where it claims to be? | A wall clock, map iteration or select order leaking into identity. |
| **Observable** | Are the plot-shaped numbers in `series`, with units? | An undeclared measure read as dimensionless. |
| **Documented** | Does the package doc state the promise and the limits? | A reader cannot tell what the bench does not claim. |

A new check needs a failing control in the bench's `checks_test.go`, and the control must fail for
the reason the check exists, not because the harness broke.

## The run line and the record

```text
BENCH <system>@seed<N> arm=<quiet|armed|control|quiet-again|control-again> profile=<profile> checks=pass:<n> fail:<n> na:<n> ... faults=declared/reached/fired ...
```

The important parts are the arm (an armed run and its control are two runs), the check counts
(`NA` is a recusal, not a pass), and the fault counts (an armed fault that reached nothing is
visible).

With `-record DIR` each arm writes:

```text
<root>/<bench>/<exp>/<stamp>-s<seed>/record.json
<root>/<bench>/<exp>/<stamp>-s<seed>/timeline.ndjson
<root>/<bench>/<exp>/<stamp>-s<seed>/trace.events
```

The record has two tiers:

| Tier | Contents | Reader |
|---|---|---|
| common | identity, world, checks, faults, nodes, CPU, VFS, network, series, timeline | any generic reader |
| bench | `details`, sidecars, CSV | that bench's own analysis |

If a number could appear in a table or a plot, put it in `series` with a unit. `record check`
treats a missing series without a `"samples": "n/a: <reason>"` note as a malformed row.

## Pitfalls

- **Do not read the host environment directly.** Use `runner.Getenv` and declare the name in
  `Bench.Env`; an undeclared read inside the bubble fails the run. A direct `os.Getenv` in bench code
  fails the CLI's environment test.
- **Do not let a wall clock into identity.** `time.Since` on a real host clock, `os.Getpid` in
  package initialisation, or a random map order will make two processes disagree.
- **Do not start goroutines that outlive `Stop`.** A parked goroutine left behind is reported under
  `teardown_leaks`; a live deadlock fails `no_wedge`.
- **A single bubble does not reset process-global state.** A second arm in one process inherits the
  first's run queue; `OneBubblePerProcess` joins the pair across runs instead.
- **A `FAIL` fails the test only in a quiet arm.** A quiet arm (no fault schedule) turns a `FAIL`
  into a test error and exit 1; an armed arm logs the same verdict as the finding and exits 0. A
  node fault makes the arm armed even when the profile is quiet. The sweep and the determinism
  driver record and compare either row.

## Next

- [Run your Go service](../get-started/bench.md): the `godes.Run` path.
- [The kvstore tour](../examples/bench.md): a complete bench and its checks.
- [How GoDES works](how-it-works.md): seeds, faults, replay and the record.
