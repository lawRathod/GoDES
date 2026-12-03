# system: `temporal`

A **production-shaped Temporal deployment** on the lab cluster, in its own namespace (`temporal`), reachable by
scenarios from across the namespace boundary. It is not an experiment: it has no fault, no verdict and no
README claim. Scenarios are **clients of it**.

```
make temporal              # the system (namespace + Postgres + schema Job + server)
make list                  # then pick a scenario to measure against it
```

Teardown is by name, because a system is not a scenario and carries no `faultlab-` prefix:

```
kubectl delete namespace temporal      # Postgres data goes with the volume
```

## Why it is a system and not a per-scenario stack

Both Temporal scenarios used to carry a byte-identical copy of this stack (server, Postgres, schema Job,
config). The copies were identical because they *were* the same thing: `diff` of the two server configs showed
one comment about `maxConns` and nothing else. Two copies of production infrastructure, each growing its own
edits, is drift with a lab coat on.

It also inverts the dependency the way production has it: a scenario is a **client**, and the client's only
knowledge of the system is the address it dials —

```
temporal-frontend.temporal.svc.cluster.local:7233          # gRPC (frontend)
temporal-frontend.temporal.svc.cluster.local:8000/metrics  # the server's own Prometheus endpoint
```

Both Services are `LoadBalancer`, so on Docker Desktop they are also published on the host's localhost, which
is how a host-driven scenario's client (run from a host shell, not a pod) reaches the system without
a tunnel.

## What is version-locked, and what is not

| setting | value | why |
|---|---|---|
| `maxConns` / `maxIdleConns` (both stores) | `5` | **The one number a scenario depends on.** 5 was chosen for a tight persistence-pool substrate — the partition-poisoning scenario, retired 2026-10-23 — where the server's own internal RPCs queue on persistence, which is how a reader's validation and its forward retry stay slow while a poller's state goes stale. The upstream template default is 20. A scenario that needs a different pool must add a patch overlay, not edit this file. |
| `numHistoryShards` | `4` | Template default, but fixed for the life of the cluster's data, so stated rather than inherited. |
| `matching.useNewMatcher` | `false` (`assets/dynamicconfig.yaml`) | The classic matcher is pinned rather than inherited: it is the matcher the partition-poisoning finding (retired 2026-10-23) was measured in. Delete that block for the production-default arm; that is a scenario decision made by patching the system, and the reason the arms below exist. |
| server / admin-tools / UI images | exact tags (`1.32.1`, `2.55.0`) | Lab contract item 8: a server whose build can change between runs is not an experiment. |

## Fault arms (`systems/overlays/`)

Two declared departures from "an ordinary deployment", both of which patch the **server pod** and therefore
belong to the system rather than to a scenario. Neither is applied by `make temporal`.

| arm | what it does | replay |
|---|---|---|
| `temporal-fault-latency` | 10 ms netem on all four service ports, via a sidecar | `make temporal-fault-latency` |
| `temporal-patched-server` | bind-mounts a hand-built server binary that removes `MustOffer`'s forward-error escape | `make temporal-patched-server` |

They live in `systems/overlays/<system>-<arm>/`, one level outside the system's directory, because kustomize
reports a base that *contains* the overlay as a cycle (`resources: ../..` → "must resolve to a file"). Each
arm's `kustomization.yaml` carries its own rationale and its own revert recipe; **reverting needs the
`kubectl delete statefulset temporal-server` step in between**, because `kubectl apply` merges container lists
by name and would otherwise leave the sidecar behind while looking fault-free.

## The UI is not in the base

`ui.yaml` is a sibling, applied by hand:

```
kubectl apply -f systems/temporal/ui.yaml      # port-forward or the LoadBalancer on :8080
```

It is ~1 GB resident, and no scenario in the tree currently has anything to *look at*: a finding's evidence is a
verdict line and a computed ratio, neither of which a UI shows. Paying for it on every run of every
scenario is how this lab runs out of memory.

## Hazards

- **The namespace is shared state, not just a neighbour.** Postgres holds both stores, so scenarios see each
  other's task rows and executions. The "one scenario at a time" rule is now load-bearing for the *data* as
  well as for timing: a scenario that counts task rows counts another scenario's too.
- **Migrations are ordered, not raced.** The schema Job writes a `faultlab_schema_ready` marker only after
  *both* stores are migrated, and the server waits for it; the server checks every store's schema version and
  exits on a mismatch. Waiting on the `temporal` store alone is the race that produced
  `Expected 1.14 ... Actual 1.12` and a restart loop.
- **`kubectl apply` cannot resize or re-template a running StatefulSet's pod** in ways you might expect;
  after changing the pod spec, delete the pod (or the StatefulSet, when a mount changed).
- **Footprint**: Postgres ~1 GiB limit, server 1 GiB requested / 3 GiB limit, UI ~1 GB. Fine alone on this
  cluster; not alongside an overlay bench sweep.
