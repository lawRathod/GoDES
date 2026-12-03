# tasqueue-unknown-task — a job whose task has no worker is consumed and destroyed

**Evidence class:** `realistic`. The trigger is a work item naming a task the worker does not register — a
deploy skew, a renamed task, a producer rolled out before its consumer. No fault is injected and nothing in
the cluster is perturbed.

**System under test:** `k8s/systems/tasqueue` (Tasqueue `v2.3.0` over its own Redis broker and results
backend). The in-process reproduction of the same mechanism is the deterministic bench arm
`TQ_PINS=unroutable=1,timeout_ms=0,drain_ms=2000` in `GoDES/spotlight/tasqueue` — this scenario is its reality
check over a real socket, a real broker, and two real pods.

## What is claimed

Tasqueue's consumer pops a message (`BLPop`, which **removes** it), looks up the task by name, and on a miss
logs `handler not found` and `continue`s (`server.go:328-332`). The message is already gone from the queue, no
status row is written, and nothing retries. The job is destroyed, and the only party that can notice is the
client that remembers submitting it.

## How to run

```sh
k8s/scripts/tasqueue-unknown-task.sh            # build image if missing, apply, print the verdict, tear the scenario down
k8s/scripts/tasqueue-unknown-task.sh --keep     # same, but leave the scenario up so the dashboard keeps updating
k8s/scripts/tasqueue-unknown-task.sh --clean    # delete both namespaces
```

By hand:

```sh
kubectl apply -k k8s/systems/tasqueue
kubectl apply -k k8s/scenarios/tasqueue-unknown-task
kubectl -n faultlab-tasqueue-unknown-task wait --for=condition=complete job/tasqueue-unknown-task-driver --timeout=180s
kubectl -n faultlab-tasqueue-unknown-task logs job/tasqueue-unknown-task-driver
```

## The verdict line

```
FINDING tasqueue-unknown-task reproduced=true submitted=6 terminal=5 pending=0 vanished=1 \
  lost_ids=[J00005] stored_status=[J00005=queued] stable_for=10s queue=tasqueue:tasks
```

- `submitted` is the driver's own count (6).
- `terminal` and `pending` come from the library's own reads: `GetSuccess`/`GetFailed` and the broker's
  pending list, **classified per submitted id**, so residue from another attempt cannot fake a number.
- `vanished` is `submitted − terminal − pending`. One job is in no bucket.
- `stored_status=queued` is what `Server.GetJob` still says about it, forever: the status row written at
  enqueue time was never updated because `statusProcessing` is only reached after the handler lookup.
- `stable_for` is a second read after a pause: the loss does not resolve, because the message no longer exists.

The worker's only trace of all this is one log line, which the script prints:

```
level=ERROR msg="handler not found" error="handler email.send.v2 not found"
```

## What this does and does not prove

- **Proves:** in a two-pod deployment (worker + client) over a real Redis, a submitted job whose task name the
  worker does not know leaves no trace in the queue, in the terminal sets, or in any of the library's counters,
  and its stored status stays `queued` permanently.
- **Does not prove:** how often this happens, or that the job would be recoverable under a different broker.
  The mechanism is in `Server.process` and does not read the broker, so it is not a Redis artefact — but a
  broker that redelivers unacked messages would change the outcome (Tasqueue's Redis broker does not ack;
  upstream issue #60 is about that same absence).
- The loss is **permanent for that job**: re-registering the task later does not resurrect it, because the
  message is gone.

## Dashboard

`observability/dashboards/tasqueue-unknown-task.json`, uid `tasqueue-unknown-task`. Two panels carry the claim:
the four gauges from the observer (`submitted`, `terminal`, `pending`, `vanished`) and the worker's handler-entry
counter. A healthy-looking queue (depth 0) and a non-zero `vanished` is the whole story: the work left the queue
without leaving a result.

## Related records

- In-process arm: `GoDES/spotlight/tasqueue` (`unroutable_task_resolved`), findings
  `GoDES/.agents/experiments/2026-09-20-tasqueue-unknown-task-job-loss-finding.md`
  (`unknown_task_terminal`).
- Upstream: `kalbhor/Tasqueue`, checked 2026-11-02 for a matching issue (none open; #60 is a different
  mechanism — Redis delivery on consumer crash).
