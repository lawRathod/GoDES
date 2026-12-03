# `temporal-deadline-collapse` — a worker-capacity outage, and the deadlines that decide whether the deferred work survives

Scenario: **a worker's capacity goes to zero for 5–15 s while arrivals continue, then comes back; does the
deferred work execute or is it deleted by `ScheduleToStartTimeout`?** The same study the deterministic bench
runs as `TestBenchDeadlineCollapse`, here on real infrastructure: `k8s/systems/temporal` with prod images
(`temporalio/server:1.32.1`, `postgres:16.4-alpine`), the real SDK, real TCP, wall clock. No seed — a cell here
is a replication and is reported as one trial, never as a fingerprint.

- evidence class: **realistic** — a worker whose pollers stop for a few seconds is an ordinary deploy/scaling
  event; nothing about the trigger needs the overlay.
- overlay record: `GoDES/.agents/experiments/2026-11-03-a-worker-outage-builds-the-burst-not-the-queue.md`
  (the law: `loss = 0` iff `S ≳ 1.3·λD/µ`, i.e. the post-recovery burst's own drain time).
- what this leg adds: `GoDES/out/temporal-k8s/SUMMARY.md` — direction confirmed, magnitude **not** (see below).

## The fault is the pollers, not the pod

A pod kill would take the arrival path down too (a dead worker schedules no activities), so the activity queue
would never form and the treatment would not be the one under test. The driver therefore stops **its own
worker** (`worker.Stop()`), keeps the process and its ledger alive, and starts a fresh worker when the window
closes. The measurement clock and the fault clock are the same clock — the reason this is one pod.

The cell's knobs live in `kustomization.yaml` as ConfigMap literals (`S2S_MS`, `OUTAGE_AT_S`, `OUTAGE_S` in
**seconds**, `ACTIVITY_SLOTS`, `RATE_PER_SEC`, …). One cell = one `kubectl apply -k`; the generated ConfigMap's
hash changes the pod template, so the Job must be deleted first (a Job's pod template is immutable) — `sweep.sh`
does both.

## What it counts

`S2S_RESULT`, one line per cell, printed by the driver and counted by it:

| field | meaning |
|---|---|
| `offered` / `completed` / `failed` / `open` | executions observed through their own handles (a handle that returns is the instant that run finished) |
| `charges` / `never_applied` | activities that actually ran, deduped by execution id — "work preserved", and its complement |
| `wait_p50/mean/max_ms` | activity queue wait, read inside the activity from `ActivityInfo.ScheduledTime` |
| `inflight_max` | peak concurrent activities, so a capacity claim is checked against the slots, not the config |

## Result, and its limits

| outage | S2S | bench (3 seeds) | this leg | verdict |
|---|---|---|---|---|
| — | 1 s | 0 % | **0 %** (0/201) | transfers |
| 5 s | 1 s | 13.4 % | **11.4 %** (23/201) | transfers within ~2 pp |
| 15 s | 1 s | 45.2 % | **18.9 %** (38/201) | direction only — **2.4× lower** |
| 15 s | 5 s | 4.1 % | **0 %** | does not transfer |
| 15 s | none | 1.2 % | **0 %** | — |

`never_applied == failed` and `charges == completed` in every cell, `inflight_max == ACTIVITY_SLOTS` (5).

**Do not quote the bench's rate as a production loss rate.** The bench's recovery tail is also not reproduced
here (trimmed corner 8.1 s vs 5.5 s loss-free — flat, where the bench shortened it to 2.5 s). Working hypothesis:
the post-recovery burst is *smeared* in k8s, because each deferred workflow task costs a poll + RPC + persistence
and one that waited through the outage returns on a `WorkflowTaskTimeout` retry, so the ~150 deferred activity
schedules arrive in waves instead of one spike. Settle it by capturing
`approximate_backlog_count{task_type="Activity"}` at 1 s cadence — patch
`matching.backlogMetricsEmitInterval` (60 s default) in `k8s/systems/temporal/assets/dynamicconfig.yaml` first.

## Reproduce

```
make -C k8s temporal                                  # the system (prod images); apply once
cd k8s/scenarios/temporal-deadline-collapse
./build.sh                                            # the workload image, ordinal tag (bumps kustomization)
./sweep.sh 1000 15                                    # one cell: S2S_MS, OUTAGE_S (SECONDS)
./sweep.sh                                            # the matrix
kubectl delete ns faultlab-temporal-deadline-collapse  # teardown
```

Cells land in `GoDES/out/temporal-k8s/cells.log`. The driver is `cmd/faultlab-temporal-s2s`.
