# raft-lease-boundary — the leader lease under a constant one-way delay

**Evidence class:** `realistic`. A constant delay in both directions is an ordinary congested
network; nothing in the scenario needs a model-only fault. The injected fault is a raft-transport
delay inside the node (every outbound RPC sleeps `d`, pipeline included), **not** `tc netem`. That
is a recorded deviation from the pre-registration (`PREREG-rq5-cluster.md`), because Chaos Mesh is
not installed and `apk add iproute2` fails offline.

**System under test:** `k8s/scenarios/raft-lease-boundary` runs three `hashicorp/raft` voters at
the library's defaults (`heartbeat 1000`, `election 1000`, `lease 500` ms). It is the cluster
counterpart of `spotlight/raft`'s `TestLeaseBoundary` (ch. `raft_case_study`, Table
`tab:RaftVenues`).

## What is claimed

Commits stop once the round trip exceeds the leader lease plus the 10 ms check interval. At the
defaults the boundary is a one-way delay of **256 ms** (`2d = 510 ms`). The cluster has a band, not
a sharp edge, because its clock is real:

| cell | one-way delay | expected |
|---|---|---|
| `DEF-d250` | 250 ms | full service in 3 of 5; no run without service |
| `DEF-d260` | 260 ms | 3 of 5 fully served, the other two lose 3 of 4 writes; 7 lease resignations, 0 stale |
| one-way 516 ms | 516 ms | no service in 5 of 5; 20 lease resignations, 1 stale |
| lease 25, 12 ms | 12 ms | some writes lost in every run, none loses all |
| lease 25, 14 ms | 14 ms | no service in 4 of 5 |
| lease 25, 16 ms | 16 ms | no service in 5 of 5 |
| contact age at the failing check | — | 500.7–520.5 ms against a 500 ms lease |

At 250 ms three of five are fully served and none is left without service. At 260 ms, 10 ms of
round trip past the condition, the classes cross: three of five are still fully served and two lose
three of their four writes. The one-way 516 ms cell is the only two-way/one-way cluster cell that
reaches "no service".

## Build

The node image is built from this worktree; there is no upstream `raft` server image. The
`faultlab-raftnode` image and its Dockerfile live with the sibling scenario
`k8s/scenarios/raft-replayed-timeoutnow`, which uses the same binary:

```sh
cd /path/to/godes/k8s/scenarios/raft-replayed-timeoutnow
./build.sh                       # host build + docker build + bumps that scenario's tag
```

Then set this scenario's `images.newTag` in `kustomization.yaml` to the tag `build.sh` printed.
The tag is an ordinal on purpose: containerd keeps its own copy per tag, and a reused `:dev` has
been measured serving the old binary (k8s/README.md item 8).

## Run one cell

```sh
cd k8s
kubectl apply -k scenarios/raft-lease-boundary
kubectl -n faultlab-raft-lease-boundary rollout status sts/raft-node --timeout=290s

# the delay is a per-node HTTP knob, so a repetition does not restart the cluster
set_delay() {
  for p in raft-node-0 raft-node-1 raft-node-2; do
    kubectl -n faultlab-raft-lease-boundary exec "$p" -- \
      wget -qO- --post-data=1 "http://127.0.0.1:2112/delay?ms=$1" >/dev/null
  done
}
set_delay 260

kubectl -n faultlab-raft-lease-boundary exec raft-node-0 -- faultlab-raftnode -mode=load \
  -load-nodes=raft-node-0.raft-node:2112,raft-node-1.raft-node:2112,raft-node-2.raft-node:2112 \
  -load-every=200ms -load-dur=8s

set_delay 0
```

The load tool prints one `LOAD` line: `baseline_rtt_p50_ms`, `offered`, `ok`, `changes`. At 260 ms
a one-way delay the expected line is `offered=15 ok=15 changes=0`; the thesis quotes the matching
bench cell (`applied=1/50`, eight lease resignations). At 516 ms one-way the expected line is
`ok=0`.

For the lease-25 cells, change the StatefulSet args (`-hb=50 -el=250 -lease=25`) and set the delay
to 12/14/16 ms. For the recovery cell, apply a 520 ms delay, wait 5 s, then set it to 0 and run the
load tool for 8 s; service returns in 0.51–1.58 s.

## Teardown

```sh
kubectl delete namespace faultlab-raft-lease-boundary
```

The PVCs go with the namespace, so this is also the reset.
