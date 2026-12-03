#!/usr/bin/env python3
"""report.py — the four tables a sweep's records have to be able to produce.

    scripts/report.py --record /tmp/sweep.jsonl [--record /tmp/other.jsonl]

The four, and why each one exists rather than being a prettier view of the last:

  1. **systems x findings** — what fired, where, how often, and whether the CONTROL at the same seed
     fired too. A firing whose control also fires is not a fault finding.
  2. **attribution** — for each firing, the world it happened in, the faults that were armed, and how
     many decisions the planes took. This is the row a reader follows to explain the firing.
  3. **knob -> outcome** — the distribution of each knob among the cells that fired against those that
     did not. It is the only table the world-recording buys: a rate says "18 of 30 seeds fired", this
     says "and all 18 drew SpanMs=2000".
  4. **cost** — wall and virtual seconds per bench, so "cheap enough to sweep" is measured.

It also reports what the instrument could NOT see: cells that died, cells whose faults were armed and
decided nothing (inconclusive -- they prove nothing about the system either way), and the invariants that
recused themselves most often. A table of PASS/FAIL that hides those is the noise this design exists to
remove.

Its other job is the one that matters: if a table cannot be built from the records, the SCHEMA is wrong,
and that is much cheaper to learn here than while writing a chapter.
"""
from __future__ import annotations

import argparse
import collections
import json
import pathlib
import statistics
import sys


def load(paths: list[str]) -> tuple[list[dict], list[dict]]:
    """Rows and descriptors from every named record.

    A record is either a sweep's JSONL file -- one object per line, the old shape -- or the ROOT
    DIRECTORY a bench run writes now: `<root>/<bench>/<exp>/<run>/record.json`, one object per file.
    Both are accepted because both exist on disk; the directory is what every new run produces.
    """
    rows, descs = [], []
    for p in paths:
        path = pathlib.Path(p)
        if not path.exists():
            sys.exit(f"report: no such record: {p}")
        if path.is_dir():
            files = sorted(path.glob("*/*/*/record.json"))
            if not files:
                sys.exit(f"report: {p} is a directory but holds no <bench>/<exp>/<run>/record.json")
            for f in files:
                rows.append(json.loads(f.read_text()))
        else:
            for line in path.read_text().splitlines():
                if line.strip():
                    rows.append(json.loads(line))
        d = path.with_suffix(path.suffix + ".descriptor.json")
        if d.exists():
            descs.append(json.loads(d.read_text()))
    return rows, descs


def key(r: dict) -> str:
    """A human reference to a row: bench@seed, with the arm when a seed has more than one."""
    if r.get("arm") in ("armed", "control", "control-again", "quiet-again", "driver"):
        return f"{r['bench']}@{r['seed']}/{r['arm']}"
    return f"{r['bench']}@{r['seed']}"


def counters(r: dict) -> str:
    """The fault counters as a reader should see them: a number when they were read, and the reason when
    they were not. A budget-aborted row carries no counters, and printing 0 there would say "nothing fired"
    about a run that was cut before the planes were asked -- the one distinction this instrument exists to
    keep."""
    if "faults" not in r:
        # No account at all -- a row the sweep driver harvested from a child that never reported. It cannot
        # claim zero firings, so it does not get to print one.
        return "?"
    fa = r.get("faults") or {}
    if fa.get("unread"):
        return "unread"
    return str(fa.get("fired", 0))


def cell_key(r: dict) -> str:
    """The DECLARED unit a coverage check has to count: (bench, profile, seed).

    Counting bench@seed collapsed a seed's armed and quiet cells into one, which made a coverage check
    that compares declared against observed under-count the observed side -- the same class of defect as a
    test that runs nothing and reports success. A cell is (bench, profile, seed), because that is what the
    descriptor declares and what one runner invocation runs.
    """
    return f"{r['bench']}/seed{r['seed']}/{r.get('profile','?')}"


def verdict_label(r: dict) -> str:
    """How a row's verdicts read: FAIL, clean, or UNJUDGED.

    A row whose checks are ALL recusals is not clean -- nothing about it could be decided -- and printing
    "clean" for it is the absence-read-as-zero mistake one level up, inside this table. Measured: a raft cell
    with nine recusals and no pass read as `clean` here while the sweep driver had already learned to say
    UNJUDGED. A reader must never mistake "we could not tell" for "it held", and that applies to every reader.
    """
    checks = r.get("checks") or []
    states = {c.get("state") for c in checks}
    outcome = r.get("outcome") or ""
    prefix = f"{outcome} " if outcome and outcome != "ran" else ""
    if "FAIL" in states:
        first = next(c for c in checks if c.get("state") == "FAIL")
        return f"{prefix}FAIL `{first['name']}`".strip()
    if not checks or "PASS" in states:
        return f"{prefix}clean".strip() if not prefix else outcome
    return f"{prefix}UNJUDGED".strip()
    recused = sum(1 for c in checks if c.get("state") == "NA")
    return f"UNJUDGED ({recused} recused)"


def state_of(r: dict, name: str) -> str | None:
    for c in r.get("checks", []):
        if c["name"] == name:
            return c["state"]
    return None


def table_systems_findings(rows: list[dict]) -> list[str]:
    out = ["## 1. Systems x findings", ""]
    # The control at the same seed: the quiet row for the same (bench, seed).
    quiet: dict[tuple, dict] = {}
    for r in rows:
        if r["profile"] == "quiet" and r.get("arm") in ("quiet", "control", "quiet-again"):
            quiet[(r["bench"], r["seed"])] = r

    fires: dict[tuple[str, str], list[dict]] = collections.defaultdict(list)
    for r in rows:
        for c in r.get("checks", []):
            if c["state"] == "FAIL":
                fires[(r["bench"], c["name"])].append(r)

    if not fires:
        out += ["_No invariant fired in these records._", ""]
    else:
        out += ["| bench | invariant | firings | seeds | control at same seed |",
                "|---|---|---|---|---|"]
        for (bench, name), rs in sorted(fires.items(), key=lambda kv: (-len(kv[1]), kv[0])):
            seeds = sorted({r["seed"] for r in rs})
            ctl = [quiet.get((bench, s)) for s in seeds]
            ctl_fired = sum(1 for c in ctl if c and state_of(c, name) == "FAIL")
            if ctl_fired:
                ctl_txt = f"{ctl_fired} of {len(seeds)} fired too"
            else:
                unj = sum(1 for c in ctl if c and verdict_label(c).startswith("UNJUDGED"))
                ctl_txt = f"{unj} of {len(seeds)} could not be judged" if unj else "clean"
            out.append(f"| {bench} | `{name}` | {len(rs)} | {len(seeds)} | {ctl_txt} |")
        out.append("")

    regressions = [(r["bench"], r["seed"], [c["name"] for c in r["checks"] if c["state"] == "FAIL"])
                   for r in rows if r["profile"] == "quiet"
                   and any(c["state"] == "FAIL" for c in r.get("checks", []))]
    out.append(f"**Firings under `quiet` (regressions, not fault findings): {len(regressions)}**")
    for bench, seed, names in regressions[:10]:
        out.append(f"- `{bench}` seed {seed}: {names}")
    out.append("")
    return out


def table_attribution(rows: list[dict]) -> list[str]:
    out = ["## 2. Attribution — the world, the dose, and what moved", ""]

    narrow = [r for r in rows if "@" in r.get("profile", "")]
    if narrow:
        out += ["### Per-primitive (narrowed runs)", "",
                "| cell | armed (one fault) | fired | outcome | result |", "|---|---|---|---|---|"]
        for r in sorted(narrow, key=lambda r: (r["bench"], r["seed"], r["profile"])):
            armed = ", ".join(r.get("faults", {}).get("armed", [])) or "(not installed)"
            out.append(f"| `{key(r)}` {r['profile']} | {armed} | {counters(r)} | "
                       f"{r.get('outcome','?')} | {verdict_label(r)} |")
        out.append("")
    fires = [r for r in rows if any(c["state"] == "FAIL" for c in r.get("checks", []))]
    if not fires:
        out += ["_Nothing to attribute._", ""]
        return out
    out += ["| cell | arm | profile | world | armed | fired | failed |", "|---|---|---|---|---|---|---|"]
    for r in sorted(fires, key=lambda r: (r["bench"], r["seed"], r["profile"])):
        world = r.get("world") or {}
        w = ", ".join(f"{k}={v}" for k, v in sorted(world.items())) if isinstance(world, dict) else str(world)
        armed = ", ".join(r.get("faults", {}).get("armed", [])) or "(not recorded)"
        failed = ", ".join(c["name"] for c in r["checks"] if c["state"] == "FAIL")
        out.append(f"| `{key(r)}` | {r.get('arm','?')} | {r['profile']} | {w} | {armed} | "
                   f"{counters(r)} | {failed} |")
    out.append("")

    return out


def table_knobs(rows: list[dict]) -> list[str]:
    out = ["## 3. Knob -> outcome", ""]
    checked = [r for r in rows if r.get("world") and r.get("checks")]
    if not checked:
        out += ["_No rows carry both a world and verdicts._", ""]
        return out

    # Per (bench, invariant): the knob values seen among the cells that fired it, against all cells.
    fires: dict[tuple[str, str], list[dict]] = collections.defaultdict(list)
    for r in checked:
        for c in r["checks"]:
            if c["state"] == "FAIL":
                fires[(r["bench"], c["name"])].append(r)

    if not fires:
        out += ["_Nothing fired, so there is no decomposition to show._", ""]
        return out

    for (bench, name), rs in sorted(fires.items(), key=lambda kv: (-len(kv[1]), kv[0])):
        world = rs[0]["world"]
        if not isinstance(world, dict):
            continue
        out += [f"### `{bench}` / `{name}` — {len(rs)} firing cell(s)", "",
                "| knob | in the firing cells | in all cells of this bench |", "|---|---|---|"]
        bench_rows = [r for r in checked if r["bench"] == bench and isinstance(r.get("world"), dict)]
        for knob in sorted(world):
            seen = sorted({str(r["world"].get(knob)) for r in rs})
            every = sorted({str(r["world"].get(knob)) for r in bench_rows})
            mark = "" if len(seen) < len(every) else "  (no discrimination)"
            out.append(f"| `{knob}` | {', '.join(seen)} | {', '.join(every)}{mark} |")
        out.append("")
    return out


def table_cost(rows: list[dict]) -> list[str]:
    out = ["## 4. Cost", "", "| bench | cells | rows | wall s (total) | wall ms (median) | virtual ms (median) |",
           "|---|---|---|---|---|---|"]
    per: dict[str, list[dict]] = collections.defaultdict(list)
    for r in rows:
        per[r["bench"]].append(r)
    unread_wall = 0
    for bench, rs in sorted(per.items()):
        if any(r.get("wall_ms_unread") for r in rs):
            unread_wall += sum(1 for r in rs if r.get("wall_ms_unread"))
        walls = [r.get("wall_ms", 0) for r in rs
                 if r.get("wall_ms") is not None and not r.get("wall_ms_unread")]
        virt = [(r.get("details") or {}).get("virtual_ms") for r in rs if isinstance(r.get("details"), dict)]
        virt = [v for v in virt if isinstance(v, (int, float))]
        out.append(f"| {bench} | {len({cell_key(r) for r in rs})} | {len(rs)} | "
                   f"{sum(walls)/1000:.1f} | {statistics.median(walls) if walls else 0:.0f} | "
                   f"{statistics.median(virt) if virt else '-'} |")
    if unread_wall:
        out.append("")
        out.append(f"{unread_wall} row(s) are excluded from the wall medians: their wall time was not "
                   f"measurable (see section 5).")
    out.append("")
    return out


def table_hygiene(rows: list[dict], descs: list[dict]) -> list[str]:
    out = ["## 5. What the instrument could not see", ""]
    noreturn = []
    ctrl_cell = {(r.get("bench"), r.get("seed"), r.get("profile"), n)
                 for r in rows if r.get("arm") in ("control", "control-again")
                 for n in (r.get("regime") or {}).get("NotReturned") or []}
    ctrl_quiet = {(r.get("bench"), r.get("seed"), n)
                  for r in rows if r.get("profile") == "quiet"
                  for n in (r.get("regime") or {}).get("NotReturned") or []}
    for r in rows:
        for name in (r.get("regime") or {}).get("NotReturned") or []:
            states = {c.get("state") for c in r.get("checks", [])}
            same = ""
            if r.get("arm") == "armed":
                if (r.get("bench"), r.get("seed"), r.get("profile"), name) in ctrl_cell:
                    same = "cell"
                elif (r.get("bench"), r.get("seed"), name) in ctrl_quiet:
                    same = "quiet"
            noreturn.append((r.get("bench", "?"), r.get("seed", "?"), r.get("profile", "?"),
                             r.get("arm", "?"), name, "FAIL" not in states, same))
    if noreturn:
        alone = sum(1 for e in set(noreturn) if e[6] == "")
        out.append(f"- **state did not return in {len(noreturn)} arm run(s)** "
                   f"(a push whose state stayed moved; EVIDENCE, not a check failure); "
                   f"{alone} of them with NOTHING unpushed doing the same -- those are the ones this "
                   f"channel exists to surface:")
        for (b, sd, pr, arm, name, clean, same) in sorted(set(noreturn))[:8]:
            flag = "all declared checks passed" if clean else "a check also failed"
            if same:
                ref = "the disarmed arm of this cell" if same == "cell" else "this seed's quiet cell"
                flag += f"; {ref} did the same, so this is the world, not the push"
            out.append(f"  - `{b}` seed={sd} {pr} {arm}: **{name}** ({flag})")
    outcomes = collections.Counter(r.get("outcome", "?") for r in rows)
    out.append(f"- outcomes: {dict(outcomes)}")
    dead = [r for r in rows if r.get("outcome") != "ran"]
    for r in dead[:8]:
        note = r.get("driver_note") or ""
        out.append(f"  - `{key(r) if 'bench' in r else r.get('bench','?')}` {r.get('arm','?')} "
                   f"{r.get('profile','?')}: **{r.get('outcome')}** {note}")
    unread = [r for r in rows if (r.get("faults") or {}).get("unread")]
    wall_unread = [r for r in rows if r.get("wall_ms_unread")]
    if wall_unread:
        out.append(f"- rows whose WALL TIME was not measurable: {len(wall_unread)} "
                   f"({(wall_unread[0].get('wall_ms_unread'))})")
    failed = [r for r in rows if r.get("outcome") == "run-failed"]
    if failed:
        out.append(f"- runs that FAILED inside their own bubble (the row is written from inside it, "
                   f"because the code after the bubble does not always run): {len(failed)}")
        for r in failed[:4]:
            out.append(f"  - `{key(r)}` {r.get('arm','?')}: {(r.get('failure') or '')[:78]}")
    out.append(f"- cells whose counters were NEVER READ (cut before the planes were asked): {len(unread)}")
    for r in unread[:4]:
        out.append(f"  - `{key(r)}` {r.get('profile','?')}: {(r.get('faults') or {}).get('unread')}")
    inconclusive = [r for r in rows if (r.get("faults") or {}).get("declared", 0) > 0
                    and (r.get("faults") or {}).get("fired", 0) == 0
                    and not (r.get("faults") or {}).get("unread")]
    out.append(f"- cells whose faults were armed and DECIDED NOTHING (inconclusive): {len(inconclusive)}")
    per = collections.Counter((r["bench"], r["profile"]) for r in inconclusive)
    for k, v in per.most_common(6):
        out.append(f"  - {k[0]}/{k[1]}: {v}")
    na = collections.Counter()
    for r in rows:
        for c in r.get("checks", []):
            if c["state"] == "NA":
                na[c["name"]] += 1
    out.append(f"- recusals (NA) by invariant: {dict(na.most_common(8))}")
    if descs:
        declared = sum(d.get("cells", 0) for d in descs)
        observed = len({cell_key(r) for r in rows})
        verdict = "agree" if declared == observed else "DISAGREE -- a cell is missing from the records"
        out.append(f"- coverage: {declared} declared cell(s) across {len(descs)} sweep(s), "
                   f"{observed} observed ({verdict})")
    out.append("")
    return out


def main() -> int:
    ap = argparse.ArgumentParser(description="the four tables from a sweep's records")
    ap.add_argument("--record", action="append", required=True,
                    help="a JSONL record (repeatable)")
    ap.add_argument("--out", default="", help="write markdown here instead of stdout")
    args = ap.parse_args()

    rows, descs = load(args.record)
    lines = [f"# Sweep report — {len(rows)} rows from {len(args.record)} record file(s)", ""]
    lines += table_systems_findings(rows)
    lines += table_attribution(rows)
    lines += table_knobs(rows)
    lines += table_cost(rows)
    lines += table_hygiene(rows, descs)
    text = "\n".join(lines)
    if args.out:
        pathlib.Path(args.out).write_text(text + "\n")
        print(f"report: wrote {args.out} ({len(lines)} lines)")
    else:
        print(text)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
