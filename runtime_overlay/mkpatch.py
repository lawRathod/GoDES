#!/usr/bin/env python3
"""Generate a simulation-determinism overlay for the installed Go toolchain.

Runtime-only. The overlay is built from two tables:

  EDITS    exact textual substitutions in existing GOROOT files
  MODULES  whole files ADDED to package runtime, from runtime_overlay/_seam/

A module holds machinery; a substitution holds a 1-3 line hook that calls
into it. Every substitution
asserts it matched exactly once, and a file may appear only once in EDITS --
entries are applied to the *pristine* original, so a duplicate file entry would
silently discard the earlier one.

Not a fork. The stock `go` command builds the runtime from the sources named in
the overlay (see `go help build`), so the patched runtime is reached with
-overlay=... and no rebuilt toolchain, no GOTOOLCHAIN, no distribution.

Design. A draw is a pure function of its ADDRESS -- (actor, site, ordinal) --
not the next value of a stream:

    actor    a goroutine's spawn-path hash, assigned in newproc1 from its
             parent. The same goroutine has the same identity in every run.
    site     which decision: runq / shuffle / select / map / timer / rand /
             cheap / crypto
    ordinal  how many times this goroutine has reached that site

dstSeedState == 0 disables everything: each site then calls the exact stock
function it called before, so an unseeded build behaves like upstream.

Assumes GOMAXPROCS=1 inside a testing/synctest bubble: the per-goroutine
counters are plain fields, not atomics.

Usage:
    mkpatch.py [-o OUTDIR] [--goroot DIR]
"""

import argparse
import difflib
import json
import pathlib
import re
import subprocess
import sys

# ---------------------------------------------------------------- the seam ---

SEAM_DIR = pathlib.Path(__file__).parent / "_seam"

# The overlay is generated for, and only for, this toolchain. Bumping Go means
# bumping this pin (and re-checking the hook anchors) in the same commit.
REQUIRED_GO = "go1.27.3"

MODULES = [
    ("base.go", "runtime/zz_seam_base.go"),
    ("trace.go", "runtime/zz_seam_trace.go"),
    ("instruments.go", "runtime/zz_seam_instruments.go"),
    ("faults.go", "runtime/zz_seam_faults.go"),
    ("net/net.go", "net/zz_seam_net.go"),
    ("adopt.go", "runtime/zz_seam_adopt.go"),
    ("poll/poll.go", "internal/poll/zz_seam_io.go"),
    ("syscallio/seam.go", "syscall/zz_seam_io.go"),
]

# Modules that exist only to inject faults. --no-faults omits them (and their
# hooks), so fault code can be provably absent from a determinism-only build.
FAULT_MODULES: set[str] = {"faults.go", "poll/poll.go", "syscallio/seam.go"}

# ------------------------------------------------- the g struct additions ---


HOOKS_DIR = SEAM_DIR / "hooks"
FAULT_HOOKS_DIR = SEAM_DIR / "faulthooks"

MARKER = re.compile(r"^(after|before|replace)(?:\*(\d+))?(?:\[([^\]]+)\])?(?:\t(.*)| <<<)$")


def die(msg: str) -> None:
    print(f"FATAL: {msg}", file=sys.stderr)
    sys.exit(1)


def count_at_line_start(text: str, pat: str) -> int:
    """Occurrences of pat that begin a line.

    An anchor must start a line: an under-indented anchor otherwise matches the TAIL of a
    line that is indented more, and str.replace then eats that line's indentation -- a
    silent mis-edit. (Found by diffing the patched file against the pristine one; the exact
    occurrence count still read 1, so the count guard could not see it.)
    """
    n = 0
    start = 0
    while True:
        i = text.find(pat, start)
        if i < 0:
            return n
        if i == 0 or text[i - 1] == "\n":
            n += 1
        start = i + 1


def replace_at_line_start(text: str, pat: str, new: str) -> str:
    """As count_at_line_start, but performs the substitution."""
    out, start = [], 0
    while True:
        i = text.find(pat, start)
        if i < 0:
            out.append(text[start:])
            return "".join(out)
        if i == 0 or text[i - 1] == "\n":
            out.append(text[start:i])
            out.append(new)
            start = i + len(pat)
        else:
            out.append(text[start:i + 1])
            start = i + 1


def parse_go_version(v: str) -> tuple:
    """(major, minor, patch) from "go1.26.6" / "1.26" -- missing parts are zero."""
    v = v.strip().removeprefix("go")
    parts = []
    for chunk in v.split(".")[:3]:
        digits = "".join(c for c in chunk if c.isdigit())
        parts.append(int(digits) if digits else 0)
    while len(parts) < 3:
        parts.append(0)
    return tuple(parts)


GUARD = re.compile(r"^go\s*(>=|<=|==|!=|>|<)\s*(\d+(?:\.\d+)*)$")


def guard_ok(guards: str, target: str) -> bool:
    """Whether every comma-separated guard holds for the target version."""
    have = parse_go_version(target)
    for one in guards.split(","):
        m = GUARD.match(one.strip())
        if not m:
            die(f"malformed version guard {one!r} (want e.g. go>=1.27, comma-separated)")
        op, want = m.group(1), parse_go_version(m.group(2))
        cmp = (have > want) - (have < want)
        ok = {">": cmp > 0, ">=": cmp >= 0, "<": cmp < 0, "<=": cmp <= 0,
              "==": cmp == 0, "!=": cmp != 0}[op]
        if not ok:
            return False
    return True


def guard_selftest() -> int:
    """Check the comparison, since a wrong guard silently skips an injection."""
    cases = [
        ("go>=1.27", "go1.27.1", True), ("go>=1.27", "go1.26.6", False),
        ("go<1.27", "go1.26.6", True), ("go<1.27", "go1.27.1", False),
        ("go<1.27", "go1.26", True), ("go>=1.26,go<1.27", "go1.26.6", True),
        ("go>=1.26,go<1.27", "go1.27.1", False), ("go==1.26.6", "go1.26.6", True),
        ("go!=1.26.6", "go1.26.6", False), ("go>1.26.6", "go1.26.6", False),
    ]
    bad = [f"{g} vs {t}: want {w}, got {guard_ok(g, t)}"
           for g, t, w in cases if guard_ok(g, t) != w]
    if bad:
        for b in bad:
            print(f"GUARDSELFTEST FAIL {b}")
        return 1
    print(f"GUARDSELFTEST PASS ({len(cases)} version comparisons)")
    return 0


def parse_recipe(path: pathlib.Path) -> list:
    """[(old, new, want)] for one recipe file, anchors reconstructed."""
    lines = path.read_text().splitlines(keepends=True)
    out, i = [], 0
    while i < len(lines):
        line = lines[i]
        if line.startswith("#") or not line.strip():
            i += 1
            continue
        if not line.startswith("@@ "):
            die(f"{path}:{i + 1}: expected an @@ marker, got {line!r}")
        m = MARKER.match(line[3:].rstrip("\n"))
        if not m:
            die(f"{path}:{i + 1}: malformed marker: {line!r}")
        mode, want, guards = m.group(1), int(m.group(2) or 1), m.group(3)
        inline = m.group(4)
        i += 1
        if inline is None:  # <<< ... >>> block anchor
            anchor = []
            while i < len(lines) and lines[i].rstrip("\n") != ">>>":
                anchor.append(lines[i])
                i += 1
            if i == len(lines):
                die(f"{path}: unterminated <<< anchor")
            i += 1
        else:
            anchor = [inline + "\n"]
        block = []
        while i < len(lines) and not lines[i].startswith("@@ "):
            block.append(lines[i])
            i += 1
        if not block:
            die(f"{path}: empty block for anchor {anchor!r}")
        a, b = "".join(anchor), "".join(block)
        if not b.endswith("\n"):
            b += "\n"
        if mode == "after":
            out.append((a, a + b, want, mode, guards))
        elif mode == "before":
            out.append((a, b + a, want, mode, guards))
        else:
            out.append((a, b, want, mode, guards))
    return out


def load_recipes(include_faults: bool) -> dict:
    """{rel: [(old, new, want, mode, guards)]}. hooks first, then faulthooks -- the one
    intended merge, so a file may appear in both directories."""
    recipes: dict = {}
    roots = [HOOKS_DIR, FAULT_HOOKS_DIR] if include_faults else [HOOKS_DIR]
    for root in roots:
        if not root.is_dir():
            die(f"{root} is missing")
        for path in sorted(root.rglob("*.hook")):
            rel = str(path.relative_to(root))[: -len(".hook")] + ".go"
            if rel in recipes and root is HOOKS_DIR:
                die(f"{rel} appears twice under {HOOKS_DIR}; merge them")
            recipes.setdefault(rel, []).extend(parse_recipe(path))
    if not recipes:
        die("no hook recipes found")
    return recipes


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("-o", "--out", default=str(pathlib.Path(__file__).parent / "patch"))
    ap.add_argument("--goroot", default=None)
    ap.add_argument("--selftest", action="store_true",
                    help="check the version-guard comparison and exit")
    ap.add_argument("--no-faults", action="store_true",
                    help="omit fault-injection modules and their hooks")
    args = ap.parse_args()
    if args.selftest:
        return guard_selftest()

    goroot = pathlib.Path(args.goroot or subprocess.run(
        ["go", "env", "GOROOT"], capture_output=True, text=True, check=True
    ).stdout.strip())
    if not (goroot / "src" / "runtime" / "proc.go").is_file():
        print(f"FATAL: {goroot} does not look like a GOROOT", file=sys.stderr)
        return 1

    incomplete = SEAM_DIR / "RECIPES_INCOMPLETE"
    if incomplete.is_file():
        die("recipe migration incomplete -- delete this note only after the"
            " round-trip passes:\n" + incomplete.read_text().strip())

    version_file = goroot / "VERSION"
    if version_file.is_file() and version_file.read_text().strip():
        version = version_file.read_text().strip().splitlines()[0].strip()
    else:
        version = subprocess.run(["go", "env", "GOVERSION"], capture_output=True,
                                 text=True, check=True).stdout.strip()
    if parse_go_version(version) != parse_go_version(REQUIRED_GO):
        die(f"unsupported toolchain {version}: this seam is pinned to {REQUIRED_GO}. "
            f"Install {REQUIRED_GO} or update REQUIRED_GO in mkpatch.py "
            f"(and re-check the hook anchors).")

    out = pathlib.Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=True)

    banner = (
        "// Code generated by runtime_overlay/mkpatch.py from "
        "{goroot}/src/{rel} ({version}). DO NOT EDIT.\n"
        "// Edit the EDITS table in mkpatch.py and re-run it instead; edits made\n"
        "// here are discarded on the next run.\n"
    )
    banner_added = (
        "// Code generated by runtime_overlay/mkpatch.py from "
        "runtime_overlay/_seam/{src_name} ({version}). DO NOT EDIT.\n"
        "// Edit runtime_overlay/_seam/{src_name} and re-run it instead; edits made\n"
        "// here are discarded on the next run.\n"
    )

    edits_by_rel = load_recipes(not args.no_faults)

    replace = {}
    diffs = []
    for rel, edits in edits_by_rel.items():
        src_path = goroot / "src" / rel
        original = src_path.read_text()
        patched = original
        skipped = 0
        for old, new, want, mode, guards in edits:
            if guards and not guard_ok(guards, version):
                skipped += 1
                continue
            if mode != "before":
                got = patched.count(old)
            else:
                got = count_at_line_start(patched, old)
                if got != want and patched.count(old) > got:
                    print(f"FATAL: {rel}: {mode} anchor {old!r} matches only mid-line "
                          f"(under-indented relative to the source). Add the missing leading "
                          f"tab, or use a <<< block anchor.", file=sys.stderr)
                    return 1
            if got != want:
                print(f"FATAL: {rel}: expected {want} occurrence(s) of {old!r}, "
                      f"found {got}.\n       The patch no longer applies to {version}. "
                      f"Edit EDITS in {pathlib.Path(__file__).name}.", file=sys.stderr)
                return 1
            patched = replace_at_line_start(patched, old, new)
        m = re.search(r"\npackage [A-Za-z_][A-Za-z0-9_]*\n", patched)
        if not m:
            print(f"FATAL: {rel}: no package clause to anchor the banner", file=sys.stderr)
            return 1
        patched = (patched[: m.start()] + "\n"
                   + banner.format(goroot=goroot, rel=rel, version=version)
                   + patched[m.start() + 1 :])

        dst_path = out / rel
        dst_path.parent.mkdir(parents=True, exist_ok=True)
        dst_path.write_text(patched)

        diffs.append("".join(difflib.unified_diff(
            original.splitlines(keepends=True),
            patched.splitlines(keepends=True),
            fromfile=f"a/src/{rel}", tofile=f"b/src/{rel}")))
        replace[str(src_path)] = str(dst_path)
        note = f", {skipped} skipped by version guard" if skipped else ""
        print(f"  patched {rel} ({len(edits) - skipped}/{len(edits)} recipes{note})")

    # Which modules this run emits. --no-faults drops the fault-only ones --
    # and their hooks, which the merge above already excluded.
    emitted = [(s, d) for s, d in MODULES
               if not (args.no_faults and s in FAULT_MODULES)]

    written = {str(out / rel) for rel in edits_by_rel}
    written |= {str(out / dest) for _, dest in emitted}
    for stray in sorted(out.rglob("*")):
        if stray.is_file() and str(stray) not in written \
                and stray.name not in ("overlay.json", "goroot.patch", "go.mod"):
            stray.unlink()
            print(f"  removed stale {stray.relative_to(out)}")

    for src_name, dest_rel in emitted:
        text = banner_added.format(src_name=src_name, version=version) \
            + (SEAM_DIR / src_name).read_text()
        dst_path = out / dest_rel
        dst_path.parent.mkdir(parents=True, exist_ok=True)
        dst_path.write_text(text)
        diffs.append("".join(difflib.unified_diff(
            [], text.splitlines(keepends=True),
            fromfile="/dev/null", tofile=f"b/src/{dest_rel}")))
        replace[str(goroot / "src" / dest_rel)] = str(dst_path)
        print(f"  added   {dest_rel}")

    (out / "goroot.patch").write_text(
        f"# generated by mkpatch.py against {version}\n" + "".join(diffs))
    (out / "overlay.json").write_text(
        json.dumps({"Replace": replace}, indent=2, sort_keys=True) + "\n")

    print(f"\ngoroot:  {goroot}\nversion: {version}")
    print(f"overlay: {out / 'overlay.json'}\ndiff:    {out / 'goroot.patch'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
