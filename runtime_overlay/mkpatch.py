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

Platform coverage is derived from the target files, never from a remembered
list. For each recipe, go/build evaluates the filename suffix and the
//go:build constraint for every supported target (Go version x GOOS/GOARCH,
SUPPORTED_TARGETS). A recipe whose target file is not compiled on every
supported target must name its platforms in the marker:

    @@ after[goos=linux,goarch=amd64]  <anchor>

Version guards compose with it, in one bracket or several:

    @@ after[go>=1.27][goos=linux,goarch=amd64,group=syscall-fsync]  <anchor>

A `group=` name marks platform-specific flavours of one behaviour: every
supported target must be covered by at least one member of the group.

Two generated modules make a wrong build fail closed:

  runtime/zz_seam_platform.go   build-tagged to fail on an unsupported GOOS/GOARCH
  runtime/zz_seam_toolchain.go  fails at startup when the Go release differs

`overlay.meta.json` records the release and target the workspace overlay was
generated for, so `go tool godes overlay verify` can report a stale one.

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

Generated banners name `$GOROOT` rather than the machine's absolute path, so a
tracked patch is byte-identical on every machine.

Every supported release gets its own tracked patch, `goroot-<version>.patch`.
`--supported` prints `SUPPORTED_GO` (primary first) for the CI matrix and the
orb setup, and `--check-repo` verifies the go.mod floor, the primary toolchain
and the presence of one tracked patch per supported release.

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
               [--supported] [--supported-targets] [--check-repo]
               [--check-anchors]
"""

import argparse
import dataclasses
import difflib
import json
import os
import pathlib
import re
import subprocess
import sys

# ---------------------------------------------------------------- the seam ---

SEAM_DIR = pathlib.Path(__file__).parent / "_seam"

# The overlay is generated for these Go release x GOOS/GOARCH targets, and
# only these. The first entry is the primary toolchain: orbs and the default CI
# job install it, and the root go.mod's toolchain directive must name it.
# Adding a release or a platform means adding its entries here, re-checking the
# hook anchors (a version guard where its source differs, a goos/goarch
# declaration where the target file is platform-specific), generating its
# goroot-<version>.patch, and nothing else.
SUPPORTED_TARGETS = (
    ("go1.27.4", "linux", "amd64"),
    ("go1.27.3", "linux", "amd64"),
)

# The release list the rest of the repository consumes. Derived from
# SUPPORTED_TARGETS so there is still exactly one source of truth; the CI
# matrix and .agents/setup keep reading SUPPORTED_GO unchanged.
SUPPORTED_GO = tuple(dict.fromkeys(version for version, _, _ in SUPPORTED_TARGETS))

# Third-party modules the overlay patches. Go 1.27 refuses -overlay entries
# whose key is beneath GOMODCACHE, so each module is built from a tracked,
# pruned copy in the repository and the bench modules replace the upstream
# module with it. The copy is proved pristine (apart from pruning) by
# cmd/godes/xsys_test.go; recipes here modify only the overlay's backing copy.
REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent


@dataclasses.dataclass(frozen=True)
class ModuleSpec:
    module: str
    version: str
    root: str          # repository-relative replacement module
    hooks: str         # directory under _seam/modulehooks
    packages: tuple[str, ...]


MODULE_SPECS = (
    ModuleSpec("golang.org/x/sys", "v0.47.0", "third_party/x-sys",
               "x-sys@v0.47.0", ("unix", "cpu")),
)

MODULES = [
    ("base.go", "runtime/zz_seam_base.go"),
    ("trace.go", "runtime/zz_seam_trace.go"),
    ("ptrhash/maps_ptrhash.go", "internal/runtime/maps/zz_seam_ptrhash.go"),
    ("instruments.go", "runtime/zz_seam_instruments.go"),
    ("wedge.go", "runtime/zz_seam_wedge.go"),
    ("identity.go", "runtime/zz_seam_identity.go"),
    ("cpu.go", "runtime/zz_seam_cpu.go"),
    ("sched.go", "runtime/zz_seam_sched.go"),
    ("faults.go", "runtime/zz_seam_faults.go"),
    ("net/net.go", "net/zz_seam_net.go"),
    ("adopt.go", "runtime/zz_seam_adopt.go"),
    ("poll/poll.go", "internal/poll/zz_seam_io.go"),
    ("syscallio/seam.go", "syscall/zz_seam_io.go"),
    ("os/identity.go", "os/zz_seam_identity.go"),
    ("os/user/identity.go", "os/user/zz_seam_identity.go"),
    ("time/identity.go", "time/zz_seam_identity.go"),
    ("syscallvirt/syscall.go", "syscall/zz_seam_syscall.go"),
    ("vfs/runtime.go", "runtime/zz_seam_vfs.go"),
    ("vfs/os.go", "os/zz_seam_vfs.go"),
    ("vfs/poll.go", "internal/poll/zz_seam_vfs.go"),
    ("vfs/syscall.go", "syscall/zz_seam_vfs.go"),
]

# Modules that exist only to inject faults. --no-faults omits them (and their
# hooks), so fault code can be provably absent from a determinism-only build.
FAULT_MODULES: set[str] = {"faults.go", "poll/poll.go", "syscallio/seam.go"}

# ------------------------------------------------- the g struct additions ---


HOOKS_DIR = SEAM_DIR / "hooks"
FAULT_HOOKS_DIR = SEAM_DIR / "faulthooks"

MARKER = re.compile(r"^(after|before|replace)(?:\*(\d+))?((?:\[[^\]]+\])*)(?:\t(.*)| <<<)$")

# A bracket holds comma-separated predicates. Version guards are the old
# go>=1.27 form; goos/goarch declare a platform; group names a behaviour whose
# platform flavours must cover every supported target.
PREDICATE_KEY = re.compile(r"^(goos|goarch|group)=([A-Za-z0-9_.-]+)$")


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


def parse_spec(path: pathlib.Path, marker_line: int, spec: str):
    """Split bracket predicates into version guards, platforms, and a group.

    Each bracket is self-contained: [goos=linux,goarch=amd64] is one platform,
    [go>=1.27] is a guard, [group=syscall-fsync] joins a flavour group. More
    than one bracket is allowed, so guards and platforms compose:
    [go>=1.27][goos=linux,goarch=amd64,group=syscall-fsync].
    """
    guards: list[str] = []
    platforms: list[tuple[str, str]] = []
    group: str | None = None
    for bracket in re.findall(r"\[([^\]]+)\]", spec):
        goos = goarch = None
        for raw in bracket.split(","):
            item = raw.strip()
            if not item:
                die(f"{path}:{marker_line}: empty predicate in [{bracket}]")
            if GUARD.match(item):
                guards.append(item)
                continue
            m = PREDICATE_KEY.match(item)
            if not m:
                die(f"{path}:{marker_line}: unknown marker predicate {item!r} "
                    f"in [{bracket}]; want go>=1.27, goos=linux, goarch=amd64, "
                    f"or group=NAME")
            key, value = m.groups()
            if key == "group":
                if group is not None and group != value:
                    die(f"{path}:{marker_line}: two group names "
                        f"({group!r}, {value!r}); a recipe belongs to one group")
                group = value
            elif key == "goos":
                if goos is not None and goos != value:
                    die(f"{path}:{marker_line}: repeated goos in one bracket")
                goos = value
            else:
                if goarch is not None and goarch != value:
                    die(f"{path}:{marker_line}: repeated goarch in one bracket")
                goarch = value
        if (goos is None) != (goarch is None):
            die(f"{path}:{marker_line}: a platform declaration needs both "
                f"goos= and goarch= (got goos={goos!r}, goarch={goarch!r})")
        if goos is not None:
            platforms.append((goos, goarch))
    return (",".join(guards) if guards else None,
            tuple(sorted(set(platforms))) if platforms else None,
            group)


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


def supported_release(version: str) -> str | None:
    """The supported release this exact version names, or None.

    Matching is exact on purpose. `parse_go_version` ignores a suffix, but a
    suffixed version such as `go1.27.4-dst.17` is a patched tree, not stock
    go1.27.4: generating an overlay against it would insert duplicate hooks.
    """
    version = version.strip()
    return version if version in SUPPORTED_GO else None


def patch_name(version: str) -> str:
    """Tracked patch filename for one release, safe for a path component."""
    return "goroot-" + re.sub(r"[^A-Za-z0-9._-]+", "_", version) + ".patch"


def module_patch_name(module: str, version: str) -> str:
    """Tracked patch filename for one module version."""
    return ("modules-" + re.sub(r"[^A-Za-z0-9._-]+", "_", module)
            + "-" + re.sub(r"[^A-Za-z0-9._-]+", "_", version) + ".patch")


# ------------------------------------------------------- supported targets ---


def target_label(target: tuple[str, str, str]) -> str:
    version, goos, goarch = target
    return f"{version}/{goos}/{goarch}"


def platform_label(platform: tuple[str, str]) -> str:
    return f"{platform[0]}/{platform[1]}"


def supported_platforms() -> list[tuple[str, str]]:
    """Unique GOOS/GOARCH pairs, sorted; the platform half of each target."""
    return sorted({(goos, goarch) for _, goos, goarch in SUPPORTED_TARGETS})


def toolchain_go(goroot: pathlib.Path) -> str:
    """The go command from the same GOROOT when it has one, else PATH's."""
    local = goroot / "bin" / "go"
    if local.is_file() and os.access(local, os.X_OK):
        return str(local)
    return "go"


def go_env(goroot: pathlib.Path, *keys: str) -> dict:
    """`go env -json KEY...` with toolchain switching off.

    GOOS/GOARCH in the environment override the host defaults, and go env
    reports that override, so this is the one place generation learns its
    target. GOTOOLCHAIN=local keeps go from downloading another release
    because of a go.mod directive.
    """
    env = dict(os.environ)
    env["GOTOOLCHAIN"] = "local"
    proc = subprocess.run([toolchain_go(goroot), "env", "-json", *keys],
                          capture_output=True, text=True, env=env)
    if proc.returncode != 0:
        die(f"go env {' '.join(keys)} failed: {proc.stderr.strip()}")
    try:
        return json.loads(proc.stdout)
    except json.JSONDecodeError as exc:
        die(f"go env {' '.join(keys)} printed no JSON: {exc}")


def resolve_goroot(arg: str | None) -> pathlib.Path:
    if arg is None:
        env = dict(os.environ)
        env["GOTOOLCHAIN"] = "local"
        proc = subprocess.run(["go", "env", "GOROOT"], capture_output=True,
                              text=True, env=env)
        if proc.returncode != 0:
            die(f"go env GOROOT failed: {proc.stderr.strip()}")
        arg = proc.stdout.strip()
    goroot = pathlib.Path(arg)
    if not (goroot / "src" / "runtime" / "proc.go").is_file():
        die(f"{goroot} does not look like a GOROOT")
    return goroot


def target_file_platforms(goroot: pathlib.Path,
                          rels: list[str]) -> dict[str, set[tuple[str, str]]]:
    """{target source: platforms it compiles for}, evaluated by go/build.

    platformtool.go asks go/build's MatchFile, which combines the filename's
    _GOOS/_GOARCH suffix with the //go:build constraint exactly as the go
    command does. No per-platform list is remembered here.
    """
    tool = pathlib.Path(__file__).resolve().parent / "platformtool.go"
    if not tool.is_file():
        die(f"platform coverage helper {tool} is missing")
    platforms = supported_platforms()
    request = {
        "targets": [{"goos": goos, "goarch": goarch} for goos, goarch in platforms],
        "files": [str(goroot / "src" / rel) for rel in rels],
    }
    env = dict(os.environ)
    env["GOTOOLCHAIN"] = "local"
    # The helper runs on this host and evaluates other GOOS/GOARCH values from
    # the request; a GOOS/GOARCH env meant for generation must not cross-build it.
    env.pop("GOOS", None)
    env.pop("GOARCH", None)
    proc = subprocess.run([toolchain_go(goroot), "run", str(tool)],
                          input=json.dumps(request), capture_output=True,
                          text=True, env=env)
    if proc.returncode != 0:
        die("platform coverage helper failed:\n" + proc.stderr.strip())
    try:
        files = json.loads(proc.stdout)["files"]
    except (json.JSONDecodeError, KeyError) as exc:
        die(f"platform coverage helper printed no usable JSON: {exc}\n"
            f"{proc.stdout.strip()[:400]}")
    out: dict[str, set[tuple[str, str]]] = {}
    for rel in rels:
        key = str(goroot / "src" / rel)
        try:
            by_target = files[key]
        except KeyError:
            die(f"platform coverage helper skipped {key}")
        out[rel] = {tuple(name.split("/", 1)) for name, ok in by_target.items()
                    if ok}
    return out


def validate_platform_coverage(
        recipes_by_rel: dict[str, list["Recipe"]],
        compiled: dict[str, set[tuple[str, str]]]) -> None:
    """Fail unless every recipe's declaration matches its file and every group
    covers every supported target."""
    all_platforms = supported_platforms()
    all_set = set(all_platforms)
    supported_text = ", ".join(target_label(t) for t in SUPPORTED_TARGETS)

    for rel, recipes in recipes_by_rel.items():
        comp = compiled[rel]
        for recipe in recipes:
            if recipe.platforms is None:
                missing = [p for p in all_platforms if p not in comp]
                if missing:
                    target = next(t for t in SUPPORTED_TARGETS
                                  if (t[1], t[2]) == missing[0])
                    if comp:
                        example = sorted(comp)[0]
                        hint = (f"[goos={example[0]},goarch={example[1]}] "
                                f"(or every platform it compiles for)")
                    else:
                        hint = ("no supported platform compiles this target; "
                                "point the recipe at a file that does")
                    die(f"{recipe.id}: target src/{rel} is not compiled for "
                        f"supported target {target_label(target)}, but the recipe "
                        f"declares no platforms.\n"
                        f"       Add {hint} to its @@ marker.")
                continue
            for platform in recipe.platforms:
                if platform not in all_set:
                    die(f"{recipe.id}: declares {platform_label(platform)}, "
                        f"which is not a supported target. Supported: "
                        f"{supported_text}.\n"
                        f"       Add it to SUPPORTED_TARGETS first, or remove "
                        f"the declaration.")
                if platform not in comp:
                    die(f"{recipe.id}: declares {platform_label(platform)}, "
                        f"but src/{rel} is not compiled for that platform "
                        f"(filename suffix or //go:build constraint).\n"
                        f"       Remove that declaration or point the hook at "
                        f"the file that compiles there.")

    groups: dict[str, list[Recipe]] = {}
    for recipes in recipes_by_rel.values():
        for recipe in recipes:
            if recipe.group is not None:
                groups.setdefault(recipe.group, []).append(recipe)
    for name, members in sorted(groups.items()):
        members.sort(key=lambda r: r.id)
        representative = members[0]
        for target in SUPPORTED_TARGETS:
            version, goos, goarch = target
            covered = False
            for recipe in members:
                if recipe.guards and not guard_ok(recipe.guards, version):
                    continue
                effective = recipe.platforms or tuple(all_platforms)
                if (goos, goarch) in effective:
                    covered = True
                    break
            if not covered:
                die(f"{representative.id}: recipe group {name!r} has no flavour "
                    f"for supported target {target_label(target)}.\n"
                    f"       Add a recipe for {goos}/{goarch} with "
                    f"[goos={goos},goarch={goarch},group={name}], or remove "
                    f"group= from the remaining flavours.")


def recipe_report(recipe: "Recipe", compiled: set[tuple[str, str]]) -> str:
    comp = ",".join(platform_label(p) for p in sorted(compiled)) or "none"
    declared = ("every supported target" if recipe.platforms is None else
                ",".join(platform_label(p) for p in recipe.platforms))
    return (f"compiled={comp}\tdeclared={declared}\t"
            f"group={recipe.group or '-'}")


# ----------------------------------------------------- generated guard code ---


def platform_tag(platforms: list[tuple[str, str]]) -> str:
    """A //go:build expression true only on an unsupported GOOS/GOARCH."""
    return " && ".join(f"!({goos} && {goarch})" for goos, goarch in platforms)


def platform_guard_source(version: str, platforms: list[tuple[str, str]]) -> str:
    names = ",".join(platform_label(p) for p in platforms)
    # Keep the message short: the compiler truncates long string constants in
    # its diagnostic, and the point is that the targets are readable.
    message = f"GoDES overlay: {names} only; run make overlay"
    return f"""// Code generated by runtime_overlay/mkpatch.py from SUPPORTED_TARGETS ({version}). DO NOT EDIT.

//go:build {platform_tag(platforms)}

package runtime

// This file is compiled only for a GOOS/GOARCH the overlay does not
// support. The declaration below fails the build, and the compiler's
// error carries the supported targets.
var _ int = {json.dumps(message)}
"""


def toolchain_guard_source(version: str, goos: str, goarch: str) -> str:
    return f"""// Code generated by runtime_overlay/mkpatch.py against {version}. DO NOT EDIT.

package runtime

// dstOverlayGoVersion is the Go release whose GOROOT sources this
// overlay replaced. buildVersion is the linker-set release of the
// toolchain that built this binary.
const dstOverlayGoVersion = {json.dumps(version)}

const dstOverlayGeneratedGOOS = {json.dumps(goos)}
const dstOverlayGeneratedGOARCH = {json.dumps(goarch)}

func init() {{
	if buildVersion != dstOverlayGoVersion {{
		throw("GoDES overlay was generated for " + dstOverlayGoVersion +
			", but this binary was built with " + buildVersion +
			"; run `make overlay` with the active toolchain")
	}}
}}
"""


def overlay_meta(version: str, goos: str, goarch: str,
                 specs=MODULE_SPECS) -> dict:
    """The provenance `go tool godes overlay verify` compares to the toolchain."""
    return {
        "go": version,
        "goos": goos,
        "goarch": goarch,
        "supported_targets": [target_label(t) for t in SUPPORTED_TARGETS],
        "modules": {spec.module: [spec.version] for spec in specs},
        "module_roots": {spec.module: spec.root for spec in specs},
    }


GO_DIRECTIVE = re.compile(r"^go\s+(\S+)\s*$")
TOOLCHAIN_DIRECTIVE = re.compile(r"^toolchain\s+(\S+)\s*$")


def check_repo(repo: pathlib.Path) -> int:
    """Verify the repository's toolchain policy against SUPPORTED_GO.

    Every module's `go` directive is a floor shared by every supported release,
    so it may not exceed the oldest one. The root module's `toolchain`
    directive names the primary. Each supported release has exactly one tracked
    patch, and no tracked patch names an unsupported release.
    """
    errors: list[str] = []
    primary = SUPPORTED_GO[0]
    oldest = min(SUPPORTED_GO, key=parse_go_version)
    oldest_tuple = parse_go_version(oldest)
    modules = sorted(
        path for path in repo.rglob("go.mod")
        if not any(part.startswith(".") or part == "out"
                   for part in path.relative_to(repo).parts)
    )
    if not modules:
        errors.append("no go.mod files found")
    for module in modules:
        rel = module.relative_to(repo).as_posix()
        lines = module.read_text().splitlines()
        go_version = next((m.group(1) for line in lines
                           if (m := GO_DIRECTIVE.match(line))), None)
        toolchain = next((m.group(1) for line in lines
                          if (m := TOOLCHAIN_DIRECTIVE.match(line))), None)
        if go_version is None:
            errors.append(f"{rel}: no `go` directive")
        elif parse_go_version(go_version) > oldest_tuple:
            errors.append(
                f"{rel}: go {go_version} is above the oldest supported "
                f"release {oldest}; a {oldest} toolchain would refuse it "
                f"with GOTOOLCHAIN=local")
        if toolchain is not None and toolchain not in SUPPORTED_GO:
            errors.append(
                f"{rel}: toolchain {toolchain} is not in SUPPORTED_GO "
                f"({', '.join(SUPPORTED_GO)})")
        if rel == "go.mod" and toolchain != primary:
            errors.append(
                f"go.mod: toolchain {toolchain or '(none)'} is not the "
                f"primary {primary}; the root module names the primary, "
                f"the first entry in SUPPORTED_GO")

    patch_dir = repo / "runtime_overlay" / "patch"
    legacy = patch_dir / "goroot.patch"
    if legacy.is_file():
        errors.append(
            "runtime_overlay/patch/goroot.patch is the old single-toolchain "
            "name; replace it with one goroot-<version>.patch per release")
    tracked = {path.name[len("goroot-"):-len(".patch")]
               for path in patch_dir.glob("goroot-*.patch")}
    for version in SUPPORTED_GO:
        if version not in tracked:
            errors.append(
                f"runtime_overlay/patch/{patch_name(version)} is missing; "
                f"run `go tool godes overlay gen` with {version} and commit it")
            continue
        header = (patch_dir / patch_name(version)).read_text().splitlines()[0]
        want = f"# generated by mkpatch.py against {version}"
        if header != want:
            errors.append(
                f"{patch_name(version)}: header is {header!r}, want {want!r}")
    for version in sorted(tracked - set(SUPPORTED_GO)):
        errors.append(
            f"runtime_overlay/patch/{patch_name(version)} names an "
            f"unsupported toolchain; delete it or add {version} to SUPPORTED_GO")

    # Third-party module copies. Go refuses overlays beneath GOMODCACHE, so
    # every consumer must build the tracked copy; a plain go build/go vet has
    # to work without the overlay or godes. The copy's own files are proved
    # pristine by cmd/godes/xsys_test.go, not here (that check needs the
    # official module, which the test fetches and verifies against go.sum).
    consumers = ("bench/etcd", "bench/temporal", "runtime_overlay/check")
    for spec in MODULE_SPECS:
        copy_dir = repo / spec.root
        prov_path = copy_dir / "PROVENANCE.json"
        try:
            prov = json.loads(prov_path.read_text())
        except (OSError, json.JSONDecodeError) as exc:
            errors.append(
                f"{spec.root}/PROVENANCE.json is missing or malformed: {exc}; "
                f"run `go tool godes xsys copy -version {spec.version}`")
            prov = {}
        if prov.get("module") != spec.module or prov.get("version") != spec.version:
            errors.append(
                f"{spec.root}/PROVENANCE.json names {prov.get('module')} "
                f"{prov.get('version')}, but mkpatch.py supports {spec.module} "
                f"{spec.version}; run `go tool godes xsys copy -version {spec.version}`")
        for name in ("LICENSE", "PATENTS", "go.mod"):
            if not (copy_dir / name).is_file():
                errors.append(f"{spec.root}/{name} is missing")
        try:
            copy_mod = (copy_dir / "go.mod").read_text()
        except OSError:
            copy_mod = ""
        if f"module {spec.module}" not in copy_mod.splitlines():
            errors.append(
                f"{spec.root}/go.mod does not declare module {spec.module}")
        for consumer in consumers:
            consumer_dir = repo / consumer
            try:
                proc = subprocess.run(
                    ["go", "mod", "edit", "-json"], cwd=consumer_dir,
                    capture_output=True, text=True,
                    env={**os.environ, "GOTOOLCHAIN": "local"})
            except OSError as exc:
                errors.append(f"{consumer}: go mod edit -json: {exc}")
                continue
            if proc.returncode != 0:
                errors.append(
                    f"{consumer}: go mod edit -json failed: {proc.stderr.strip()}")
                continue
            try:
                mod = json.loads(proc.stdout)
            except json.JSONDecodeError as exc:
                errors.append(f"{consumer}: go mod edit -json printed no JSON: {exc}")
                continue
            require = next((r for r in mod.get("Require", [])
                            if r.get("Path") == spec.module), None)
            replace = next((r for r in mod.get("Replace", [])
                            if r.get("Old", {}).get("Path") == spec.module), None)
            if require is None:
                errors.append(
                    f"{consumer}/go.mod does not require {spec.module} {spec.version}")
            elif require.get("Version") != spec.version:
                errors.append(
                    f"{consumer}/go.mod requires {spec.module} "
                    f"{require.get('Version')}, but this overlay supports "
                    f"{spec.version}; add the supported version to "
                    f"MODULE_SPECS and its recipes, or pin the bench back")
            want_root = copy_dir.resolve()
            if replace is None or replace.get("New", {}).get("Version"):
                errors.append(
                    f"{consumer}/go.mod has no directory replace for "
                    f"{spec.module}; add `replace {spec.module} => "
                    f"{os.path.relpath(want_root, consumer_dir)}`")
            else:
                got = replace.get("New", {}).get("Path", "")
                if not os.path.isabs(got):
                    got = os.path.join(consumer_dir, got)
                if pathlib.Path(got).resolve() != want_root:
                    errors.append(
                        f"{consumer}/go.mod replaces {spec.module} with {got}, "
                        f"not the tracked copy {want_root}")
        patch = patch_dir / module_patch_name(spec.module, spec.version)
        if not patch.is_file():
            errors.append(
                f"runtime_overlay/patch/{module_patch_name(spec.module, spec.version)} "
                f"is missing; run `go tool godes overlay gen` and commit it")
        else:
            header = patch.read_text().splitlines()[0]
            want = f"# generated by mkpatch.py for {spec.module} {spec.version}"
            if header != want:
                errors.append(
                    f"{module_patch_name(spec.module, spec.version)}: header is "
                    f"{header!r}, want {want!r}")

    for error in errors:
        print(f"TOOLCHAIN POLICY FAIL {error}")
    if errors:
        return 1
    print(f"TOOLCHAIN POLICY PASS ({len(modules)} go.mod files; "
          f"supported {', '.join(SUPPORTED_GO)}; primary {primary})")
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
    platforms: tuple[tuple[str, str], ...] | None  # None means every supported target
    group: str | None
    anchor: str
    block: str
    module: str = ""   # module path for a module recipe; "" is GOROOT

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
        mode, want, spec, inline = m.group(1), int(m.group(2) or 1), m.group(3), m.group(4)
        guards, platforms, group = parse_spec(path, marker_line, spec)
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
                          want=want, guards=guards, platforms=platforms,
                          group=group, anchor=a, block=b))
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


MODULE_HOOKS_DIR = SEAM_DIR / "modulehooks"


def load_module_recipes() -> dict[str, dict[str, list[Recipe]]]:
    """{module: {rel: [Recipe]}} from _seam/modulehooks/<spec.hooks>.

    Module recipes use the same parser, anchors and --omit IDs as GOROOT
    recipes. The target is the tracked replacement module's file, never the
    module cache: Go refuses overlays beneath GOMODCACHE.
    """
    out: dict[str, dict[str, list[Recipe]]] = {}
    for spec in MODULE_SPECS:
        root = MODULE_HOOKS_DIR / spec.hooks
        if not root.is_dir():
            die(f"{root} is missing for {spec.module} {spec.version}")
        recipes: dict[str, list[Recipe]] = {}
        for path in sorted(root.rglob("*.hook")):
            rel = str(path.relative_to(root))[: -len(".hook")] + ".go"
            hook = str(path.relative_to(SEAM_DIR))
            parsed = parse_recipe(path, hook, rel)
            recipes.setdefault(rel, []).extend(
                dataclasses.replace(recipe, module=spec.module)
                for recipe in parsed)
        out[spec.module] = recipes
    return out


def apply_recipe_set(
        edits_by_rel: dict[str, list[Recipe]], source_root: pathlib.Path,
        version: str, omit: set[str], source_label: str,
        banner_for, format_text=None) -> tuple[dict[str, str], list[str], tuple[int, int, int]]:
    """Apply one target tree's recipes with the one fail-closed rule.

    Returns the patched files by relative path, their unified diffs, and the
    applied/skipped/omitted counts. Every recipe is verified immediately, so a
    mid-line anchor, a duplicate or a no-op recipe is fatal before anything is
    written.
    """
    applied = skipped = omitted = 0
    files: dict[str, str] = {}
    diffs: list[str] = []
    for rel, edits in edits_by_rel.items():
        src_path = source_root / rel
        if not src_path.is_file():
            die(f"{source_label}/{rel} is missing from {source_root}; the recipe target does not exist")
        original = src_path.read_text()
        patched = original
        for recipe in edits:
            if recipe.guards and not guard_ok(recipe.guards, version):
                skipped += 1
                print(f"  recipe skipped  {recipe.id} -> {source_label}/{rel} "
                      f"(guard {recipe.guards})")
                continue
            if recipe.id in omit:
                omitted += 1
                print(f"  recipe omitted  {recipe.id} -> {source_label}/{rel} (--omit)")
                continue
            spans = line_start_spans(patched, recipe.anchor)
            if len(spans) != recipe.want:
                anywhere = patched.count(recipe.anchor)
                if len(spans) == 0 and anywhere:
                    die(f"{recipe.id}: {recipe.mode} anchor matches only mid-line "
                        f"in {source_label}/{rel} ({anywhere} occurrence(s), none at a line "
                        f"start).\n"
                        f"       Add the missing leading indentation to the anchor, "
                        f"or use a <<< block anchor.")
                hint = (f" ({anywhere} anywhere; some match only mid-line)"
                        if anywhere > len(spans) else "")
                die(f"{recipe.id}: expected {recipe.want} whole-line occurrence(s) "
                    f"of {recipe.anchor!r} in {source_label}/{rel} for {version}, found "
                    f"{len(spans)}{hint}.\n       The patch no longer applies. Edit "
                    f"{recipe.hook}.")
            before = patched
            patched = replace_spans(patched, spans, recipe.anchor, recipe.replacement)
            verify_applied(recipe, before, patched)
            applied += 1
            print(f"  recipe applied  {recipe.id} -> {source_label}/{rel} ({recipe.mode})")
        m = re.search(r"\npackage [A-Za-z_][A-Za-z0-9_]*\n", patched)
        if not m:
            die(f"{source_label}/{rel}: no package clause to anchor the banner")
        patched = (patched[: m.start()] + "\n"
                   + banner_for(rel)
                   + patched[m.start() + 1 :])
        if format_text is not None:
            patched = format_text(patched, f"{source_label}/{rel}")
        files[rel] = patched
        diffs.append("".join(difflib.unified_diff(
            original.splitlines(keepends=True),
            patched.splitlines(keepends=True),
            fromfile=f"a/{source_label}/{rel}", tofile=f"b/{source_label}/{rel}")))
    return files, diffs, (applied, skipped, omitted)


def source_version(goroot: pathlib.Path) -> str:
    """The release a Go source tree belongs to, without running its go command.

    A development checkout has no VERSION file; internal/goversion names the
    release it will become.
    """
    version_file = goroot / "VERSION"
    if version_file.is_file() and version_file.read_text().strip():
        return version_file.read_text().split()[0]
    path = goroot / "src" / "internal" / "goversion" / "goversion.go"
    m = path.is_file() and re.search(r"^const Version = (\d+)$", path.read_text(), re.M)
    if not m:
        die(f"{goroot} has neither a VERSION file nor internal/goversion's Version")
    return f"go1.{m.group(1)}"


def check_anchors(goroot: pathlib.Path) -> int:
    """Report every GOROOT recipe whose anchor no longer matches this source.

    Any Go tree is accepted, supported or not, and nothing is generated. A
    match says the recipe still lands, not that the result compiles or behaves.
    """
    version = source_version(goroot)
    checked = 0
    failures = []
    for rel, recipes in load_recipes(True).items():
        path = goroot / "src" / rel
        text = path.read_text() if path.is_file() else None
        for recipe in recipes:
            if recipe.guards and not guard_ok(recipe.guards, version):
                continue
            checked += 1
            if text is None:
                failures.append(f"{recipe.id}: src/{rel} does not exist")
                continue
            spans = line_start_spans(text, recipe.anchor)
            if len(spans) != recipe.want:
                failures.append(
                    f"{recipe.id}: src/{rel}: expected {recipe.want} match(es), "
                    f"found {len(spans)}: {recipe.anchor!r}")
                continue
            text = replace_spans(text, spans, recipe.anchor, recipe.replacement)
    for failure in failures:
        print(f"ANCHOR FAIL {failure}")
    print(f"anchors: {checked - len(failures)} of {checked} recipes match {version}")
    return 1 if failures else 0


def gofmt_text(text: str, label: str) -> str:
    """gofmt a patched third-party file, so the copy's generated source is
    gofmt-clean like the official module. GOROOT recipes are not formatted:
    their tracked patches are the exact hook output."""
    proc = subprocess.run(["gofmt"], input=text, capture_output=True, text=True)
    if proc.returncode != 0:
        die(f"gofmt {label}: {proc.stderr.strip()}")
    return proc.stdout


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("-o", "--out", default=str(pathlib.Path(__file__).parent / "patch"))
    ap.add_argument("--goroot", default=None)
    ap.add_argument("--selftest", action="store_true",
                    help="check the version-guard comparison and exit")
    ap.add_argument("--supported", action="store_true",
                    help="print the supported releases (primary first) and exit")
    ap.add_argument("--supported-targets", action="store_true",
                    help="print the supported go1.x/goos/goarch targets and exit")
    ap.add_argument("--supported-modules", action="store_true",
                    help="print the supported third-party module versions and exit")
    ap.add_argument("--check-repo", action="store_true",
                    help="check go.mod toolchain policy and tracked patches, then exit")
    ap.add_argument("--check-anchors", action="store_true",
                    help="report every GOROOT recipe that does not match --goroot, "
                         "which may be an unsupported release, and exit")
    ap.add_argument("--list-recipes", action="store_true",
                    help="print recipe IDs (target/mode/platform coverage) and exit")
    ap.add_argument("--omit", action="append", default=[], metavar="RECIPE_ID",
                    help="generate without one recipe; repeatable (see --list-recipes)")
    ap.add_argument("--no-faults", action="store_true",
                    help="omit fault-injection modules and their hooks")
    ap.add_argument("--no-modules", action="store_true",
                    help="omit third-party module recipes (GOROOT-only generation)")
    args = ap.parse_args()
    if args.selftest:
        return guard_selftest()
    if args.supported:
        for version in SUPPORTED_GO:
            print(version)
        return 0
    if args.supported_targets:
        for target in SUPPORTED_TARGETS:
            print(target_label(target))
        return 0
    if args.supported_modules:
        for spec in MODULE_SPECS:
            print(f"{spec.module} {spec.version}")
        return 0
    if args.check_repo:
        return check_repo(pathlib.Path(__file__).resolve().parent.parent)
    if args.check_anchors:
        return check_anchors(resolve_goroot(args.goroot))

    edits_by_rel = load_recipes(not args.no_faults)
    module_recipes = {} if args.no_modules else load_module_recipes()
    total = sum(len(edits) for edits in edits_by_rel.values())
    total += sum(len(edits) for recipes in module_recipes.values()
                 for edits in recipes.values())

    goroot = resolve_goroot(args.goroot)

    if args.list_recipes:
        compiled = target_file_platforms(goroot, sorted(edits_by_rel))
        for rel, edits in edits_by_rel.items():
            for recipe in edits:
                guard = f"[{recipe.guards}]" if recipe.guards else ""
                print(f"{recipe.id}\t{rel}\t{recipe.mode}{guard}\t"
                      f"{recipe_report(recipe, compiled[rel])}")
        for spec in MODULE_SPECS:
            for rel, edits in module_recipes.get(spec.module, {}).items():
                for recipe in edits:
                    guard = f"[{recipe.guards}]" if recipe.guards else ""
                    print(f"{recipe.id}\t{spec.root}/{rel}\t{recipe.mode}{guard}\t"
                          f"module={spec.module}@{spec.version}")
        return 0

    omit = set(args.omit)
    known = {recipe.id for edits in edits_by_rel.values() for recipe in edits}
    known |= {recipe.id for recipes in module_recipes.values()
              for edits in recipes.values() for recipe in edits}
    unknown = sorted(omit - known)
    if unknown:
        die("--omit names unknown recipe(s): " + ", ".join(unknown)
            + " (run mkpatch.py --list-recipes)")

    incomplete = SEAM_DIR / "RECIPES_INCOMPLETE"
    if incomplete.is_file():
        die("recipe migration incomplete -- delete this note only after the"
            " round-trip passes:\n" + incomplete.read_text().strip())

    version_file = goroot / "VERSION"
    if version_file.is_file() and version_file.read_text().strip():
        version = version_file.read_text().strip().splitlines()[0].strip()
    else:
        version = go_env(goroot, "GOVERSION")["GOVERSION"]
    if supported_release(version) is None:
        if re.fullmatch(r"go\d+\.\d+(?:\.\d+)?", version) is None:
            die(f"unsupported toolchain {version}: not a stock Go release; "
                f"mkpatch.py supports {', '.join(SUPPORTED_GO)}.\n"
                f"       A suffixed version names a patched tree (godst, a "
                f"compiler experiment), not the stock sources the overlay "
                f"targets. Point --goroot at a stock Go release.")
        die(f"unsupported toolchain {version}: mkpatch.py supports "
            f"{', '.join(SUPPORTED_GO)}.\n"
            f"       Add it to SUPPORTED_TARGETS in mkpatch.py after "
            f"re-checking the hook anchors and generating its "
            f"{patch_name(version)}, or point --goroot at a supported tree.")

    target_env = go_env(goroot, "GOOS", "GOARCH")
    goos, goarch = target_env["GOOS"], target_env["GOARCH"]
    if (version, goos, goarch) not in SUPPORTED_TARGETS:
        supported = ", ".join(target_label(t) for t in SUPPORTED_TARGETS)
        die(f"unsupported target {version}/{goos}/{goarch}: mkpatch.py "
            f"generates only for {supported}.\n"
            f"       GOOS/GOARCH come from the environment and `go env`; "
            f"generate on a supported platform, or add this target to "
            f"SUPPORTED_TARGETS in mkpatch.py.")

    compiled = target_file_platforms(goroot, sorted(edits_by_rel))
    validate_platform_coverage(edits_by_rel, compiled)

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
    goroot_files, goroot_diffs, goroot_counts = apply_recipe_set(
        edits_by_rel, goroot / "src", version, omit, "src",
        lambda rel: banner.format(rel=rel, version=version))
    # The GOROOT patch also records the generated modules and guards below.
    # Module recipes have their own patch: they replace files in the tracked
    # copy, not in GOROOT.
    diffs = list(goroot_diffs)
    applied, skipped, omitted = goroot_counts
    for rel, patched in goroot_files.items():
        dst_path = out / rel
        dst_path.parent.mkdir(parents=True, exist_ok=True)
        dst_path.write_text(patched)
        replace[str(goroot / "src" / rel)] = str(dst_path)

    module_patches: dict[tuple[str, str], pathlib.Path] = {}
    for spec in (() if args.no_modules else MODULE_SPECS):
        src_root = REPO_ROOT / spec.root
        module_files, module_diffs, counts = apply_recipe_set(
            module_recipes[spec.module], src_root, version, omit, spec.root,
            lambda rel, spec=spec: (
                "// Code generated by runtime_overlay/mkpatch.py from "
                f"{spec.root}/{{rel}} ({spec.module} {spec.version}). DO NOT EDIT.\n"
                "// Edit runtime_overlay/_seam/modulehooks/"
                f"{spec.hooks}/{{hook}} and re-run it instead; edits made\n"
                "// here are discarded on the next run.\n").format(
                    rel=rel, hook=rel[:-3] + ".hook"),
            gofmt_text)
        a, s_, o = counts
        applied += a
        skipped += s_
        omitted += o
        for rel, patched in module_files.items():
            dst_path = out / "modules" / spec.hooks / rel
            dst_path.parent.mkdir(parents=True, exist_ok=True)
            dst_path.write_text(patched)
            replace[str(src_root / rel)] = str(dst_path)
        patch_path = out / module_patch_name(spec.module, spec.version)
        patch_path.write_text(
            f"# generated by mkpatch.py for {spec.module} {spec.version}\n"
            + "".join(module_diffs))
        module_patches[(spec.module, spec.version)] = patch_path

    # Which modules this run emits. --no-faults drops the fault-only ones --
    # and their hooks, which the merge above already excluded.
    emitted = [(s, d) for s, d in MODULES
               if not (args.no_faults and s in FAULT_MODULES)]

    # Generated guard modules. They are not recipes: they carry the supported
    # target and toolchain lists, so a wrong build fails before any hook runs.
    generated = [
        ("runtime/zz_seam_platform.go",
         platform_guard_source(version, supported_platforms())),
        ("runtime/zz_seam_toolchain.go",
         toolchain_guard_source(version, goos, goarch)),
    ]

    written = {str(out / rel) for rel in edits_by_rel}
    written |= {str(out / dest) for _, dest in emitted}
    written |= {str(out / rel) for rel, _ in generated}
    for spec in MODULE_SPECS:
        written |= {str(out / "modules" / spec.hooks / rel)
                    for rel in module_recipes.get(spec.module, {})}
    for stray in sorted(out.rglob("*")):
        if stray.is_file() and str(stray) not in written \
                and stray.name not in ("overlay.json", "overlay.meta.json",
                                       "go.mod") \
                and not ((stray.name.startswith("goroot-")
                          or stray.name.startswith("modules-"))
                         and stray.name.endswith(".patch")):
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

    for dest_rel, text in generated:
        dst_path = out / dest_rel
        dst_path.parent.mkdir(parents=True, exist_ok=True)
        dst_path.write_text(text)
        diffs.append("".join(difflib.unified_diff(
            [], text.splitlines(keepends=True),
            fromfile="/dev/null", tofile=f"b/src/{dest_rel}")))
        replace[str(goroot / "src" / dest_rel)] = str(dst_path)
        print(f"  added   {dest_rel}")

    patch_path = out / patch_name(version)
    patch_path.write_text(
        f"# generated by mkpatch.py against {version}\n" + "".join(diffs))
    (out / "overlay.json").write_text(
        json.dumps({"Replace": replace}, indent=2, sort_keys=True) + "\n")
    (out / "overlay.meta.json").write_text(
        json.dumps(overlay_meta(version, goos, goarch,
                                [] if args.no_modules else MODULE_SPECS),
                   indent=2, sort_keys=True) + "\n")

    print(f"\nrecipes: {applied} applied, {skipped} skipped by guard, "
          f"{omitted} omitted ({total} total)")
    for spec in MODULE_SPECS:
        if (spec.module, spec.version) in module_patches:
            patch_path = module_patches[(spec.module, spec.version)]
            print(f"module:  {spec.module} {spec.version} -> {patch_path}")
    print(f"goroot:  {goroot}\nversion: {version}\ntarget:  {goos}/{goarch}")
    print(f"overlay: {out / 'overlay.json'}\ndiff:    {patch_path}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
