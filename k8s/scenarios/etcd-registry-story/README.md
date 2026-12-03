# etcd-registry-story — the rollout that never ended

**Evidence class:** `realistic`. A registry that overwrites one status key per worker is an
ordinary workload; etcd's `etcd-defrag` CronJob is a documented remedy. Nothing is injected at the
network layer.

**System under test:** one etcd v3.7.2 member (`quay.io/coreos/etcd:v3.7.2`) with a 64 MiB quota,
periodic auto-compaction, and the real `ghcr.io/ahrtr/etcd-defrag` CronJob every minute. It is the
cluster leg of `spotlight/etcd`'s world K (ch. 7 §EtcdCluster, Figure `fig:EtcdStory`).

## What is claimed

A member that compacts cheaply but must defragment locally can be held in a refusal → repair cycle
by a short burst, at an arrival rate it otherwise serves. The 64 MiB member takes 93 writes/s and a
20 000-write burst over 30 s; the CronJob repairs when the file passes 80 % of the quota and
disarms afterwards.

| quantity | thesis |
|---|---|
| headroom one repair leaves, H | measured per run |
| file cost per write, b_eff | measured per run |
| defragmentation time | measured per run |
| predicted boundary λ* = H/(b_eff·(P + defrag)) | 62 writes/s |
| story run | alarm up in 95 % of samples; queue grows to 45 000 writes |
| control | file stays below the quota; queue 0 |
| both arms | two runs each over a 32-minute horizon |

The member's `dbSize` (allocated file, what the quota reads) and `dbSizeInUse` (live data) are the
two gauges; the divergence is the mechanism.

## Apply

```sh
cd k8s
kubectl apply -k scenarios/etcd-registry-story
kubectl -n etcd-story wait --for=condition=ready pod/etcd-0 --timeout=240s
```

`etcd.yaml` uses `--auto-compaction-retention=RETENTION` as a literal placeholder so a cell states
its retention in the same command. The thesis's world K uses `5s`:

```sh
kubectl kustomize scenarios/etcd-registry-story \
  | sed 's#--auto-compaction-retention=RETENTION#--auto-compaction-retention=5s#' \
  | kubectl apply -f -
```

The CronJob's `--etcd-storage-quota-bytes` **must** equal the member's quota (64 MiB) or the rule
computes usage against the 2 GiB default and never fires. It already does.

## Run one arm

The client is the repository's own `storyclient`; it talks to the member through a port-forward, so
the cell's rate, burst, queue and horizon are command-line flags:

```sh
kubectl -n etcd-story port-forward svc/etcd 23791:2379 >/tmp/pf-23791.log 2>&1 &
PF=$!

# live set: 6 600 keys of 4 KiB, written once
go run ./spotlight/etcd/cmd/storyclient -endpoints http://127.0.0.1:23791 \
  -keys 6600 -value 4096 -workers 64 -fill

# the story arm: 93 writes/s, a 20 000-write burst over 30 s, 32 min
go run ./spotlight/etcd/cmd/storyclient -endpoints http://127.0.0.1:23791 \
  -keys 6600 -value 4096 -rate 93 -horizon 32m \
  -burst-at 30s -burst-writes 20000 -burst-window 30s \
  -workers 64 -retry 250ms -queue-cap 0 -label story -out out/etcd/story/story.csv

kill $PF
```

The control is the same command with `-burst-writes 0` (and a fresh member: delete and re-apply the
StatefulSet, or `kubectl -n etcd-story delete pod etcd-0`; the volume is `emptyDir`, so the reset is
the pod).

The thesis reports two runs of each arm. `storyclient` prints one line per second with accepted,
refused, `dbSize`, `dbSizeInUse`, alarm and queue length, so the "alarm in 95 % of samples" and the
45 000-write queue are read from the CSV, not from a dashboard.

## Cluster limits

- There is no seed and no fingerprint; a cell is a repetition, never a replay.
- `etcd-defrag` checks once a minute; that poll interval is part of the world, not an instrument
  setting. A run shorter than a few poll intervals cannot see the cycle.
- The thesis's world K differs from the bench's world C1 in quota, retention, load and repair
  interval, so the two venues are quoted side by side and never pooled.

## Teardown

```sh
kubectl delete namespace etcd-story
```
