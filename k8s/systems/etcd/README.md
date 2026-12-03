# system: `etcd`

A **production-shaped single-member etcd** in its own namespace (`etcd`), deployed by the lab's conventions
(`kustomization.yaml`, exact image tag, labelled namespace). It is a **counterpart to demonstrate against**,
not an experiment: no fault, no verdict, no claim of its own.

```
make etcd                     # apply the system (the lab's root Makefile derives this target from kustomization.yaml)
systems/etcd/demo.sh          # fresh-apply it and run the two quota findings end to end
systems/etcd/demo.sh --keep   # same, but leave it running (metrics: port-forward 2381)
kubectl delete namespace etcd # teardown, by name
```

Two attempts are comparable because the system is **fresh-applied between them**: the namespace is deleted
(which takes the `emptyDir` with it), then rendered and applied again, so both start from the same zero. The
data is `emptyDir` on purpose — resetting must not depend on a StorageClass or on remembering to delete a PVC.
The quota override is the one permitted knob, and `demo.sh` prints it on its own line (`QUOTA=4194304 …`).

## Why this exists, and why not the cluster's own etcd

etcd's space quota is a **per-process** flag (`--quota-backend-bytes`), so it cannot be scoped to a namespace.
Driving the control-plane member to NOSPACE would take the API server read-only, which is not a demonstration
anyone wants on their own cluster. This system is a *real* etcd — real binary, real volume, real network, real
kernel — with a deliberately small quota (8 MiB), so the only thing at risk is a namespace.

## What it demonstrates

The pair of numbers is the whole story, and `demo.sh` prints them at every step:

| field | meaning | Prometheus name |
|---|---|---|
| `dbSize` | bytes **allocated** in the backend file — what the quota compares | `etcd_mvcc_db_total_size_in_bytes` |
| `dbSizeInUse` | bytes actually reachable — what dashboards usually watch | `etcd_mvcc_db_total_size_in_use_in_bytes` |

**Finding 1 — the quota counts the file, not the data.** Overwriting a key writes a new mvcc revision and
keeps the old one as history; compaction deletes that history *inside* the file, but bbolt never shrinks the
file, so the allocated size — the number the quota reads — stays where it was, free pages included. Measured
on the bench: a 512 KiB quota went read-only with **52 KB of live data**, and after a compaction the in-use
gauge read **29.7 %** while the write was still refused.

**Finding 2 — NOSPACE is a second, independent gate.** Crossing the quota raises the alarm, and the alarm
blocks writes by itself (`applierV3Capped`) regardless of size. Recovery is `compact → defrag → disarm`, and the
order is load-bearing: a disarm issued while the file is still over the quota is undone by the very next write,
so **`disarm → defrag` needs a second disarm**. Measured: the member stayed read-only at **4.7 % of quota in
use** until the defrag.

## What `demo.sh` runs

| step | does | what to look for |
|---|---|---|
| 0 | baseline | both numbers tiny and equal |
| 1 | 1 000 writes over 25 keys | `dbSize` climbs far past the ~100 KB of live data — the file grows per **write**, not per key |
| 2 | fill past the quota | first refusal is `etcdserver: mvcc: database space exceeded`; `dbSize` over the quota; alarm `NOSPACE` |
| 3 | compact | **`dbSize` does not move**; `dbSizeInUse` drops |
| 4 | disarm, then write | still refused while `dbSizeInUse` is far under the quota — finding 1 |
| 5 | defrag, then disarm | `dbSize` falls below the quota; the write is **accepted** — finding 2 |
| 6 | the trap | disarm before the defrag, and the next write re-raises NOSPACE: a second disarm is needed |

## Dashboard

`k8s/observability/dashboards/etcd-quota-demo.json` (uid `etcd-quota-demo`, Grafana folder `faultlab`) is the
panel set for this member. The pod opts into the lab's scrape job with
`prometheus.io/scrape: "true"` / `prometheus.io/port: "2381"`, so nothing else is needed.

```
make obs && make etcd
kubectl -n faultlab-observability rollout restart deploy/prometheus   # a new scrape target needs this
kubectl -n faultlab-observability port-forward svc/grafana 3000:3000  # http://localhost:3000 -> folder "faultlab"
```

What it shows, in the order the demo hits it:

| panel | what it proves |
|---|---|
| **Allocated ÷ quota** (stat, thresholded at 100 %) | the number the write gate reads: `b.be.Size()` |
| **In use ÷ quota** (stat) | the number dashboards usually watch — it can be well under 100 % while writes fail |
| **Fragmentation** (stat: allocated − in use) | free pages inside the file: why a compacted member looks empty and behaves full |
| **The divergence** (timeseries + quota line) | compact drops the blue line, doesn't move the yellow one; defrag drops the yellow one |
| **Revisions / file growth** | the file grows per *write*, not per key |
| **WAL fsync + backend commit p99** | the device view the disk findings were measured against |
| **has leader / leader changes** | cluster health, deliberately separate from quota |
| **text panel: no alarm metric** | etcd exports **no** gauge for NOSPACE — checked in `server/etcdserver/metrics.go` and `server/storage/metrics.go`. The state exists only in `etcdctl alarm list`, `GET /health` (503, `ALARM NOSPACE`) and the write error, which the panel spells out with the commands |

That last panel is the reason the dashboard is not enough on its own: after the file crosses the quota, every
number here can look healthy while every write is refused.

## Measured on a real cluster (Docker Desktop, 2026-10-31)

The first run of this system, therefore the numbers a reader can expect to see rather than the bench's:

| step | observed |
|---|---|
| 1 — churn | 1 000 writes over **25 keys** (102 400 B of live data) → `dbSize` **6 402 048 B = 76.3 % of an 8 MiB quota**, i.e. **63× the live data** |
| 2 — fill | bulk batches to ~60 %, then single 4 KiB writes; **refused at single write 318** with `etcdserver: mvcc: database space exceeded`; `dbSize` **8 384 512 (100.0 %)**, `dbSizeInUse` **8 142 848 (97.1 %)**, alarm `NOSPACE` |
| 3 — compact | `dbSize` **unchanged at 8 384 512 (100.0 %)** while `dbSizeInUse` fell to **2 113 536 (25.2 %)** |
| 4 — disarm, probe | **still refused**: `etcdserver: mvcc: database space exceeded`, at 25.2 % of quota in use — finding 1 |
| 5 — defrag, disarm, probe | `dbSize` **2 113 536 (25.2 %)**, alarm still listed, then the same 4 KiB probe is **accepted** — finding 2 |

Two operational details the real cluster taught that the bench could not:

- **The image is distroless** (`exec: "sh": executable file not found`). No shell, no `printf`, no `tr` in the
  pod — so the demonstration writes through `etcdctl txn` batches piped over stdin, built on the host. Three
  subtleties, each measured: an **empty** compare block routes every put into the *failure* block and prints
  `SUCCESS` while writing nothing; a stream must end with **three** newlines or etcdctl answers `EOF`; and a
  comparison has to be true by construction, hence the `__batch_sentinel` key.
- **The size of the probe write decides the answer.** The quota check reserves `256 + len(key) + len(value)`,
  so a 1-byte probe fits into the few kilobytes of headroom under the quota and reports `OK` where a 4 KiB
  write — the size the workload actually uses — is refused. Step 2 therefore crosses the boundary one key at
  a time (a 100-put batch reserves ~400 KB, so it stops *before* the file overshoots and a naive fill shows a
  cluster that a compaction alone rescues).

## Limits and status

- **Not yet executed by the author**: written in a sandbox with no cluster. The arguments, quota and
  `endpoint status` fields match the bench experiments, and `kubectl --dry-run=client` accepts the manifest,
  but expect a one-line tweak on first run (image tag, or `printf`/`tr` in the in-pod value generation).
- **Single member.** No quorum, no elections, no lease behaviour: those live in the bench cluster driver, not
  here.
- **8 MiB is a demonstration dose**, chosen so the episode fits in seconds. The accounting it exercises is
  size-independent; only the numbers scale.
- The system is **shared state** while it is up: a second `demo.sh` run against it (`--no-reset`) continues from
  where the first stopped, which is useful for showing the ordering trap and confusing for anything else. The
  default is a reset.
