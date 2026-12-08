#!/usr/bin/env python3
"""Generate a simulation-determinism overlay for the installed Go toolchain.

Runtime-only. The overlay is built from two tables:

  EDITS    exact textual substitutions in existing GOROOT files
  MODULES  whole files ADDED to package runtime, from runtime_overlay/_seam/

A module holds machinery; a substitution holds a 1-3 line hook that calls
into it. Every recipe asserts its anchor matches exactly as many whole lines
as it declares, and a file may appear only once in EDITS -- entries are applied
to the *pristine* original, so a duplicate file entry would silently discard
the earlier one.

One rule for every mode. An anchor is matched only at the start of a line
(indentation included), and the same occurrence list is used to count and to
replace. A `<<< ... >>>` anchor matches a whole block of lines. Counting with
`str.count` and replacing at line start is what let a mid-line `after` anchor
pass its count check and then change nothing.

Every applied recipe is verified immediately: the file must change, and the
inserted block must add exactly the declared number of line-start occurrences.
A recipe that does not land is fatal and names the hook file and line. Recipes
skipped by a version guard or by `--omit` are reported, never silently dropped.

Recipe IDs are `<hook path relative to _seam>:<marker line>`, for example
`hooks/internal/sync/mutex.hook:57`. They are what `--omit` accepts and what
`--list-recipes` prints, so a mutation gate can drop one recipe at a time.

Generated banners name `$GOROOT` rather than the machine's absolute path, so
the tracked `goroot.patch` is byte-identical on every machine.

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
    mkpatch.py [-o OUTDIR] [--goroot DIR] [--no-faults]
               [--omit RECIPE_ID]... [--list-recipes] [--selftest]
"""

import argparse
import dataclasses
import difflib
import json
import pathlib
import re
import subprocess
import sys

# ---------------------------------------------------------------- the seam ---

SEAM_DIR = pathlib.Path(__file__).parent / "_seam"

# The overlay is generated for these Go releases, and only these. Bumping or
# adding Go means editing this list and re-checking the hook anchors in the
# same commit; anchors that differ between supported releases use a version
# guard (`@@ after[go>=1.27]`) rather than a looser match.
SUPPORTED_GO = ("go1.27.3",)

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


def line_start_spans(text: str, pat: str) -> list[int]:
    """Offsets where pat matches one or more whole lines, indentation included.

    The anchor must begin at the start of a line. Every anchor ends with a
    newline, so a line-start match also covers the complete anchor line(s).
    Counting and replacing both use this one list: a recipe can no longer pass
    its count and then fail to change anything.
    """
    spans = []
    start = 0
    while True:
        i = text.find(pat, start)
        if i < 0:
            return spans
        if i == 0 or text[i - 1] == "\n":
            spans.append(i)
            start = i + len(pat)
        else:
            start = i + 1


def replace_spans(text: str, spans: list[int], old: str, new: str) -> str:
    """Replace exactly the occurrences line_start_spans found."""
    out, pos = [], 0
    for i in spans:
        out.append(text[pos:i])
        out.append(new)
        pos = i + len(old)
    out.append(text[pos:])
    return "".join(out)


def verify_applied(recipe: "Recipe", before: str, after: str) -> None:
    """Fail unless this recipe changed the file and its block is in the output.

    The block is counted at line starts, like the anchor. The expected number
    of added occurrences is the recipe's declared match count; anything else
    means the replacement did not fully apply.
    """
    if after == before:
        die(f"{recipe.id}: recipe made no change to src/{recipe.rel}; "
            f"the replacement is identical to the anchor")
    added = (len(line_start_spans(after, recipe.block))
             - len(line_start_spans(before, recipe.block)))
    if added != recipe.want:
        die(f"{recipe.id}: inserted block appears {added} time(s) in "
            f"src/{recipe.rel}, expected {recipe.want}; the recipe did not "
            f"fully apply")


GO_VERSION = re.compile(r"^(?:devel\s+)?(?:go)?(\d+)\.(\d+)(?:\.(\d+))?")


def parse_go_version(v: str) -> tuple:
    """(major, minor, patch) from a Go release or toolchain version.

    Accepts "go1.27.3", "1.27", "go1.27.3-dst.17", "go1.27.3-X:nodwarf5" and
    "devel go1.28-abcdef". A suffix after the release triple is ignored for
    ordering; it still appears in the generated banner and is compared by
    `go tool godes overlay verify`.
    """
    m = GO_VERSION.match(v.strip())
    if not m:
        die(f"cannot parse Go version {v!r}")
    return tuple(int(part or 0) for part in m.groups())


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
        ("go>=1.27", "go1.27.3-dst.17", True),
        ("go<1.27", "go1.27.3-X:nodwarf5", False),
    ]
    bad = [f"{g} vs {t}: want {w}, got {guard_ok(g, t)}"
           for g, t, w in cases if guard_ok(g, t) != w]
    if bad:
        for b in bad:
            print(f"GUARDSELFTEST FAIL {b}")
        return 1
    print(f"GUARDSELFTEST PASS ({len(cases)} version comparisons)")
    return 0


@dataclasses.dataclass(frozen=True)
class Recipe:
    """One @@ recipe, anchored to its hook file and marker line."""
    hook: str             # path relative to _seam, used in the stable ID
    line: int             # 1-based line of the @@ marker
    rel: str              # target GOROOT source path
    mode: str             # after | before | replace
    want: int             # expected whole-line occurrences of the anchor
    guards: str | None
    anchor: str
    block: str

    @property
    def id(self) -> str:
        return f"{self.hook}:{self.line}"

    @property
    def replacement(self) -> str:
        if self.mode == "after":
            return self.anchor + self.block
        if self.mode == "before":
            return self.block + self.anchor
        return self.block


def parse_recipe(path: pathlib.Path, hook: str, rel: str) -> list[Recipe]:
    """Recipes in one hook file, anchors reconstructed and IDs assigned."""
    lines = path.read_text().splitlines(keepends=True)
    out, i = [], 0
    while i < len(lines):
        line = lines[i]
        if line.startswith("#") or not line.strip():
            i += 1
            continue
        if not line.startswith("@@ "):
            die(f"{path}:{i + 1}: expected an @@ marker, got {line!r}")
        marker_line = i + 1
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
            die(f"{path}:{marker_line}: empty block for anchor {anchor!r}")
        a, b = "".join(anchor), "".join(block)
        if not a.endswith("\n"):
            die(f"{path}:{marker_line}: an anchor must end with a newline")
        if not b.endswith("\n"):
            b += "\n"
        out.append(Recipe(hook=hook, line=marker_line, rel=rel, mode=mode,
                          want=want, guards=guards, anchor=a, block=b))
    return out


def load_recipes(include_faults: bool) -> dict[str, list[Recipe]]:
    """{rel: [Recipe]}. hooks first, then faulthooks -- the one intended merge,
    so a file may appear in both directories."""
    recipes: dict = {}
    roots = [HOOKS_DIR, FAULT_HOOKS_DIR] if include_faults else [HOOKS_DIR]
    for root in roots:
        if not root.is_dir():
            die(f"{root} is missing")
        for path in sorted(root.rglob("*.hook")):
            rel = str(path.relative_to(root))[: -len(".hook")] + ".go"
            if rel in recipes and root is HOOKS_DIR:
                die(f"{rel} appears twice under {HOOKS_DIR}; merge them")
            hook = str(path.relative_to(SEAM_DIR))
            recipes.setdefault(rel, []).extend(parse_recipe(path, hook, rel))
    if not recipes:
        die("no hook recipes found")
    return recipes


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("-o", "--out", default=str(pathlib.Path(__file__).parent / "patch"))
    ap.add_argument("--goroot", default=None)
    ap.add_argument("--selftest", action="store_true",
                    help="check the version-guard comparison and exit")
    ap.add_argument("--list-recipes", action="store_true",
                    help="print recipe IDs (and their target/mode) and exit")
    ap.add_argument("--omit", action="append", default=[], metavar="RECIPE_ID",
                    help="generate without one recipe; repeatable (see --list-recipes)")
    ap.add_argument("--no-faults", action="store_true",
                    help="omit fault-injection modules and their hooks")
    args = ap.parse_args()
    if args.selftest:
        return guard_selftest()

    edits_by_rel = load_recipes(not args.no_faults)
    total = sum(len(edits) for edits in edits_by_rel.values())
    if args.list_recipes:
        for rel, edits in edits_by_rel.items():
            for recipe in edits:
                guard = f"\t[{recipe.guards}]" if recipe.guards else ""
                print(f"{recipe.id}\t{rel}\t{recipe.mode}{guard}")
        return 0

    omit = set(args.omit)
    known = {recipe.id for edits in edits_by_rel.values() for recipe in edits}
    unknown = sorted(omit - known)
    if unknown:
        die("--omit names unknown recipe(s): " + ", ".join(unknown)
            + " (run mkpatch.py --list-recipes)")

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
    have = parse_go_version(version)
    if not any(have == parse_go_version(supported) for supported in SUPPORTED_GO):
        die(f"unsupported toolchain {version}: mkpatch.py supports "
            f"{', '.join(SUPPORTED_GO)}. Add the version to SUPPORTED_GO in "
            f"mkpatch.py after re-checking the hook anchors, or point --goroot "
            f"at a supported tree.")

    out = pathlib.Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=True)

    banner = (
        "// Code generated by runtime_overlay/mkpatch.py from "
        "$GOROOT/src/{rel} ({version}). DO NOT EDIT.\n"
        "// Edit the EDITS table in mkpatch.py and re-run it instead; edits made\n"
        "// here are discarded on the next run.\n"
    )
    banner_added = (
        "// Code generated by runtime_overlay/mkpatch.py from "
        "runtime_overlay/_seam/{src_name} ({version}). DO NOT EDIT.\n"
        "// Edit runtime_overlay/_seam/{src_name} and re-run it instead; edits made\n"
        "// here are discarded on the next run.\n"
    )

    replace = {}
    diffs = []
    applied = skipped = omitted = 0
    for rel, edits in edits_by_rel.items():
        src_path = goroot / "src" / rel
        if not src_path.is_file():
            die(f"{rel} is missing from {goroot}; the recipe target does not exist")
        original = src_path.read_text()
        patched = original
        for recipe in edits:
            if recipe.guards and not guard_ok(recipe.guards, version):
                skipped += 1
                print(f"  recipe skipped  {recipe.id} -> src/{rel} "
                      f"(guard {recipe.guards})")
                continue
            if recipe.id in omit:
                omitted += 1
                print(f"  recipe omitted  {recipe.id} -> src/{rel} (--omit)")
                continue
            spans = line_start_spans(patched, recipe.anchor)
            if len(spans) != recipe.want:
                anywhere = patched.count(recipe.anchor)
                if len(spans) == 0 and anywhere:
                    die(f"{recipe.id}: {recipe.mode} anchor matches only mid-line "
                        f"in src/{rel} ({anywhere} occurrence(s), none at a line "
                        f"start).\n"
                        f"       Add the missing leading indentation to the anchor, "
                        f"or use a <<< block anchor.")
                hint = (f" ({anywhere} anywhere; some match only mid-line)"
                        if anywhere > len(spans) else "")
                die(f"{recipe.id}: expected {recipe.want} whole-line occurrence(s) "
                    f"of {recipe.anchor!r} in src/{rel} for {version}, found "
                    f"{len(spans)}{hint}.\n       The patch no longer applies. Edit "
                    f"{recipe.hook}.")
            before = patched
            patched = replace_spans(patched, spans, recipe.anchor, recipe.replacement)
            verify_applied(recipe, before, patched)
            applied += 1
            print(f"  recipe applied  {recipe.id} -> src/{rel} ({recipe.mode})")
        m = re.search(r"\npackage [A-Za-z_][A-Za-z0-9_]*\n", patched)
        if not m:
            print(f"FATAL: {rel}: no package clause to anchor the banner", file=sys.stderr)
            return 1
        patched = (patched[: m.start()] + "\n"
                   + banner.format(rel=rel, version=version)
                   + patched[m.start() + 1 :])

        dst_path = out / rel
        dst_path.parent.mkdir(parents=True, exist_ok=True)
        dst_path.write_text(patched)

        diffs.append("".join(difflib.unified_diff(
            original.splitlines(keepends=True),
            patched.splitlines(keepends=True),
            fromfile=f"a/src/{rel}", tofile=f"b/src/{rel}")))
        replace[str(src_path)] = str(dst_path)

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

    print(f"\nrecipes: {applied} applied, {skipped} skipped by guard, "
          f"{omitted} omitted ({total} total)")
    print(f"goroot:  {goroot}\nversion: {version}")
    print(f"overlay: {out / 'overlay.json'}\ndiff:    {out / 'goroot.patch'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
