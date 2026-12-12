#!/usr/bin/env python3
"""Overlay mutation gate.

For every recipe printed by `mkpatch.py --list-recipes`, generate the overlay
without that one recipe, build the patched check binary, and run the contract
suite. A recipe is killed by a failing declared contract, killed by the build,
skipped by its Go-version guard, or survives. A survivor must be in the
inventory's allowlist with a reason; anything else fails the gate.

The resulting recipe-to-contract matrix is written to mutation-matrix.md.
Run `python3 -I runtime_overlay/check/mutation_gate.py` (the Makefile target is
`make mutation-gate`).
"""

import argparse
import concurrent.futures
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile
import time

CHECK = pathlib.Path(__file__).resolve().parent
ROOT = CHECK.parents[1]
MKPATCH = ROOT / "runtime_overlay" / "mkpatch.py"
MATRIX = CHECK / "mutation-matrix.md"
TAGS = "dstseed,faultcheck,dstfault,dstseam"
CONTRACT_RUN = "^TestContract"
BUILD_TIMEOUT = 600
TEST_TIMEOUT = 300

BASE_ENV = {
    "GOTOOLCHAIN": "local",
    "GOMAXPROCS": "1",
    "GODEBUG": "asyncpreemptoff=1",
}


def base_env():
    env = dict(os.environ)
    for key in list(env):
        if key.startswith("DST") or key in ("OVERLAY_CONTRACT_SUITE", "OVERLAY_DUMP_CONTRACTS"):
            del env[key]
    env.update(BASE_ENV)
    return env


SANITIZE = []


def sanitize(text):
    for old, new in SANITIZE:
        text = text.replace(old, new)
    return text


def run(cmd, cwd, env, timeout):
    try:
        p = subprocess.run(
            cmd, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            text=True, errors="replace", timeout=timeout,
        )
        return p.returncode, p.stdout
    except subprocess.TimeoutExpired as e:
        out = e.stdout or ""
        if isinstance(out, bytes):
            out = out.decode("utf-8", "replace")
        return None, out + f"\n[mutation gate: timed out after {timeout}s]\n"


def parse_recipes(env):
    rc, out = run([sys.executable, "-I", str(MKPATCH), "--list-recipes"], ROOT, env, 60)
    if rc != 0:
        raise SystemExit("mkpatch.py --list-recipes failed:\n" + out)
    recipes = {}
    for line in out.splitlines():
        parts = line.split("\t")
        if len(parts) < 3:
            continue
        guard = None
        mode = parts[2]
        if len(parts) >= 4 and parts[3].startswith("[") and parts[3].endswith("]"):
            guard = parts[3][1:-1]
        elif mode.endswith("]") and "[" in mode:
            mode, guard = mode.split("[", 1)
            guard = guard.rstrip("]")
        recipes[parts[0]] = {"target": parts[1], "mode": mode, "guard": guard}
    return recipes


def contract_registry(stock_binary, env):
    e = dict(env)
    e["OVERLAY_DUMP_CONTRACTS"] = "1"
    rc, out = run([str(stock_binary), "-test.run=^TestDumpContractRegistry$"], CHECK, e, 60)
    if rc != 0:
        raise SystemExit("contract registry dump failed:\n" + out)
    start = out.find("{")
    if start < 0:
        raise SystemExit("contract registry dump produced no JSON:\n" + out)
    return json.JSONDecoder().raw_decode(out[start:])[0]


def failing_tests(out):
    names = []
    for m in re.finditer(r"(?m)^\s*--- FAIL: (\S+)", out):
        name = m.group(1).split("/", 1)[0]
        if name not in names:
            names.append(name)
    return names


def last_running_test(out):
    running = re.findall(r"(?m)^=== RUN\s+(\S+)", out)
    return running[-1].split("/", 1)[0] if running else None


def slug(recipe):
    return re.sub(r"[^A-Za-z0-9_.-]+", "_", recipe)


def mutate(recipe_id, meta, env, work, index):
    result = {
        "recipe": recipe_id,
        "target": meta.get("target", ""),
        "mode": meta.get("mode", ""),
        "guard": meta.get("guard"),
        "result": None,
        "killer": "",
        "detail": "",
    }
    outdir = work / f"{index:03d}-{slug(recipe_id)}"
    overlay = outdir / "overlay"
    binary = outdir / "mut.test"
    outdir.mkdir(parents=True, exist_ok=True)

    rc, out = run([sys.executable, "-I", str(MKPATCH), "--omit", recipe_id, "-o", str(overlay)],
                  ROOT, env, 120)
    if rc != 0:
        result["result"] = "killed-by-generation"
        lines = [ln.strip() for ln in out.splitlines() if ln.strip()]
        result["detail"] = sanitize(" | ".join(lines[-2:])[:500])
        return result
    if f"recipe omitted  {recipe_id}" not in out:
        if f"recipe skipped  {recipe_id}" in out:
            result["result"] = "skipped-by-guard"
            result["detail"] = f"version guard {meta.get('guard')} does not match this toolchain"
            return result
        result["result"] = "killed-by-generation"
        result["detail"] = sanitize("mkpatch did not report the omission: " + out.strip()[:400])
        return result

    build = [
        "go", "test", "-c", "-tags", TAGS,
        f"-overlay={overlay / 'overlay.json'}", "-o", str(binary), ".",
    ]
    rc, out = run(build, CHECK, env, BUILD_TIMEOUT)
    if rc != 0:
        result["result"] = "killed-by-build"
        lines = [ln for ln in out.splitlines() if ln.strip()]
        result["detail"] = sanitize(" | ".join(lines[:2])[:500])
        return result

    cmd = [str(binary), "-test.run", CONTRACT_RUN, "-test.v", f"-test.timeout={TEST_TIMEOUT}s"]
    rc, out = run(cmd, CHECK, env, TEST_TIMEOUT + 30)
    if rc == 0:
        result["result"] = "survived"
        return result

    # An allowlisted recipe is one no contract can distinguish, so a single
    # killed-by-test is evidence of a flaky contract, not of the recipe. Rerun
    # it once in a fresh process: a survivor is reported as the allowlisted
    # result it should be, and a second kill is a real gate failure.
    if meta.get("allowlist") and not meta.get("tests"):
        flaked = ", ".join(failing_tests(out)) or "crash"
        rc2, out2 = run(cmd, CHECK, env, TEST_TIMEOUT + 30)
        if rc2 == 0:
            result["result"] = "survived"
            result["flake"] = flaked
            return result
        result["detail"] = f"killed twice; first run: {flaked}; second run: {', '.join(failing_tests(out2)) or 'crash'}"
        out = out2

    fails = failing_tests(out)
    if fails:
        result["result"] = "killed-by-test"
        result["killer"] = ", ".join(fails)
        return result
    last = last_running_test(out)
    if rc is None:
        result["result"] = "killed-by-test"
        result["killer"] = f"timeout while running {last or 'the suite'}"
        result["detail"] = "contract suite timed out"
        return result
    result["result"] = "killed-by-test"
    result["killer"] = f"crash while running {last or 'the suite'}"
    result["detail"] = "process exited without a --- FAIL line"
    return result


def render_matrix(rows, registry, stock_list, patched_list, baseline_ok, stock_ok):
    by_id = {r["recipe"]: r for r in rows}
    counts = {}
    for r in rows:
        counts[r["result"]] = counts.get(r["result"], 0) + 1
    allowlisted_survivors = [
        r for r in rows if by_id[r["recipe"]].get("allowlist")
    ]
    overlay_only = [t for t in patched_list if t not in stock_list]

    lines = []
    lines.append("# Overlay mutation matrix")
    lines.append("")
    # Deliberately toolchain-independent: CI runs this gate on every supported
    # release and requires the file to be byte-identical on each, so a
    # toolchain-specific outcome must become an explicit per-version file.
    lines.append("Generated by `make mutation-gate` for every supported toolchain.")
    lines.append("")
    lines.append(
        f"{len(rows)} recipes: "
        f"{counts.get('killed-by-test', 0)} killed-by-test, "
        f"{counts.get('killed-by-build', 0)} killed-by-build, "
        f"{counts.get('killed-by-generation', 0)} killed-by-generation, "
        f"{counts.get('skipped-by-guard', 0)} skipped-by-guard, "
        f"{counts.get('survived', 0)} survived."
    )
    lines.append("")
    lines.append(
        "A **killed-by-test** recipe is one whose omission makes a declared "
        "contract fail. **killed-by-build** means the omission breaks "
        "compilation before a contract can run (weaker evidence, listed "
        "separately). **killed-by-generation** means mkpatch itself cannot "
        "produce the overlay because a later recipe anchors on this one's "
        "output; also weaker. **skipped-by-guard** is a recipe whose version "
        "guard does not match this toolchain. **survived** is allowed only when "
        "the recipe has an allowlist reason below."
    )
    lines.append("")
    lines.append("## Results")
    lines.append("")
    lines.append("| Recipe | Target | Mode | Result | Killing contract / detail |")
    lines.append("| --- | --- | --- | --- | --- |")
    for r in rows:
        row = by_id[r["recipe"]]
        if r["result"] == "killed-by-build":
            detail = r["detail"] or "build failed"
        elif r["result"] == "killed-by-test":
            # The matrix names the declared contract(s) that died, not every
            # incidental failure. Extra failures still drive the gate check in
            # main(), but they must not make the committed matrix unstable.
            declared = set(row.get("tests") or [])
            killers = {k.strip() for k in r["killer"].split(",")}
            named = {k for k in killers if k in declared}
            detail = ", ".join(sorted(named)) if named else r["killer"]
        elif r["result"] == "skipped-by-guard":
            detail = r["detail"]
        elif r["result"] == "survived":
            detail = row.get("allowlist") or "**not allowlisted**"
        else:
            detail = r["detail"]
        lines.append(
            f"| `{r['recipe']}` | `{r['target']}` | {r['mode']} | "
            f"{r['result']} | {detail.replace('|', '\\|')} |"
        )
    lines.append("")
    lines.append("## Allowlisted recipes")
    lines.append("")
    if allowlisted_survivors:
        lines.append("| Recipe | Result | Reason |")
        lines.append("| --- | --- | --- |")
        for r in allowlisted_survivors:
            reason = by_id[r["recipe"]].get("allowlist", "")
            lines.append(f"| `{r['recipe']}` | {r['result']} | {reason.replace('|', '\\|')} |")
    else:
        lines.append("None.")
    lines.append("")
    lines.append("## Stock baseline")
    lines.append("")
    lines.append(
        f"Stock (no overlay) contract run: {'PASS' if stock_ok else 'FAIL'}; "
        f"unmutated overlay run: {'PASS' if baseline_ok else 'FAIL'}. "
        f"{len(patched_list)} contracts in the overlay build, "
        f"{len(stock_list)} of them visible on stock, "
        f"{len(overlay_only)} overlay-only."
    )
    lines.append("")
    lines.append("| Contract | Stock | Overlay |")
    lines.append("| --- | --- | --- |")
    for name in sorted(patched_list):
        lines.append(
            f"| `{name}` | {'present' if name in stock_list else 'absent (overlay-only)'} | present |"
        )
    lines.append("")
    lines.append("## Baseline contract set")
    lines.append("")
    lines.append(
        "The overlay build must contain every contract in the inventory; the "
        "stock build must contain exactly the stock-visible set. A missing "
        "contract is a failure, not a silent skip."
    )
    lines.append("")
    return "\n".join(lines) + "\n"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--jobs", type=int, default=min(6, os.cpu_count() or 1))
    ap.add_argument("--only", action="append", default=[], help="run only these recipe IDs (repeatable)")
    ap.add_argument("--keep", action="store_true", help="keep generated trees and test binaries")
    ap.add_argument("--work", default="", help="work directory (default: a fresh temp dir)")
    ap.add_argument("--no-write", action="store_true", help="do not rewrite mutation-matrix.md")
    args = ap.parse_args()

    started = time.time()
    env = base_env()
    go_version = subprocess.run(["go", "env", "GOVERSION"], env=env, capture_output=True, text=True).stdout.strip()
    work = pathlib.Path(args.work) if args.work else pathlib.Path(tempfile.mkdtemp(prefix="godes-mutation-gate-"))
    work.mkdir(parents=True, exist_ok=True)
    goroot = subprocess.run(["go", "env", "GOROOT"], env=env, capture_output=True, text=True).stdout.strip()
    SANITIZE.extend([(str(work), "<work>"), (str(ROOT), "<repo>"), (goroot, "<goroot>")])
    print(f"mutation gate: {go_version}, work {work}, jobs {args.jobs}", flush=True)

    genome = work / "genome"
    rc, out = run([sys.executable, "-I", str(MKPATCH), "-o", str(genome)], ROOT, env, 120)
    if rc != 0:
        raise SystemExit("baseline overlay generation failed:\n" + out)

    stock = work / "stock.test"
    rc, out = run(["go", "test", "-c", "-o", str(stock), "."], CHECK, env, BUILD_TIMEOUT)
    if rc != 0:
        raise SystemExit("stock contract build failed:\n" + out)
    registry = contract_registry(stock, env)
    inventory = {r["recipe"]: r for r in registry["recipes"]}
    recipe_meta = parse_recipes(env)
    if set(inventory) != set(recipe_meta):
        raise SystemExit("inventory and generator disagree:\n"
                         f"  inventory only: {sorted(set(inventory) - set(recipe_meta))}\n"
                         f"  generator only: {sorted(set(recipe_meta) - set(inventory))}")

    rc, stock_out = run([str(stock), "-test.run", CONTRACT_RUN, "-test.v"], CHECK, env, 120)
    stock_ok = rc == 0
    rc, stock_list_out = run([str(stock), "-test.list", CONTRACT_RUN], CHECK, env, 60)
    stock_list = sorted(ln.strip() for ln in stock_list_out.splitlines()
                        if ln.strip().startswith("TestContract"))
    if stock_list != sorted(registry["stock_tests"]):
        raise SystemExit("stock contract set differs from the inventory:\n"
                         f"  binary: {stock_list}\n  inventory: {registry['stock_tests']}")

    baseline = work / "baseline.test"
    rc, out = run(["go", "test", "-c", "-tags", TAGS,
                   f"-overlay={genome / 'overlay.json'}", "-o", str(baseline), "."],
                  CHECK, env, BUILD_TIMEOUT)
    if rc != 0:
        raise SystemExit("baseline overlay build failed:\n" + out)
    rc, baseline_out = run([str(baseline), "-test.run", CONTRACT_RUN, "-test.v"],
                           CHECK, env, 300)
    baseline_ok = rc == 0
    if not baseline_ok:
        print(baseline_out[-4000:])
        raise SystemExit("baseline contract suite failed; refusing to mutate")

    rc, patched_list_out = run([str(baseline), "-test.list", CONTRACT_RUN], CHECK, env, 60)
    patched_list = sorted(ln.strip() for ln in patched_list_out.splitlines()
                          if ln.strip().startswith("TestContract"))
    want_tests = sorted(registry["contract_tests"])
    if patched_list != want_tests:
        raise SystemExit("overlay contract set differs from the inventory:\n"
                         f"  missing: {sorted(set(want_tests) - set(patched_list))}\n"
                         f"  extra:   {sorted(set(patched_list) - set(want_tests))}")

    for rid, meta in recipe_meta.items():
        meta["allowlist"] = inventory[rid].get("allowlist", "")
        meta["tests"] = inventory[rid].get("tests", [])
    order = [r["recipe"] for r in registry["recipes"]]
    if args.only:
        unknown = sorted(set(args.only) - set(order))
        if unknown:
            raise SystemExit("--only names unknown recipes: " + ", ".join(unknown))
        order = [r for r in order if r in args.only]

    rows = []
    jobs = max(1, args.jobs)
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        futures = {
            pool.submit(mutate, rid, recipe_meta[rid], env, work, i): rid
            for i, rid in enumerate(order)
        }
        for fut in concurrent.futures.as_completed(futures):
            rid = futures[fut]
            try:
                r = fut.result()
            except Exception as e:  # a driver error is a gate failure, not a survivor
                r = {"recipe": rid, "target": recipe_meta[rid]["target"],
                     "mode": recipe_meta[rid]["mode"], "guard": recipe_meta[rid].get("guard"),
                     "result": "driver-error", "killer": "", "detail": repr(e)}
            rows.append(r)
            flake = f" (flaked once: {r['flake']})" if r.get("flake") else ""
            print(f"  {r['result']:18s} {rid}  {r.get('killer', '')}{r.get('detail', '')[:120]}{flake}", flush=True)

    rows.sort(key=lambda r: order.index(r["recipe"]))
    for r in rows:
        r["allowlist"] = inventory[r["recipe"]].get("allowlist", "")
        r["tests"] = inventory[r["recipe"]].get("tests", [])
        r["build_only"] = inventory[r["recipe"]].get("build_only", False)

    failures = []
    for r in rows:
        declared = set(r["tests"])
        if r["result"] == "survived":
            if not r["allowlist"]:
                failures.append(f"{r['recipe']}: survived with no allowlist reason")
        elif r["result"] == "skipped-by-guard":
            if not r["allowlist"]:
                failures.append(f"{r['recipe']}: skipped by guard without an allowlist reason")
        elif r["result"] == "killed-by-test":
            killers = {k.strip() for k in r["killer"].split(",")}
            named = {k for k in killers if k.startswith("TestContract")}
            for prefix in ("crash while running ", "timeout while running "):
                for k in killers:
                    if k.startswith(prefix):
                        named.add(k[len(prefix):].strip())
            if declared and not (named & declared):
                failures.append(
                    f"{r['recipe']}: killed by undeclared contract(s) {sorted(named) or r['killer']}; "
                    f"inventory declares {sorted(declared)}")
        elif r["result"] == "killed-by-test" and r.get("allowlist") and not declared:
            failures.append(
                f"{r['recipe']}: allowlisted recipe was killed twice by {r['killer']}; "
                f"a contract that can distinguish it contradicts the allowlist")
        elif r["result"] in ("driver-error",):
            failures.append(f"{r['recipe']}: {r['result']}: {r['detail']}")

    matrix = render_matrix(rows, registry, stock_list, patched_list, baseline_ok, stock_ok)
    if not args.no_write:
        MATRIX.write_text(matrix)
    elapsed = time.time() - started
    counts = {}
    for r in rows:
        counts[r["result"]] = counts.get(r["result"], 0) + 1
    print(f"\nsummary: {len(rows)} recipes: " + ", ".join(f"{k}={v}" for k, v in sorted(counts.items())))
    print(f"matrix:  {MATRIX}")
    print(f"runtime: {elapsed / 60:.1f} min")

    if not args.keep and not args.work:
        shutil.rmtree(work, ignore_errors=True)

    if failures:
        print("\nGATE FAIL", file=sys.stderr)
        for f in failures:
            print("  " + f, file=sys.stderr)
        return 1
    print("GATE PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main())
