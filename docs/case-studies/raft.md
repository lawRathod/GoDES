# raft: a leader lease turns a slow link into a cluster that cannot commit

**System:** `hashicorp/raft` v1.8.0, three voters, a constant delay on every transport write in
both directions.

**Cells:** [`EXPERIMENTS.md` §3](https://github.com/lawRathod/GoDES/blob/main/EXPERIMENTS.md).

## Mechanism

Raft's followers start an election when they hear nothing for an election timeout. `hashicorp/raft`
adds a check on the leader: if the leader has not heard from a quorum within
`LeaderLeaseTimeout`, it resigns. The contact age is reset by any successful replication or
heartbeat RPC, so the relevant quantity is the **round trip**, not the one-way delay.

```text
commits stop  <=>  2d > lease + minCheckInterval
```

`minCheckInterval` is 10 ms. At the library defaults (`lease 500 ms`, `heartbeat 1000 ms`,
`election 1000 ms`) the boundary is a one-way delay of 256 ms.

## One cell

```sh
RAFT_LOG=WARN DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  ./scripts/bench.sh raft -faults slowlink -seed 1 -budget 200s \
  -record out/thesis/raft/def-d256 -- -run '^TestLeaseBoundary$' -timeout 260s
```

## Measured

| one-way delay | thesis | measured |
|---|---|---|
| 254 ms | 50/50 | 50/50, 0 changes |
| 256 ms | 1/50, 8 lease resignations, contact age 510 ms | 1/50, 8 lease resignations, contact age 510.0 ms |
| 17 ms at lease 25 | 50/50 | 50/50 |
| 18 ms at lease 25 | 1/50 | 1/50, 8 resignations |
| 42 ms at lease 75 | 50/50 | 50/50 |
| 43 ms at lease 75 | 1/50 | 1/50, 8 resignations |

When the delay is removed, service returns without intervention: 119 ms after a 5 s heal at
100 ms one-way, against the thesis's 116 ms. The state lasts exactly as long as its trigger, so it
is **not** metastable.
