#!/usr/bin/env python3
"""Regression tests for mkpatch.py's anchoring and per-recipe reporting.

Each case runs the generator end to end against a tiny synthetic GOROOT and
_seam, so it exercises the same command path CI uses. The pre-phase0b generator
must fail every named case: it accepted a mid-line `after` anchor, accepted a
duplicate whose second occurrence was mid-line, accepted a replacement that
changed nothing, had no --omit/--list-recipes, and reported guard skips only as
a per-file count.

Run directly, or through `make overlay-selftest`:

    python3 mkpatch_selftest.py [GENERATOR]

GENERATOR defaults to mkpatch.py next to this file. Pass another copy to show
which cases a candidate fails.
"""

import pathlib
import shutil
import subprocess
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
REAL_SEAM = HERE / "_seam"
GEN = pathlib.Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else HERE / "mkpatch.py"
VERSION = "go1.27.3"
TARGET = "internal/sync/mutex.go"
HOOK_ID = "hooks/internal/sync/mutex.hook"

CASES = []


def case(fn):
    CASES.append(fn)
    return fn


def text(*lines: str) -> str:
    return "\n".join(lines) + "\n"


def fixture(root: pathlib.Path, source: str, hook: str,
            version: str = VERSION) -> tuple[pathlib.Path, pathlib.Path]:
    """Build a mini repo: copied generator, synthetic _seam and GOROOT."""
    seam = root / "_seam"
    (seam / "hooks").mkdir(parents=True)
    (seam / "faulthooks").mkdir()
    # The generator emits each MODULES source; copy the real ones, but no real
    # hooks, so only this case's recipe can apply.
    for path in REAL_SEAM.rglob("*.go"):
        rel = path.relative_to(REAL_SEAM)
        if rel.parts[0] in ("hooks", "faulthooks"):
            continue
        dest = seam / rel
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(path, dest)
    shutil.copyfile(GEN, root / "mkpatch.py")

    goroot = root / "goroot"
    (goroot / "src" / "runtime").mkdir(parents=True)
    (goroot / "VERSION").write_text(version + "\n")
    (goroot / "src" / "runtime" / "proc.go").write_text(
        "package runtime\n\nfunc proc() {}\n")
    target = goroot / "src" / TARGET
    target.parent.mkdir(parents=True, exist_ok=True)
    # The banner is inserted before the package clause; real GOROOT files have
    # a copyright header, so give the fixture one too.
    target.write_text("// synthetic test source\n\n" + source)
    hook_path = seam / "hooks" / pathlib.Path(TARGET).with_suffix(".hook")
    hook_path.parent.mkdir(parents=True, exist_ok=True)
    hook_path.write_text(hook)
    return goroot, hook_path


def run(root: pathlib.Path, goroot: pathlib.Path, out: str, *args: str):
    proc = subprocess.run(
        [sys.executable, str(root / "mkpatch.py"), "--goroot", str(goroot),
         "-o", str(root / out), *args],
        cwd=root, text=True, capture_output=True,
    )
    return proc, root / out


def need(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def need_text(haystack: str, needle: str) -> None:
    need(needle in haystack, f"output does not contain {needle!r}:\n{haystack}")


@case
def midline_anchor_fails():
    source = text(
        "package sync",
        "",
        "func TryLock() bool {",
        "\tif !atomic.CompareAndSwapInt32(&m.state, old, old|mutexLocked) {",
        "\t\treturn false",
        "\t}",
        "\treturn true",
        "}",
    )
    # The source line is indented by one tab; this anchor has none, so it only
    # matches mid-line. The old generator counted it anywhere and changed nothing.
    hook = text(
        "@@ after\tif !atomic.CompareAndSwapInt32(&m.state, old, old|mutexLocked) {",
        "\t\tdstLockWait(unsafe.Pointer(m), dstLockTry)",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook)
        proc, _ = run(pathlib.Path(td), goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"mid-line anchor was accepted:\n{log}")
        need_text(log, "matches only mid-line")
        need_text(log, f"{HOOK_ID}:1")


@case
def duplicate_anchor_fails():
    source = text(
        "package sync",
        "",
        "func target() {",
        "\tbody()",
        "}",
        "",
        "// func target() {",
    )
    # One occurrence starts a line, the second is inside the comment. The old
    # count saw two anywhere and replaced only one, then reported success.
    hook = text(
        "@@ after*2\tfunc target() {",
        "\tduplicateHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook)
        proc, _ = run(pathlib.Path(td), goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"duplicate anchor was accepted:\n{log}")
        need_text(log, f"{HOOK_ID}:1")
        need_text(log, "expected 2 whole-line occurrence(s)")
        need_text(log, "found 1")


@case
def missing_insertion_fails():
    source = text(
        "package sync",
        "",
        "func f() {",
        "\tbody()",
        "}",
    )
    # A replace whose block is identical to its anchor changes nothing. The old
    # generator called that a successful patch.
    hook = text(
        "@@ replace\tfunc f() {",
        "func f() {",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook)
        proc, _ = run(pathlib.Path(td), goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"a no-op replacement was accepted:\n{log}")
        need_text(log, f"{HOOK_ID}:1")
        need_text(log, "made no change")


@case
def omit_removes_exactly_one_recipe():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
        "",
        "func beta() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
        "@@ after\tfunc beta() {",
        "\tbetaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook)
        base, base_out = run(root, goroot, "base")
        need(base.returncode == 0, f"baseline generation failed:\n{base.stdout}{base.stderr}")
        base_go = (base_out / TARGET).read_text()
        need("\talphaHook()" in base_go and "\tbetaHook()" in base_go,
             "baseline is missing an inserted block")
        need(f"$GOROOT/src/{TARGET}" in base_go,
             "banner does not use the $GOROOT placeholder")
        need(str(goroot) not in base_go,
             "banner embeds the absolute GOROOT path")

        proc, omit_out = run(root, goroot, "omit", "--omit", f"{HOOK_ID}:1")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0, f"--omit failed:\n{log}")
        need_text(log, f"recipe omitted  {HOOK_ID}:1")
        omitted_go = (omit_out / TARGET).read_text()
        need("\talphaHook()" not in omitted_go, "the omitted recipe was still applied")
        need("\tbetaHook()" in omitted_go, "--omit removed more than the named recipe")
        need(omitted_go == base_go.replace("\talphaHook()\n", "", 1),
             "--omit changed more than the named recipe's insertion")


@case
def list_recipes_prints_stable_ids():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
        "",
        "func beta() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
        "@@ after\tfunc beta() {",
        "\tbetaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook)
        proc, _ = run(pathlib.Path(td), goroot, "out", "--list-recipes")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0, f"--list-recipes failed:\n{log}")
        lines = [line for line in proc.stdout.splitlines() if line.strip()]
        need(f"{HOOK_ID}:1\t{TARGET}\tafter" in lines,
             f"missing first recipe ID in {lines!r}")
        need(f"{HOOK_ID}:3\t{TARGET}\tafter" in lines,
             f"missing second recipe ID in {lines!r}")


@case
def guard_skip_is_reported_by_id():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
        "",
        "func beta() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
        "@@ after[go>=1.99]\tfunc beta() {",
        "\tbetaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook)
        proc, out = run(root, goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0, f"guarded generation failed:\n{log}")
        need_text(log, f"recipe skipped  {HOOK_ID}:3")
        need_text(log, "guard go>=1.99")
        generated = (out / TARGET).read_text()
        need("\talphaHook()" in generated, "the unguarded recipe was not applied")
        need("\tbetaHook()" not in generated, "the guarded recipe was applied")


@case
def unsupported_version_fails_closed():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook, version="go1.26.6")
        proc, _ = run(pathlib.Path(td), goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"unsupported toolchain was accepted:\n{log}")
        need_text(log, "unsupported toolchain go1.26.6")
        need_text(log, "go1.27.3")
        need_text(log, "SUPPORTED_GO")


@case
def future_version_fails_closed():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook, version="go1.27.5")
        proc, _ = run(pathlib.Path(td), goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"an unknown future toolchain was accepted:\n{log}")
        need_text(log, "unsupported toolchain go1.27.5")
        need_text(log, "go1.27.4")
        need_text(log, "SUPPORTED_GO")


@case
def patched_tree_fails_closed():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
    )
    # A custom tree names different sources than stock go1.27.4. Parsing the
    # release triple alone would accept it and insert duplicate hooks.
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook,
                            version="go1.27.4-dst.17")
        proc, _ = run(pathlib.Path(td), goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"a patched toolchain was accepted:\n{log}")
        need_text(log, "unsupported toolchain go1.27.4-dst.17")
        need_text(log, "names a patched tree")
        need_text(log, "not a stock Go release")


@case
def supported_versions_are_listed_primary_first():
    proc = subprocess.run([sys.executable, str(GEN), "--supported"],
                          text=True, capture_output=True)
    need(proc.returncode == 0, f"--supported failed:\n{proc.stdout}{proc.stderr}")
    versions = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
    need(versions[:2] == ["go1.27.4", "go1.27.3"],
         f"--supported = {versions!r}, want go1.27.4 then go1.27.3")
    need("go1.27.3" in versions, "go1.27.3 is no longer supported")


@case
def patch_is_tracked_per_version():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook, version="go1.27.4")
        proc, out = run(root, goroot, "out")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0, f"generation failed:\n{log}")
        patch = out / "goroot-go1.27.4.patch"
        need(patch.is_file(), f"missing {patch}; files: {sorted(p.name for p in out.iterdir())}")
        need_text(patch.read_text(), "# generated by mkpatch.py against go1.27.4")
        need(not (out / "goroot.patch").exists(),
             "generation still wrote the old single-toolchain goroot.patch")


@case
def unknown_omit_id_fails():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
    )
    hook = text(
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        goroot, _ = fixture(pathlib.Path(td), source, hook)
        proc, _ = run(pathlib.Path(td), goroot, "out",
                      "--omit", f"{HOOK_ID}:99")
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"an unknown --omit ID was accepted:\n{log}")
        need_text(log, "unknown recipe")
        need_text(log, "--list-recipes")


@case
def guard_selftest_passes():
    proc = subprocess.run([sys.executable, str(GEN), "--selftest"],
                          text=True, capture_output=True)
    need(proc.returncode == 0, f"--selftest failed:\n{proc.stdout}{proc.stderr}")
    need_text(proc.stdout, "GUARDSELFTEST PASS")


def main() -> int:
    need(GEN.is_file(), f"generator not found: {GEN}")
    print(f"mkpatch selftest: {GEN}")
    failed = 0
    for fn in CASES:
        try:
            fn()
            print(f"  ok   {fn.__name__}")
        except AssertionError as exc:
            failed += 1
            print(f"  FAIL {fn.__name__}: {exc}")
    if failed:
        print(f"SELFTEST FAIL ({failed}/{len(CASES)} cases)")
        return 1
    print(f"SELFTEST PASS ({len(CASES)} cases)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
