# Benches

A bench is a declaration plus one experiment, not a test suite. The executable contract is
`runner.Bench[S]` in [`runner/bench.go`](../runner/bench.go); the design checklist is
[Writing good benches](../docs/learn/writing-benches.md).

## What is here

| Directory | What it is |
|---|---|
| [`etcd`](etcd/) | A real embedded etcd v3.7.2 member, its bbolt store and a `clientv3`, on a simulated disk and network. Quota, metastable, crash and fsync-window cells. |
| [`etcdwatch`](etcdwatch/) | Three embedded etcd v3.6.1 members and a multi-endpoint watch workload reproducing issue #20221, with the v3.6.2 control in `etcdwatch/fixed` and Antithesis SDK property checks. |
| [`cockroach`](cockroach/) | A real single-node CockroachDB v26.2.15 server and a SQL client, on a simulated disk and network. Bring-up and acknowledged-row cells. |
| [`temporal`](temporal/) | A real Temporal server and Go SDK, single-node and six-node layouts, the zombie storm, congestion and multinode fault cells. |
| [`../examples/kvstore`](../examples/kvstore/) | The three-node replicated key-value store tour, with five planted bugs. |

Each is its own Go module where it needs third-party dependencies. The root library stays
standard-library only.

## Running one

```sh
go tool godes bench list
go tool godes bench etcd -seed 1
go tool godes bench temporal -seed 1 -- -run '^TestBenchZombie$'
go tool godes bench ./examples/kvstore -seed 1
```

A registered bench name is a shortcut for the package directory and the tags it needs. Any package
directory with a `TestBench` works too.

## Experiments

An experiment is a JSON sweep spec under the package's `experiments/` directory, run with
`go tool godes sweep -spec <file>`. A cell is one process and one record; the sweep is resumable and
validates rows. There are no shell drivers.

The catalogue, the commands and the measured results are in
[`EXPERIMENTS.md`](../EXPERIMENTS.md). The thesis reproduction is the `v0.1.0-thesis` tag; see
[`THESIS.md`](../THESIS.md).

## Reading a run

```sh
go tool godes view <record.json|run dir|sweep root>
go tool godes replay <record.json>
go tool godes shrink <record.json>
go tool godes record check <root>
```

`record.json` holds the checks, world, fault schedule, scheduler, node identities, CPU ledger,
series, build identity and the inputs replay needs. `timeline.ndjson` holds the per-node 100 ms
grid, and `trace.events` the retained schedule trace.
