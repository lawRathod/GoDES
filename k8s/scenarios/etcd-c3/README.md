# etcd-c3 — the three-member cycle on Kubernetes

**Evidence class:** `realistic`. A fixed registry key set overwritten in rotation, a short burst,
periodic auto-compaction and the real `etcd-defrag` CronJob. The 3× `replicas` and peer DNS are
the only departure from `scenarios/etcd-registry-story`, which is the single-member world K.

This is the cluster arm for the bench's `TestMetastableCluster` (C3). The thesis's C3 row uses a
**10 s** poll; a Kubernetes CronJob cannot run more often than **one minute**. The cluster therefore
does not reproduce the thesis's 10 s duty/episode numbers. It reproduces the same cycle with the
cluster's real repair interval, and is compared with a bench cell at that same 60 s interval.

## Run

```sh
cd k8s
kubectl apply -k scenarios/etcd-c3
kubectl -n faultlab-etcd-c3 wait --for=condition=ready pod/etcd-0 pod/etcd-1 pod/etcd-2 --timeout=240s

# three local endpoints, one per member
for i in 0 1 2; do
  kubectl -n faultlab-etcd-c3 port-forward pod/etcd-$i $((23791+i)):2379 \
    >/tmp/pf-etcd-$i.log 2>&1 &
done

cd spotlight/etcd
# live set: 200 keys of 4 KiB
go run ./cmd/storyclient -endpoints http://127.0.0.1:23791,http://127.0.0.1:23792,http://127.0.0.1:23793 \
  -keys 200 -value 4096 -workers 16 -fill

# the cycle: 18 writes/s, 600-write burst over 2 s at 30 s, 300 s
go run ./cmd/storyclient -endpoints http://127.0.0.1:23791,http://127.0.0.1:23792,http://127.0.0.1:23793 \
  -keys 200 -value 4096 -rate 18 -horizon 300s \
  -burst-at 30s -burst-writes 600 -burst-window 2s \
  -workers 8 -retry 250ms -queue-cap 4096 -out /tmp/c3.csv -label c3
```

`storyclient` accepts a comma-separated `-endpoints` list; that is why one process can use all
three members rather than a single load-balanced service address.

Control: the same command with `-burst-writes 0` on a fresh member set.

## Measured

Armed run, seed-less cluster, **one 300 s run** and one control (cluster cells are not seeded
replays):

| quantity | cluster | bench, same 60 s poll |
|---|---:|---:|
| accepted writes | **1 276** | **1 212** |
| refused attempts | 8 340 | 8 472 |
| queue at end | 4 096 (cap) | 4 096 (cap) |
| dropped by queue cap | 620 | 670 |
| alarm duty over 300 s | **0.887** (266/300 s) | **0.899** |
| alarm rises / episodes | 5 | 4 |
| file at end / live data | 2 445 312 / 1 175 552 B | — |

The bench column is `TestMetastableCluster` at `rate=18`, `burst=600/2s`, `quota=2 200 000`,
`poll_ms=60000`, `horizon=300000`.

Control: **5 400 accepted, 0 refused, alarm 0/299 s, queue 0, db 1 462 272 B**. The bench
control at the same 60 s poll accepted 5 386, refused 0.

## What holds and what does not

**Holds:** three members, the cluster-wide `NOSPACE` alarm, the queue cap, and the cycle at
18 writes/s with the real 60 s `etcd-defrag` repair. The matched bench cell predicts the cluster's
duty within **1.2 percentage points** and its accepted count within **5 %** (1 212 vs 1 276).

**Does not hold:** the thesis's C3 row at a **10 s** poll (duty 0.831, 14 episodes in 180 s,
accepted 15.1/s). A CronJob cannot be scheduled below one minute; the cluster is a different
repair interval, so those numbers are bench-only. Do not quote them as cluster-confirmed.

Raw CSV: `out/investigate/k8s-c3/run.csv` (armed) and `control.csv` (control). The matched bench
records are under `out/investigate/k8s-c3/bench-p60*/`.

The `etcd-defrag` log confirms it defrags each member in turn and disarms the cluster-wide alarm.
```
[Before defragmentation] endpoint: ... dbSize: 2 269 184 dbSizeInUse: 1 470 464
[Post defragmentation]  endpoint: ... dbSize: 1 249 280 dbSizeInUse: 1 241 088
...
The defragmentation is successful.
Found NOSPACE alarms
Auto-disalarm operation completed successfully
```

## Teardown

```sh
kubectl delete namespace faultlab-etcd-c3
```

The volume is `emptyDir`, so deleting the pods is also the reset between cells.
