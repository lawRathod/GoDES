# tasqueue — a production-shaped Tasqueue deployment

A **counterpart**, not an experiment: a worker that registers the task names it knows and runs Tasqueue's own
server over Tasqueue's own Redis broker and results backend. It carries no fault, no verdict and no claim of
its own (lab contract item 9); the finding that uses it is `scenarios/tasqueue-unknown-task`.

## What it is

| piece | what | image |
|---|---|---|
| `redis` | broker **and** results backend, the two backends Tasqueue's README points a deployment at | `redis:7.4.2-alpine` |
| `tasqueue-worker` | `cmd/faultlab-tasqueue -mode=worker`: registers `email.send`, runs `Server.Start`, exports `/metrics` | `faultlab-tasqueue:<ordinal>` |
| this repo's pin | `github.com/kalbhor/tasqueue/v2 v2.3.0` (the version the in-process bench runs) | — |

The worker registers **one** task on purpose. A worker that registered everything a producer might send would
have no deploy skew in it, and the scenario would have nothing to talk to.

## Image

The library is a Go library, so there is no upstream image to pin: the image is built from this worktree.

```sh
k8s/systems/tasqueue/build.sh          # go build (CGO off, host toolchain) + docker build
k8s/systems/tasqueue/build.sh --check  # do the manifests' tag and the image agree?
```

The tag is an **ordinal** (`faultlab-tasqueue:1`, `:2`, …) that `build.sh` bumps on every build, written into
this system's and the scenario's `kustomization.yaml` together. It is never a fixed name, and that is measured
rather than cautious: the node's containerd keeps its own copy per tag, so a rebuilt `:dev` kept serving the
**old binary** (node digest `2eb42ff…` against docker's `1aff8b9…`) — a demo reporting the behaviour of code
that no longer exists on disk. A tag bump is a one-line diff in two files, committed with any change to the app.

The Dockerfile packages a **host-built** static binary instead of using a `golang:` builder, because this
repository's Go is a patched toolchain — a builder image would compile the same source against a different
runtime, and the point of the image is to be the same code as the bench, not merely the same text.

## Apply and tear down

```sh
kubectl apply -k k8s/systems/tasqueue
kubectl -n tasqueue rollout status deploy/tasqueue-worker --timeout=120s

kubectl delete namespace tasqueue    # teardown; Redis has no persistence, so this is also the reset
```

A system is not a scenario and does not carry the `faultlab-` prefix, so there is no `make` target for tearing
it down — the plain `kubectl delete namespace` above is the whole procedure.

## Metrics

`/metrics` on port 2112, scraped by the lab's Prometheus (annotation-gated). Only one series is the worker's own:
`tasqueue_worker_attempts_total`, handler entries counted by the demo's handler. The library exports nothing —
that absence is the finding, not an omission in this manifest.

## What this system deliberately does not claim

- No fault, no verdict line, no `finding` label. The demonstration is `scenarios/tasqueue-unknown-task`.
- No persistence, no replication, no auth: a Redis that dies takes the queue with it. This namespace exists to
  be an honest, deletable counterpart for one measurement, not a reference deployment.
- No `PrometheusRule`: the finding is visible only because a client remembers what it submitted. Adding an
  alert here would imply the library reports the condition, which it does not.
