# Thesis reproduction report

The thesis's exact reproduction is the **`v0.1.0-thesis`** tag, not a command on main.

```sh
git worktree add /tmp/godes-thesis v0.1.0-thesis
cd /tmp/godes-thesis
```

The tag carries the source, the experiment manifest, the drivers and the pinned toolchain the
manuscript used. Follow its `README.md` and `EXPERIMENTS.md`; main's `godes` command surface did not
exist in that tree.

## What main carries

Main ports a subset of the thesis experiments to JSON sweep specs:

- etcd: the showcase armed/control pair, the showcase burst threshold, the T1 ladders at 2 MiB and
  16 MiB, and the recovery storm;
- Temporal: the zombie storm, congestion worlds A and A-exp-service, and the multinode crash,
  partition, reset, stall, pause and pct cells.

[`EXPERIMENTS.md`](EXPERIMENTS.md) lists every spec and the results measured on main.
[`THESIS.md`](THESIS.md) lists what is ported and what is not.

## What has changed since the thesis

Phases 0–7 changed the runtime: the root module is standard-library only, the benches have their
own modules, the runtime overlay is generated per supported Go release, the scheduler is
selectable, faults can target nodes and links, files are simulated per node, and replay, view and
shrink exist. A thesis number and a number from main are therefore comparable only when the
source, toolchain, cell and seed are the same. The ported specs have not all been rerun against the
current runtime; quote a main number only from a record made on main.

## What the thesis claimed that is not on main

- The full etcd (77 cells) and Temporal (112 cells) manifests are not sweep specs. The tests and
  knobs for many remain, but the manifest has not been converted or rerun.
- The Kubernetes cells are not on main and are not runnable here.
- The raft and Tasqueue benches are not on main. Their thesis cells live in the tag.

## Where to look

- [`THESIS.md`](THESIS.md): the ported experiment table and the unported remainder.
- [`EXPERIMENTS.md`](EXPERIMENTS.md): current specs, commands and measured results.
- [`docs/guides/benchmarks-and-experiments.md`](docs/guides/benchmarks-and-experiments.md):
  the sweep schema and the reading tools.
