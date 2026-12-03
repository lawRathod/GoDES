# tasqueue-retry-overlap — a deadline below the handler time turns every retry into a second concurrent execution

**Evidence class:** `realistic`. A per-job deadline shorter than the handler's real service time is an ordinary
configuration (the timeout is chosen from a p99 the deployment later outgrows), and no fault is injected.

**System under test:** `k8s/systems/tasqueue` (Tasqueue `v2.3.0` over its own Redis broker and results
backend; worker `-service-ms=50`). In-process reproduction: `GoDES/spotlight/tasqueue`, arm
`TQ_PINS=timeout_ms=2`, where the record carries the same number (`inflight_max=4`).

## What is claimed

`execJob` runs the handler on its own goroutine, waits for **either** the handler or the attempt's deadline, and
on the deadline it cancels the context and returns — without joining the handler. `retryJob` then re-enqueues
immediately. So the retry does not replace the abandoned attempt, it runs **beside** it: with `MaxRetries=3` and
a 2 ms deadline against a 50 ms handler, one job has **four executions in flight at once**, and the attempt count
stays exactly at its budget — which is why a per-job attempt counter cannot see it.

The price is load without work: 20 jobs × 4 attempts = 80 handler executions, and **zero** completions (every
attempt is abandoned at 2 ms and the last one is recorded as failed).

## How to run

```sh
k8s/scripts/tasqueue-retry-overlap.sh          # build if needed, apply system+scenario, print the verdict
k8s/scripts/tasqueue-retry-overlap.sh --keep   # leave the scenario up
k8s/scripts/tasqueue-retry-overlap.sh --clean  # delete the scenario namespace
```

By hand:

```sh
cd GoDES/k8s
kubectl apply -k systems/tasqueue
kubectl apply -k scenarios/tasqueue-retry-overlap
kubectl -n faultlab-tasqueue-retry-overlap wait --for=condition=complete job/tasqueue-retry-overlap-driver --timeout=180s
kubectl -n faultlab-tasqueue-retry-overlap logs job/tasqueue-retry-overlap-driver
```

## The verdict line

```
FINDING tasqueue-retry-overlap reproduced=true submitted=20 success=0 failed=20 \
  max_inflight_per_job=4 (was 0 before this run) attempts_this_run=80 (budget 80) retries=3 timeout_ms=2
```

- `max_inflight_per_job` is the **worker's own** high-water mark: how many executions of one job id were in the
  handler at the same instant. It is read from the worker's `/metrics` over the cluster network, and the
  `was N before this run` clause is what makes it attributable — without it, a rerun against a worker that
  already peaked would "reproduce" from the earlier run.
- `attempts_this_run` is the delta of the worker's cumulative attempt counter, and `budget` is
  `jobs × (retries+1)`: the equality proves every attempt the retry gate allows was actually entered.
- `success=0 failed=20` is the other half: 80 executions, no successful work.
- Ids carry a per-run nonce, so a shared results backend cannot satisfy the classification with a previous
  attempt's terminal rows (measured: it did, before the nonce).

## What this does and does not prove

- **Proves:** an attempt that exceeded its deadline keeps running, the retry runs concurrently with it, and the
  amplification is `retries+1` per job. The library reports none of it: the attempt count is within budget, and
  the only visible signal is that the container burns CPU while completing nothing.
- **Does not prove:** hysteresis. With a fixed service time this is a cliff — fix the deadline and it recovers
  immediately. A *self-sustaining* collapse needs `service(load)` to grow with the overlap (a CPU limit, a
  shared downstream), which this scenario does not install. The in-process record's
  `inflight_max` is the same measurement in the deterministic bubble; both agree at 4.
- **Does not claim** this is a Tasqueue safety violation: no result is corrupted, nothing runs twice to a
  terminal write. It is load amplification, and the wasted executions are real work that can never be used.

## Dashboard

`observability/dashboards/tasqueue-retry-overlap.json`, uid `tasqueue-retry-overlap`: the worker's overlap
high-water mark, its cumulative attempt counter, and its restart count (a restart would reset the mark and must
not be mistaken for the finding).
