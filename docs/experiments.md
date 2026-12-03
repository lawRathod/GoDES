# Experiments

The thesis index is
[`THESIS.md`](https://github.com/lawRathod/GoDES/blob/main/THESIS.md): one entry per experiment,
with the cells, seeds and the command `go tool godes repro <experiment>` that runs them with
their controls.

The full catalogue — one `go tool godes bench` command per cell, the world knobs and the number the
thesis reports — is
[`EXPERIMENTS.md`](https://github.com/lawRathod/GoDES/blob/main/EXPERIMENTS.md).
The measured results are in
[`REPRODUCTION-REPORT.md`](https://github.com/lawRathod/GoDES/blob/main/REPRODUCTION-REPORT.md).

This page is the short path.

## Prerequisites

```sh
# once on go1.27.3 (the overlay is pinned)
go tool godes overlay gen
go tool godes overlay verify

# no sibling checkouts: temporal, raft, nats, asynq, etcd and Tasqueue resolve from their modules
```

## One cell

A cell is one bench, one world, one seed. The canonical entry point is `go tool godes bench`:

```sh
# one raft cell: 256 ms one-way delay at the library defaults
RAFT_LOG=WARN DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  go tool godes bench raft -faults slowlink -seed 1 -budget 200s \
  -record out/thesis/raft/def-d256 -- -run '^TestLeaseBoundary$' -timeout 260s
```

Expected: `applied=1/50`, eight lease resignations, contact age `510.0 ms`.

The same shape works for every system; the catalogue has the environment for each.

## Safe execution

Several Temporal cells allocate more than 2 GB. Run them **one at a time**, in a cgroup:

```sh
systemd-run --user --scope --collect \
  -p MemoryMax=3G -p MemorySwapMax=1G -p MemoryHigh=2500M \
  -- env GOMEMLIMIT=2GiB TMPDIR=/var/tmp/godes \
  go tool godes bench temporal ...
```

The 690 s Temporal worlds did not finish within 10–15 minutes on a 9 GiB WSL host; the catalogue
says so rather than pretending they ran.

## What is in the catalogue

| system | cells | what it covers |
|---|---|---|
| Temporal | T-01…T-11 | downstream timeout loop, congestion, worlds A/B/N, Poisson arrivals, remedies, schedule-to-start deletion |
| etcd | E-01…E-12 | cost per write, t_latch, lifecycle, gauges, cycle, poll interventions, three members |
| raft | R-01…R-08 | lease boundary, tipping grid, interventions, heartbeat, recovery |
| Tasqueue | Q-01…Q-02 | unroutable job, panic |

Kubernetes cells are catalogued in
[`k8s/THESIS.md`](https://github.com/lawRathod/GoDES/blob/main/k8s/THESIS.md); they need a cluster.
