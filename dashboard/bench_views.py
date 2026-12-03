"""bench_views.py — the bench-local tier, rendered honestly.

The contract has two tiers, and the rule cuts both ways: a generic reader must NOT parse `details`
(that is what stops a new bench from needing a new dashboard), and a bench IS allowed to read its own
tier — "a human, or that bench's own script". This module is the second reader. Each function takes
one record plus its path and draws what that bench chose to measure, in the bench's own vocabulary.

So: the panels above it (Corpus/Run/Compare/Coverage) are the standard; this is the exception, and it
says so on screen. Nothing here belongs in another bench's view, and nothing here is a claim that the
common tier should change.

The one thing worth knowing before reading: most of these numbers are NOT sortable across cells,
because a per-run scalar has no home in the common tier yet (it has series, not measures). Ask the
bench to declare a scalar stream and they can be.
"""
from __future__ import annotations

import json
from pathlib import Path

import altair as alt
import pandas as pd
import streamlit as st


# --- small helpers -------------------------------------------------------------------------------


def _num(v, unit: str = "") -> str:
    if v is None:
        return "—"
    if isinstance(v, bool):
        return "yes" if v else "no"
    if isinstance(v, float):
        return f"{v:,.3f}{(' ' + unit) if unit else ''}"
    return f"{v:,}{(' ' + unit) if unit else ''}"


def _kv_table(rows: list[tuple[str, object, str]], key_header: str, unit_header: str = "") -> None:
    """A two/three column table; `rows` is (name, value, unit). Absent stays an em-dash, never a 0."""
    df = pd.DataFrame([{"measure": n, "value": _num(v, u), "unit": u} for n, v, u in rows],
                      columns=["measure", "value", "unit"])
    if not unit_header:
        df = df.drop(columns=["unit"])
    st.dataframe(df, hide_index=True, width="stretch")
    st.caption(f"{len(df)} measures · `{key_header}`")


def _bars(df: pd.DataFrame, x: str, y: str, title: str, x_title: str = "", y_title: str = "") -> None:
    st.altair_chart(
        alt.Chart(df).mark_bar().encode(
            x=alt.X(f"{x}:Q" if df[x].dtype.kind in "if" else f"{x}:N",
                    title=x_title or x, sort=None),
            y=alt.Y(f"{y}:Q", title=y_title or y),
            tooltip=list(df.columns),
        ).properties(height=220, title=title),
        width="stretch",
    )


def _items(rec_path: Path) -> pd.DataFrame:
    """The per-execution ledger the bench leaves as a SIDECAR, not in the row.

    One JSON object per line: id, arrival index, how the start was answered, whether the business
    effect landed, the server's terminal status, and when it closed. This is the cohort layer — the
    only place "which work was lost" exists as a row rather than as a count.
    """
    f = rec_path.parent / "items.jsonl" if rec_path else None
    if not f or not f.exists():
        return pd.DataFrame()
    rows = []
    for line in f.read_text().splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            rows.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    return pd.DataFrame(rows)


# --- temporal ------------------------------------------------------------------------------------


def render_temporal(rec: dict, rec_path: Path | None) -> None:
    d = rec.get("details") or {}
    hist = d.get("history") or {}

    # 1. Queue depth ------------------------------------------------------------------------------
    st.markdown("##### Queue depth — four different things that are easy to conflate")
    cols = st.columns(5)
    cols[0].metric("backlog peak", _num(d.get("backlog_peak")))
    cols[1].metric("backlog at end", _num(d.get("backlog_at_end")))
    cols[2].metric("gauge seen", _num(d.get("backlog_seen")))
    cols[3].metric("pending at end", _num(d.get("pending_at_end")))
    cols[4].metric("open at end", _num(rec.get("open_at_end", d.get("open_at_end"))))
    st.caption(
        "`series.backlog` sums the LIVE `approximate_backlog_count` series — matching's task-queue "
        "depth across partitions × priorities × both task types, so a worker outage raises it. "
        "`series.pending` is `pending_tasks` and counts history tasks scheduled for the FUTURE "
        "(timers), so it is not a pure depth. `backlog_peak`/`at_end` are single values, and "
        "`backlog_seen=false` means the gauge never emitted — absence, not zero."
    )

    # 2. Latency ----------------------------------------------------------------------------------
    st.markdown("##### Latency — all derived from history event timestamps, never RTT")
    lat = [
        ("activity wait min", hist.get("activity_start_latency_ms_min"), "ms"),
        ("activity wait mean", hist.get("activity_start_latency_ms_mean"), "ms"),
        ("activity wait p50", hist.get("activity_start_latency_p50"), "ms"),
        ("activity wait p90", hist.get("activity_start_latency_p90"), "ms"),
        ("activity wait p99", hist.get("activity_start_latency_p99"), "ms"),
        ("activity wait max", hist.get("activity_start_latency_ms_max"), "ms"),
        ("parked >500ms", hist.get("activity_starts_parked_over_500ms"), "starts"),
        ("parked >3s", hist.get("activity_starts_parked_over_3s"), "starts"),
        ("wft wait min", hist.get("wft_wait_ms_min"), "ms"),
        ("wft wait mean", hist.get("wft_wait_ms_mean"), "ms"),
        ("wft wait max", hist.get("wft_wait_ms_max"), "ms"),
        ("workflow duration mean", hist.get("workflow_duration_ms_mean"), "ms"),
        ("workflow duration max", hist.get("workflow_duration_ms_max"), "ms"),
        ("timer lateness max", hist.get("timer_lateness_ms_max"), "ms"),
        ("slowest attempt (max_op_ms)", d.get("max_op_ms"), "ms"),
    ]
    deadlines = [
        ("s2s deadline min", hist.get("s2s_deadline_ms_min"), "ms"),
        ("s2s deadline mean", hist.get("s2s_deadline_ms_mean"), "ms"),
        ("wft deadline mean", hist.get("wft_deadline_ms_mean"), "ms"),
        ("max wft timeout", hist.get("max_workflow_task_timeout_ms"), "ms"),
    ]
    left, right = st.columns([3, 2])
    with left:
        _kv_table(lat, "history (activity / workflow-task waits, durations, lateness)")
    with right:
        _kv_table(deadlines, "the deadline each run EFFECTIVELY got (timer floor included)")
        st.caption("`s2s=1000` reading 1 002 ms is the timer floor, not an error: the number a sweep "
                   "targets must be the effective one.")

    buckets = hist.get("activity_start_latency_hist") or []
    if buckets:
        top = hist.get("activity_start_latency_ms_max") or 0
        width = (top / (len(buckets) - 1)) if top else 0
        bar = pd.DataFrame({
            "from_ms": [round(i * width, 1) for i in range(len(buckets))],
            "starts": buckets,
        })
        bar = bar[bar["starts"] > 0]
        st.altair_chart(
            alt.Chart(bar).mark_bar().encode(
                x=alt.X("from_ms:Q", title=f"activity queue wait, bucket start (ms) — "
                                            f"width {width:.1f} ms, PER CELL"),
                y=alt.Y("starts:Q", title="starts"),
                tooltip=["from_ms", "starts"],
            ).properties(height=200, title="activity start-latency histogram (21 buckets)"),
            width="stretch",
        )
        st.caption("Bucket width = max/20, so it is per-cell and two histograms are not directly "
                   "addable. An empty middle is the outage: work starts either before it or in one "
                   "compressed burst when the worker returns.")

    # 3. Recovery tail ----------------------------------------------------------------------------
    tail = d.get("recovery_tail")
    if isinstance(tail, dict) and tail.get("n"):
        st.markdown("##### Recovery tail — when the work actually finished, relative to the end of offering")
        c = st.columns(5)
        for i, (label, key) in enumerate((("p50", "p50"), ("p90", "p90"), ("p99", "p99"), ("max", "max"))):
            c[i].metric(label, _num(tail.get(key), "ms"))
        c[4].metric("after stop", _num(tail.get("after_stop")))
        st.caption(f"n={tail.get('n')} · offering ended at {_num(tail.get('offering_ended_ms'), 'ms')}. "
                   "This is the number a 'deadline trims the tail' claim is read against.")

    # 4. The cohort -------------------------------------------------------------------------------
    items = _items(rec_path)
    if not items.empty:
        st.markdown(f"##### The cohort — {len(items)} executions from `items.jsonl` (a sidecar)")
        status = items.get("status", pd.Series(dtype=str)).fillna("?")
        start = items.get("start", pd.Series(dtype=str)).fillna("?")
        applied = pd.to_numeric(items.get("applied"), errors="coerce")
        c = st.columns(4)
        c[0].metric("rows", len(items))
        c[1].metric("completed", int((status == "Completed").sum()))
        c[2].metric("failed", int((status == "Failed").sum()))
        c[3].metric("effects applied", _num(int(applied.fillna(0).sum())))
        st.caption(
            f"ledgers: `charges` {len(d.get('charges') or {})} id(s), `executions` "
            f"{len(d.get('executions') or {})} attempt(s) — the second is empty for one-attempt "
            "workloads and fills for overlap/duplicate findings. "
            "`applied` is the BUSINESS effect, not the server status: a run can report Failed and "
            "still have charged (the ghost-write class), and `start=unsure` means the client never "
            "learned whether its start was accepted. The lost work is a scattered sample of ids, not a "
            "cursor — that is why it is a scatter and not a summary."
        )
        plot = items.copy()
        plot["closed_at_ms"] = pd.to_numeric(plot.get("closed_at_ms"), errors="coerce")
        plot["idx"] = pd.to_numeric(plot.get("index"), errors="coerce")
        plot = plot.dropna(subset=["closed_at_ms", "idx"])
        if not plot.empty:
            st.altair_chart(
                alt.Chart(plot).mark_circle(size=26, opacity=0.7).encode(
                    x=alt.X("idx:Q", title="arrival index"),
                    y=alt.Y("closed_at_ms:Q", title="closed at (ms, virtual)"),
                    color=alt.Color("status:N", title="server status"),
                    tooltip=["id", "idx", "status", "start", "applied", "closed_at_ms"],
                ).properties(height=240).interactive(),
                width="stretch",
            )
        by_status = (items.assign(status=status)
                     .groupby(["status", "start"]).size().rename("rows").reset_index())
        st.dataframe(by_status, hide_index=True, width="stretch")

    # 5. Admission --------------------------------------------------------------------------------
    svc = d.get("service") or {}
    if svc:
        rows = []
        for name, v in svc.items():
            if not isinstance(v, dict):
                continue
            rows.append({"operation": name, "attempted": v.get("attempted", 0),
                         "refused": v.get("refused", 0)})
        adm = pd.DataFrame(rows).sort_values(["refused", "attempted"], ascending=False)
        refused = int(adm["refused"].fillna(0).sum())
        st.markdown(f"##### Admission — {len(adm)} frontend operations, {refused} refused")
        if refused:
            _bars(adm[adm["refused"] > 0], "operation", "refused", "refused per operation",
                  x_title="operation", y_title="requests refused")
        else:
            st.caption("Nothing was refused by the namespace rate limiter in this run — the column is "
                       "here because a priority-class starvation shows up in it and nowhere else.")
        st.dataframe(adm, hide_index=True, width="stretch", height=200)

    # 6. Store — the only account that sees rows no metric counts ---------------------------------
    store = d.get("store")
    if isinstance(store, dict):
        st.markdown("##### Store — rows no metric counts")
        c = st.columns(6)
        c[0].metric("matching_tasks", _num(store.get("matching_tasks")))
        c[1].metric("current_executions", _num(store.get("current_executions")))
        c[2].metric("decoded", _num(store.get("decoded")))
        c[3].metric("residual ≤ ack", _num(store.get("residual_below_ack")))
        c[4].metric("residual > ack", _num(store.get("residual_above_ack")))
        c[5].metric("residual expired", _num(store.get("residual_expired")))
        q = store.get("queues") or []
        if q:
            st.dataframe(pd.DataFrame(q), hide_index=True, width="stretch", height=200)
        st.caption("A queue whose Rows are all Expired is matching holding tasks nothing will ever "
                   "ack — invisible to every gauge in the list above.")

    # 7. Counters ---------------------------------------------------------------------------------
    sc = d.get("server_counters") or {}
    hist_counts = [
        ("activity scheduled", hist.get("activity_task_scheduled")),
        ("activity starts", hist.get("activity_task_starts")),
        ("activity never started", hist.get("activity_never_started")),
        ("activity timeouts", hist.get("activity_task_timeouts")),
        ("s2s timeouts after offering", hist.get("s2s_timeouts_after_offering")),
        ("workflow-task starts", hist.get("workflow_task_starts")),
        ("workflow-task timeouts", hist.get("workflow_task_timeouts")),
        ("workflow-task timeouts never started", hist.get("wft_timeouts_never_started")),
        ("max workflow-task attempt", hist.get("max_workflow_task_attempt")),
    ]
    left, right = st.columns(2)
    with left:
        st.markdown("##### Server counters")
        if sc:
            _kv_table([(k, v, "") for k, v in sorted(sc.items())], "server_counters")
    with right:
        st.markdown("##### History event counts")
        _kv_table([(k, v, "") for k, v in hist_counts], "history")

    ms = d.get("metric_series") or {}
    if ms:
        st.markdown("##### Which gauges actually emitted")
        rows = []
        for name, v in sorted(ms.items()):
            if not isinstance(v, dict):
                rows.append({"metric": name, "recordings": None, "last": v, "tags": ""})
                continue
            rows.append({"metric": name, "recordings": v.get("recordings"), "last": v.get("last"),
                         "tags": ", ".join(f"{k}={val}" for k, val in (v.get("tags") or {}).items())})
        st.dataframe(pd.DataFrame(rows), hide_index=True, width="stretch")
        st.caption("`recordings` is what separates 'the gauge reads zero' from 'the gauge does not "
                   "exist here' — the state series sums both to 0.")

    # 8. Slowest ---------------------------------------------------------------------------------
    slow = d.get("slowest_executions") or []
    if slow:
        with st.expander(f"slowest executions ({len(slow)}) — which wait it actually was"):
            for e in slow:
                st.markdown(f"**{e.get('id')}** · {_num(e.get('duration_ms'), 'ms')} · "
                            f"{e.get('events')} events · wft timeouts {e.get('wft_timeouts')} · "
                            f"activity timeouts {e.get('activity_timeouts')}")
                st.code(" → ".join(e.get("timeline") or []) or "(no timeline)", language=None)

    # 9. Network ----------------------------------------------------------------------------------
    net = rec.get("network") or {}
    links = net.get("links") or []
    if links:
        st.markdown("##### Network plane — volumes, not times")
        st.dataframe(pd.DataFrame(links), hide_index=True, width="stretch")
        if net.get("bypasses"):
            st.warning(f"{net['bypasses']} socket(s) escaped the simulation seam — a real connect(2) "
                       "inside a run that claims to be simulated. Volumes above are still the seam's.")


VIEWS = {"temporal": render_temporal}
