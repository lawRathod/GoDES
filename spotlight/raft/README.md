# spotlight/raft

`hashicorp/raft` v1.8.0, three voters, running inside a `testing/synctest` bubble on a simulated
clock and network. No raft code is reimplemented: the cluster is upstream raft from the module
cache.

## Run

```sh
# the drawn world
go tool godes bench raft

# one boundary cell: 256 ms one-way at the library defaults
RAFT_LOG=WARN DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  go tool godes bench raft -faults slowlink -seed 1 -budget 200s \
  -record out/thesis/raft/def-d256 -- -run '^TestLeaseBoundary$' -timeout 260s
```

`RAFT_LOG=WARN` is required when a check reads a resignation or a contact age. The `slowlink`
profile is overridden to every write, open-ended, anchored at the drive mark; without
`DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0` it is a different fault.

## What is here

| file | |
|---|---|
| `bench_test.go` | `TestBench` (drawn world) and the non-voter transfer arm |
| `lease_boundary_test.go` | the boundary, direction, heartbeat and heal cells |
| `config.go` | the world a seed draws |
| `system.go`, `gate.go` | the real cluster, transport gate and peer-delay arms |
| `checks.go` | the invariants, including `commands_applied` and `leadership_churn` |
| [`docs/case-studies/raft.md`](../../docs/case-studies/raft.md) | the full case study, evidence register and cell inventory |

## The result

Commits stop when the round trip exceeds the leader lease plus the 10 ms check interval:

```text
commits stop  <=>  2d > lease + minCheckInterval
```

At the library defaults (`lease 500`, `heartbeat 1000`, `election 1000` ms) the boundary is a
one-way delay of 256 ms. The state ends with the delay, so it is not metastable. Read
[the case study](../../docs/case-studies/raft.md).

The older multi-node harness and its `RAFT_CONFIG`/`experiment.sh` instructions are not part of
this tree; this bench is the entry point.
