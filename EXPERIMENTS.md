# Experiments on main

An experiment is a declared sweep spec under a bench's `experiments/` directory. Every cell is one
process and one record; `go tool godes sweep` is resumable and refuses a cell whose expected arms
are missing or whose rows fail `go tool godes record check`.

```sh
go tool godes sweep -spec <spec.json>
go tool godes view <record root>
go tool godes record check <record root>
```

The full schema and every flag are in
[docs/guides/benchmarks-and-experiments.md](docs/guides/benchmarks-and-experiments.md). This page is
the catalogue and the measured results.

The exact thesis reproduction is the **`v0.1.0-thesis`** tag; see [THESIS.md](THESIS.md). The specs
below are what main can run today.

## kvstore

| Spec | Cells | Record root |
|---|---|---|
| `examples/kvstore/experiments/tour.json` | Each bug's clean and armed cell under `fifo` and `pct:2`, seeds 1–3 | `out/kvstore-tour` |
| `examples/kvstore/experiments/threshold.json` | The no-backoff retry bug's burst sizes 0–1,200, seeds 1–3 | `out/kvstore-threshold` |
| `examples/kvstore/experiments/queue-threshold.json` | Queue capacity, worker count and client deadline, seeds 1–3 | `out/kvstore-queue-threshold` |
| `examples/kvstore/experiments/race-seeds.json` | FIFO, seeds 1–10, race pin on and off | `out/kvstore-race-seeds` |

The threshold spec is monotonic across seeds 1–3: 100 recovers, 200–500 recover too late for the
post-burst window, and 800 and above leave the queue full at the horizon. The race cell is a
seed-exploration demo: seed 5 fails `requests_resolved`, every other race seed and every control
passes. `pct:2` with a 2,000,000-step budget did not find it in 100 seeds. The tour's clean,
burst, crash-clean, clock-clean and race-clean controls pass; the durability, lease, retry and
queue armed cells fail their intended checks.

See [`examples/kvstore/README.md`](examples/kvstore/README.md) for every command.

## etcd

| Spec | Cells | Record root |
|---|---|---|
| `bench/etcd/experiments/showcase/metastable-pair.json` | Armed burst 1,500 and no-burst control, seed 1 | `out/showcase/etcd-metastable` |
| `bench/etcd/experiments/showcase/metastable-threshold.json` | Burst 0, 250, 500, 1,000 and 1,500 × seeds 1–3 | `out/showcase/etcd-burst-atlas` |
| `bench/etcd/experiments/metastable/t1-2mib.json` | Six rate/remedy cells × seeds 1–20 | `out/metastable-t1-2mib` |
| `bench/etcd/experiments/metastable/t1-16mib.json` | Sixteen cells × seeds 1–20 | `out/metastable-t1-16mib` |
| `bench/etcd/experiments/recovery/storm.json` | Sync, backoff and jitter retry disciplines | `out/recovery-storm` |

**Measured on seed 1 (2026-12-14), showcase pair.** The armed cell fails
`state_outlasts_the_trigger`: 1,468 writes acknowledged late, 658 requests abandoned at the
horizon, backlog 654, the alarm clear for 0 ms, 11 episodes, duty 0.551 over the last 300 s. The
control passes: all 1,015 arrivals acknowledged inside the 500 ms deadline, backlog 0. The sweep
reports both cells as valid records; the armed cell exits 1 because its check failed.

The showcase pair takes about 3.5 minutes of wall time on the reference host. The T1 ladders are
much longer and are meant for a quiet machine.

Experiment drivers selected by `GODES_EXPERIMENT` (not sweep specs): `churn`, `cluster`, `disk`,
`lease`, `lifecycle`, `metrics`, `peerdown`, `quota`, `recovery-bench`, `metastable-bench`,
`metastable-cluster`, `crash-bootstrap`. The crash proofs and the fsync-window proof are in the
Makefile (`check-crash-proofs`, `check-fsync-window`, `check-bootstrap-crash`).

**The `member/` fsync observation.** etcd v3.7.2's `TouchDirAll` does not fsync the data directory
after creating `member/`. With the pre-sync off, a single member loses the entry, refuses to start
and loses every acknowledged key (0 of 6 on seeds 1–10); a three-member cluster rejoins with the
same member ID and catches up from quorum. This is **unverified on a real filesystem** and is not a
confirmed etcd bug. `crash.host` follows POSIX strictly, so it is harsher than a journaled Linux
filesystem.

## Temporal

| Spec | Cells | Record root |
|---|---|---|
| `bench/temporal/experiments/zombie/storm.json` | Zombie activity armed and aware, exponential arrivals and service, seed 1 | `out/showcase/temporal-zombie-storm` |
| `bench/temporal/experiments/congestion/world-a.json` | Thesis world A: armed, aware and no-trigger control, seed 1 | `out/thesis/temporal-congestion-world-a` |
| `bench/temporal/experiments/congestion/world-a-exp-service.json` | World A with exponential service as well; a finding cell | `out/thesis/temporal-congestion-world-a-exp-service` |
| `bench/temporal/experiments/multinode/crash-matching.json` | `crash.process` of matching with restart, seeds 1–3 | `out/multinode/temporal-crash-matching` |
| `bench/temporal/experiments/multinode/partition-history-matching.json` | Directed partition history → matching, seeds 1–3 | `out/multinode/temporal-partition-history-matching` |
| `bench/temporal/experiments/multinode/reset-history-matching.json` | Connection reset history ↔ matching, seeds 1–3 | `out/multinode/temporal-reset-history-matching` |
| `bench/temporal/experiments/multinode/stall-history-matching.json` | 20 s delay history → matching, seeds 1–3 | `out/multinode/temporal-stall-history-matching` |
| `bench/temporal/experiments/multinode/pause-history.json` | Pause history for 20 s, seeds 1–3 | `out/multinode/temporal-pause-history` |
| `bench/temporal/experiments/multinode/pct2.json` | `pct:2` with 100,000 steps on the multi-node default, seeds 1–3 | `out/multinode/temporal-pct2` |

**World A, measured on seeds 1–3.** Backlog at the 690 s load stop is armed 109/37/48, aware
77/33/37 and control 50/0/14, so the armed arm is highest on every seed. Over the last 300 s under
load the linear fit is armed +0.04/−0.08/−0.02, aware +0.04/−0.08/−0.03 and control
+0.04/−0.06/+0.00 backlog/s: only seed 1 rises, and all three arms rise at nearly the same rate. The
20 s drain leaves armed 69, aware 53 and control 21 and settles none of them. A 600 s drain
diagnostic (seed 1, 5 s sampling) reaches backlog 0 at 766 s (armed), 751 s (aware) and 731 s
(control), with every check passing. **World A is slower to recover, not metastable.** The 20 s
drain is kept for comparability with the thesis.

**Zombie storm, measured on seed 1 (2026-12-14).** The armed zombie activity starts 154 workflows,
completes 99 and leaves 55 still running after the 20 s drain; 49 activity tasks are scheduled and
not started, and matching backlog is 48 at the last sample. The aware control in the same world and
trigger starts 154 and completes 154, with matching backlog 0. The armed cell fails
`all_runs_finished`, `system_drained` and `no_execution_left_open`; the control passes. The pair
takes about 14 minutes of wall time on the reference host; the spec's budget is 5 minutes per cell.

The multi-node layout is six simulated nodes (`temporal-frontend`, `temporal-history`,
`temporal-matching`, `temporal-internal-worker`, `temporal-worker`, `temporal-downstream`) over one
embedded SQLite database in the harness process. A crash or pause of a service node does not roll
back or freeze that database; see [Limits](docs/learn/limits.md#multi-node-temporal).

## Not ported

The thesis manifest's full etcd (77 cells) and Temporal (112 cells) sets are not sweep specs on
main. The tests and knobs for many of them remain in the bench packages, but they have not been
converted or rerun against the current runtime. The old Kubernetes cells are not on main. See
[THESIS.md](THESIS.md) for the list.
