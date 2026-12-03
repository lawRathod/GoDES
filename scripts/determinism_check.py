#!/usr/bin/env python3
"""The reading half of scripts/determinism_check.sh: three levels, asserted per bench.

VERDICT  the record fingerprint (envelope + check verdicts; check DETAILS are excluded by design there).
EVIDENCE sha256 over `details` with the fields that carry a MEASUREMENT removed -- the list is stated
         below, not inferred, because "identical except for what varied" is not a test.
EVENT    the seam's schedule trace, (events, hash), compared BY ARM POSITION: a bench that declares
         Determinism runs two bubbles per process, and the two arms are allowed to differ from each other
         while each must equal its own position in another process.
"""
import collections
import glob
import hashlib
import json
import statistics
import sys

bench, n, root = sys.argv[1], int(sys.argv[2]), sys.argv[3]
claims_events = bench != "temporal"   # temporal is the one bench without the claim; see its case study
budget_pct = 1.0

# Fields that carry a measurement rather than an outcome. Stated, so the evidence hash means something.
VOLATILE = {
    "recovery_tail", "slowest_executions", "metric_series", "store", "store_mid", "store_at_stop",
    "store_settled", "server_counters", "regime", "service", "samples", "drain_samples", "backlog_series",
    "open_traces", "status_at_end", "declared_ms", "max_op_ms", "schedule",
}
# Latency extremes are event-timing derived: they are exactly the level temporal does not claim.
HISTORY_VOLATILE = {
    "activity_start_latency_ms_max", "activity_start_latency_ms_mean", "activity_start_latency_ms_min",
    "activity_start_latency_p50", "activity_start_latency_p90", "activity_start_latency_p99",
    "activity_start_latency_hist", "activity_starts_parked_over_500ms", "activity_starts_parked_over_3s",
    "activity_starts_parked_over_5s", "workflow_duration_ms_max", "workflow_duration_ms_mean",
    "workflow_duration_ms_min", "wft_wait_ms_max", "wft_wait_ms_mean", "wft_wait_ms_min",
    "s2s_deadline_ms_max", "s2s_deadline_ms_mean", "s2s_deadline_ms_min", "timer_lateness_ms_max",
    "timer_lateness_ms_mean",
}


def evidence(details):
    d = {k: v for k, v in details.items() if k not in VOLATILE}
    if isinstance(d.get("history"), dict):
        d["history"] = {k: v for k, v in d["history"].items() if k not in HISTORY_VOLATILE}
    return hashlib.sha256(json.dumps(d, sort_keys=True, default=str).encode()).hexdigest()[:16]


runs = []
for log in sorted(glob.glob(f"{root}/run-*.log")):
    per = []
    for line in open(log):
        if line.startswith("SEAMTRACE events="):
            q = line.split()
            per.append((int(q[1].split("=")[1]), int(q[2].split("=")[1])))
    if per:
        runs.append(per)

fps, evid = collections.Counter(), collections.Counter()
for f in sorted(glob.glob(f"{root}/{bench}/*/*/record.json")):
    r = json.load(open(f))
    fps[r.get("fingerprint")] += 1
    evid[evidence(r.get("details") or {})] += 1

ok = True
print(f"bench={bench} runs={n} records={sum(fps.values())} trace_runs={len(runs)}"
      f" arms_per_run={sorted({len(r) for r in runs})}")

print(f"  VERDICT   distinct fingerprints: {len(fps)}  {dict(fps)}")
if len(fps) != 1:
    ok = False
    print("            FAIL: the verdicts moved between runs")

runs_n = len(runs) or n
arms = max((len(r) for r in runs), default=1)
if arms <= 1:
    if len(evid) == 1:
        print(f"  EVIDENCE  identical across all {sum(evid.values())} records")
    else:
        print(f"  EVIDENCE  distinct hashes: {len(evid)} of {sum(evid.values())}  {dict(evid)}")
        if not claims_events:
            ok = False
            print("            FAIL: this bench's evidence moved between runs")
else:
    counts = sorted(evid.values())
    stable = len(evid) <= arms and counts == [runs_n] * len(evid)
    print(f"  EVIDENCE  distinct hashes: {len(evid)} (arms per process: {arms}) counts {counts}"
          f" {'-- one per arm, each stable' if stable else ''}")
    if not stable:
        ok = False
        print("            FAIL: evidence is neither arm-stable nor single-valued")

depth = max((len(r) for r in runs), default=0)
for pos in range(depth):
    vals = [(r[pos] if len(r) > pos else None) for r in runs]
    distinct = len(set(vals))
    evs = [e for e, _ in vals if e]
    med = statistics.median(evs) if evs else 0
    spread = ((max(evs) - min(evs)) / med * 100) if med else 0.0
    label = f"arm{pos + 1}"
    if claims_events:
        print(f"  EVENT {label} distinct (events,hash): {distinct} of {len(vals)}  counts {sorted(set(evs))}")
        if distinct != 1:
            ok = False
            print(f"            FAIL: {label} produced {distinct} different streams")
    else:
        print(f"  EVENT {label} distinct (events,hash): {distinct} of {len(vals)}  counts {sorted(set(evs))}"
              f"  spread={spread:.2f}%  (budget {budget_pct:.1f}%)")
        if spread > budget_pct:
            ok = False
            print(f"            FAIL: {label} spread grew past the {budget_pct:.1f}% budget")

if not runs:
    ok = False
    print("  EVENT     FAIL: no SEAMTRACE lines (seam absent, or the trace was never enabled)")

print("RESULT", "PASS" if ok else "FAIL")
sys.exit(0 if ok else 1)
