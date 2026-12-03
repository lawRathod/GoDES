# Bench standard

A `spotlight/` bench is a **declaration plus one experiment**, not a test suite. The executable
contract is `runner.Bench[S]` in
[`spotlight/runner/bench.go`](https://github.com/lawRathod/GoDES/blob/main/spotlight/runner/bench.go);
the normative prose is
[`spotlight/README.md`](https://github.com/lawRathod/GoDES/blob/main/spotlight/README.md).

This page is the checklist a new bench must satisfy. If the two disagree, the code wins.

## The eight dimensions

| dimension | question | a bench fails when |
|---|---|---|
| **Complete** | is every `runner.Bench` field set or deliberately nil with a reason? | a default silently substitutes for a decision |
| **Honest** | does the build actually carry the tags/overlay the declaration needs? | a determinism or net claim is made on a build that cannot honour it |
| **Legal world** | is every combination legal by construction, and is every mechanism reachable? | a snapshot path is configured above the command count and can only recuse |
| **Attributable** | can a result be assigned to a mechanism? | the fault never fired but the row is green |
| **Falsifiable** | does every check have a failing control? | a check has only ever returned `ok` |
| **Reproducible** | is the bench deterministic where it claims to be? | a wall clock, map iteration or select order leaks into identity |
| **Observable** | are the plot-shaped numbers in `series`, with units? | an undeclared measure is read as dimensionless |
| **Documented** | does the package doc state the promise and the limits? | a reader cannot tell what the bench does not claim |

## What a run line must say

```text
BENCH <system>@seed<N> arm=<quiet|armed> profile=<fault-profile> checks=pass:<n> fail:<n> na:<n> ...
```

The important parts are:

- `arm` — an armed run and its control are two runs, never one run with a boolean;
- `checks` — `NA` is a recusal, not a pass;
- `faults=declared/reached/fired` — an armed fault that reached nothing is visible;
- `net=on|absent` — a claim about sockets is not made silently.

## The record

One run writes one `record.json`:

```text
<root>/<bench>/<exp>/<stamp>-s<seed>/record.json
```

The record has two tiers:

| tier | contents | reader |
|---|---|---|
| common | identity, world, checks, faults, `network`, `series` | any generic reader |
| bench | `details`, sidecars, CSVs | that bench's own analysis |

If a number could appear in a table or a plot, it belongs in `series` with a declared unit.
Everything else is `details`. The fingerprint is a digest over checks, not over measurements.

## Commands

```sh
go tool godes bench list
go tool godes bench check raft
make bench-build
go tool godes bench raft -seed 2 -faults degraded
```

A cell that needs a generated overlay must go through `go tool godes bench <bench>`; a bare `go test` is not
the same build.
