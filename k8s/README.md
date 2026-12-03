# Kubernetes fault lab

> **The thesis cluster cells are catalogued in [`THESIS.md`](THESIS.md)** — one scenario and one
> command per claim, with the expected number. This file is the lab's contract.

Where the overlay's findings get confirmed on **real infrastructure**. The overlay is the instrument:
deterministic, seeded, with a control cell and fingerprints. This directory is the reality check: real TCP,
real kernel, real scheduler — which proves a finding is not an artefact of the model, at the cost of
reproducibility (there is no seed here, so a scenario reports *N of M trials*, never a fingerprint).

## Venue

Runs on the **existing** cluster, whatever context is current -- here, Docker Desktop's Kubernetes
(`docker-desktop`, single control-plane node, `local-path` storage class). **This lab never creates, configures
or deletes a cluster.** Its whole footprint is namespaced objects plus the single ClusterRole/ClusterRoleBinding
pair Prometheus needs to discover pods; `kubectl apply -k` against the current context is every entry point.

One consequence worth knowing before it costs an hour: **NodePorts do not cross the WSL / Docker Desktop
boundary.** The Services still declare them (portability), but from a shell inside WSL `localhost:30000` is
nothing at all — `make tunnel` port-forwards Grafana and Prometheus to localhost:3000 and :9090, which works on
any context.

## The contract

1. **Declared manifests only.** Nothing imperative: the cluster add-ons, the workloads, the *fault*, and the
   dashboards all live as files here. A scenario runs with `kubectl apply -k scenarios/<id>` and nothing else.
2. **The fault is a manifest too.** A fault injected by a shell command is not reproducible, so faults are
   Chaos Mesh `NetworkChaos`/`StressChaos` CRDs carrying an explicit `duration` and a label `selector`. That
   also makes the fault reviewable in a diff, which is the whole point of declaring it.
3. **Scoped by selector, never machine-wide.** A scenario may only touch its own pods. Machine-wide netem leaks
   into every other namespace and turns a timing experiment into a mystery.
4. **Every scenario self-asserts.** It prints one verdict line and writes it to a file, so the claim is checkable
   without a human reading a graph. The graph is for the story; the line is the evidence.
5. **Every scenario declares its evidence class**: `realistic` (a real network/clock can produce the trigger) or
   `fault-model-only` (only the overlay's fault vocabulary can, e.g. a silent drop *inside* a TCP stream). And it
   links the overlay record and the repro command it is confirming.
6. **One scenario at a time, torn down after.** Namespaces isolate objects, not timing: a neighbour's CPU pressure
   or CNI churn shows up in your latencies.
7. **Numbers are labelled by origin.** Overlay magnitudes (firings, virtual_ms) are model quantities; a scenario
   reports counts it measured itself. Never quote one as the other.
8. **Every image is an EXACT tag**, never a floating one (`nats:2.15.0-alpine3.22`, not `nats:2.15-alpine`). A
   scenario whose server build can change between runs is not an experiment. The server and the client that waits
   for its acknowledgement are two halves of the same measurement, so they move together.
9. **A system is not an experiment.** Infrastructure a scenario needs as a *counterpart* — a real broker, a real
   workflow engine — lives under `systems/<name>/`, in its own namespace named after the product (`temporal`,
   not `faultlab-temporal`), with no fault, no verdict and no claim of its own. Scenarios are its **clients**
   and reach it across the namespace boundary by DNS. A departure from the system's shipped behaviour (a
   latency arm, a patched binary) is a manifest under `systems/overlays/<system>-<arm>/`, labelled as such and
   never part of the base. Rationale and the version-locked settings: `systems/temporal/README.md`.

## Layout

```
k8s/
  README.md              # this contract
  observability/         # Prometheus + Grafana + provisioned datasources/dashboards + kube-state-metrics,
                         # reused by all scenarios
  systems/
    <name>/              # a production-shaped counterpart: namespace, app, store, config, README
    overlays/<name>-<arm>/  # a declared departure from that system (fault or instrumentation); one level out,
                            # because kustomize calls a base containing its overlay a cycle
  scenarios/
    <id>/                # one finding: kustomization.yaml, apps, fault manifest, dashboard, README
    <id>/                # or a README alone, when the scenario's client runs from a host shell and it declares
                         # no cluster objects of its own
  scripts/               # thin wrappers around kubectl/kustomize; no logic that is not replayable
```

Conventions: one namespace per scenario, named `faultlab-<id>`; a system's namespace is named after the product
and carries `faultlab.dev/system: <name>`; every scenario object is labelled `faultlab.dev/scenario: <id>`; app
metrics carry `finding="<id>"` so one Prometheus serves all scenarios. `make <name>` applies whichever of
`scenarios/<name>`, `systems/<name>`, `systems/overlays/<name>` exists — a directory without a
`kustomization.yaml` is not applyable, so a host-driven scenario cannot be applied as "nothing" by mistake.

`make list` prints what there is to run, derived from the tree — a directory is applyable exactly when it carries
a `kustomization.yaml`, the same rule `make <name>` applies, so the two cannot drift. It has a section for the
**host-driven** scenarios specifically because they are the ones that vanish from view without it: an experiment
with no manifests of its own leaves no kustomization for any other listing to find. `make run SCENARIO=<name>`
applies one scenario and prints its verdict line in a single step; it is sugar over `make <name>` and `make
verify`, which remain the contract.

## What the observability stack can see

Three sources, only the first of which needs a scenario to cooperate:

| source | what it answers | how a scenario gets it |
|---|---|---|
| the scenario's own `/metrics` | the caller's view: attempts, timeouts, acks — the disagreement that IS the finding | declare `prometheus.io/scrape: "true"` + `prometheus.io/port`; the pod label `faultlab.dev/scenario` becomes the series' `finding` label |
| kubelet cAdvisor, via the apiserver proxy | pod CPU, memory, network, disk and PSI pressure — for every pod, opted in or not | nothing. `kubectl apply -k observability` is the whole cost |
| kube-state-metrics (`--resources=pods`) | pod **requests** (the scheduler's denominator, which cAdvisor does not report), restart counts, phase | nothing |

Two properties of the infrastructure series are worth knowing before writing a query against them. They carry
**no `finding` label** — cAdvisor knows the pod, not which experiment it belongs to — so they are joined to a
scenario by `namespace` and `pod`. And they are scraped at **5s, not the 1s the app job uses**, because kubelet's
cAdvisor housekeeping refreshes on its own ~10s cadence; the corollary is recorded in `prometheus.yaml` and it
matters for claims: **throttling or PSI bursts shorter than that interval are invisible in this cluster**, which
is the gap the DES leg exists to cover.

The dashboards and who owns what: `overview.json` is the instrument's own health (if targets are down, every
scenario verdict is meaningless); `temporal-server.json` is upstream 20528, server internals; `godes-observatory.json`
is the cross-cutting metastability/performance/network view, and its every expression is checked against a live
Prometheus by `scripts/verify-observatory.sh` — a mistyped metric name is valid PromQL and renders an empty panel
that reads exactly like "nothing happened"; `etcd-quota-demo.json`, `tasqueue-*.json` and `consul-raft.json` are
per-system views for the `systems/` counterparts, and the raft one carries its own version of that lesson in a
text panel (two documented raft metrics are event-emitted and vanish after the endpoint's 60 s window).

## Order of work

| stage | deliverable | why in this order |
|---|---|---|
| **0** | conventions applied to the current context: namespaces, the `faultlab.dev/scenario` label, the `make` targets | every later stage assumes objects can be found and torn down by scenario |
| **1** | observability stack as a kustomize component: Prometheus (1s scrape), Grafana with **provisioned** datasource + dashboards, nats monitoring scraped | build it once, before any scenario, or the first scenario gets rewritten around it |
| **2** | one scenario per finding: apps, server, fault manifest, dashboard, verdict line, README — the spec for each is its own `scenarios/<name>/README.md` | cheapest, crispest, and unambiguously `realistic` |
| **3** | run it, capture N of M trials into an experiment record under `.agents/experiments/` | the demo is only evidence once its output is recorded |
| **4** | generalise: raft leadership (needs 3–5 *pods*, cluster may stay 1 node), then the `fault-model-only` cockroach scenario, labelled as such | the pattern must hold for two findings before it is a lab |

Within every stage the order is fixed: **verdict line before dashboard** (evidence before story), and
**manifests before scripts** (scripts only wrap what is already declared).

## Visibility tooling

| layer | tool | shows |
|---|---|---|
| pod network | `nicolaka/netshoot` ephemeral container | `tcpdump`, `iftop`, `mtr`, `iperf3` |
| the applied fault | `tc -s qdisc show dev eth0` | the netem qdisc and its own packet/backlog/drop counters |
| TCP health | `ss -ti`, `nstat -az`, `ss -s` | rtt, retransmits, congestion state |
| nats server | `/varz /connz /jsz /subz /healthz`, `prometheus-nats-exporter`, `nats-top` | stored messages, consumers, pending acks — the "no problem here" view |
| applications | `/metrics` + Prometheus + Grafana | the caller's view: attempts, timeouts, acks (the disagreement) |
| fault state | Chaos Mesh dashboard | when the chaos was actually active, as a timeline |
| flow-level (opt-in) | Cilium + Hubble (replaces the cluster's default CNI) | per-flow verdicts and drops; heavier, only if a scenario needs L3/L4 forensics |

## Budget

Observability ≈ 0.5 GB, scenario pods ≈ 0.2 GB, Chaos Mesh ≈ 0.3–0.5 GB -- all on the cluster that is already
running. That fits this machine alone, but **not alongside Go bench sweeps**: the 9.9 GB budget has already been
exhausted twice during multi-cell sweeps, so cluster work and overlay sweeps should not run concurrently.
