# Thesis experiment index

The exact reproduction of the thesis is the **`v0.1.0-thesis`** tag. That tag contains the
source, the experiment manifest and the drivers the manuscript used. Main does not carry the
`godes repro` driver; the experiments that have been ported are sweep specs run by
`go tool godes sweep`.

```sh
git worktree add /tmp/godes-thesis v0.1.0-thesis
cd /tmp/godes-thesis
# Follow the tag's README and EXPERIMENTS.md. The tag predates the runtime overlay and
# command surface described on main; use the Go version it pins.
```

A run on main is fixed by the source, the overlay, the cell and the seed. A run from the tag is
not comparable with a run on main unless the source, toolchain and world are the same. The ported
experiments below have not all been rerun on main since Phases 0–7 changed the runtime; where a
number is quoted on main, it comes from a record made on main and is linked from
[EXPERIMENTS.md](EXPERIMENTS.md).

## Ported to sweep specs on main

These are the experiments that have a declared sweep spec today. Each spec is one JSON file; run
it with `go tool godes sweep -spec <file>` and view it with `go tool godes view <record root>`.

### etcd

| Experiment | Spec |
|---|---|
| The showcase armed/control pair (3-member metastable cluster, 1,500-write burst) | `bench/etcd/experiments/showcase/metastable-pair.json` |
| The showcase burst threshold (0, 250, 500, 1,000 and 1,500 extra writes × seeds 1–3) | `bench/etcd/experiments/showcase/metastable-threshold.json` |
| T1 recovery-limit ladder at a 2 MiB quota (six rate/remedy cells × seeds 1–20) | `bench/etcd/experiments/metastable/t1-2mib.json` |
| T1 ladder at a 16 MiB quota (sixteen cells × seeds 1–20) | `bench/etcd/experiments/metastable/t1-16mib.json` |
| The retry-discipline recovery experiment (sync, backoff, jitter) | `bench/etcd/experiments/recovery/storm.json` |

The `member/` fsync observation from the bootstrap crash cells is documented on the
[etcd page](docs/examples/etcd.md#the-member-fsync-observation). It is unverified on a real
filesystem and is not a confirmed etcd bug.

### Temporal

| Experiment | Spec |
|---|---|
| The zombie retry storm, armed versus aware, exponential arrivals and service | `bench/temporal/experiments/zombie/storm.json` |
| Thesis world A: armed, aware and no-trigger control | `bench/temporal/experiments/congestion/world-a.json` |
| World A with exponential service times as well (a finding cell) | `bench/temporal/experiments/congestion/world-a-exp-service.json` |
| Matching crash and restart, six-node layout | `bench/temporal/experiments/multinode/crash-matching.json` |
| Directed partition history → matching | `bench/temporal/experiments/multinode/partition-history-matching.json` |
| Connection reset history ↔ matching | `bench/temporal/experiments/multinode/reset-history-matching.json` |
| 20 s delay history → matching | `bench/temporal/experiments/multinode/stall-history-matching.json` |
| Pause the history service for 20 s | `bench/temporal/experiments/multinode/pause-history.json` |
| `pct:2` with 100,000 steps on the multi-node default | `bench/temporal/experiments/multinode/pct2.json` |

World A with Poisson arrivals and fixed service times is **slower to recover, not metastable**; the
spec note holds the measured numbers. The zombie storm's armed and aware pair is the comparison;
see the [Temporal page](docs/examples/temporal.md).

## Not yet ported

The thesis manifest's full etcd (77 cells) and Temporal (112 cells) sets are not sweep specs on
main. The tests and knobs for many of them still exist in `bench/etcd` and `bench/temporal`, but
they have not been converted to specs or rerun against the current runtime. That includes the full
T1 and Temporal congestion, intervention, world, exponent, validation, arrival and remedy
ladders, the raft lease experiment, the schedule-to-start deletion, the impatient caller, the
bystander, the no-trigger cells and the GoDES cost/determinism experiments.

The old Kubernetes cells are not on main and are not runnable. The thesis tag keeps them.

## Where the detail is

- [`EXPERIMENTS.md`](EXPERIMENTS.md) is the current catalogue: which specs exist, what they run,
  and the results measured on main.
- [`docs/guides/benchmarks-and-experiments.md`](docs/guides/benchmarks-and-experiments.md) is the
  user-facing guide to running a sweep, reading its records and drawing the atlas.
- [`REPRODUCTION-REPORT.md`](REPRODUCTION-REPORT.md) records what the `v0.1.0-thesis` tag contains.
