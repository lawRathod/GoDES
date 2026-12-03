# system: `raft` — three real Consul servers, i.e. hashicorp/raft in its shipped form

A **production-shaped three-voter raft cluster** in its own namespace (`raft`), deployed by the lab's
conventions (kustomization, exact image tag, labelled namespace). It is a **counterpart to demonstrate
against**, not an experiment: no fault, no verdict, no claim of its own (lab contract item 9).

```
make raft                      # apply the system (the lab's root Makefile derives this target from kustomization.yaml)
kubectl -n raft get pods       # consul-0, consul-1, consul-2
port-forward any pod to 8500   # Consul UI + HTTP API (see "Reaching it")
kubectl delete namespace raft  # teardown; the PVCs go with it, so this is also the reset
```

## Why Consul, and what "prod image" had to mean here

`hashicorp/raft` is a **library**. There is no upstream `raft` server image, and the in-process bench
(`spotlight/raft/`) drives it directly, so "the raft setup we have in our bench, as a production image" cannot
be a pull of the bench. Consul is the product that ships that library, so this system is **hashicorp/raft as
Consul configures and runs it**: real TCP, real WAL on a real volume, real elections, real leadership transfer.

The provenance is checkable, and the check matters because Consul vendors its own copy:

| what | value | how it was checked |
|---|---|---|
| image | `hashicorp/consul:1.20.2` | exact tag, pulled and run (lab contract item 8) |
| raft vendored by Consul 1.20.2 | **`github.com/hashicorp/raft v1.7.0`** | `curl -s https://raw.githubusercontent.com/hashicorp/consul/v1.20.2/go.mod \| grep hashicorp/raft` |
| raft the bench drives | `v1.8.0` | this repo's `go.mod:175` |
| the RPC under test | **byte-for-byte the same** | quoted below |

The handler our TimeoutNow finding names is unchanged between the two versions — unconditional, no term, no
sender check, no "am I already leader":

```go
// systems/raft, v1.7.0:2210-2215          // and v1.8.0:2232-2237, identical
func (r *Raft) timeoutNow(rpc RPC, req *TimeoutNowRequest) {
        r.setLeader("", "")
        r.setState(Candidate)
        r.candidateFromLeadershipTransfer.Store(true)
        rpc.Respond(&TimeoutNowResponse{}, nil)
}
```

So the *mechanism* of the finding is present in this product. The numbers are not: see "Verifying the bench
finding on this cluster".

## What it is

| piece | what | why |
|---|---|---|
| `consul-0..2` | three `consul agent -server` pods, `bootstrap_expect = 3` | raft is only a consensus protocol from 3 voters up; two voters tolerate no failure, one cannot show a transfer at all |
| headless Service `consul` | serf-lan 8301, raft 8300, HTTP 8500, with `publishNotReadyAddresses: true` | pods find each other by `<pod>.consul.raft.svc.cluster.local`; publishing not-ready addresses is what lets a `bootstrap_expect=3` first boot converge instead of deadlocking |
| `podManagementPolicy: Parallel` | all three pods start at once | with `OrderedReady`, pod-0 waits for a quorum that needs pod-1 and pod-2, and none of them ever becomes Ready |
| 1 GiB PVC per pod | raft log + snapshots | "does a follower catch up from a snapshot after a restart" is unanswerable if the log dies with the pod |
| `ui_config { enabled = true }` | Consul's own UI on 8500 | free in this image, and its Raft page is the most direct answer to "what are my nodes doing" |
| telemetry | `prometheus_retention_time = "60s"`, `disable_hostname = true` | without the retention setting `/v1/agent/metrics?format=prometheus` returns an empty body and every panel is blank |

Timings are the library's defaults as Consul sets them (`performance.raft_multiplier = 1`): **heartbeat
1000 ms, election 1000 ms, leader lease 500 ms**. They are deliberately NOT tuned to the bench's
50/250/25 ms world: this leg exists to show that the *shape* of a finding survives the product's own timing,
not to reproduce the bench's millisecond numbers.

## Reaching it

```sh
kubectl -n raft port-forward pod/consul-0 8500:8500     # UI at http://localhost:8500/ui
kubectl -n raft exec consul-0 -- consul info | sed -n '/^raft:/,/^runtime:/p'
kubectl -n raft exec consul-0 -- consul operator raft list-peers
```

`consul info` is the **ground truth** for the fields the metric set does not carry: `term`, `state`,
`last_contact`, `fsm_pending`, `commit_index`, `last_log_term`. `list-peers` names the leader, the applied
index and how far each follower trails.

## Metrics

Scraped through the lab's Prometheus by annotation, on port 8500, path `/v1/agent/metrics`, query
`format=prometheus`. That path is the reason the lab's Prometheus relabeling grew two **opt-in** rules
(`prometheus_io_path` and `prometheus_io_format`): every other pod in the lab still exposes `/metrics`, and a
path alone is not enough because Prometheus escapes a `?` inside `__metrics_path__`, so the query has to be set
as `__param_format`.

What is worth knowing before writing a query against this system — all verified on the live cluster, not read
off the docs:

| metric | what it really is |
|---|---|
| `consul_server_isLeader` | **the role gauge**. 1 on the leader, 0 elsewhere. Use this for "who leads now" |
| `consul_raft_state_leader` / `_candidate` / `_follower` | **transition counters**, not state. `rate()`/`increase()` them for churn; never `sum()` them for a leader count |
| `consul_raft_leader_lastContact` | leader-side age since each follower was last contacted (ms) — the quantity compared against `LeaderLeaseTimeout`. Leader-only, so it is also the lease's own thermometer |
| `consul_raft_replication_heartbeat` / `_appendEntries_rpc` | leader-side per-peer RPC RTT, labelled by `peer_id` |
| `consul_raft_rpc_appendEntries` / `_processHeartbeat` | follower-side processing time |
| `consul_raft_commitTime`, `leader_dispatchLog`, `fsm_apply`, `fsm_enqueue`, `snapshot_persist`, `rpc_installSnapshot` | summaries in **ms**; `quantile` lines are the agent's reservoir quantiles, so `_sum/_count` and `{quantile=...}` can disagree on a short window |
| `consul_raft_thread_main_saturation` / `_fsm_saturation` | the single-threaded hot spots — the main-loop mechanism, as a percentage |
| `consul_raft_wal_*` | the raft log as the WAL sees it: appends, entries/bytes written, segment rotations, head/tail truncations, oldest segment age |
| **absent** | `raft.peers` and `raft.verify_leader` are documented but **event-emitted**: the endpoint only reports series updated inside the retention window (`60s`), so they show up during a membership change and then vanish. `members_servers` and the replication summaries are the ones that stay. Raft's **term has no metric at all** |

`retention = 60s` is a property of the endpoint, not of Prometheus: a panel built on an event-emitted series is
green for a minute and empty forever after. That trap is written into the dashboard's own text panel.

## Dashboard

`observability/dashboards/consul-raft.json` (uid `consul-raft`, in the `faultlab` folder,
`http://localhost:3000/d/consul-raft`). Deliberately a **typical operational view**, not a finding view:

| row | answers |
|---|---|
| cluster & leadership | is there exactly one leader, three members, and is autopilot happy — and which pod is leading |
| leadership churn | leader transitions and election attempts per 5m. Every bump should be explained by a restart, a transfer, or a fault you injected |
| lease and commit path | `lastContact` against the 500 ms lease, commit latency, leader disk write, FSM enqueue/apply, heartbeat and AppendEntries RTT on both ends |
| log, snapshot and disk | apply gap, log growth, snapshot persist/install, WAL writes, segment rotation, head vs tail truncation |
| saturation and resources | raft main/FSM thread saturation, pod CPU/memory/network from cAdvisor, Go runtime |

Every expression was checked against a live Prometheus by `scripts/verify-observatory.sh`, which is how the
`raft.peers`/`verify_leader` trap above was found: a mistyped or absent metric is valid PromQL and renders an
empty panel that reads like "nothing happened".

## Verifying the bench finding on this cluster

Two of the three claims in `2026-10-27-raft-replayed-timeoutnow.md` are reachable here, one is not.

**Reachable — the transfer path is real.** Verified end to end on this cluster (2026-11-02):

```sh
# id optional; without it raft picks the peer with the highest match index
kubectl -n raft exec consul-0 -- \
  curl -s -X POST 'http://127.0.0.1:8500/v1/operator/raft/transfer-leader'
# {"Success":true}

kubectl -n raft exec consul-0 -- consul info | grep -E 'state|term'
```

Observed: leadership moved `consul-0` → `consul-1`, and the dashboard moved with it —
`consul_server_isLeader` flipped, `increase(consul_raft_state_leader[15m])` incremented on the new leader,
`increase(consul_raft_state_candidate[15m])` with it. That is a real `TimeoutNow` on a real TCP connection, and
the churn counters are what an extra, unnecessary election costs.

**Reachable — the lease boundary.** A `NetworkChaos` delay on port 8300 (all raft traffic, both directions)
walks the same ladder the bench walked, scaled ~20x: the flip sits between the 500 ms lease and the 1000 ms
election timeout, and the mechanism shows in `consul_raft_leader_lastContact` climbing toward 500 ms **before**
any follower campaigns. Suggested rungs: 300 / 450 / 600 / 900 ms, with a window, and the definition of
"absorbed" being the one the bench used — every client write still commits.

**Not reachable — the *replay* itself.** The finding is about an **at-least-once RPC**: a second copy of a
`TimeoutNow` delivered to the handler after the transfer completed. netem's `duplicate` action duplicates
*packets*, and TCP deduplicates, reorders and retransmits — it never hands the application a second request.
That half stays in the overlay and is labelled `fault-model-only` in the lab's vocabulary (contract item 5), for
the same reason the experiment record gives. Producing it here would need an L7 proxy in front of port 8300
that parses raft's framing — a declared departure, so it would live under `systems/overlays/raft-<arm>`, never
in this base.

## What this system deliberately does not claim

- **No TLS, no ACLs, no gossip encryption.** A lab on a laptop, in a namespace you delete. Consul logs the
  missing-encryption warning on purpose, and it is not a finding.
- **No required anti-affinity.** The cluster is a single node (k8s/README.md, "Venue"); a *required* rule would
  leave two pods Pending forever. The rule is `preferred`, so a multi-node cluster still spreads them.
- **One datacenter, no mesh, no autopilot tuning.** Nothing here exercises Consul's product surface; the raft
  group is the subject.
- **No persistence guarantee beyond the PVC.** The storage class is the cluster default, and it is `Delete`, so
  the namespace teardown remains the reset.
- **Not a latency benchmark.** cAdvisor's 5s housekeeping and Docker Desktop's shared kernel put a floor under
  what this leg can claim about real millisecond numbers — which is exactly why the *shape* is the claim.
