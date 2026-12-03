#!/usr/bin/env python3
"""sweep.py — run a declared sweep, and collect one row per run.

    scripts/sweep.py --benches nats,raft --profiles quiet,adversarial --seeds 1-20 \
                     --record out/sweep [--budget 2m] [--cell-timeout 15m]
    scripts/sweep.py --selftest     # the required self-test of the excursion table's logic

What it does, and why each part is here:

  * **It writes the descriptor BEFORE running.** The declaration (benches, profiles, seeds, budget,
    per-bench tags and toolchain) lands in `<record>.descriptor.json` first, so what actually ran can be
    checked against what was asked for. A sweep whose shape is remembered rather than recorded is a
    sweep whose coverage nobody can audit.

  * **One cell is one process.** A wedge costs one cell rather than the sweep, and a target that keeps
    process-global state adopting the first bubble (nats-server, temporal, cockroach) gets the one
    bubble per process it needs -- the constraint that made the previous sweep's subprocess mode
    mandatory rather than optional.

  * **A cell that produced no row still gets one.** The driver counts rows before and after; a child
    killed by its own budget, killed by this driver's timeout, or one that panicked before writing,
    gets a row naming the exit and the last thing it said. A table that silently lacks the cells that
    died is a table that reports a clean sweep.

  * **Cells are (bench, profile, seed), and the control is the quiet profile at the same seed.** The
    driver therefore always runs whatever profiles you name; if you name a faulted one, name `quiet`
    too, and the pair is a join on (bench, seed). Benches that can host two arms in one process
    contribute their own control rows as well -- extra evidence, not a conflict.

  * **It reports as it goes.** One line per cell when the cell finishes, then a tally. A sweep you
    cannot watch is a sweep you wait on.
"""
from __future__ import annotations

import argparse
import collections
import hashlib
import json
import os
import re
import pathlib
import subprocess
import sys
import tempfile
import time

ROOT = pathlib.Path(__file__).resolve().parent.parent


def bench_table() -> dict[str, dict]:
    """The per-bench facts, asked of the one place that keeps them.

    Two lists that must agree is how one of them goes stale -- which is why the table lives in
    bench.sh and this asks for it rather than keeping a copy.
    """
    out = subprocess.run(["bash", str(ROOT / "scripts/bench.sh"), "--list"],
                         capture_output=True, text=True, cwd=ROOT)
    if out.returncode != 0:
        sys.exit(f"sweep: bench.sh --list failed: {out.stderr.strip()}")
    return {b["name"]: b for b in json.loads(out.stdout)}


def parse_seeds(spec: str) -> list[int]:
    seeds: list[int] = []
    for part in spec.split(","):
        part = part.strip()
        if not part:
            continue
        if "-" in part:
            lo, hi = part.split("-", 1)
            seeds.extend(range(int(lo), int(hi) + 1))
        else:
            seeds.append(int(part))
    if not seeds:
        sys.exit("sweep: --seeds is empty")
    return seeds


WORLD_RE = re.compile(r"WORLD (\S+)@seed(\d+) (\{.*\})")


def scan_worlds(bench: str, spec: str) -> dict[int, dict]:
    """The world each seed draws, from the bench's OWN index (`DSTWORLDS`) -- no bubble is run.

    `Bench.World(seed)` is a pure function of the seed (the record writes it for runs that never came up),
    so the whole input space can be read for the price of a compile and a JSON marshal: measured on
    temporal, 8 seeds in 0.052 s. This is what makes the world axis AIMABLE instead of sampled -- and it is
    the same mechanism for every bench, because it is the hook every bench already implements.
    """
    env = dict(os.environ)
    env["DSTWORLDS"] = spec
    p = subprocess.run(["bash", str(ROOT / "scripts/bench.sh"), bench], capture_output=True, text=True,
                       cwd=ROOT, env=env, timeout=1800)
    out: dict[int, dict] = {}
    for m in WORLD_RE.finditer(p.stdout + p.stderr):
        try:
            out[int(m.group(2))] = json.loads(m.group(3))
        except ValueError:
            continue
    if not out:
        sys.exit(f"sweep: {bench}: DSTWORLDS={spec} produced no WORLD line. A bench whose World hook is nil "
                 f"cannot be indexed (the runner says so):\n" + (p.stdout + p.stderr)[-600:])
    return out


def parse_world_pick(spec: str) -> dict[str, str]:
    """`Field=value[,Field=value]` -- the world a cell should run in, named by its own axis values."""
    want: dict[str, str] = {}
    for part in spec.split(","):
        part = part.strip()
        if not part:
            continue
        if "=" not in part:
            sys.exit(f"sweep: --pick={spec!r}: want Field=value (e.g. Workload=heartbeat_guarantee)")
        k, v = part.split("=", 1)
        want[k.strip()] = v.strip()
    if not want:
        sys.exit(f"sweep: --pick={spec!r} names no axis value")
    return want


def pick_seeds(index: dict[int, dict], want: dict[str, str]) -> list[int]:
    """The seeds whose DRAWN world matches every requested axis value.

    Matching is on the drawn world, never a patched one: the seed still draws it, so the finding stays
    attributable to a seed and no row can be the product of a world the bench did not draw.
    """
    return [seed for seed in sorted(index)
            if all(str(index[seed].get(k)) == v for k, v in want.items())]


def world_axes(index: dict[int, dict]) -> dict[str, collections.Counter]:
    """The space as drawn: every axis, and how many of these seeds carry each of its values."""
    axes: dict[str, collections.Counter] = {}
    for w in index.values():
        for k, v in w.items():
            axes.setdefault(k, collections.Counter())[str(v)] += 1
    return axes


def record_files(root: pathlib.Path) -> list[pathlib.Path]:
    """The record files a `--record` argument holds, in run order.

    A run writes `<root>/<bench>/<exp>/<run>/record.json`, one object per file. A sweep recorded before
    that layout left ONE jsonl file of rows, so a plain file is still read when one is named. Sorting the
    paths gives run order: a run's id starts with its UTC stamp, which is fixed width.
    """
    if root.is_dir():
        return sorted(root.glob("*/*/*/record.json"))
    return [root] if root.exists() else []


def rows_in(path: pathlib.Path) -> int:
    """How many rows the record holds NOW -- the mark read_rows starts from after a cell runs."""
    if path.is_dir():
        return len(record_files(path))
    if not path.exists():
        return 0
    with path.open("rb") as f:
        return sum(1 for _ in f)


def read_rows(path: pathlib.Path, start: int) -> list[dict]:
    """The rows recorded since `start`, a count taken by rows_in before the cell ran."""
    files = record_files(path)
    if not files:
        return []
    rows = []
    for f in files[start:]:
        if path.is_dir():
            rows.append(json.loads(f.read_text()))
        else:
            for line in f.read_text().splitlines():
                if line.strip():
                    rows.append(json.loads(line))
    return rows


def append_row(path: pathlib.Path, row: dict) -> None:
    """Write a DRIVER row -- one the runner could not write -- into the record tree.

    The runner leaves a row for every outcome it survives (refused, run-failed, budget-aborted). This is
    for the cell that died before it could, so the row is filed under its own bench with the experiment
    `driver`, in the same `<bench>/<exp>/<run>/record.json` shape as every other run: a reader then has
    one layout and no exception to remember.
    """
    if not path.is_dir():
        with path.open("a") as f:
            f.write(json.dumps(row) + "\n")
        return
    base = path / str(row.get("bench") or "bench") / "driver"
    base.mkdir(parents=True, exist_ok=True)
    stem = f"{time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())}-s{row.get('seed', 0)}"
    for n in range(1, 100):
        d = base / (stem if n == 1 else f"{stem}-{n}")
        try:
            d.mkdir()
        except FileExistsError:
            continue
        (d / "record.json").write_text(json.dumps(row, indent=2) + "\n")
        return
    sys.exit(f"sweep: cannot find a free driver directory under {base}")


def _text(x) -> str:
    """A subprocess stream as text, whichever of bytes/str/None it arrives as.

    TimeoutExpired carries bytes even when the call used text=True (it is built from the raw pipes), so
    concatenating its two streams raised `TypeError: can't concat str to bytes` -- measured the first time a
    cell in this sweep exceeded its timeout, i.e. on the exact path a wedged cell takes. A driver that
    crashes on a slow cell loses the cell AND the sweep.
    """
    if x is None:
        return ""
    if isinstance(x, bytes):
        return x.decode("utf-8", "replace")
    return x


def run_cell(bench: str, profile: str, seed: int, record: pathlib.Path,
             budget: str, cell_timeout: float, dose: float = 1.0,
             window_ms: tuple[int, int] | None = None, rate: str = "",
             anchor: str = "", pin: str = "") -> tuple[int, str, str]:
    """Run one cell. Returns (exit code, captured output, note).

    `dose` is DSTDOSE, a multiplier on the profile's magnitudes: the child gets it in its environment so a
    ladder needs no new profiles. It is passed as a string, exactly as a user would set it by hand.
    """
    cmd = ["bash", str(ROOT / "scripts/bench.sh"), bench, "-seed", str(seed),
           "-faults", profile, "-record", str(record)]
    if budget:
        cmd += ["-budget", budget]
    env = dict(os.environ)
    if pin:
        env["DSTPIN"] = pin
    else:
        env.pop("DSTPIN", None)
    if dose != 1.0:
        env["DSTDOSE"] = repr(dose)
    if rate:
        env["DSTRATE"] = rate
    env.pop("DSTWINDOW", None)
    if window_ms is not None:
        env["DSTWINDOW"] = f"{window_ms[0]},{window_ms[1]}"
    env.pop("DSTANCHOR", None)
    env.pop("DSTWORLDS", None)
    if anchor and profile != "quiet":
        env["DSTANCHOR"] = anchor
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, cwd=ROOT, timeout=cell_timeout, env=env)
        return p.returncode, p.stdout + p.stderr, ""
    except subprocess.TimeoutExpired as e:
        out = _text(e.stdout) + _text(e.stderr)
        return 124, out, f"the cell did not finish within {cell_timeout:g}s"


CRASH_PATTERNS: list[tuple[str, str]] = [
    (r"^F\d{6}\s+\d\d:\d\d:\d\d\.\d+\s+\d+", "log.Fatal"),
    (r"^\s*panic:", "panic"),
    (r"^fatal error:", "fatal error"),
    (r"runtime error:", "runtime error"),
    (r"^signal:\s|^\[signal", "signal"),
]

CRASH_NOISE = (
    r"appreciates your feedback",
    r"support@cockroachlabs\.com",
    r"^!",
    r"^goroutine ",
    r"^created by ",
    r"\+0x[0-9a-f]+",
    r"^/(?:usr|home)/",
    r"^FAIL\b",
    r"^exit status",
)


def normalize_crash(text: str) -> str:
    """Collapse what legitimately differs between two runs of the same crash.

    Numbers are the problem. Two runs of this hunt's cockroach crash say "expected closed timestamp
    side-transport message with sequence number 18, got 37" and "... 20, got 39": the same assertion with
    different counters. Replacing numbers by N is what turned three hand-compared runs into one signature by
    hand; here it is mechanical, so a sweep can prove by itself that six seeds died the same death.
    """
    t = re.sub(r"\b0x[0-9a-fA-F]+\b", "0xN", text)
    t = re.sub(r"\d+", "N", t)
    return re.sub(r"\s+", " ", t).strip()


FAIL_REASON_RE = re.compile(
    r"(runner:|bench:|seam:|faults:|DST[A-Z]+=|refus|panic:|context deadline|timed? ?out|"
    r"attempts the stream|cannot |no simulated endpoint|unknown fault profile)", re.I)


def fail_reason(output: str) -> str:
    """The line that says WHY a cell failed, which the last three lines usually are not.

    The same defect as the crash tail, one level milder: a Go test that fails ends with a banner
    (`FAIL <pkg>` and a bare `FAIL`), so a tail taken from the end reports nothing but the fact of failure --
    measured on a cell whose armed profile was refused by DSTWINDOW, where the reason was printed several lines
    earlier and thrown away. Prefers a line that looks like a reason; falls back to the tail.
    """
    lines = [l.strip() for l in output.splitlines() if l.strip()]
    for l in lines:
        if FAIL_REASON_RE.search(l) and not l.startswith("FAIL"):
            return l[:300]
    return lines[-1][:300] if lines else ""


def crash_of(output: str) -> dict | None:
    """What the child died of, as a comparable signature -- or None if it did not die.

    This is for ANY Go program, not this repo's benches: a panic, a log.Fatal, a runtime error or a signal
    all arrive on stderr in shapes we can recognise, and the point of a signature is that two cells can be
    compared without a human reading both. `file:line` and any bracketed role tag are kept verbatim, because
    they are what a reader needs; the prose is normalized, because that is what varies.
    """
    lines = output.splitlines()
    for i, line in enumerate(lines):
        if not any(re.search(pat, line) for pat, _ in CRASH_PATTERNS):
            continue
        kind = next(k for pat, k in CRASH_PATTERNS if re.search(pat, line))
        loc = re.search(r"([\w./@-]+\.go):(\d+)", line)
        tag = re.search(r"\[([^\]]{1,60})\]", line)
        if not loc:
            for cand in lines[i + 1:i + 10]:
                loc = re.search(r"([\w./@-]+\.go):(\d+)", cand)
                if loc:
                    break
        if kind in ("panic", "fatal error", "runtime error"):
            msg = re.sub(r"^\s*panic:\s*", "", line).strip()
        elif kind == "log.Fatal":
            tail = line.split("!", 1)[1].strip() if "!" in line else ""
            if not tail:
                for cand in lines[i + 1:i + 9]:
                    c = cand.strip()
                    if not c or any(re.search(n, c) for n in CRASH_NOISE):
                        continue
                    tail = c.split("!", 1)[1].strip() if "!" in c else c.lstrip("!").strip()
                    break
            msg = tail
        else:
            msg = line.strip()
        if not msg:
            msg = line.strip()
        norm = normalize_crash(msg)
        head = "|".join([kind, loc.group(1) if loc else "", loc.group(2) if loc else "", norm])
        sig = hashlib.sha1("|".join([head, tag.group(1) if tag else ""]).encode()).hexdigest()[:12]
        # `15@kv/kvserver/...` is a scope prefix: keep the path a reader can open.
        where = loc.group(1).split("@")[-1] if loc else None
        return {
            "kind": kind,
            "sig_site": hashlib.sha1(head.encode()).hexdigest()[:12],
            "file": where,
            "line": int(loc.group(2)) if loc else None,
            "tag": tag.group(1) if tag else None,
            "message": msg[:300],
            "normalized": norm[:300],
            "sig": sig,
            "context": lines[max(0, i - 1):i + 4],
        }
    m = re.search(r"^FAIL\s+(\S+)", output, re.M)
    if m:
        return {"kind": "test-failure", "file": None, "line": None, "tag": None,
                "message": f"FAIL {m.group(1)}", "normalized": normalize_crash(f"FAIL {m.group(1)}"),
                "sig": hashlib.sha1(f"test-failure|{m.group(1)}".encode()).hexdigest()[:12],
                "context": []}
    return None


def describe_crash(crash: dict | None) -> str:
    if not crash:
        return "crash=none"
    where = f"{crash['file']}:{crash['line']}" if crash.get("file") else "(no file:line)"
    tag = f" [{crash['tag']}]" if crash.get("tag") else ""
    return f"crash={crash['kind']} {where}{tag} sig={crash['sig']}"


WIN_RE = re.compile(r"\[(\d+),(\d+)\)ms")


def explain_outcome(row: dict) -> str:
    """Why a cell fired, or why it did not -- in the terms the runs themselves established.

    The measured rule is that a firing follows the APPLIED LATENCY against the world's own declared deadline,
    not the fault's nominal magnitude: a link that delayed 3 messages by 1000ms fired a cell whose `ack_wait`
    was 2000ms, because a request crosses two links and both halves can pay the delay. The per-link numbers are
    in the row now, so this states the comparison instead of leaving it to whoever reads the sweep.

    It states an UPPER BOUND, and says so: `max_out + max_back` is what a round trip could cost when both
    halves are delayed, and the record does not correlate a request with its reply, so a bound is what can be
    honestly derived.
    """
    f = row.get("faults") or {}
    if f.get("declared", 0) == 0:
        return ""
    if f.get("fired", 0) == 0:
        return explain_inconclusive(row)
    links = (row.get("network") or {}).get("links") or []
    worst = max([l.get("latency_ms_max") or 0 for l in links] or [0])
    total_msgs = sum(l.get("messages") or 0 for l in links)
    total_lat = sum(l.get("latency_ms_sum") or 0 for l in links)
    per_msg = total_lat / total_msgs if total_msgs else 0
    dls = {k: v for k, v in (row.get("deadlines") or {}).items() if v}
    if not worst:
        return (f"no delivery latency was applied (this fault drops rather than delays), so the firing is about "
                f"exposure, not about a deadline being crossed; fired {f.get('fired')} time(s)")
    if not dls:
        return f"no deadline was declared by this world, so {worst}ms of added latency cannot be compared to one"
    name, tight = min(dls.items(), key=lambda kv: kv[1])
    if worst >= tight:
        verdict = f"ONE hop's {worst}ms already exceeds `{name}` ({tight}ms)"
    elif 2 * worst >= tight:
        verdict = (f"one hop's {worst}ms is under `{name}` ({tight}ms), but a request crossing two links can "
                   f"pay {2 * worst}ms, which reaches it")
    else:
        verdict = f"the worst hop ({worst}ms) is far below `{name}` ({tight}ms), so this firing is not that"
    return (f"WINDOW/latency: {verdict}; peak {worst}ms on {total_lat // worst if worst else 0} message(s), "
            f"average {per_msg:.0f}ms per message over {total_msgs}; fired {f.get('fired')} time(s)")


def explain_inconclusive(row: dict) -> str:
    """WHY nothing fired -- the question an adopter asks first, which the tool used to answer "inconclusive".

    An armed fault that decided nothing is the most common real outcome and the least informative one: it
    looks identical whether the window never opened, the site was never exercised, or the rate is simply too
    low. All three are decidable from what every row already carries, so the tool should say which.

    The one thing this CANNOT claim: that the site was consulted INSIDE the window. `decisions` counts every
    consultation at the site, window or not -- measured as 440 decisions against a run whose whole life was
    138ms with the window opening at 1000ms -- so it only separates "the site saw nothing at all" from "the
    site saw events and none decided".
    """
    f = row.get("faults") or {}
    if f.get("declared", 0) == 0 or f.get("fired", 0) > 0:
        return ""
    details = row.get("details") or {}
    span, src = details.get("virtual_ms"), "virtual_ms"
    if span is None:
        span, src = (row.get("world") or {}).get("SpanMs"), "world.SpanMs"
    armed = f.get("armed") or []
    anchored = any("anchor=" in a for a in armed)
    starts = [int(m.group(1)) for a in armed for m in [WIN_RE.search(a)] if m]
    decisions = f.get("decisions", 0)
    if span is None:
        return "fired=0, and the row carries no run span, so unreachable-vs-unlucky is unknown"
    if starts and min(starts) >= span:
        where = "counted from the anchor" if anchored else "counted from the run's start"
        return (f"UNREACHABLE BY CONSTRUCTION: the window opens at {min(starts)}ms ({where}) and the run's "
                f"whole span is {span}ms ({src}); the fault cannot be exercised, whatever its rate")
    if decisions == 0:
        return (f"the site was never exercised: 0 consultations over a {span}ms run ({src}), so no window "
                f"could have decided anything")
    got = f"a window starting at {min(starts)}ms" if starts else "no window (open-ended)"
    return (f"decided nothing although {got} lay inside the {span}ms run ({src}), with {decisions} "
            f"consultations at the site -- in total, window or not: so either none fell inside the window "
            f"(key or timing), or the rate is too low for it. Raise the rate/dose, or check the fault's key "
            f"against what the site reports")


def describe_cell(rows: list[dict]) -> str:
    if not rows:
        return "rows=0"
    arms = ",".join(r.get("arm", "?") for r in rows)
    outcomes = ",".join(sorted({r.get("outcome", "?") for r in rows}))
    if all("faults" not in r for r in rows):
        fired: object = "?"
    else:
        fired = max(((r.get("faults") or {}).get("fired", 0) for r in rows), default=0)
    pass_n = sum(1 for r in rows for c in r.get("checks", []) if c.get("state") == "PASS")
    fail_n = sum(1 for r in rows for c in r.get("checks", []) if c.get("state") == "FAIL")
    na_n = sum(1 for r in rows for c in r.get("checks", []) if c.get("state") == "NA")
    unjudged = "" if (pass_n or fail_n or na_n == 0) else f" UNJUDGED(all {na_n} check(s) recused)"
    nret: list[str] = []
    for r in rows:
        for name in (r.get("regime") or {}).get("NotReturned") or []:
            tag = f"{r.get('arm', '?')}:{name}"
            if tag not in nret:
                nret.append(tag)
    state = f" state_not_returned={','.join(sorted(nret))}" if nret else ""
    return (f"rows={len(rows)} arms={arms} outcome={outcomes} fired={fired} "
            f"checks=pass:{pass_n} fail:{fail_n} na:{na_n}{unjudged}{state}")


def _excursion(m: dict) -> float:
    """One regime metric's peak deviation as a ratio of its own baseline.

    A ratio so a queue depth and a raft term can share one table; a metric whose baseline is 0 has no
    ratio to take and is measured in its own units (the same choice SummarizeRegime makes).
    """
    base = abs(m.get("Baseline") or 0.0)
    dev = abs(m.get("PeakDeviation") or 0.0)
    return dev / base if base else dev


def unpushed_echo(name: str, ctrl_nr: set[str], has_ctrl_arm: bool, world_nr: set[str]) -> str:
    """Which UNPUSHED reference left this metric out of band too -- "cell", "quiet", or "" (neither did).

    The not-returned summary is the other place a discovery can appear, and it needs the same
    discrimination as the excursion table: a metric the world moves on its own is not evidence about the
    push. "cell" is the cell's own disarmed arm, "quiet" that seed's quiet cell (the only reference a
    bench that runs each arm as its own broadcast has), and "" is the answer that MAKES the row a
    discovery -- nothing unpushed did this.
    """
    if name in ctrl_nr:
        return "cell"
    if not has_ctrl_arm and name in world_nr:
        return "quiet"
    return ""


def cell_excursions(rows: list[dict], bench: str, seed: int, profile: str,
                   world: dict[str, float] | None = None) -> list[tuple]:
    """What THIS cell's push moved that its own UNPUSHED world did not.

    The discovery question is not "which state moved" but "which state moved BECAUSE OF THE PUSH". A
    control moves too -- raft's `applied_spread` peaks at 2.0 in the disarmed arm of the same cell -- so a
    table ranked on absolute deviation puts the world's own bring-up at the top and buries the push under
    it. Each armed metric is ranked on its EXCESS over that metric in the unpushed world, and the
    reference's own figure travels with the row so a reader sees both numbers instead of trusting a
    subtraction.

    The reference is the cell's own disarmed arm when it has one. Not every bench runs one: measured on
    nats, whose armed cell carries ONLY `armed` (the sweep's unarmed baseline is that seed's separate
    `quiet` cell), so `world` -- the same seed's quiet-cell excursion, already collected -- is the
    reference there. When neither exists the row says so and carries the RAW excursion: an absent control
    is not a control that measured zero, and printing `vs control x0.00` for a run that never happened is
    the exact conflation of absence with zero this repository keeps paying for.

    Pairing is by CELL, which is why this takes one cell's rows: the row stream carries no dose field, and
    two rungs of one profile differ only in their fault spec.
    """
    armed_rows = [r for r in rows if r.get("arm") == "armed"]
    if not armed_rows:
        return []
    ctrl: dict[str, float] = {}
    for r in rows:
        if r.get("arm") not in ("control", "control-again"):
            continue
        for m in (r.get("regime") or {}).get("Metrics") or []:
            if m.get("Judged"):
                ctrl[m["Name"]] = max(ctrl.get(m["Name"], 0.0), _excursion(m))
    has_ctrl = any(r.get("arm") in ("control", "control-again") for r in rows)
    ref, ref_src = (ctrl, "control") if has_ctrl else (world or {}, "quiet" if world else "")
    worst: dict[str, float] = {}
    for r in armed_rows:
        for m in (r.get("regime") or {}).get("Metrics") or []:
            if m.get("Judged"):
                worst[m["Name"]] = max(worst.get(m["Name"], 0.0), _excursion(m))
    reg = armed_rows[0].get("regime") or {}
    notret = set(reg.get("NotReturned") or [])
    out = []
    for name, rel in worst.items():
        was = ref.get(name, 0.0)
        if rel - was > 0:
            out.append((rel - was, name, bench, seed, profile, rel, was if ref_src else None, ref_src,
                        reg.get("RecoveryMs") if reg.get("HasRecoveryMs") else None,
                        name in notret))
    return out


def selftest() -> int:
    """The table's own logic, on synthetic rows: the smallest thing that fails if it breaks.

    The discrimination under test is the one the table exists for -- a metric the unpushed world moves
    just as far is NOT a discovery -- plus the rule this repository keeps re-learning: a control that
    never ran is not a control that measured zero.
    """
    def cell(name: str, base: float, dev: float, judged: bool = True) -> dict:
        return {"Name": name, "Judged": judged, "Baseline": base, "PeakDeviation": dev}

    def row(arm: str, metrics: list[dict], nr: list[str] | None = None, rec: int = 0,
            has_rec: bool = False) -> dict:
        return {"arm": arm, "regime": {"Metrics": metrics, "NotReturned": nr or [],
                                        "RecoveryMs": rec, "HasRecoveryMs": has_rec}}

    world_moves = [cell("applied_spread", 0, 2), cell("max_term", 2, 0)]
    cases = []

    got = cell_excursions([row("armed", world_moves + [cell("pending", 1, 1)], rec=40, has_rec=True),
                           row("control", world_moves)], "nats", 3, "slowlink")
    cases.append(("control-equal noise is dropped and the excess is reported",
                  [g[1] for g in got] == ["pending"] and got[0][7] == "control"
                  and abs(got[0][0] - 1.0) < 1e-9 and got[0][5] == 1.0 and got[0][6] == 0.0))

    # 2. No disarmed arm in the cell: the seed's quiet cell is the reference, and the row SAYS so.
    got = cell_excursions([row("armed", [cell("pending", 1, 1)])], "nats", 3, "slowlink",
                          world={"pending": 0.25})
    cases.append(("a cell without its own control falls back to the quiet cell",
                  len(got) == 1 and got[0][7] == "quiet" and abs(got[0][0] - 0.75) < 1e-9))

    # 3. Neither reference exists: the raw excursion is reported and attributed to NOTHING, so no reader
    #    can mistake it for a measurement against a control.
    got = cell_excursions([row("armed", [cell("pending", 1, 1)])], "nats", 3, "slowlink")
    cases.append(("an absent reference leaves the excursion unattributed, never 'control x0.00'",
                  len(got) == 1 and got[0][7] == "" and got[0][6] is None and got[0][0] == 1.0))

    # 4. A recused metric is not a verdict: an unjudged metric contributes nothing.
    got = cell_excursions([row("armed", [cell("pending", 1, 1, judged=False)])], "nats", 3, "slowlink")
    cases.append(("an unjudged metric is not an excursion", got == []))

    # 5. Not-returned travels per metric, and the recovery figure stays absent when nothing returned.
    got = cell_excursions([row("armed", [cell("max_term", 2, 1)], nr=["max_term"])],
                          "raft", 3, "slowlink")
    cases.append(("the not-returned flag is per metric, and rec stays None",
                  len(got) == 1 and got[0][1] == "max_term" and got[0][8] is None and got[0][9] is True))

    # 6. The not-returned attribution: the cell's own disarmed arm wins, the quiet cell is the fallback ONLY    #    for a bench that broadcasts each arm separately, and "nothing unpushed did this" is what makes a
    #    not-returned row a discovery rather than the world's own bring-up.
    cases.append(("the unpushed echo names its reference and never falls back past a cell's own arm",
                  unpushed_echo("max_term", {"max_term"}, False, set()) == "cell"
                  and unpushed_echo("max_term", set(), False, {"max_term"}) == "quiet"
                  and unpushed_echo("max_term", set(), True, {"max_term"}) == ""
                  and unpushed_echo("max_term", set(), False, set()) == ""))

    idx = {1: {"Workload": "heartbeat_guarantee", "Offered": 1},
           2: {"Workload": "timer_amp", "Offered": 20},
           3: {"Workload": "heartbeat_guarantee", "Offered": 20}}
    cases.append(("a world pick matches on every requested axis, and the axes are counted",
                  parse_world_pick("Workload=heartbeat_guarantee, Offered=1")
                  == {"Workload": "heartbeat_guarantee", "Offered": "1"}
                  and pick_seeds(idx, {"Workload": "heartbeat_guarantee"}) == [1, 3]
                  and pick_seeds(idx, {"Workload": "heartbeat_guarantee", "Offered": "20"}) == [3]
                  and pick_seeds(idx, {"Workload": "cascade_amp"}) == []
                  and world_axes(idx)["Workload"]["heartbeat_guarantee"] == 2))
    try:
        parse_world_pick("Workload")
        cases.append(("a pick without '=' is refused", False))
    except SystemExit:
        cases.append(("a pick without '=' is refused", True))

    bad = [why for why, ok in cases if not ok]
    for why, ok in cases:
        print(f"  {'ok  ' if ok else 'FAIL'} {why}")
    print(f"selftest: {len(cases) - len(bad)}/{len(cases)} cases passed")
    return 1 if bad else 0


def main() -> int:
    ap = argparse.ArgumentParser(description="run a declared sweep")
    ap.add_argument("--benches", required=True, help="comma-separated bench names")
    ap.add_argument("--profiles", default="quiet", help="comma-separated fault profiles")
    ap.add_argument("--seeds", default="", help="e.g. 1-200 or 1,7,42 (omit it when --pick names the world)")
    ap.add_argument("--pin", default="",
                    help="force world knobs for every cell, e.g. 'puts=50,every_ms=1' (DSTPIN). The rest of "
                         "the world is still the seed's draw, so a seed sweep varies everything but these.")
    ap.add_argument("--record", required=True,
                    help="the record ROOT directory: one <bench>/<exp>/<run>/record.json per run")
    ap.add_argument("--worlds", default="",
                    help="seed range to INDEX without running anything (DSTWORLDS). Prints the space the "
                         "bench draws from, and which (world, profile) cells exist but have never been "
                         "run. The world is drawn by the seed, so this is how a sweep aims at a WORLD "
                         "instead of sampling one.")
    ap.add_argument("--pick", default="",
                    help="Field=value[,Field=value]: run only the seeds whose DRAWN world carries those "
                         "values (e.g. Workload=heartbeat_guarantee,Offered=1). Needs --worlds. The world is "
                         "not patched -- the matching seed draws it, so the cell stays attributable.")
    ap.add_argument("--budget", default="", help="per-run wall budget passed to the runner (DSTBUDGET)")
    ap.add_argument("--rel-timeouts", default="",
                    help="dose rungs expressed as multiples of the SMALLEST DEADLINE THE WORLD DECLARED "
                         "(the bench records these per row, resolved: nats' unset AckWait is 30s, not 0), e.g. "
                         "0.5,2 places the episode at half and at twice the tightest timeout this world runs "
                         "under. This is the axis a firing follows -- aimed, not swept.")
    ap.add_argument("--rel-doses", default="",
                    help="dose rungs expressed as a FRACTION OF THE WORKLOAD'S OWN SPAN, e.g. 0.5,2,8 -- so "
                         "one sweep asks the portable question: at what multiple of its own work does this "
                         "system break? Converted per seed from the control's span, divided by the profile's "
                         "declared offset. Needs a magnitude: a profile without one is refused.")
    ap.add_argument("--anchor", default="", choices=["", "drive"],
                    help="anchor every ARMED cell's window to a mark the bench makes (`drive` = the workload "
                         "start), so the episode lands where the traffic is rather than at an absolute offset. "
                         "The quiet control never carries it: an anchor is a property of an armed fault, and a "
                         "control that inherits one is refused by the runner -- which also costs the sweep the "
                         "control SPANS its --window fractions are computed from (measured 2026-10-15). Use "
                         "this INSTEAD of setting DSTANCHOR in the environment.")
    ap.add_argument("--window", default="",                    help="place the episode as a FRACTION of the workload instead of trusting an absolute "
                         "offset: START,END in [0,1], converted to milliseconds per seed from the control "
                         "run's own span and passed as DSTWINDOW. This is the fix for 'unreachable by "
                         "construction' -- an offset in milliseconds is a guess, and it misses both when "
                         "bring-up outlasts it and when the world is shorter than it.")
    ap.add_argument("--rate", default="",
                    help="set every armed fault's RATE, in permille (1000 = every event), for the whole sweep. "
                         "This is the other half of severity: DSTDOSE moves magnitude, this moves how much of "
                         "the workload the episode touches, and a peak aimed at a deadline with a 20%% rate "
                         "delivers a fraction of it.")
    ap.add_argument("--doses", default="1",
                    help="comma-separated DSTDOSE multipliers on every MAGNITUDE of the armed profile, so "
                         "one profile is a LADDER (e.g. 0.25,1,4 -> a slow disk, a stalled disk, a dead one). "
                         "Rate, count and windows are not scaled: they are a different axis.")
    ap.add_argument("--cell-timeout", type=float, default=900.0,
                    help="seconds before a cell is killed BY THE DRIVER (default 900)")
    args = ap.parse_args()

    table = bench_table()
    benches = [b.strip() for b in args.benches.split(",") if b.strip()]
    profiles = [p.strip() for p in args.profiles.split(",") if p.strip()]
    if any(p != "quiet" for p in profiles) and "quiet" not in profiles:
        profiles.append("quiet")
        print("# sweep: added the quiet control cells (a faulted sweep without them measures nothing)")
    seeds = parse_seeds(args.seeds) if args.seeds else []
    world_index: dict[str, dict[int, dict]] = {}
    if args.pick and not args.worlds:
        sys.exit("sweep: --pick names a world, so it needs --worlds=RANGE to index the space first")
    if not seeds and not args.pick and not args.worlds:
        sys.exit("sweep: --seeds or --pick is required")
    if args.worlds:
        for b in benches:
            world_index[b] = scan_worlds(b, args.worlds)
        print(f"# worlds: indexed {args.worlds} for {len(benches)} bench(es); NOTHING was run to do it")
        for b in benches:
            idx = world_index[b]
            axes = world_axes(idx)
            shape = ", ".join(f"{k}({len(v)})" for k, v in sorted(axes.items()))
            print(f"SWEEP   WORLD SPACE {b}: {len(idx)} seed(s), {len(axes)} axis(es): {shape}")
            for k, vals in sorted(axes.items()):
                shown = ", ".join(f"{v} x{n}" for v, n in vals.most_common(6))
                print(f"SWEEP     {b} {k}: {shown}" + (f", +{len(vals) - 6} more" if len(vals) > 6 else ""))
            # What EXISTS, against what has been RUN. A cell with seeds available and zero runs recorded is
            # the honest headline for "found by design": the instrument can name what it has never tried.
            if pathlib.Path(args.record).exists():
                prior = read_rows(pathlib.Path(args.record), 0)
                never = []
                for k, vals in sorted(axes.items()):
                    for v in vals:
                        for p in profiles:
                            ran = sum(1 for r in prior
                                      if isinstance(r.get("world"), dict)
                                      and str((r.get("world") or {}).get(k)) == v
                                      and r.get("profile") == p)
                            if not ran:
                                never.append(f"{k}={v} × {p}")
                print(f"SWEEP     {b}: {len(never)} (world-value, profile) cell(s) exist among these seeds with "
                      f"NO run recorded" + (
                          "; e.g. " + ", ".join(never[:4]) + (f" (+{len(never) - 4} more)"
                                                              if len(never) > 4 else "")
                          if never else " -- every axis value has been run against every requested profile"))
        if args.pick:
            want = parse_world_pick(args.pick)
            for b in benches:
                got = pick_seeds(world_index[b], want)
                if not got:
                    sys.exit(f"sweep: --pick={args.pick!r}: no seed in {args.worlds} draws that world for {b}. "
                             f"The space is: " + "; ".join(f"{k}={sorted(set(str(w.get(k)) for w in world_index[b].values()))}"
                                                            for k in sorted(want)))
                print(f"SWEEP   PICK {b}: {args.pick} is drawn by seed(s) {got[0]}-{got[-1]} ({len(got)} of "
                      f"{len(world_index[b])}) -- the world is NOT patched; the seed draws it")
            seeds = sorted({s for b in benches for s in pick_seeds(world_index[b], parse_world_pick(args.pick))})
        if not seeds and not args.pick:
            # An INDEX-ONLY call: the space and its coverage, nothing run. It is the cheapest useful answer
            # this tool gives -- what worlds exist, and which ones the fault profiles have never met.
            print("SWEEP   index only (no --seeds and no --pick): nothing was run. Add --pick Field=value to "
                  "run the world you want, or --seeds to run a list.")
            return 0
    try:
        doses = [float(x) for x in args.doses.split(",") if x.strip()]
    except ValueError:
        sys.exit(f"sweep: --doses={args.doses!r}: want comma-separated numbers, e.g. 0.25,1,4")
    if not doses or any(d <= 0 for d in doses):
        sys.exit(f"sweep: --doses={args.doses!r}: want positive multipliers (1 is the profile as declared)")

    if sum(bool(x) for x in (args.rel_doses, args.rel_timeouts, args.doses != "1")) > 1:
        sys.exit("sweep: --doses, --rel-doses and --rel-timeouts all size the same axis; pick one")
    rel_timeouts: list[tuple[str, float]] = []
    if args.rel_timeouts:
        last_name = ""
        for item in args.rel_timeouts.split(","):
            item = item.strip()
            if not item:
                continue
            name, _, mult = item.partition("=")
            if not mult:
                name, mult = last_name, name
            elif name:
                last_name = name
            try:
                v = float(mult)
            except ValueError:
                sys.exit(f"sweep: --rel-timeouts={args.rel_timeouts!r}: want [name=]multiple, e.g. election=0.5,2")
            if v <= 0:
                sys.exit(f"sweep: --rel-timeouts={args.rel_timeouts!r}: want positive multiples of a deadline")
            rel_timeouts.append((name, v))
    rel_doses: list[float] = []
    if args.rel_doses:
        try:
            rel_doses = [float(x) for x in args.rel_doses.split(",") if x.strip()]
        except ValueError:
            sys.exit(f"sweep: --rel-doses={args.rel_doses!r}: want comma-separated fractions, e.g. 0.5,2,8")
        if not rel_doses or any(d <= 0 for d in rel_doses):
            sys.exit(f"sweep: --rel-doses={args.rel_doses!r}: want positive fractions of the workload's span")

    window: tuple[float, float] | None = None
    if args.window:
        try:
            lo, hi = (float(x) for x in args.window.split(","))
        except ValueError:
            sys.exit(f"sweep: --window={args.window!r}: want START,END as fractions, e.g. 0.1,0.6")
        if not (0.0 <= lo <= 1.0 and 0.0 <= hi <= 1.0) or (hi != 0.0 and hi <= lo and lo != 0.0):
            sys.exit(f"sweep: --window={args.window!r}: want 0 <= START <= END <= 1, or END=0 for open-ended")
        window = (lo, hi)

    def doses_for(profile: str) -> list[float]:
        """The control carries no dose.

        DSTDOSE scales a magnitude, and the quiet profile has none -- the runner REFUSES a dose it cannot
        apply ("inject something else" is the failure this project keeps finding), so sending it one would
        turn every control cell into a setup failure. One undosed control per seed is also the right shape:
        a control is a control at any dose, and repeating it per rung would triple the sweep to say nothing.
        """
        return [1.0] if profile == "quiet" else doses

    for b in benches:
        if b not in table:
            sys.exit(f"sweep: unknown bench {b!r}; have {sorted(table)}")

    profiles = ["quiet"] + [p for p in profiles if p != "quiet"]

    declared_offset: dict[str, int] = {}
    declared_transport: set[str] = set()
    declared_window: dict[str, int] = {}
    listing_err = ""
    try:
        _p = subprocess.run(["bash", str(ROOT / "scripts" / "bench.sh"), "--profiles", "--compact"],
                            capture_output=True, text=True, cwd=ROOT, timeout=120)
        listing = _p.stdout
        if _p.returncode != 0 or not listing.strip():
            listing_err = (f"profile listing unreadable (exit={_p.returncode}): "
                           f"{(_p.stderr or '(no stderr)').strip().splitlines()[-1][:200] if _p.stderr else '(no stderr)'}")
        for line in listing.splitlines():
            if "\t" not in line:
                continue
            name, rendered = line.split("\t", 1)
            if any(x in rendered for x in ("drop", "delay", "stall", "skew", "collapse", "overload")):
                if "transport." in rendered:
                    declared_transport.add(name)
                m = re.search(r"offset=(\d+)ms", rendered)
                if m:
                    prev = declared_offset.get(name)
                    declared_offset[name] = int(m.group(1)) if prev is None else min(prev, int(m.group(1)))
                w = WIN_RE.search(rendered)
                if w:
                    prev = declared_window.get(name)
                    declared_window[name] = int(w.group(1)) if prev is None else min(prev, int(w.group(1)))
    except Exception:
        pass
    def _declaring(table: dict[str, int], profiles: list[str]) -> list[str]:
        return [p for p in profiles if p != "quiet" and p.split("@", 1)[0] not in table]

    if rel_timeouts:
        # The same requirement as a relative ladder: something to scale. The DEADLINE comes from each seed's
        # control row, which is why this needs --profiles' magnitudes up front and nothing else.
        missing = _declaring(declared_offset, profiles)
        if missing:
            detail = f" [{listing_err}]" if listing_err else ""
            sys.exit(f"sweep: --rel-timeouts needs a magnitude to scale, and {missing} declare none{detail}")
    if rel_doses:
        missing = _declaring(declared_offset, profiles)
        if missing:
            detail = f" [{listing_err}]" if listing_err else ""
            sys.exit(f"sweep: --rel-doses needs a magnitude to scale, and {missing} declare none{detail}")

    record = pathlib.Path(args.record)
    descriptor_path = record.with_suffix(record.suffix + ".descriptor.json")

    _rungs = len(rel_doses) or len(rel_timeouts) or 0

    def cells_for(profile: str) -> int:
        if profile == "quiet":
            return len(seeds)
        return len(seeds) * max(len(doses_for(profile)), _rungs)

    descriptor = {
        "tool": "sweep.py",
        "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "benches": [{"name": b, "dir": table[b]["dir"],
                     "quiet_tags": table[b]["quietTags"],
                     "fault_tags": table[b]["faultTags"],
                     "toolchain": table[b]["toolchain"]} for b in benches],
        "profiles": profiles,
        "doses": doses,
        "rel_doses": rel_doses,
        "rel_timeouts": rel_timeouts,
        "rate_override": args.rate or None,
        "anchor": args.anchor or None,
        # The world knobs forced for every cell. In the descriptor because a sweep whose descriptor omits a
        # world decision cannot be audited: the cells would show a world nobody declared.
        "pin": args.pin or None,
        "window_fraction": list(window) if window else None,
        "seeds": seeds,
        "budget": args.budget or "(bench default)",
        "cell_timeout_s": args.cell_timeout,
        "record": str(record),
        "cells": len(benches) * sum(cells_for(pr) for pr in profiles),
    }
    descriptor_path.write_text(json.dumps(descriptor, indent=2) + "\n")

    print(f"# sweep: {len(benches)} bench(es) x {len(profiles)} profile(s) x {len(doses)} dose(s) "
          f"x {len(seeds)} seed(s) = {descriptor['cells']} cell(s)")
    if args.anchor:
        print(f"# anchor:   {args.anchor} (every ARMED cell's window hangs from that mark; the control never does)")
    elif os.environ.get("DSTANCHOR"):
        print(f"# anchor:   DSTANCHOR={os.environ['DSTANCHOR']} came from the ENVIRONMENT: the quiet control "
              f"cells will be REFUSED by the runner (nothing armed to anchor) and their spans are what the "
              f"window fractions need. Use --anchor instead.")
    print(f"# record:   {record}")
    print(f"# declared: {descriptor_path}")

    started = time.time()
    not_run = 0
    aborts = 0
    abort_wall_ms = 0
    abort_rungs: collections.Counter = collections.Counter()
    skipped = 0
    fired_invariants: dict[str, int] = {}
    inconclusive = 0
    crash_sigs: collections.Counter = collections.Counter()
    crash_labels: dict[str, str] = {}
    run_failures: collections.Counter = collections.Counter()
    crash_sites: collections.Counter = collections.Counter()
    # Cells that produced verdicts and not one judgeable answer, grouped by the reason the checks gave.
    unjudged: collections.Counter = collections.Counter()
    state_noreturn: collections.Counter = collections.Counter()
    excursions: list[tuple] = []
    # The unarmed world's own excursion per (bench, seed), read from that seed's QUIET cell: the reference
    # a cell that carries no disarmed arm of its own still needs.
    world_exc: dict[tuple[str, int], dict[str, float]] = {}
    space: dict[tuple[str, str, str], list] = {}
    # Every check FAIL the sweep saw, with the cell that produced it: a discovery is one line here rather
    # than a name with no address.
    fail_cells: list[tuple] = []
    # And which metrics that unpushed world left out of band, so the not-returned summary can attribute an
    # armed metric to the same reference the excursion table uses.
    world_nr: dict[tuple[str, int], set[str]] = {}
    crash_site_labels: dict[str, str] = {}
    ladder: dict[tuple[str, float], list] = {}
    # Inconclusive cells grouped by WHY: the three reasons call for three different actions from the reader --
    # fix the window, exercise the site, or raise the dose.
    inconclusive_reasons: collections.Counter = collections.Counter()
    control_span: dict[int, int] = {}
    control_links: dict[int, int] = {}
    # The tightest deadline each seed's world declared (the bench resolves defaults, so an unset AckWait
    # arrives as 30000 rather than 0). This is what a threshold-aimed ladder is expressed against.
    control_deadline: dict[int, int] = {}
    # And the whole set, so a rung can NAME the deadline it aims at.
    control_deadlines: dict[int, dict[str, int]] = {}
    window_start: dict[str, int] = {}
    predicted: collections.Counter = collections.Counter()
    nolinks: collections.Counter = collections.Counter()
    seeds_for: dict[str, list[int]] = {b: seeds for b in benches}
    if args.pick:
        want = parse_world_pick(args.pick)
        for b in benches:
            seeds_for[b] = pick_seeds(world_index[b], want)
    for bench in benches:
        for seed in seeds_for[bench]:
            for profile in profiles:
                if profile == "quiet":
                    rung_items = [(None, d) for d in doses_for(profile)]
                elif rel_timeouts:
                    rung_items = list(rel_timeouts)
                elif rel_doses:
                    rung_items = [(None, d) for d in rel_doses]
                else:
                    rung_items = [(None, d) for d in doses_for(profile)]
                for aim_name, dose in rung_items:
                    if (not window) and profile != "quiet" and seed in control_span and profile in window_start:
                        start = window_start[profile]
                        span = control_span[seed]
                        if start and span < start:
                            predicted[profile] += 1
                            print(f"# warn: seed {seed}'s control spans {span}ms but {profile}'s window opens "
                                  f"at {start}ms: this cell is predicted UNEXERCISED. Anchoring will not "
                                  f"help -- the window opens after the workload, not before bring-up -- so "
                                  f"shrink the offset, or use a world that runs longer")
                    if profile != "quiet" and seed in control_links and control_links[seed] == 0 \
                            and profile.split("@", 1)[0] in declared_transport:
                        nolinks[profile] += 1
                        print(f"# warn: seed {seed}'s control observed NO transport links, but {profile} "
                              f"faults transport.write: this cell is predicted UNEXERCISABLE by construction. "
                              f"The world has no peers to carry the message -- pick another seed (the node "
                              f"count is drawn per seed), not another dose")
                    effective, aimed = dose, ""
                    if (rel_doses or rel_timeouts) and profile != "quiet":
                        ref = declared_offset.get(profile.split("@", 1)[0], 0)
                        base, what = control_span.get(seed), "the workload span"
                        if rel_timeouts and aim_name:
                            if aim_name not in control_deadlines.get(seed, {}):
                                skipped += 1
                                print(f"# skip: seed {seed} declares no `{aim_name}` deadline "
                                      f"(has {sorted(control_deadlines.get(seed, {}))})")
                                continue
                            base, what = control_deadlines[seed][aim_name], f"`{aim_name}`"
                        elif rel_timeouts:
                            base, what = control_deadline.get(seed), "the tightest declared deadline"
                        if not base or not ref:
                            skipped += 1
                            print(f"# skip: cannot express {profile} against {what} for seed {seed} "
                                  f"(base={base}ms, profile offset={ref}ms): no cell to size")
                            continue
                        effective = dose * base / ref
                        aimed = f" aimed={dose:g}x{what.split()[-1]}={dose * base:.0f}ms"
                    window_ms = None
                    if window is not None and profile != "quiet" and seed in control_span:
                        span = control_span[seed]
                        lo = int(window[0] * span)
                        hi = int(window[1] * span) if window[1] else 0
                        if hi and hi <= lo:
                            hi = lo + 1
                        window_ms = (lo, hi)
                    before = rows_in(record)
                    code, output, note = run_cell(bench, profile, seed, record,
                                                  args.budget, args.cell_timeout, effective, window_ms,
                                                  args.rate if profile != "quiet" else "",
                                                  args.anchor, args.pin)
                    rows = read_rows(record, before)
                    reason = ""
                    if not rows:
                        # A cell that produced nothing is a ROW, not a gap: the table must be able to say
                        # "this cell died", and name what it died of.
                        not_run += 1
                        crash = crash_of(output)
                        tail = [l for l in output.strip().splitlines() if l.strip()][-3:]
                        reason = fail_reason(output)
                        row = {
                            "bench": bench, "seed": seed, "profile": profile, "dose": dose,
                        "dose_effective": effective, "arm": "driver",
                            "outcome": "not-run", "driver_note": note or f"exit={code}",
                            "driver_tail": tail, "driver_reason": reason,
                            "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                        }
                        if crash:
                            row["crash"] = crash
                            crash_sigs[crash["sig"]] += 1
                            crash_labels[crash["sig"]] = describe_crash(crash)
                            crash_sites[crash.get("sig_site", crash["sig"])] += 1
                            crash_site_labels[crash.get("sig_site", crash["sig"])] = describe_crash(crash)
                        append_row(record, row)
                        rows = read_rows(record, before)
                    ctrl_nr = {n for r in rows if r.get("arm") in ("control", "control-again")
                               for n in (r.get("regime") or {}).get("NotReturned") or []}
                    has_ctrl_arm = any(r.get("arm") in ("control", "control-again") for r in rows)
                    if not any(r.get("arm") == "armed" for r in rows):
                        # A quiet cell: what this world's state does with no push at all.
                        w = world_exc.setdefault((bench, seed), {})
                        wn = world_nr.setdefault((bench, seed), set())
                        for r in rows:
                            wn |= set((r.get("regime") or {}).get("NotReturned") or [])
                            for m in (r.get("regime") or {}).get("Metrics") or []:
                                if m.get("Judged"):
                                    w[m["Name"]] = max(w.get(m["Name"], 0.0), _excursion(m))
                    # Why an armed metric is in the not-returned list: "" when nothing unpushed did the
                    # same (a DISCOVERY), otherwise which reference did.
                    excursions.extend(cell_excursions(rows, bench, seed, profile,
                                                      world_exc.get((bench, seed))))
                    for r in rows:
                        rf = r.get("faults") or {}
                        for name in (r.get("regime") or {}).get("NotReturned") or []:
                            states = {c.get("state") for c in r.get("checks", [])}
                            state_noreturn[(bench, seed, profile, r.get("arm", "?"), name,
                                            "FAIL" not in states,
                                            unpushed_echo(name, ctrl_nr, has_ctrl_arm,
                                                          world_nr.get((bench, seed), set())))] += 1
                        if r.get("arm") == "quiet":
                            d = r.get("details") or {}
                            span = d.get("virtual_ms")
                            if span is None:
                                span = (r.get("world") or {}).get("SpanMs")
                            if span is not None:
                                control_span[seed] = int(span)
                            net = r.get("network") or {}
                            if isinstance(net, dict):
                                control_links[seed] = len(net.get("links") or [])
                            dls = {k: v for k, v in (r.get("deadlines") or {}).items() if v}
                            if dls:
                                control_deadline[seed] = min(dls.values())
                                control_deadlines[seed] = dls
                        for a_ in rf.get("armed") or []:
                            m = WIN_RE.search(a_)
                            if m:
                                st = int(m.group(1))
                                prev = window_start.get(profile)
                                window_start[profile] = st if prev is None else min(prev, st)
                    died = next((r.get("crash") for r in rows if r.get("crash")), None)
                    why = ""
                    for r in rows:
                        rf = r.get("faults") or {}
                        if r.get("arm") != "quiet" and r.get("checks"):
                            states = {c.get("state") for c in r["checks"]}
                            if "PASS" not in states and "FAIL" not in states:
                                why = next((c.get("detail") or "" for c in r["checks"]), "")
                                unjudged[(r.get("bench"), r.get("seed"), why[:70])] += 1
                        if r.get("outcome") == "run-failed":
                            run_failures[(r.get("failure") or "run failed, no reason recorded")[:120]] += 1
                        wl = ((r.get("world") or {}).get("Workload")
                              if isinstance(r.get("world"), dict) else None) or ""
                        if wl:
                            k = (bench, wl, r.get("profile") or "?")
                            e = space.setdefault(k, [0, 0, 0, 0, 0, 0])
                            e[0] += 1
                            if r.get("arm") == "armed":
                                e[1] += 1
                                e[2] += int((r.get("faults") or {}).get("fired") or 0)
                                e[4] += 1 if (r.get("regime") or {}).get("NotReturned") else 0
                        states = {c.get("state") for c in r.get("checks") or []}
                        for c in r.get("checks") or []:
                            if c.get("state") == "FAIL":
                                for_cell = space.get((bench, wl, r.get("profile") or "?")) if wl else None
                                if for_cell:
                                    for_cell[3] += 1
                                fail_cells.append((bench, r.get("seed"), r.get("profile"),
                                                   r.get("arm"), wl, c.get("name"),
                                                   (c.get("detail") or "")[:100],
                                                   (r.get("faults") or {}).get("fired")))
                        if r.get("outcome") == "budget-aborted":
                            aborts += 1
                            abort_wall_ms += int(r.get("wall_ms") or 0)
                            abort_rungs[profile] += 1
                        if rf.get("armed"):
                            if rf.get("fired", 0) == 0:
                                if rf.get("unread"):
                                    why = (f"fault coverage UNAVAILABLE, not zero: {rf['unread']}. This "
                                           f"`fired=0` is a counter that was never taken, so it cannot say the "
                                           f"fault did nothing -- the row's outcome ({r.get('outcome')}) and "
                                           f"details carry what the episode actually did")
                                elif rf.get("decisions") is None:
                                    why = (f"an armed fault fired 0 times and NO decision count was recorded, "
                                           f"so nothing here says whether the sampler was consulted: the "
                                           f"episode decided nothing -- this is UNRESOLVED, not quiet "
                                           f"(declared={rf.get('declared', 0)}, "
                                           f"reached={rf.get('reached', 0)})")
                                else:
                                    why = explain_outcome(r) or (
                                        f"an armed fault fired 0 times although the sampler was consulted "
                                        f"({rf.get('decisions')} decisions): the episode decided nothing -- "
                                        f"this is UNRESOLVED, not quiet (declared={rf.get('declared', 0)}, "
                                        f"reached={rf.get('reached', 0)})")
                                inconclusive_reasons[why.split(":")[0].split("(")[0].strip()] += 1
                            break
                    win = (f" win={window_ms[0]},{window_ms[1] or 'open'}ms" if window_ms else "")
                    if aimed:
                        rung = aimed
                    elif rel_doses and profile != "quiet":
                        rung = f" rel={dose:g}x->dose={effective:.3g}"
                    else:
                        rung = f" dose={dose:g}"
                    print(f"CELL {bench} seed={seed} profile={profile}{rung}{win} exit={code} {describe_cell(rows)}"
                          + (f" {describe_crash(died)}" if died else "")
                      + (f" | reason: {reason}"
                         if reason and (not died or died.get("kind") == "test-failure") else "")
                          + (f" | why: {why}" if why else "")
                          + (f" | {note}" if note else ""))
                    for r in rows:
                        for c in r.get("checks", []):
                            if c.get("state") == "FAIL":
                                fired_invariants[c["name"]] = fired_invariants.get(c["name"], 0) + 1
                        if r.get("arm") == "armed":
                            rung = ladder.setdefault((profile, dose), [0, 0, set()])
                            rung[0] += 1
                            rung[1] += (r.get("faults") or {}).get("fired", 0) or 0
                            rung[2].update(c["name"] for c in r.get("checks", []) if c.get("state") == "FAIL")
                        f = r.get("faults", {})
                        if f.get("armed") and not (f.get("fired", 0) or 0):
                            inconclusive += 1
                            break
                    sys.stdout.flush()

    elapsed = time.time() - started
    print()
    print(f"SWEEP cells={descriptor['cells']} not_run={not_run} skipped={skipped} "
          f"inconclusive={inconclusive} "
          f"wall_s={elapsed:.1f}")
    if predicted:
        print(f"SWEEP   predicted unexercised cells={sum(predicted.values())} (window opens after the "
              f"control's own span): " + ", ".join(f"{k} x{n}" for k, n in predicted.most_common()))
    if nolinks:
        print(f"SWEEP   predicted UNEXERCISABLE cells={sum(nolinks.values())} (the seed's world carries no "
              f"transport links): " + ", ".join(f"{k} x{n}" for k, n in nolinks.most_common()))
    if aborts:
        print(f"SWEEP   budget-aborted cells={aborts} ({abort_wall_ms / 1000:.0f}s of wall time, no verdict "
              f"obtained): " + ", ".join(f"{k} x{n}" for k, n in abort_rungs.most_common()) +
              " -- these rungs do not finish at this magnitude, so they are PATHOLOGICAL rather than merely "
              "inconclusive; raise --budget to confirm, or record them as such")
    if len(seeds) > 1 and control_deadlines:
        spread = []
        for name in sorted({k for d in control_deadlines.values() for k in d}):
            vals = [d[name] for d in control_deadlines.values() if name in d]
            if len(vals) > 1 and min(vals) != max(vals):
                spread.append(f"{name} {min(vals)}..{max(vals)}ms ({max(vals) / min(vals):.0f}x)")
        if spread:
            print("SWEEP   the seeds declare different deadlines (" + ", ".join(spread) +
                  "): an absolute dose or a millisecond window means a different thing per seed. This is a "
                  "FACT about the worlds, not advice that relative rungs make them comparable -- aiming at a "
                  "named deadline equalises the AIM, and a magnitude-governed behaviour can still depend on "
                  "the absolute value: measured on nats, a 2x-ack_wait aim (400ms) was clean while the same "
                  "absolute 4000ms produced the identical divergence on a seed whose ack_wait is 10x smaller")
    if excursions:
        excursions.sort(key=lambda e: e[0], reverse=True)
        print("SWEEP   largest state excursions AGAINST the same world with no push (the cell's own"
              " disarmed arm where one ran, otherwise that seed's quiet cell; x = how much further the"
              " pushed world moved; rec = ms to come back, 'NOT RETURNED' = it never did):")
        for ex, name, bench_x, seed_x, prof_x, rel, was, ref_src, rec, nr in excursions[:5]:
            when = "NOT RETURNED" if nr else (f"rec={rec}ms" if rec is not None else "returned")
            if ref_src == "control":
                against = f"armed x{rel:.2f} vs control x{was:.2f}"
            elif ref_src == "quiet":
                against = f"armed x{rel:.2f} vs this seed's quiet cell x{was:.2f}"
            else:
                against = (f"armed x{rel:.2f}; NO unpushed arm ran in this cell, so the excursion is "
                           f"unattributed")
            print(f"SWEEP     x{ex:8.2f}  {bench_x} seed={seed_x} {prof_x}: {name} ({against}; {when})")
    if fail_cells:
        print("SWEEP   check FAILURES, with the cell that produced them (a discovery needs an address):")
        for (b_n, seed_n, prof_n, arm_n, wl_n, name_n, detail_n, fired_n) in fail_cells:
            where = f"{b_n} seed={seed_n} {prof_n} {arm_n}" + (f" workload={wl_n}" if wl_n else "")
            print(f"SWEEP     {name_n} x1  {where} (fault fired {fired_n}): {detail_n}")
    if space:
        # What the seeds actually covered. The pairs NOT listed are the point: a (workload, profile) no seed
        # drew is a cell the sweep has never tried, and it is invisible to every other reader here.
        print("SWEEP   WORLD × FAULT coverage (the workload is drawn by the seed, so an unlisted combination "
              "is one no seed drew -- whether it EXISTS is the bench's business, not this reader's):")
        seen: dict[str, set] = {}
        profs: dict[str, set] = {}
        for (b_n, wl_n, prof_n), e in sorted(space.items()):
            seen.setdefault(b_n, set()).add(wl_n)
            profs.setdefault(b_n, set()).add(prof_n)
            what = (f"{e[1]} armed cell(s) fired {e[2]}" if e[1] else f"unarmed x{e[0]}")
            flags = []
            if e[3]:
                flags.append(f"{e[3]} check FAIL")
            if e[4]:
                flags.append(f"{e[4]} state NOT RETURNED")
            print(f"SWEEP     {b_n:<10} {wl_n} × {prof_n:<12} {what}" +
                  (" -- " + ", ".join(flags) if flags else ""))
        for b_n in sorted(seen):
            untried = sorted({(w, p) for w in seen[b_n] for p in profs[b_n]
                              if (b_n, w, p) not in space})
            print(f"SWEEP     {b_n}: {len(seen[b_n])} workload(s) × {len(profs[b_n])} profile(s) drew "
                  f"{len([k for k in space if k[0] == b_n])} of {len(seen[b_n]) * len(profs[b_n])} "
                  f"combination(s)" + (f"; NOT RUN: " + ", ".join(f"{w}×{p}" for w, p in untried[:6])
                                        + (f" (+{len(untried) - 6} more)" if len(untried) > 6 else "")
                                        if untried else "; every combination drawn was run"))
    if state_noreturn:
        print(f"SWEEP   state did not return in {sum(state_noreturn.values())} arm run(s) "
              f"(a push whose state stayed moved -- EVIDENCE, not a check failure):")
        for (b_n, seed_n, prof_n, arm_n, name_n, clean, same), n in state_noreturn.most_common(10):
            flag = "all declared checks passed" if clean else "a check also failed"
            if same and arm_n == "armed":
                ref = ("the DISARMED arm of this cell" if same == "cell"
                       else "this seed's quiet cell")
                flag += f"; {ref} did the same, so this is the world, not the push"
            print(f"SWEEP     x{n}  {b_n} seed={seed_n} {prof_n} {arm_n}: {name_n} ({flag})")
    if inconclusive_reasons:
        print(f"SWEEP   inconclusive cells={inconclusive} by reason:")
        for reason, n in inconclusive_reasons.most_common():
            print(f"SWEEP     x{n}  {reason}")
    if len(doses) > 1 and ladder:
        print("SWEEP   dose ladder (profile@dose: armed cells, total fault decisions, invariants fired)")
        for (prof, dose), (cells, fired, names) in sorted(ladder.items(), key=lambda kv: (kv[0][0], kv[0][1])):
            what = ", ".join(sorted(names)) if names else "none"
            print(f"SWEEP     {prof}@{dose:g}: cells={cells} fired={fired} invariants: {what}")
    if unjudged:
        # Distinct from a pass and distinct from a failure: nothing in this cell could be decided, and the
        # reasons are the recusals the benches gave.
        print(f"SWEEP   UNJUDGED cells={sum(unjudged.values())} (verdicts given, none judgeable):")
        for (bench, seed, why), n in unjudged.most_common(3):
            print(f"SWEEP     {bench} seed {seed}: x{n} {why}")
    if run_failures:
        print(f"SWEEP   run-failed cells={sum(run_failures.values())} by reason:")
        for why, n in run_failures.most_common():
            print(f"SWEEP     x{n}  {why}")
    if crash_sigs:
        print(f"SWEEP   crash SITE signatures={len(crash_sites)} over {sum(crash_sites.values())} cells")
        for sig, n in crash_sites.most_common():
            print(f"SWEEP     site={sig} x{n}  {crash_site_labels[sig]}")
        if len(crash_sigs) != len(crash_sites):
            print(f"SWEEP   role-specific signatures={len(crash_sigs)} "
                  f"(the victim differs across cells; the site does not)")
            for sig, n in crash_sigs.most_common():
                print(f"SWEEP     role={sig} x{n}  {crash_labels[sig]}")
    if fired_invariants:
        for name, n in sorted(fired_invariants.items(), key=lambda kv: (-kv[1], kv[0])):
            print(f"SWEEP   fired {name} x{n}")
    else:
        print("SWEEP   no invariant fired")
    return 0


if __name__ == "__main__":
    # `--selftest` short-circuits before argparse so the required `--benches` cannot veto it: the table's
    # logic is checked in the same file it lives in, without a sweep and without a framework.
    if "--selftest" in sys.argv:
        raise SystemExit(selftest())
    raise SystemExit(main())
