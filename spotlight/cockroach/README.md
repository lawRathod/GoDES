# spotlight/cockroach

> **SUPERSEDED — read [`doc.go`](doc.go), which is the current statement of what this bench does.**
> This README describes a retired structure (`cluster_test.go`, `bubble_test.go`, `bubble_fixes.go`,
> a bubble leg); none of those files exist. The bench is `RealTime` (no bubble), three nodes over
> loopback, and one bench file per concern.

The spotlight bench for a real **CockroachDB** cluster: three nodes, in-process, in-memory
stores, driven from a Go test. One scenario, two legs, **no per-target adaptation**.

| file | role |
|---|---|
| `cluster_test.go` | the scenario (`runCluster`) **and the reference leg** — real loopback sockets, real time, no bubble |
| `bubble_test.go` | **the bubble leg** — the same scenario inside `testing/synctest`, sockets on the simulated network |
| `bubble_fixes.go` | one call to `seam.Install`; nothing else (see *What the bench needs* below) |
| `main_test.go` | cockroach's own test bootstrap (server factories, security assets) |

There is deliberately no transport file: it comes from GoDES's `net/fake` + `net/seam`.
This bench once carried a 420-line copy of the transport, and until 2026-10-05 an
enrollment line for the cluster's process globals; both are gone, which is the point.

## The scenario

Three in-memory nodes → `WaitForFullReplication` → a `Put` through node 0 → **node 3 isolated**
through cockroach's own `rpc.Partitioner` (an RPC-interceptor partition, so it still works under a
bubble — it drops *above* the simulated transport) → a second `Put` must still commit on the
majority → heal → all three nodes must agree on the value.

## Run it

Reference leg (no bubble, real TCP):

```sh
GOTOOLCHAIN=local go test -tags stdmalloc -run '^TestThreeNodesRealTCP$' -timeout 300s .
```

Bubble leg — **dormant under the repository-wide go1.27.3 pin**:

> Cockroach needs a Go `< 1.27` toolchain (swiss linknames), so it cannot use the
> pinned 1.27.3 overlay. The bench is excluded from the default and CI builds.
> The commands below describe the retired 1.26.x setup; `mkpatch.py` now refuses
> any toolchain other than 1.27.3.

```sh
# build on a real disk: /tmp here is a 4.9 GB tmpfs and a filled one reads as a compile error
export GOTMPDIR=$HOME/.cache/go-tmp

# RETIRED: 1.26.x-only path; mkpatch.py now rejects this toolchain.
# python3 ../../runtime_overlay/mkpatch.py --goroot ~/toolchains/go1.26.6 -o ~/.cache/godes/ov
# GOFLAGS=-mod=mod GOTOOLCHAIN=local PATH=$HOME/toolchains/go1.26.6/bin:$PATH \
#   go test -c -tags stdmalloc,dstnet -overlay=~/.cache/godes/ov/overlay.json -o ~/.cache/godes/bench.test .
# GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 ~/.cache/godes/bench.test -test.run '^TestThreeNodesInBubble$' -test.v
```

`RUNNER_DUMP_DEADLOCK`-style analysis of a wedge, if one ever appears:

```sh
kill -QUIT <pid> > dump.txt
python3 ../../scripts/undurable.py dump.txt      # the goroutines that hold the clock
```

## What the bench needs beyond the cluster (nothing, and why)

1. **The transport** — `net/fake` + `net/seam`, imported directly. Possible because those modules
   carry **no third-party dependency**, so a bench in its own module can depend on them without
   inheriting GoDES's dependency graph (cockroach pins `proto/otlp` v0.11.0 where GoDES's
   graph requires v1.10.0, and merging the graphs breaks cockroach's own `pkg/util/log`).
2. **Nothing else.** Enrollment is automatic: a channel made before the bubble — such as
   `structlogging`'s hot-ranges ticker, created at package init — joins the bubble on first use.
   Before that, three loggers parked on a foreign channel held the whole cluster at virtual 1.93 s
   with the CPU idle and no report, which is why that patch exists and why `undurable.py` does too.

## Status

Both legs pass, with the same narrative:

```
3 nodes up: [1 2 3] · wrote k=v through n1 · window open: n3 isolated
window open: write through node 0 succeeded (majority intact)
window closed: n3 reachable again · converged after window: map[0:v2 1:v2 2:v2]
```

| leg | result |
|---|---|
| reference (real TCP) | `ok 4.1s` |
| bubble (`synctest`, full overlay) | **PASS**, ~5.5 s wall for ~2.4 s virtual |

Determinism: **envelope, not bit-exact**. Across seeds 42 / 7 / 1234 the *outcome* is
identical — bring-up once, the majority write once, `converged map[0:v2 1:v2 2:v2]` — while the
timeline varies run to run (2.38–2.49 s virtual, 2183–2226 log lines at the same seed). That is
what a program this size should be expected to give, and it is what the bench claims.

Honest limits:

- **No transport-level faults yet.** The policy plumbing exists (`fake.NewCompositePolicy`:
  latency + jitter + drop + partition windows), but this bench passes only a latency. Wiring it
  from a config file is the next step in `../../.agents/plans/2026-10-05-transport-as-a-library.md`.
- **Short blocking syscalls are fine; parks are not.** cockroach's own file I/O keeps a goroutine
  in `_Gsyscall` only transiently, and synctest needs only an instant where everything is durably
  blocked. What freezes a bubble is a *park* on an outside event — a socket (solved by the
  transport), a pipe to another process, a lock held elsewhere.
- **The run is slower than real time** (5.5 s wall for 2.4 s virtual): control is what the bubble
  buys here, not speed.
