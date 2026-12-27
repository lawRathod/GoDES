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

import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
GEN = pathlib.Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else HERE / "mkpatch.py"
# The seam belongs to the generator under test: pointing the harness at
# another checkout's mkpatch.py must also use that checkout's hooks.
REAL_SEAM = GEN.parent / "_seam"
# The checkout under test, for packages outside runtime_overlay.
REPO = GEN.parent.parent
# The evaluator is part of this harness, not the candidate generator, so an
# older generator can be tested without it.
PLATFORM_TOOL = HERE / "platformtool.go"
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
            version: str = VERSION, target: str = TARGET,
            extras: dict[str, str] | None = None) -> tuple[pathlib.Path, pathlib.Path]:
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
    if PLATFORM_TOOL.is_file():
        shutil.copyfile(PLATFORM_TOOL, root / "platformtool.go")

    goroot = root / "goroot"
    (goroot / "src" / "runtime").mkdir(parents=True)
    (goroot / "VERSION").write_text(version + "\n")
    (goroot / "src" / "runtime" / "proc.go").write_text(
        "package runtime\n\nfunc proc() {}\n")
    # The banner is inserted before the package clause; real GOROOT files have
    # a copyright header, so give the fixture one too.
    sources = {target: source}
    sources.update(extras or {})
    for rel, body in sources.items():
        path = goroot / "src" / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("// synthetic test source\n\n" + body)
    hook_path = seam / "hooks" / pathlib.Path(target).with_suffix(".hook")
    hook_path.parent.mkdir(parents=True, exist_ok=True)
    hook_path.write_text(hook)
    return goroot, hook_path


def run(root: pathlib.Path, goroot: pathlib.Path, out: str, *args: str,
        env: dict[str, str] | None = None):
    proc = subprocess.run(
        [sys.executable, str(root / "mkpatch.py"), "--goroot", str(goroot),
         "-o", str(root / out), "--no-modules", *args],
        cwd=root, text=True, capture_output=True,
        env={**os.environ, **(env or {})},
    )
    return proc, root / out


def run_with_targets(root: pathlib.Path, goroot: pathlib.Path, out: str,
                     targets: tuple, *args: str,
                     env: dict[str, str] | None = None):
    """Run main() with SUPPORTED_TARGETS replaced, to exercise a future matrix."""
    argv = [str(root / "mkpatch.py"), "--goroot", str(goroot),
            "-o", str(root / out), "--no-modules", *args]
    script = (
        "import sys\n"
        f"sys.path.insert(0, {str(root)!r})\n"
        "import mkpatch\n"
        f"mkpatch.SUPPORTED_TARGETS = {targets!r}\n"
        f"sys.argv = {argv!r}\n"
        "sys.exit(mkpatch.main())\n"
    )
    proc = subprocess.run([sys.executable, "-c", script], cwd=root,
                          text=True, capture_output=True,
                          env={**os.environ, **(env or {})})
    return proc, root / out


def need(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def need_text(haystack: str, needle: str) -> None:
    need(needle in haystack, f"output does not contain {needle!r}:\n{haystack}")


def go_env(*keys: str) -> list[str]:
    proc = subprocess.run(["go", "env", *keys], text=True, capture_output=True,
                          env={**os.environ, "GOTOOLCHAIN": "local"})
    need(proc.returncode == 0, f"go env {' '.join(keys)} failed:\n{proc.stderr}")
    return proc.stdout.split()


def real_overlay(root: pathlib.Path) -> pathlib.Path:
    """Generate the real overlay from this machine's GOROOT into root/overlay."""
    out = root / "overlay"
    proc = subprocess.run(
        [sys.executable, str(GEN), "-o", str(out)],
        cwd=root, text=True, capture_output=True,
        env={**os.environ, "GOTOOLCHAIN": "local"},
    )
    log = proc.stdout + proc.stderr
    need(proc.returncode == 0, f"real overlay generation failed:\n{log}")
    need((out / "overlay.json").is_file(), f"no overlay.json in {out}:\n{log}")
    return out


def trivial_module(root: pathlib.Path) -> None:
    root.mkdir(parents=True, exist_ok=True)
    (root / "go.mod").write_text("module trivial\n\ngo 1.27.3\n")
    (root / "main.go").write_text("package main\n\nfunc main() {}\n")


def build_env(**extra: str) -> dict[str, str]:
    env = {**os.environ, "GOTOOLCHAIN": "local", "GOFLAGS": ""}
    env.pop("GOOS", None)
    env.pop("GOARCH", None)
    env.update(extra)
    return env


def foreign_overlay(overlay: pathlib.Path, root: pathlib.Path) -> pathlib.Path:
    """The real overlay map with every key rebased onto a GOROOT that is not here."""
    data = json.loads((overlay / "overlay.json").read_text())
    goroot = pathlib.Path(go_env("GOROOT")[0])
    prefix = str(goroot)
    foreign_prefix = str(root / "foreign-goroot")
    replace = {}
    module_prefix = str(REPO / "third_party")
    for key, value in data["Replace"].items():
        if key.startswith(module_prefix):
            replace[key] = value
            continue
        need(key.startswith(prefix),
             f"overlay key {key!r} does not start with {prefix!r} or {module_prefix!r}")
        replace[foreign_prefix + key[len(prefix):]] = value
    path = root / "foreign-overlay.json"
    path.write_text(json.dumps({"Replace": replace}, indent=2, sort_keys=True) + "\n")
    return path


def seam_stamp_module(root: pathlib.Path) -> pathlib.Path:
    """A module that only imports the shared seam probe under -tags dstseam."""
    mod = root / "seamstamp"
    mod.mkdir(parents=True)
    (mod / "go.mod").write_text(
        "module github.com/lawRathod/GoDES/seamstamp\n\ngo 1.27.3\n\n"
        "require github.com/lawRathod/GoDES v0.0.0\n\n"
        f"replace github.com/lawRathod/GoDES => {REPO}\n")
    (mod / "main.go").write_text(
        "package main\n\n"
        'import _ "github.com/lawRathod/GoDES/internal/seam"\n\n'
        "func main() {}\n")
    return mod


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
        first = next((line for line in lines
                      if line.startswith(f"{HOOK_ID}:1\t{TARGET}\tafter")), "")
        second = next((line for line in lines
                       if line.startswith(f"{HOOK_ID}:3\t{TARGET}\tafter")), "")
        need(first, f"missing first recipe ID in {lines!r}")
        need(second, f"missing second recipe ID in {lines!r}")
        for field in ("compiled=", "declared=", "group="):
            need_text(first, field)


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
        need_text(log, "SUPPORTED_TARGETS")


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
        need_text(log, "SUPPORTED_TARGETS")


@case
def check_anchors_reports_every_miss_on_a_development_tree():
    source = text(
        "package sync",
        "",
        "func alpha() {",
        "\tbody()",
        "}",
    )
    # Guards must see the version goversion names: go<1.99 is skipped and
    # go>=1.99 is checked.
    hook = text(
        "@@ after\tfunc gone() {",
        "\tgoneHook()",
        "@@ after\tfunc alpha() {",
        "\talphaHook()",
        "@@ after\tfunc alsoGone() {",
        "\talsoGoneHook()",
        "@@ after[go<1.99]\tfunc old() {",
        "\toldHook()",
        "@@ after[go>=1.99]\tfunc missingOnTip() {",
        "\ttipHook()",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, hook_path = fixture(root, source, hook, extras={
            "internal/goversion/goversion.go":
                "package goversion\n\nconst Version = 99\n"})
        (goroot / "VERSION").unlink()
        proc, out = run(root, goroot, "out", "--check-anchors")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 1, f"want exit 1, got {proc.returncode}:\n{log}")
        for line in (1, 5, 9):
            need_text(log, f"ANCHOR FAIL {HOOK_ID}:{line}:")
        need_text(log, "anchors: 1 of 4 recipes match go1.99")
        need(not out.exists(), "--check-anchors generated an overlay")

        hook_path.write_text(text("@@ after\tfunc alpha() {", "\talphaHook()"))
        proc, _ = run(root, goroot, "out", "--check-anchors")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0, f"matching recipes failed:\n{log}")
        need_text(log, "anchors: 1 of 1 recipes match go1.99")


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


@case
def unsupported_target_fails_closed():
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
                      env={"GOOS": "darwin", "GOARCH": "arm64"})
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0, f"an unsupported GOOS/GOARCH was accepted:\n{log}")
        need_text(log, "unsupported target go1.27.3/darwin/arm64")
        need_text(log, "GOOS/GOARCH come from the environment")
        need_text(log, "SUPPORTED_TARGETS")


@case
def supported_env_target_is_honoured():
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
    targets = (
        ("go1.27.3", "linux", "amd64"),
        ("go1.27.3", "darwin", "arm64"),
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook)
        proc, out = run_with_targets(root, goroot, "out", targets,
                                     env={"GOOS": "darwin", "GOARCH": "arm64"})
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0,
             f"a supported GOOS/GOARCH from the environment was rejected:\n{log}")
        meta = json.loads((out / "overlay.meta.json").read_text())
        need((meta.get("goos"), meta.get("goarch")) == ("darwin", "arm64"),
             f"meta target = {meta.get('goos')}/{meta.get('goarch')}, "
             f"want darwin/arm64")


@case
def supported_targets_are_listed():
    proc = subprocess.run([sys.executable, str(GEN), "--supported-targets"],
                          text=True, capture_output=True)
    need(proc.returncode == 0,
         f"--supported-targets failed:\n{proc.stdout}{proc.stderr}")
    targets = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
    need(targets[:2] == ["go1.27.4/linux/amd64", "go1.27.3/linux/amd64"],
         f"--supported-targets = {targets!r}")


@case
def linux_only_target_without_declaration_fails():
    source = text(
        "//go:build linux",
        "",
        "package syscall",
        "",
        "func Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {",
        "\treturn 0, 0, 0",
        "}",
    )
    hook = text(
        "@@ after\tfunc Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {",
        "\t_ = dstTrapHook(trap, a1)",
    )
    targets = (
        ("go1.27.3", "linux", "amd64"),
        ("go1.27.3", "darwin", "arm64"),
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook, target="syscall/syscall_linux.go")
        proc, _ = run_with_targets(root, goroot, "out", targets)
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0,
             f"a linux-only hook without a declaration was accepted:\n{log}")
        need_text(log, "hooks/syscall/syscall_linux.hook:1")
        need_text(log, "not compiled for supported target go1.27.3/darwin/arm64")
        need_text(log, "declares no platforms")
        need_text(log, "[goos=linux,goarch=amd64]")


@case
def missing_flavour_for_supported_target_fails():
    source = text(
        "//go:build linux",
        "",
        "package syscall",
        "",
        "func Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {",
        "\treturn 0, 0, 0",
        "}",
    )
    hook = text(
        "@@ after[goos=linux,goarch=amd64,group=syscall-trap]\tfunc Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {",
        "\t_ = dstTrapHook(trap, a1)",
    )
    targets = (
        ("go1.27.3", "linux", "amd64"),
        ("go1.27.3", "darwin", "arm64"),
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook, target="syscall/syscall_linux.go")
        proc, _ = run_with_targets(root, goroot, "out", targets)
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0,
             f"a group with a missing flavour was accepted:\n{log}")
        need_text(log, "recipe group 'syscall-trap' has no flavour")
        need_text(log, "go1.27.3/darwin/arm64")
        need_text(log, "[goos=darwin,goarch=arm64,group=syscall-trap]")


@case
def declared_platform_must_compile_the_target():
    source = text(
        "//go:build linux && amd64",
        "",
        "package syscall",
        "",
        "func Fsync(fd int) (err error) {",
        "\treturn nil",
        "}",
    )
    hook = text(
        "@@ after[goos=linux,goarch=arm64,group=syscall-fsync]\tfunc Fsync(fd int) (err error) {",
        "\treturn dstIOFaultSys(dstIOOpFsync, int32(fd), 0)",
    )
    targets = (
        ("go1.27.3", "linux", "amd64"),
        ("go1.27.3", "linux", "arm64"),
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook,
                            target="syscall/zsyscall_linux_amd64.go")
        proc, _ = run_with_targets(root, goroot, "out", targets)
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0,
             f"a declaration on a non-compiled platform was accepted:\n{log}")
        need_text(log, "declares linux/arm64")
        need_text(log, "is not compiled for that platform")
        need_text(log, "filename suffix or //go:build constraint")


@case
def list_recipes_reports_platform_coverage():
    source = text(
        "//go:build linux",
        "",
        "package syscall",
        "",
        "func Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {",
        "\treturn 0, 0, 0",
        "}",
    )
    hook = text(
        "@@ after[go>=1.27][goos=linux,goarch=amd64,group=syscall-trap]\tfunc Syscall(trap, a1, a2, a3 uintptr) (r1, r2 uintptr, err Errno) {",
        "\t_ = dstTrapHook(trap, a1)",
    )
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        goroot, _ = fixture(root, source, hook, target="syscall/syscall_linux.go")
        proc, _ = run(root, goroot, "out", "--list-recipes")
        log = proc.stdout + proc.stderr
        need(proc.returncode == 0, f"--list-recipes failed:\n{log}")
        line = next((ln for ln in proc.stdout.splitlines()
                     if ln.startswith("hooks/syscall/syscall_linux.hook:1\t")), "")
        need(line, f"missing the platform-specific recipe in {proc.stdout!r}")
        need_text(line, "compiled=linux/amd64")
        need_text(line, "declared=linux/amd64")
        need_text(line, "group=syscall-trap")


@case
def overlay_records_toolchain_and_target():
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        overlay = real_overlay(pathlib.Path(td))
        meta_path = overlay / "overlay.meta.json"
        need(meta_path.is_file(),
             f"generation did not write {meta_path}; files: "
             f"{sorted(p.name for p in overlay.iterdir())}")
        meta = json.loads(meta_path.read_text())
        version = go_env("GOVERSION")[0]
        goos, goarch = go_env("GOOS", "GOARCH")
        need(meta.get("go") == version,
             f"meta go = {meta.get('go')!r}, want {version!r}")
        need((meta.get("goos"), meta.get("goarch")) == (goos, goarch),
             f"meta target = {meta.get('goos')}/{meta.get('goarch')}, "
             f"want {goos}/{goarch}")
        need("go1.27.4/linux/amd64" in meta.get("supported_targets", []),
             f"meta supported_targets = {meta.get('supported_targets')!r}")


@case
def cross_compile_unsupported_target_fails():
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        overlay = real_overlay(root)
        mod = root / "trivial"
        trivial_module(mod)
        proc = subprocess.run(
            ["go", "build", f"-overlay={overlay / 'overlay.json'}",
             "-o", str(root / "trivial-cross"), "."],
            cwd=mod, text=True, capture_output=True,
            env=build_env(GOOS="darwin", GOARCH="arm64", CGO_ENABLED="0"),
        )
        log = proc.stdout + proc.stderr
        need(proc.returncode != 0,
             f"GOOS=darwin GOARCH=arm64 built with the overlay:\n{log}")
        need_text(log, "GoDES overlay:")
        need_text(log, "linux/amd64")
        need_text(log, "run make overlay")


@case
def dstseam_build_needs_the_overlay():
    need((REPO / "internal" / "seam" / "seam_dstseam.go").is_file(),
         f"no internal/seam package under {REPO}")
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        overlay = real_overlay(root)
        mod = seam_stamp_module(root)

        plain = subprocess.run(
            ["go", "build", "-o", str(root / "plain"), "."],
            cwd=mod, text=True, capture_output=True, env=build_env(),
        )
        need(plain.returncode == 0,
             f"an untagged build without the overlay failed:\n"
             f"{plain.stdout}{plain.stderr}")

        valid = subprocess.run(
            ["go", "build", "-tags", "dstseam",
             f"-overlay={overlay / 'overlay.json'}", "-o", str(root / "valid"), "."],
            cwd=mod, text=True, capture_output=True, env=build_env(),
        )
        need(valid.returncode == 0,
             f"a dstseam build with the matching overlay failed:\n"
             f"{valid.stdout}{valid.stderr}")

        foreign = foreign_overlay(overlay, root)
        bad = subprocess.run(
            ["go", "build", "-tags", "dstseam",
             f"-overlay={foreign}", "-o", str(root / "foreign"), "."],
            cwd=mod, text=True, capture_output=True, env=build_env(),
        )
        log = bad.stdout + bad.stderr
        need(bad.returncode != 0,
             f"a dstseam build with a foreign-GOROOT overlay map succeeded:\n{log}")
        need_text(log, "dstOverlayStamp")


@case
def stale_toolchain_overlay_fails_loudly():
    with tempfile.TemporaryDirectory(prefix="mkpatch-selftest-") as td:
        root = pathlib.Path(td)
        overlay = real_overlay(root)
        guard = overlay / "runtime" / "zz_seam_toolchain.go"
        need(guard.is_file(),
             f"generation did not write {guard}; files under runtime: "
             f"{sorted(p.name for p in (overlay / 'runtime').iterdir())}")
        version = go_env("GOVERSION")[0]
        stale = "go1.27.3" if version != "go1.27.3" else "go1.27.4"
        text = guard.read_text()
        old = f'const dstOverlayGoVersion = "{version}"'
        need(old in text, f"{guard} does not record {version}:\n{text}")
        guard.write_text(text.replace(old, f'const dstOverlayGoVersion = "{stale}"', 1))

        mod = root / "trivial"
        trivial_module(mod)
        binary = root / "trivial-stale"
        build = subprocess.run(
            ["go", "build", f"-overlay={overlay / 'overlay.json'}",
             "-o", str(binary), "."],
            cwd=mod, text=True, capture_output=True, env=build_env(),
        )
        need(build.returncode == 0,
             f"building the relabelled overlay failed before startup:\n"
             f"{build.stdout}{build.stderr}")
        run_proc = subprocess.run([str(binary)], text=True, capture_output=True,
                                  env=build_env())
        log = run_proc.stdout + run_proc.stderr
        need(run_proc.returncode != 0,
             f"a stale overlay ran to completion:\n{log}")
        need_text(log, f"GoDES overlay was generated for {stale}")
        need_text(log, "run `make overlay` with the active toolchain")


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
