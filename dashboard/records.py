"""records.py — the dashboard for the standardised record corpus.

This page reads ONE shape: `<root>/<bench>/<exp>/<run>/record.json`, summarised by
`scripts/corpus.py` into `out/corpus/{runs,points}.csv`. It never walks a legacy layout and never
learns a bench name, because the record's common tier (identity, checks, faults, `series`, `phases`)
is the same in every bench — that is what the tier contract buys, and this page is the reader that
spends it.

What each tab answers:

  Corpus   what is in the tree, filtered on the world knobs the seed drew, and which cells failed.
  Run      one run end to end: verdicts, the world it drew, the faults it armed, its measures over
           time with the run's phases drawn on the axis, and the bench-local `details` as evidence
           rather than as a table.
  Compare  two or more runs ALIGNED on a named phase. at_ms is not shared between cells (one raft
           cell spans 290 ms, another 1 220 238 ms), so an unaligned overlay is a lie about shape.
  Coverage how far the tree meets the standard: schema version, series, declared units, phases —
           the record-side half of `make bench-check`, which grates the source-side half.

Run it with the repo's venv (pandas + altair + streamlit):

    make dashboard
    uv run --python .venv/bin/python -m streamlit run dashboard/records.py
"""
from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
from pathlib import Path

import altair as alt
import pandas as pd
import streamlit as st

sys.path.insert(0, str(Path(__file__).resolve().parent))
import bench_views  # noqa: E402  -- the bench-local tier's own reader, kept beside the generic page

st.set_page_config(layout="wide", page_title="GoDES records", page_icon="📊")

GODES = Path(__file__).resolve().parent.parent
def corpus_dir(rs: list[Path]) -> Path:
    """Where this root set's cache lives.

    `run_dir` is ROOT-RELATIVE, so two trees that nest a run at the same relative path would collide in
    one cache and one tree's rows would answer a question about the other's. The default tree keeps the
    plain `out/corpus`; any other root set gets its own directory, and GODES_CORPUS overrides both.
    """
    if env := os.environ.get("GODES_CORPUS"):
        return Path(env)
    if rs == [GODES / "out"]:
        return GODES / "out" / "corpus"
    key = os.pathsep.join(sorted(str(r) for r in rs))
    return GODES / "out" / "corpus" / hashlib.sha256(key.encode()).hexdigest()[:8]

st.markdown(
    """
<style>
html, body, [class*="css"] { font-size: 15px !important; }
h1 { font-size: 1.35rem !important; } h2 { font-size: 1.1rem !important; }
h3 { font-size: 1rem !important; }
[data-testid="stMetricValue"] { font-size: 1.15rem !important; }
[data-testid="stMetricLabel"] { font-size: 0.7rem !important; opacity: 0.85; }
[data-testid="stDataFrame"] { font-size: 0.8rem; }
</style>
""",
    unsafe_allow_html=True,
)

# --- discovery -----------------------------------------------------------------------------------


def roots() -> list[Path]:
    """The trees to read: repo `out/`, or GODES_DATA_ROOTS, or positional args.

    A record root is any directory above a bench level (`<root>/<bench>/<exp>/<run>/record.json`)."""
    explicit = [Path(c) for c in os.environ.get("GODES_DATA_ROOTS", "").split(os.pathsep) if c.strip()]
    explicit += [Path(a) for a in sys.argv[1:] if not a.startswith("-")]
    # An explicit root REPLACES discovery rather than adding to it: "point the dashboard at this tree"
    # must mean that tree, not that tree plus the repo's own.
    out: list[Path] = explicit or [GODES / "out"]
    seen, keep = set(), []
    for p in out:
        rp = p.expanduser().resolve()
        if rp.is_dir() and rp not in seen:
            seen.add(rp)
            keep.append(rp)
    return keep


@st.cache_data(show_spinner=False)
def _digest(roots_key: tuple[str, ...]) -> tuple[int, int]:
    """(records, newest record mtime) — the cache key AND the staleness test."""
    n, newest = 0, 0.0
    for root in roots_key:
        for p in Path(root).rglob("record.json"):
            if "corpus" in p.parts:
                continue
            n += 1
            newest = max(newest, p.stat().st_mtime)
    return n, int(newest)


def _ensure_corpus(roots_list: list[Path]) -> str:
    """Rebuild the cache when it is missing, older than the newest record, or built from OTHER roots.

    A dashboard that silently shows yesterday's rows is worse than one that shows nothing: every
    number on the screen would be unaccounted for. The same goes for another tree's rows.
    """
    CORPUS.mkdir(parents=True, exist_ok=True)
    _, newest = _digest(tuple(str(r) for r in roots_list))
    pts = CORPUS / "points.csv"
    if pts.exists() and (CORPUS / "vocab.json").exists():
        built = int((CORPUS / "runs.csv").stat().st_mtime)
        try:
            built_roots = sorted(json.loads((CORPUS / "vocab.json").read_text()).get("roots") or [])
        except (OSError, json.JSONDecodeError):
            built_roots = []
        if built >= newest and built_roots == sorted(str(r) for r in roots_list):
            return f"corpus current (built {pd.Timestamp(built, unit='s', tz='UTC'):%H:%M:%S}Z, {len(built_roots)} root(s))"
    cp = subprocess.run(
        [sys.executable, str(GODES / "scripts" / "corpus.py"),
         "--roots", os.pathsep.join(str(r) for r in roots_list), "--out", str(CORPUS)],
        capture_output=True, text=True, cwd=str(GODES),
    )
    if cp.returncode != 0:
        return f"corpus build FAILED: {(cp.stderr or cp.stdout).strip().splitlines()[-1:]}"
    return "corpus rebuilt " + (cp.stdout.strip().splitlines() or ["(no output)"])[-1]


@st.cache_data(show_spinner=False)
def load(key: tuple[str, ...]) -> tuple[pd.DataFrame, pd.DataFrame, dict]:
    """runs, points, vocab — the three derived files, typed. Empty frames when there is nothing."""
    def _read(name: str, cols: list[str]) -> pd.DataFrame:
        f = CORPUS / name
        if not f.exists():
            return pd.DataFrame(columns=cols)
        df = pd.read_csv(f, dtype=str, keep_default_na=False)
        return df

    runs = _read("runs.csv", ["run_dir", "bench", "exp"])
    for c in ("seed", "schema_version", "horizon_ms", "wall_ms", "checks_total",
              "checks_failed", "checks_na", "regime_samples", "network_messages"):
        if c in runs:
            runs[c + "_n"] = pd.to_numeric(runs[c], errors="coerce")
    pts = _read("points.csv", ["run_dir", "measure", "at_ms", "v"])
    for c in ("at_ms", "v", "folded"):
        if c in pts:
            pts[c + "_n"] = pd.to_numeric(pts[c], errors="coerce")
    vocab = {}
    if (CORPUS / "vocab.json").exists():
        vocab = json.loads((CORPUS / "vocab.json").read_text())
    return runs, pts, vocab


@st.cache_data(show_spinner=False)
def index(key: tuple[str, ...]) -> dict[str, Path]:
    """run_dir -> the record's absolute path, so a selected row can be opened as a file."""
    out = {}
    for root in key:
        rootp = Path(root)
        for p in sorted(rootp.rglob("record.json")):
            if "corpus" in p.parts:
                continue
            out[str(p.parent.relative_to(rootp))] = p
    return out


def rec_at(path: Path) -> dict:
    try:
        return json.loads(path.read_text())
    except (OSError, json.JSONDecodeError) as e:  # a record mid-write is a real thing
        st.error(f"{path}: {e}")
        return {}


def units_of(rec: dict) -> dict[str, str]:
    return {s.get("name", ""): s.get("unit", "") for s in rec.get("series") or []}


# --- charts --------------------------------------------------------------------------------------


def _axis_title(measure: str, unit: str) -> str:
    return f"{measure} ({unit})" if unit else f"{measure} (unit undeclared)"


def phase_rules(phases: pd.DataFrame, x_field: str, height: int) -> alt.Chart:
    """Dash-dot rules for every phase boundary, labelled once at the top.

    Drawn from `phases`, which the runner fills from the armed schedule and the bench fills from its
    own marks. A chart without them can only be read in absolute virtual time, and that is not a
    quantity two cells share.
    """
    long = pd.concat([
        phases.rename(columns={"start_ms": "at"})[["at", "name"]],
        phases.rename(columns={"end_ms": "at"})[["at", "name"]],
    ]).drop_duplicates()
    long = long[long["at"] > 0]
    if long.empty:
        return alt.Chart(pd.DataFrame({"at": []}))
    return (
        alt.Chart(long)
        .mark_rule(strokeDash=[5, 4], strokeWidth=1)
        .encode(
            x=alt.X(f"{x_field}:Q", title="virtual time (ms)"),
            color=alt.Color("name:N", title="phase", legend=alt.Legend(orient="top", labelLimit=200)),
            tooltip=["name:N", "at:Q"],
        )
        .properties(height=height)
    )


def line_series(df: pd.DataFrame, y: str, x: str, color: str | None, height: int = 220) -> alt.Chart:
    enc = dict(
        x=alt.X(f"{x}:Q", title="virtual time (ms)"),
        y=alt.Y(f"{y}:Q", title=y),
        tooltip=[x, y] + ([color] if color else []),
    )
    if color:
        enc["color"] = alt.Color(f"{color}:N", title=None)
    return alt.Chart(df).mark_line(point=alt.OverlayMarkDef(size=12)).encode(**enc).properties(height=height)


def run_series(rec: dict) -> pd.DataFrame:
    rows = []
    for s in rec.get("series") or []:
        for p in s.get("points") or []:
            rows.append({"measure": s.get("name"), "unit": s.get("unit", ""),
                         "at_ms": p.get("at_ms"), "v": p.get("v")})
    df = pd.DataFrame(rows, columns=["measure", "unit", "at_ms", "v"])
    return df.dropna(subset=["at_ms", "v"]) if len(df) else df


def run_phases(rec: dict) -> pd.DataFrame:
    df = pd.DataFrame(rec.get("phases") or [], columns=["name", "start_ms", "end_ms"])
    return df


def sidecars(rec_path: Path) -> pd.DataFrame:
    """Everything in the run's directory that is not the row itself: the bench-local tier's bulk."""
    rows = []
    for p in sorted(rec_path.parent.iterdir()):
        if p.name == "record.json" or not p.is_file():
            continue
        rows.append({"file": p.name, "bytes": p.stat().st_size})
    return pd.DataFrame(rows, columns=["file", "bytes"])


def check_table(rec: dict) -> pd.DataFrame:
    rows = [{"check": c.get("name"), "state": c.get("state"), "detail": c.get("detail", "")}
            for c in rec.get("checks") or [] if isinstance(c, dict)]
    return pd.DataFrame(rows, columns=["check", "state", "detail"])


def state_style(df: pd.DataFrame) -> "pd.io.formats.style.Styler":
    def colour(v: str) -> str:
        return {"FAIL": "background-color:#5a1f1f;color:#ffd9d9",
                "NA": "color:#888"}.get(str(v), "background-color:#1f4a2a;color:#d9ffe3")
    return df.style.map(colour, subset=["state"] if "state" in df else None)


# --- page ----------------------------------------------------------------------------------------

ROOTS = roots()
CORPUS = corpus_dir(ROOTS)
STATUS = _ensure_corpus(ROOTS)
RUNS, POINTS, VOCAB = load(tuple(str(r) for r in ROOTS))
INDEX = index(tuple(str(r) for r in ROOTS))

with st.sidebar:
    st.caption(STATUS)
    st.caption(f"{len(RUNS)} runs · {len(POINTS)} points · {len(VOCAB.get('measures', {}))} measures")
    if st.button("Rebuild corpus", width="stretch"):
        st.cache_data.clear()
        _ensure_corpus(ROOTS)
        st.rerun()
    st.divider()
    st.markdown("**roots**")
    for r in ROOTS:
        st.caption(f"`{r}`")

st.title("GoDES records")
if RUNS.empty:
    st.info("No `record.json` under any root yet. Run a bench with `-record <root>` first.")
    st.stop()

tab_corpus, tab_run, tab_compare, tab_cov = st.tabs(["Corpus", "Run", "Compare", "Coverage"])

# --- Corpus -------------------------------------------------------------------------------------


def _fail_states(df: pd.DataFrame) -> pd.Series:
    return df.get("checks_failed_n", pd.Series(0, index=df.index)).fillna(0).astype(int)


with tab_corpus:
    f1, f2, f3, f4 = st.columns([2, 2, 1, 1])
    benches = f1.multiselect("bench", sorted(RUNS["bench"].dropna().unique()), key="c_bench")
    pool = RUNS[RUNS["bench"].isin(benches)] if benches else RUNS
    exps = f2.multiselect("experiment", sorted(pool["exp"].dropna().unique()), key="c_exp")
    arms = f3.multiselect("arm", sorted(pool["arm"].dropna().unique()), key="c_arm")
    only_fail = f4.checkbox("only failing", value=False)

    view = RUNS
    if benches:
        view = view[view["bench"].isin(benches)]
    if exps:
        view = view[view["exp"].isin(exps)]
    if arms:
        view = view[view["arm"].isin(arms)]
    view = view.assign(failed=_fail_states(view))
    if only_fail:
        view = view[view["failed"] > 0]

    # A world knob is the fastest way to ask "is this true above 3 nodes?" — the column is JSON text,
    # so the knobs are discovered from the rows in front of the reader rather than hardcoded.
    knob = None
    knobs = set()
    for w in view.get("world", []):
        try:
            knobs |= {k for k, v in json.loads(w).items() if isinstance(v, (int, float)) and not isinstance(v, bool)}
        except (json.JSONDecodeError, TypeError):
            continue
    if knobs:
        knob = st.selectbox("filter on a world knob", ["(none)"] + sorted(knobs), key="c_knob")
    if knob and knob != "(none)":
        def _val(w: str):
            try:
                return json.loads(w).get(knob)
            except (json.JSONDecodeError, TypeError):
                return None
        view = view.assign(_knob=view["world"].map(_val))
        lo, hi = pd.to_numeric(view["_knob"], errors="coerce").agg(["min", "max"])
        if pd.notna(lo) and pd.notna(hi) and lo != hi:
            keep = st.slider(f"{knob} between", float(lo), float(hi), (float(lo), float(hi)))
            knobv = pd.to_numeric(view["_knob"], errors="coerce")
            view = view[(knobv >= keep[0]) & (knobv <= keep[1])]

    cols = [c for c in ["bench", "exp", "arm", "seed", "outcome", "failed", "checks_total",
                        "horizon_ms", "wall_ms", "fingerprint", "run_dir"] if c in view]
    st.dataframe(view[cols].sort_values(["bench", "exp", "seed"]), width="stretch",
                 hide_index=True, height=420)
    st.caption("`failed` counts FAIL verdicts. `fingerprint` is what the determinism gate compares: "
               "two arms with the same fingerprint concluded the same thing.")
    if view.get("alerts_any") is not None:
        pass

# --- Run ----------------------------------------------------------------------------------------

with tab_run:
    labels = {}
    # A v1 row with a series is the one worth opening first; a legacy or sampled-nothing row is one
    # select away, and defaulting to it would put an empty panel on screen for no reason.
    ordered = RUNS.assign(
        _sv=pd.to_numeric(RUNS.get("schema_version"), errors="coerce").fillna(0),
        _pts=RUNS["run_dir"].isin(set(POINTS["run_dir"])) if not POINTS.empty else False,
    ).sort_values(["_pts", "_sv", "bench", "exp", "seed", "arm"], ascending=[False, False, True, True, True, True])
    for _, r in ordered.iterrows():
        labels[f"{r['bench']} / {r['exp']} / s{r['seed']} / {r['arm']} — {r['run_dir']}"] = r["run_dir"]
    pick = st.selectbox("run", list(labels), index=0, key="r_pick")
    run_dir = labels[pick]
    rec_path = INDEX.get(run_dir)
    rec = rec_at(rec_path) if rec_path else {}

    head = st.columns([1, 1, 1, 1, 1])
    head[0].metric("outcome", rec.get("outcome", "?"))
    head[1].metric("schema", f"v{rec.get('schema_version', 0)}")
    checks = check_table(rec)
    head[2].metric("checks", f"{len(checks)}")
    head[3].metric("failed", int((checks.get("state") == "FAIL").sum()) if len(checks) else 0)
    head[4].metric("wall", f"{rec.get('wall_ms', 0)} ms")
    if rec.get("describe"):
        st.caption(rec["describe"])

    left, right = st.columns([2, 1])
    with right:
        st.markdown("**identity**")
        ident = {k: rec.get(k) for k in
                 ("bench", "exp", "arm", "profile", "seed", "at", "commit", "toolchain",
                  "envelope", "fingerprint", "fingerprint_control", "horizon_ms", "pinned")
                 if rec.get(k) not in (None, "", 0)}
        st.dataframe(pd.DataFrame({"field": list(ident), "value": [str(v) for v in ident.values()]}),
                     hide_index=True, width="stretch")
        if rec.get("fingerprint_control"):
            st.caption("`fingerprint_control` present → this row has a disarmed arm to compare with.")
        faults = rec.get("faults") or {}
        if faults:
            st.markdown("**faults**")
            st.dataframe(pd.DataFrame([{
                "declared": faults.get("declared"), "reached": faults.get("reached"),
                "fired": faults.get("fired"), "decisions": faults.get("decisions"),
            }]), hide_index=True, width="stretch")
            if faults.get("armed"):
                st.dataframe(pd.DataFrame({"armed": faults["armed"]}), hide_index=True,
                             width="stretch")
            if faults.get("unreached"):
                st.warning("armed but never reached: " + ", ".join(faults["unreached"]))

    with left:
        if len(checks):
            st.markdown("**verdicts**")
            st.dataframe(state_style(checks), hide_index=True, width="stretch")

        ph = run_phases(rec)
        ser = run_series(rec)
        st.markdown("**measures**")
        if ser.empty:
            st.info("This run declares no `series` — a v0 row, or a bench that samples nothing. "
                    "Its numbers, if any, are in `details`.")
        else:
            avail = sorted(ser["measure"].unique())
            # Keyed on the run: a selection carried over from another bench lists measures this run does
            # not have, and the panel then draws nothing while looking healthy.
            chosen = st.multiselect("measures", avail, default=avail, key=f"r_meas::{run_dir}")
            sub = ser[ser["measure"].isin(chosen)]
            grid = st.columns(min(2, max(1, len(chosen))))
            for i, (measure, g) in enumerate(sub.groupby("measure", sort=True)):
                unit = str(g["unit"].iloc[0] or "")
                with grid[i % len(grid)]:
                    st.caption(_axis_title(measure, unit) +
                               (f"  ·  folded {int(g['folded'].max())}" if "folded" in g else ""))
                    base = line_series(g, "v", "at_ms", None, height=200).encode(
                        y=alt.Y("v:Q", title=_axis_title(measure, unit)))
                    chart = (phase_rules(ph, "at_ms", 200) + base) if not ph.empty else base
                    st.altair_chart(chart, width="stretch")
            if not ph.empty:
                st.caption("dashed rules = phases: " +
                           ", ".join(f"{r['name']} [{r['start_ms']},{r['end_ms']})"
                                     for _, r in ph.iterrows()))

    if rec.get("bench") in bench_views.VIEWS:
        st.divider()
        st.subheader(f"bench-local view · {rec['bench']}")
        st.caption("Reads `details` and the run's sidecars — the tier a generic reader must NOT parse. "
                   "These numbers are the bench's own; they are not in `series`, so they cannot be "
                   "sorted across cells (a per-run scalar has no home in the common tier yet).")
        bench_views.VIEWS[rec["bench"]](rec, rec_path)

    sc = sidecars(rec_path) if rec_path else pd.DataFrame()
    st.divider()
    with st.expander(f"bench-local evidence — details JSON + {len(sc)} sidecar file(s)"):
        st.caption("This is the tier a generic reader must not parse. It is here for a human.")
        if len(sc):
            st.dataframe(sc, hide_index=True, width="stretch")
        if rec.get("details"):
            st.json(rec["details"])

# --- Compare ------------------------------------------------------------------------------------

with tab_compare:
    # The label carries the run_dir because two arms of one cell legitimately share bench/exp/seed/arm
    # -- keying on those alone silently collapsed a pair into one entry.
    labels2 = {f"{r['bench']}/{r['exp']}/s{r['seed']}/{r['arm']} · {r['run_dir']}": r["run_dir"]
               for _, r in RUNS.sort_values(["bench", "exp", "seed", "arm", "run_dir"]).iterrows()}
    picks = st.multiselect("runs", list(labels2), default=list(labels2)[:2], key="cp_runs")
    if len(picks) < 2:
        st.info("Pick at least two runs. Cells of one experiment share a world and an arm; that is "
                "the comparison this tab exists for.")
    else:
        recs = {p: rec_at(INDEX[labels2[p]]) for p in picks if labels2[p] in INDEX}
        names = sorted({n for r in recs.values() for n in units_of(r)})
        phase_names = sorted({p["name"] for r in recs.values() for p in r.get("phases") or []})
        align_opts = ["absolute"] + [f"phase: {n}" for n in phase_names]
        align = st.selectbox("align on", align_opts, index=1 if phase_names else 0, key="cp_align")
        chosen_measure = st.multiselect("measures", names, default=names[:2],
                                        key="cp_meas::" + "|".join(picks))

        frames, missing = [], []
        for label, r in recs.items():
            base = 0
            if align != "absolute":
                want = align.split("phase: ", 1)[1]
                hit = [p for p in r.get("phases") or [] if p.get("name") == want]
                if hit:
                    base = hit[0]["start_ms"]
                else:
                    missing.append(label)
            df = run_series(r)
            if df.empty:
                continue
            df = df.assign(run=label, x=df["at_ms"] - base)
            frames.append(df)
        if missing:
            st.warning("no phase they declared for: " + ", ".join(missing) +
                       " — those runs are drawn unshifted, which is not a comparison.")
        if frames:
            allser = pd.concat(frames)
            units_by_measure = allser.groupby("measure")["unit"].first().to_dict()
            grid = st.columns(min(2, max(1, len(chosen_measure))))
            for i, m in enumerate(chosen_measure):
                g = allser[allser["measure"] == m]
                with grid[i % len(grid)]:
                    st.caption(_axis_title(m, str(units_by_measure.get(m) or "")))
                    st.altair_chart(
                        line_series(g, "v", "x", "run", height=220).encode(
                            y=alt.Y("v:Q", title=_axis_title(m, str(units_by_measure.get(m) or ""))),
                            x=alt.X("x:Q", title="ms from " + ("run start" if align == "absolute"
                                                              else align.split(": ")[1])),
                        ), width="stretch")

            last = (allser.sort_values("x").groupby(["run", "measure"])["v"].last()
                    .unstack("run"))
            st.markdown("**at the end of the compared window**")
            st.dataframe(last.round(3), width="stretch")
            if len(last.columns) == 2:
                a, b = last.columns
                st.caption(f"Δ = {b} − {a}")
                st.dataframe((last[b] - last[a]).rename("Δ").to_frame().round(3),
                             width="stretch")

# --- Coverage -----------------------------------------------------------------------------------


def _has(series: pd.Series | None) -> pd.Series:
    """Non-empty cells. `None` (the column is simply absent for a bench) counts as none present."""
    if series is None:
        return pd.Series(dtype=bool)
    return series.fillna("").astype(str).str.len() > 0


with tab_cov:
    st.caption("The record side of the standard, per bench. The source side is `make bench-check "
               "BENCH=<bench>`; this table answers what the tree on disk actually carries.")
    if POINTS.empty:
        st.info("No series points in the corpus yet: every run is either v0 or sampled nothing.")
    rows = []
    for bench, g in RUNS.groupby("bench"):
        sv = pd.to_numeric(g.get("schema_version"), errors="coerce").fillna(0)
        rows.append({
            "bench": bench,
            "runs": len(g),
            "v1": int((sv >= 1).sum()),
            "v0": int((sv < 1).sum()),
            "series": int(_has(g.get("series_present", pd.Series([""] * len(g)))).sum())
            if "series_present" in g else None,
            "horizon": int(_has(g.get("horizon_ms")).sum()),
            "deadlines": int(_has(g.get("deadlines")).sum()),
            "phases": int(pd.to_numeric(g.get("phases_n"), errors="coerce").fillna(0).gt(0).sum())
            if "phases_n" in g else 0,
            "regime": int(_has(g.get("regime")).sum()),
            "failing": int((_fail_states(g) > 0).sum()),
        })
    cov = pd.DataFrame(rows)
    # `series` is not a runs.csv column: it comes from the points table, which is the honest source
    # (a series with zero points is not a series).
    have = POINTS.groupby("run_dir")["measure"].nunique()
    ser_runs = RUNS["run_dir"].isin(have.index)
    cov["series"] = [int(ser_runs[RUNS["bench"] == b].sum()) for b in cov["bench"]]
    st.dataframe(cov, hide_index=True, width="stretch")

    st.markdown("**measures and their units**")
    meas = []
    for name, meta in sorted(VOCAB.get("measures", {}).items()):
        meas.append({"measure": name, "unit": meta.get("unit", ""),
                     "benches": ", ".join(meta.get("benches", [])),
                     "runs": meta.get("runs"), "points": meta.get("points")})
    if meas:
        st.dataframe(pd.DataFrame(meas), hide_index=True, width="stretch")
    undeclared = [m for m in meas if not m["unit"]]
    if undeclared:
        st.warning("undeclared unit: " + ", ".join(m["measure"] for m in undeclared))

    st.markdown("**checks by state**")
    check_cols = [c for c in RUNS.columns if c.startswith("check_")]
    if check_cols:
        tally = []
        for c in check_cols:
            v = RUNS[c].fillna("").astype(str)
            tally.append({"check": c[6:], "PASS": int((v == "PASS").sum()),
                          "FAIL": int((v == "FAIL").sum()), "NA": int((v == "NA").sum()),
                          "benches": ", ".join(sorted(RUNS.loc[v != "", "bench"].unique()))})
        st.dataframe(pd.DataFrame(tally).sort_values("FAIL", ascending=False),
                     hide_index=True, width="stretch")
