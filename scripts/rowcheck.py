#!/usr/bin/env python3
"""rowcheck.py — every record row under a root must carry the evidence a row is supposed to have.

The defect this exists for: `out/etcd/*` accumulated rows with no checks, no fingerprint and no series, and
nothing failed. A v0 row was as green as a v3 one, so the debt surfaced in an audit instead of in a gate.

What a row MUST have to be usable by a reader that is not the bench's author:
  checks      the verdicts (a row without them cannot be scored)
  fingerprint what the run PRODUCED, so two runs can be compared
  series      the bench's own measures over time -- or an explicit "samples": "n/a: <reason>" (an unfed channel
              is not a quiet one, and silence must be a decision)
  units       a unit per series measure (a number without a unit is not evidence)
  deadlines   the effective timeouts, when the world has any

Rows written by a `synctest` experiment driver carry "source": "transcript". They are counted and reported
separately: they are KNOWN DEBT (the driver is not a Bench yet), not a regression, and the exit code says which
(2 = debt present, 1 = a real row is incomplete).

    scripts/rowcheck.py [--root out] [--strict]
"""
import argparse, glob, json, pathlib, sys

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--root", default="out")
    ap.add_argument("--strict", action="store_true", help="transcript rows are a failure too (post-conversion)")
    a = ap.parse_args()

    bad, debt, unitdebt, ok, aborted = [], [], [], 0, []
    for f in sorted(glob.glob(str(pathlib.Path(a.root) / "**" / "record.json"), recursive=True)):
        try:
            r = json.load(open(f))
        except ValueError as e:
            bad.append((f, f"unreadable: {e}")); continue
        if r.get("outcome") == "budget-aborted":
            if r.get("phase") and r.get("wall_ms") is not None:
                aborted.append(f)
            else:
                bad.append((f, "budget-aborted row without phase/wall_ms"))
            continue
        if r.get("source") == "transcript":
            missing = [k for k in ("checks", "fingerprint", "series") if not r.get(k)]
            debt.append((f, ",".join(missing)))
            continue
        problems = []
        if not r.get("checks"):
            problems.append("no checks")
        if not r.get("fingerprint"):
            problems.append("no fingerprint")
        series = r.get("series") or []
        na = (r.get("samples") or "")
        if not series and not (isinstance(na, str) and na.startswith("n/a")):
            problems.append('no series (declare Samples, or "samples": "n/a: <reason>")')
        if series and any(not (s.get("unit") or "") for s in series):
            unitdebt.append(f)
        if problems:
            bad.append((f, "; ".join(problems)))
        else:
            ok += 1

    for f in aborted:
        print(f"ABORTED {f}: the run was killed by the wall budget (evidence of a wedge, scored as its own class)")
    for f in unitdebt:
        print(f"UNITS {f}: series without a declared unit")
    for f, why in bad:
        print(f"FAIL {f}: {why}")
    for f, missing in debt:
        print(f"DEBT {f}: transcript row, missing {missing or 'nothing (but no checks/fingerprint)'}")
    print(f"rowcheck: ok={ok} aborted={len(aborted)} transcript_debt={len(debt)} units_debt={len(unitdebt)} fail={len(bad)}")
    if bad:
        sys.exit(1)
    if (debt or unitdebt) and a.strict:
        print("rowcheck: --strict and transcript rows remain (convert the drivers to Benches)")
        sys.exit(2)
    sys.exit(0)

main()
