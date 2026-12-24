---
title: "Antithesis SDK tests"
description: "Run code instrumented with the Antithesis Go SDK under go tool godes test unchanged: assertions become property checks, Sometimes and Reachable are judged across seeds, SetupComplete is a phase and SendEvent is a timeline event."
type: docs
weight: 3
---

Code instrumented with the [Antithesis Go SDK](https://github.com/antithesishq/antithesis-sdk-go)
runs under `go tool godes test` unchanged. Each assertion becomes a `property: <id>` check in the
seed's record, `Sometimes` and `Reachable` are judged across the seeds, and `random.GetRandom` draws
from the run seed, so a failing seed replays exactly.

```go
func TestLedger(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3, 4, 5}}, func(w *godes.World) {
		w.Node("server", godes.NodeOptions{}, func() {
			// ... listen ...
			lifecycle.SetupComplete(map[string]any{"addr": addr})
			// ... serve ...
		})
		w.Node("client", godes.NodeOptions{}, func() {
			amount := int(random.GetRandom()%100) + 1
			// ... deposit, read the total back ...
			assert.AlwaysLessThanOrEqualTo(total, sent,
				"total never exceeds what was sent", nil)
			assert.Sometimes(amount > 90, "a large deposit",
				map[string]any{"amt": amount})
			lifecycle.SendEvent("deposits finished", map[string]any{"sent": sent})
			assert.Reachable("client finished", nil)
		})
	})
}
```

```text
$ go tool godes test . -run '^TestLedger$' -v
...
godes: Antithesis SDK properties
property               seeds reached seeds true  (5 seeds)
  always                           5          5  total never exceeds what was sent
  reachable                        5          5  client finished
  sometimes                        5          3  a large deposit
```

A false `Always` fails its seed with the SDK's details, the node and the virtual time (shown here
on two lines), and prints the `go tool godes replay` command for that seed:

```text
CHECK TestLedger/seed=2@seed2 property: total never exceeds what was sent FAIL
  false at 0ms on client: {"left":57,"right":17}
```

## Sweeps

`go tool godes sweep` judges the same properties across the seeds of a sweep. Cells that differ
only in seed form one group, so each bench, shape, fault profile, scheduler policy and arm gets its
own table. Cells the sweep skipped because their records were already complete count too. A
property failure prints a `PROPERTY` line and makes the sweep exit 1.

```text
PROPERTIES sdksweep shape=default profile=quiet policy=fifo arm=quiet
property               seeds reached seeds true  (5 seeds)
  always                           5          5  always fine
  sometimes                        5          2  a large deposit
  sometimes                        5          0  never true  FAIL: never true in 5 seeds (reached in 5)
PROPERTY sdksweep shape=default profile=quiet policy=fifo arm=quiet sometimes "never true": ...
```

## How each call is judged

| SDK call | In one seed | Across the seeds |
|---|---|---|
| `assert.Always`, the `AlwaysGreaterThan`/`LessThan` family, `AlwaysSome` | FAIL when false; NA when not reached | fails when false in any seed, or never reached |
| `assert.AlwaysOrUnreachable` | FAIL when false | fails when false in any seed |
| `assert.Sometimes`, the `SometimesGreaterThan`/`LessThan` family, `SometimesAll` | PASS when true; NA otherwise | fails when never true |
| `assert.Reachable` | PASS when reached; NA otherwise | fails when never reached |
| `assert.Unreachable` | FAIL when reached | fails when reached in any seed |
| `lifecycle.SetupComplete` | a `setup` phase from 0 to the first call | |
| `lifecycle.SendEvent` | an `sdk.event` line in `timeline.ndjson` | |

A property failure is the test's own assertion, so it fails the seed under a fault profile too,
unlike a bench check, which an armed arm logs as a finding. The numeric variants add `left` and
`right` to the details, and the grouped variants add each named boolean.

Everything the SDK reported is in the record's `antithesis` block: each property with whether it was
reached, true or false, its first true and first false report (time, node, details), the setup time
and node, the events, and a count of the lines GoDES does not judge (`antithesis_guidance`, the
SDK's own errors and warnings).

## How it works

Without Antithesis's native library, the SDK writes each call as one JSON line to the file
`ANTITHESIS_SDK_LOCAL_OUTPUT` names, opened during package init. `godes test` and `godes bench` set
that variable to `/dev/null` for every child, so the value never comes from your shell. Before each
world starts, the runner finds that descriptor and routes its writes to the run instead of the
kernel, keeping each line with the bubble time and the writing node. The lines are decoded after
the world ends, so the capture adds nothing to the trace.

`random.GetRandom`, `random.RandomChoice` and `random.Source` read `crypto/rand`, which the runtime
overlay already feeds from the seed.

## Limits

- The cross-seed table runs in a multi-seed `godes test` invocation and in `godes sweep`. A single
  seed (`-seed N`, or `godes replay`) is judged alone, so a never-true `Sometimes` stays NA there.
- The SDK reports each assertion only the first time it passes and the first time it fails in a
  process. A seed is one process holding every node, so the report counts are at most two per
  seed, and the node named is the first one to report. Seeds reached and seeds true are exact.
- An assertion that never runs in any seed is not listed: the Go SDK only catalogs assertions when
  Antithesis's instrumentor rewrites the code.
- Antithesis custom faults are commands its platform runs from outside the program. Use a fault
  profile or `Options.NodeFaults` instead.
- A process that holds more than one write-only, append-mode descriptor on `/dev/null` is refused,
  because the runner cannot tell which one is the SDK's.
