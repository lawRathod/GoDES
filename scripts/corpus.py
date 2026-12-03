#!/usr/bin/env python3
"""corpus.py — every `record.json` under one or more roots, as three files a human queries
instead of a script.

    python3 scripts/corpus.py                                    # out/ -> out/corpus/
    python3 scripts/corpus.py --roots out:/var/tmp/godes-raft3/out --out out/corpus
    python3 scripts/corpus.py --selftest

It writes:

    runs.csv    one row per record: identity, cost, counters, every check as a column, and the
                bench-local `details` / `world` / `pinned` / `deadlines` as JSON text so a legacy
                row is still queryable with json_extract.
    points.csv  one row per series point: run, measure, unit, at_ms, v. Long form, because a
                measure name is DATA, not a column -- the set of measures is the bench's own
                business and changes without warning.
    vocab.json  which measures exist, in which unit, over how many runs and points. This is what
                tells a viewer what it can plot and what the axes mean.

THE CORPUS IS A CACHE, NOT THE SOURCE OF TRUTH. `record.json` is the evidence: written once per
run, cited by the chapter, and still readable when this script is wrong, deleted, or never run.
Everything here is derived and disposable — delete `out/corpus/` and rerun. It exists only
because reading 81 JSON objects by hand is not an analysis.

The queries it exists to make possible, against the live tree:

    select bench, exp, count(*) as runs,
           count(*) filter (where outcome <> 'ran') as not_ran,
           sum(checks_failed) as failed
    from 'out/corpus/runs.csv' group by all order by bench, exp;

    select measure, at_ms, avg(v) from 'out/corpus/points.csv'
    where measure = 'apply_lag_ms' group by all order by at_ms;

`scripts/report.py` reads three of the 81 rows today because its glob is `*/*/*/record.json`,
and the tree has records at three, four and five levels. Discovery here is `rglob`, so depth is
not something this file knows about.
"""
from __future__ import annotations

import argparse
import contextlib
import csv
import io
import json
import os
import sys
import tempfile
from pathlib import Path

RUN_COLUMNS = [
    "run_dir", "bench", "exp", "arm", "profile", "seed", "schema_version", "outcome", "phase",
    "commit", "toolchain", "tags", "overlay", "at", "horizon_ms", "wall_ms", "fingerprint",
    "fingerprint_control", "envelope", "wedge", "failure", "faults_declared", "faults_reached",
    "faults_fired", "checks_total", "checks_failed", "checks_na", "regime_samples", "regime_moved",
    "regime_not_returned", "regime_recovery_ms", "network_messages", "network_bytes",
    "network_bypasses", "phases", "phases_n", "pinned", "deadlines", "world", "details",
]
POINT_COLUMNS = ["run_dir", "bench", "exp", "arm", "seed", "measure", "unit", "at_ms", "v", "folded"]


def _text(v: object) -> object:
    """A CSV cell. Absent stays ABSENT rather than becoming 0 or "None": every reader in this
    repo has been burned once by an absence printed as a zero."""
    return "" if v is None else v


def _json_text(v: object) -> str:
    """A structured cell, re-serialised with sorted keys so the column is stable regardless of
    the order the writer happened to emit. Empty when the record has no such value."""
    return "" if v is None else json.dumps(v, sort_keys=True)


def _discover(roots: list[Path]) -> list[tuple[Path, Path]]:
    """Every `record.json` under every root, as (root, path), in a stable order.

    `rglob` rather than a depth-shaped glob: the tree holds records at three, four and five
    levels down and a fifth level appearing must not silently halve the corpus.
    """
    seen: set[Path] = set()
    found: list[tuple[Path, Path]] = []
    for root in roots:
        if root.is_dir():
            key = root.resolve()
            if key in seen:
                continue
            seen.add(key)
            found += [(root, p) for p in sorted(root.rglob("record.json"))]
            continue
        # A root that does not exist is a typo or an unmounted disk, and silently contributing
        # zero rows to a corpus would look exactly like a sweep that produced none.
        print(f"corpus: root not found: {root}", file=sys.stderr)
    return found


def _load(path: Path) -> dict | None:
    """A record as a dict, or None when the file is unreadable or is not a JSON object.

    Report and skip rather than raise: a truncated record.json is a real thing mid-sweep, and one
    torn file must not cost the other eighty rows.
    """
    try:
        rec = json.loads(path.read_text())
    except (OSError, ValueError) as e:
        print(f"corpus: skipping {path}: {e}", file=sys.stderr)
        return None
    if not isinstance(rec, dict):
        print(f"corpus: skipping {path}: not a JSON object", file=sys.stderr)
        return None
    return rec


def _runs_row(root: Path, path: Path, rec: dict) -> dict:
    """One `runs.csv` row: the common tier, the derived counters, and one column per check."""
    faults = rec.get("faults") if isinstance(rec.get("faults"), dict) else {}
    checks = [c for c in (rec.get("checks") or []) if isinstance(c, dict)]
    states = [c.get("state") for c in checks]

    # The regime channel: a state that was pushed and had not come back. Absent for a bench that
    # declares no samples (three etcd rows today), which is not the same as zero of them.
    regime = rec.get("regime") if isinstance(rec.get("regime"), dict) else None
    samples = moved = not_returned = recovery_ms = None
    if regime is not None:
        samples = regime.get("Samples")
        moved = len(regime.get("Moved") or [])
        not_returned = len(regime.get("NotReturned") or [])
        if regime.get("HasRecoveryMs"):
            recovery_ms = regime.get("RecoveryMs")

    net = rec.get("network") if isinstance(rec.get("network"), dict) else None
    messages = nbytes = bypasses = None
    if net is not None:
        links = [l for l in (net.get("links") or []) if isinstance(l, dict)]
        messages = sum(int(l.get("messages") or 0) for l in links)
        nbytes = sum(int(l.get("bytes") or 0) for l in links)
        bypasses = _text(net.get("bypasses"))

    row = {
        "run_dir": path.parent.relative_to(root).as_posix(),
        "schema_version": _text(rec.get("schema_version", 0)),
        "checks_total": len(checks),
        "checks_failed": states.count("FAIL"),
        "checks_na": states.count("NA"),
        "faults_declared": _text(faults.get("declared")),
        "faults_reached": _text(faults.get("reached")),
        "faults_fired": _text(faults.get("fired")),
        "regime_samples": _text(samples),
        "regime_moved": _text(moved),
        "regime_not_returned": _text(not_returned),
        "regime_recovery_ms": _text(recovery_ms),
        "network_messages": _text(messages),
        "network_bytes": _text(nbytes),
        "network_bypasses": bypasses,
        # The run's named intervals, as JSON text plus a count: a reader that wants to align two cells
        # needs the marks, and a reader that wants to grade the tree needs "does this row have any".
        "phases": _json_text(rec.get("phases")),
        "phases_n": len(rec.get("phases") or []),
        "pinned": _json_text(rec.get("pinned")),
        "deadlines": _json_text(rec.get("deadlines")),
        "world": _json_text(rec.get("world")),
        "details": _json_text(rec.get("details")),
    }
    for k in ("bench", "exp", "arm", "profile", "seed", "outcome", "phase", "commit", "toolchain",
              "tags", "overlay", "at", "horizon_ms", "wall_ms", "fingerprint",
              "fingerprint_control", "envelope", "wedge", "failure"):
        row[k] = _text(rec.get(k))
    for c in checks:
        if c.get("name"):
            row[f"check_{c['name']}"] = _text(c.get("state"))
    return row


def _points_rows(run_dir: str, rec: dict) -> list[dict]:
    """One `points.csv` row per series point.

    Two sources, because the record learned to carry its own series after `network` already had one:
    `record.series` is the common tier (schema_version 1 and later), and `network.series` is the
    transport plane's bucket series that v0 rows already carry. Both become rows in the same long table
    so a query never has to know which era a run is from; `network`'s buckets are named
    `network.messages` / `network.max_queue` for the same reason -- one namespace, whatever wrote it.

    A v0 record with neither contributes nothing. That is the whole tolerance for old rows: identity and
    checks still come out in `runs.csv`, and only the series are missing.
    """
    rows: list[dict] = []

    def add(name: str, unit: str, points, folded) -> None:
        for p in points or []:
            if not isinstance(p, dict):
                continue
            rows.append({
                "run_dir": run_dir,
                "bench": _text(rec.get("bench")),
                "exp": _text(rec.get("exp")),
                "arm": _text(rec.get("arm")),
                "seed": _text(rec.get("seed")),
                "measure": name,
                "unit": _text(unit),
                "at_ms": _text(p.get("at_ms")),
                "v": _text(p.get("v")),
                "folded": _text(folded or 0),
            })

    for s in rec.get("series") or []:
        if isinstance(s, dict) and s.get("name"):
            add(s["name"], _text(s.get("unit")), s.get("points"), s.get("folded"))

    net = rec.get("network")
    if isinstance(net, dict):
        buckets = net.get("series") or []
        # `count`, not "": these ARE counts, and a corpus that left them empty would reproduce the very
        # undeclared-unit gap the record's own Units map exists to close.
        for name, key in (("network.messages", "messages"), ("network.max_queue", "max_queue")):
            add(name, "count", [{"at_ms": b.get("at_ms"), "v": b.get(key)}
                                 for b in buckets if isinstance(b, dict)], net.get("folded"))
    return rows


def _vocab(point_rows: list[dict], runs: int, roots: list[Path]) -> dict:
    """Which measures the corpus can plot, in what unit, over how many runs and points.

    Built from the point rows rather than from the series headers so the per-measure point counts
    and the file itself cannot disagree. A measure seen in two units is a producer bug; the first
    non-empty unit wins, in discovery order, so the answer is at least stable.
    """
    measures: dict[str, dict] = {}
    for r in point_rows:
        e = measures.setdefault(r["measure"], {"unit": "", "benches": set(), "runs": set(), "points": 0})
        if r["unit"] and not e["unit"]:
            e["unit"] = r["unit"]
        e["benches"].add(r["bench"])
        e["runs"].add(r["run_dir"])
        e["points"] += 1
    return {
        "runs": runs,
        "points": len(point_rows),
        "roots": [str(r) for r in roots],
        "measures": {
            name: {"unit": e["unit"], "benches": sorted(e["benches"]),
                   "runs": len(e["runs"]), "points": e["points"]}
            for name, e in measures.items()
        },
    }


def _write_csv(path: Path, rows: list[dict], fields: list[str]) -> None:
    """A CSV a rerun reproduces byte for byte: fixed field order, LF endings, no extras.

    shortcut: CSV, not parquet — DuckDB reads it with no dependency and the file is diffable, so it
    can be committed where out/ is gitignored. Upgrade to parquet when a sweep pushes a file past
    ~1M rows.
    """
    with path.open("w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=fields, extrasaction="ignore", lineterminator="\n")
        w.writeheader()
        w.writerows(rows)


def _write(roots: list[Path], out: Path) -> int:
    """Build the three derived files. Nothing is written outside `out`."""
    runs: list[dict] = []
    points: list[dict] = []
    for root, path in _discover(roots):
        rec = _load(path)
        if rec is None:
            continue
        run_dir = path.parent.relative_to(root).as_posix()
        runs.append(_runs_row(root, path, rec))
        points += _points_rows(run_dir, rec)

    out.mkdir(parents=True, exist_ok=True)
    check_columns = sorted({k for r in runs for k in r if k.startswith("check_")})
    _write_csv(out / "runs.csv", runs, RUN_COLUMNS + check_columns)
    _write_csv(out / "points.csv", points, POINT_COLUMNS)
    (out / "vocab.json").write_text(
        json.dumps(_vocab(points, len(runs), roots), indent=2, sort_keys=True) + "\n")
    print(f"corpus: wrote {out}/{{runs.csv ({len(runs)}), points.csv ({len(points)}), vocab.json}} "
          f"from {len(roots)} root(s)")
    return 0


# --- selftest -------------------------------------------------------------------------

def _fixture(root: Path) -> None:
    """The shapes that exist and the shape that is coming: a v0 row with no series, a v1 row five
    levels down with two series, and a file truncated mid-sweep."""
    def w(rel: str, body: str) -> None:
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(body)

    w("benchA/exp1/20260101T000000Z-s1/record.json", json.dumps({
        "bench": "benchA", "exp": "exp1", "arm": "armed", "profile": "armed", "seed": 1,
        "outcome": "ran", "commit": "deadbee", "wall_ms": 120, "at": "2026-01-01T00:00:00Z",
        "checks": [{"name": "quiesced", "state": "PASS"}, {"name": "recovered", "state": "NA"}],
        "details": {"retries": 3, "note": "legacy"},
        "world": {"N": 3},
        "pinned": ["n"],
        "network": {"links": [{"messages": 2, "bytes": 10}, {"messages": 3, "bytes": 5}],
                    "bypasses": 1},
        "regime": {"Samples": 4, "Moved": ["a"], "NotReturned": [], "HasRecoveryMs": True,
                   "RecoveryMs": 20},
    }))
    w("a/b/c/d/20260101T000100Z-s7/record.json", json.dumps({
        "schema_version": 1, "bench": "benchB", "exp": "exp2", "arm": "control", "profile": "quiet",
        "seed": 7, "outcome": "ran",
        "checks": [{"name": "quiesced", "state": "FAIL"}],
        "series": [
            {"name": "recovery_latency", "unit": "ms", "folded": 0, "points": [
                {"at_ms": 0, "v": 1}, {"at_ms": 100, "v": 2}, {"at_ms": 200, "v": 3}]},
            {"name": "appends", "unit": "", "points": [{"at_ms": 0, "v": 10}, {"at_ms": 100, "v": 12}]},
        ],
    }))
    w("x/y/z/torn/record.json", '{"bench": "trunc')


def _selftest() -> int:
    """Assert the corpus over a fixture tree, through `main` rather than around it."""
    fails: list[str] = []

    def check(label: str, ok: object, got: object = "") -> None:
        print(f"{'ok  ' if ok else 'FAIL'}  {label}" + (f"  (got: {got})" if not ok else ""))
        if not ok:
            fails.append(label)

    def read(p: Path) -> list[dict]:
        with p.open(newline="") as f:
            return list(csv.DictReader(f))

    with tempfile.TemporaryDirectory() as td:
        tmp = Path(td)
        root, out = tmp / "out", tmp / "out" / "corpus"
        _fixture(root)
        before = {p for p in tmp.rglob("*") if p.is_file()}

        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            rc = main(["--roots", str(root), "--out", str(out)])

        runs = read(out / "runs.csv")
        points = read(out / "points.csv")
        header = list(runs[0]) if runs else []
        vocab = json.loads((out / "vocab.json").read_text())
        by_dir = {r["run_dir"]: r for r in runs}

        check("the run over the fixture succeeds", rc == 0, rc)
        v0 = by_dir.get("benchA/exp1/20260101T000000Z-s1")
        check("a v0 record three levels down is found", v0 is not None, sorted(by_dir))
        check("a v0 record without the field is schema_version 0",
              v0 is not None and v0["schema_version"] == "0", v0 and v0["schema_version"])
        check("a v0 record's details JSON survives verbatim",
              v0 is not None and v0["details"] == json.dumps({"retries": 3, "note": "legacy"},
                                                            sort_keys=True), v0 and v0["details"])
        check("a v0 record's network links are summed",
              v0 is not None and (v0["network_messages"], v0["network_bytes"], v0["network_bypasses"])
              == ("5", "15", "1"), v0 and v0["network_messages"])

        v1 = by_dir.get("a/b/c/d/20260101T000100Z-s7")
        check("a v1 record five levels down is found", v1 is not None, sorted(by_dir))
        check("a v1 record reports schema_version 1", v1 is not None and v1["schema_version"] == "1",
              v1 and v1["schema_version"])
        check("both series contribute exactly their points", len(points) == 5, len(points))
        lat = [(p["at_ms"], p["v"]) for p in points if p["measure"] == "recovery_latency"]
        check("series points keep their own at_ms and v",
              lat == [("0", "1"), ("100", "2"), ("200", "3")], lat)
        check("the union of check names is one column per name",
              [h for h in header if h.startswith("check_")] == ["check_quiesced", "check_recovered"],
              [h for h in header if h.startswith("check_")])
        check("a check name shared by two records yields ONE column",
              header.count("check_quiesced") == 1
              and {r.get("check_quiesced") for r in runs} == {"PASS", "FAIL"},
              {r.get("check_quiesced") for r in runs})

        check("a truncated record is skipped, not raised",
              "corpus: skipping" in err.getvalue() and "torn" in err.getvalue(), err.getvalue())
        check("the truncated record contributes no row and no point",
              len(runs) == 2 and len(points) == 5, (len(runs), len(points)))

        check("vocab reports a declared unit per measure",
              vocab["measures"]["recovery_latency"]["unit"] == "ms"
              and vocab["measures"]["appends"]["unit"] == "", vocab["measures"])
        check("vocab counts points per measure and the total",
              vocab["measures"]["recovery_latency"]["points"] == 3
              and vocab["measures"]["appends"]["points"] == 2
              and vocab["points"] == 5 and vocab["runs"] == 2, vocab)

        first = ((out / "runs.csv").read_bytes(), (out / "points.csv").read_bytes())
        with contextlib.redirect_stderr(io.StringIO()):
            main(["--roots", str(root), "--out", str(out)])
        again = ((out / "runs.csv").read_bytes(), (out / "points.csv").read_bytes())
        check("two runs over one tree are byte-identical", first == again,
              [len(a) for a in first] + [len(b) for b in again])

        after = {p for p in tmp.rglob("*") if p.is_file()}
        stray = sorted(str(p) for p in after - before if out not in p.parents)
        check("nothing is written outside --out", not stray, stray)

    print(f"\n{'FAILED' if fails else 'PASS'}: {len(fails)} failure(s)")
    return 1 if fails else 0


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description="one derived corpus from every record.json")
    ap.add_argument("--roots", default="out",
                    help=f"roots to walk, {os.pathsep}-separated (default: out)")
    ap.add_argument("--out", default="out/corpus", help="write the three files here")
    ap.add_argument("--selftest", action="store_true", help="assert over a fixture tree")
    args = ap.parse_args(argv)
    if args.selftest:
        return _selftest()
    roots = [Path(p) for p in args.roots.split(os.pathsep) if p.strip()]
    return _write(roots, Path(args.out))


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
