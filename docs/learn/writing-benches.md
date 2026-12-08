---
description: "Guidance for writing a good bench: the eight dimensions as a checklist, what a run line must say, and the record format."
---

# Writing good benches

A bench points GoDES at a Go service: the world a seed draws, how to start the service, how to ask
it to work, and the invariants to read while it is up. This page is a design checklist. The full
standard is
[`spotlight/README.md`](https://github.com/lawRathod/GoDES/blob/main/spotlight/README.md); the
executable contract is `runner.Bench[S]` in
[`spotlight/runner/bench.go`](https://github.com/lawRathod/GoDES/blob/main/spotlight/runner/bench.go).
If this page and the code disagree, the code wins.

## Where a bench lives

A bench lives in your own Go module, next to the service it drives; you do not need to edit this
repository. [Write a bench](../get-started/bench.md) sets up the module and walks through the
`example` bench; [Example bench](../examples/bench.md) is the worked result. Run it with:

```sh
go tool godes bench <path> -seed 1
go tool godes bench <path> -seed 1 -faults degraded -record out/mine
```

`go tool godes bench <path>` supplies the overlay and the build tags the arm needs. A bare
`go test` is not the same build, and a run without the overlay cannot make the determinism claim.

A bench runs the real code; a model runs your description of it. A bench only works when the
service can run in one `synctest` bubble: `Build` starts it, `Stop` makes every goroutine leave,
and sockets cross `net/seam`. If it needs a subprocess, a wall clock, or a runtime the bubble
cannot close, [model it](../get-started/model.md) instead. [Limits](limits.md) lists what that
excludes.

## The eight dimensions

Treat these as a design checklist, not a score. A dimension can be deliberately not applicable,
but the bench's package doc should say why.

| dimension | question | what to watch for |
|---|---|---|
| **Complete** | is every `runner.Bench` field set, or deliberately nil with a reason? | a default silently substitutes for a decision |
| **Honest** | does the build actually carry the tags and overlay the declaration needs? | a determinism or net claim on a build that cannot honour it |
| **Legal world** | is every combination legal by construction, and is every mechanism reachable? | a snapshot path configured above the command count can only recuse |
| **Attributable** | can a result be assigned to a mechanism? | the fault never fired but the row is green |
| **Falsifiable** | does every check have a failing control? | a check that has only ever returned `ok` |
| **Reproducible** | is the bench deterministic where it claims to be? | a wall clock, map iteration or select order leaks into identity |
| **Observable** | are the plot-shaped numbers in `series`, with units? | an undeclared measure is read as dimensionless |
| **Documented** | does the package doc state the promise and the limits? | a reader cannot tell what the bench does not claim |

`runner.Run` refuses a bench with no `Budget`, `Build` or `Drive`. Every other field is a decision:
set it, or leave it nil and say why in the package doc.

## What a run line must say

```text
BENCH <system>@seed<N> arm=<quiet|armed|control|quiet-again|control-again> profile=<fault-profile> checks=pass:<n> fail:<n> na:<n> ...
```

The important parts are:

- `arm` — an armed run and its control are two runs, never one run with a boolean;
- `checks` — `NA` is a recusal, not a pass;
- `faults=declared/reached/fired` — an armed fault that reached nothing is visible;
- `net=on|absent` — a claim about sockets is not made silently.

## The record

One run writes one `record.json` when a record root is set (`-record DIR`, or `DST_RECORD`); without
one, nothing is written:

```text
<root>/<bench>/<exp>/<stamp>-s<seed>/record.json
```

The record has two tiers:

| tier | contents | reader |
|---|---|---|
| common | identity, world, checks, faults, `network`, `series` | any generic reader |
| bench | `details`, sidecars, CSVs | that bench's own analysis |

If a number could appear in a table or a plot, it belongs in `series` with a declared unit.
Everything else is `details`. The fingerprint is a digest over check names, check states and the
bench's `Envelope`, not over measurements.

## Next

The full standard, including the evidence each dimension needs, is
[`spotlight/README.md`](https://github.com/lawRathod/GoDES/blob/main/spotlight/README.md). For a
run of a real system, see [etcd](../examples/etcd.md) and [Temporal](../examples/temporal.md); for
the vocabulary, see [How GoDES works](how-it-works.md).
