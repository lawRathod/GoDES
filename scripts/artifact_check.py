#!/usr/bin/env python3
"""Fail if a record path cited by the thesis docs is in neither the artifact nor git.

The sources are THESIS.md, REPRODUCTION-REPORT.md, EXPERIMENTS.md, k8s/THESIS.md and
docs/**.  Command output destinations (`-record`, `-out`, `-pinfile`) and `<...>`/`{...}`
templates are not evidence paths and are skipped; everything else must be in the archive
(or under a cited directory that is) or tracked by git.  Absolute home-directory paths are a
hard failure: a citation must be repo-relative so the bundle can carry it.
"""
import fnmatch
import glob
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SOURCES = ["THESIS.md", "REPRODUCTION-REPORT.md", "EXPERIMENTS.md", "k8s/THESIS.md"]
SOURCES += sorted(
    p for p in glob.glob(os.path.join(ROOT, "docs", "**", "*"), recursive=True)
    if os.path.isfile(p)
)
TOKEN = re.compile(r"(?<![\w./-])out/[A-Za-z0-9._/*<>%+-]+")
OUTPUT = re.compile(r"-(?:record|out|pinfile)\s+(out/[^\s`]+)")
ABSOLUTE = re.compile(r"/(?:home)/[^\s`'\")\]]+")


def archive_entries(path):
    raw = subprocess.check_output(["tar", "--zstd", "-tf", path], text=True)
    return [e[2:] if e.startswith("./") else e for e in raw.splitlines() if e]


def under(path, entries):
    prefix = path + "/"
    return any(e == path or e.startswith(prefix) for e in entries)


def main():
    if len(sys.argv) != 2:
        sys.exit("usage: artifact_check.py <archive.tar.zst>")
    archive = sys.argv[1]
    if not os.path.isabs(archive):
        archive = os.path.join(ROOT, archive)
    entries = archive_entries(archive)
    tracked = [
        p for p in subprocess.check_output(
            ["git", "-C", ROOT, "ls-files", "-z"], text=True
        ).split("\0")
        if p
    ]

    cited = {}
    absolutes = {}
    templates = set()
    outputs = set()
    for rel in SOURCES:
        path = rel if os.path.isabs(rel) else os.path.join(ROOT, rel)
        try:
            text = open(path, encoding="utf-8", errors="ignore").read()
        except OSError:
            continue
        src = os.path.relpath(path, ROOT)
        for line in text.splitlines():
            for m in ABSOLUTE.finditer(line):
                absolutes.setdefault(m.group(0).rstrip(".,;:)`"), set()).add(src)
            outs = {m.group(1).rstrip(".,;:)`") for m in OUTPUT.finditer(line)}
            outputs |= outs
            for m in TOKEN.finditer(line):
                t = m.group(0).rstrip(".,;:)`")
                if t in outs:
                    continue
                if any(ch in t for ch in "<>{}"):
                    templates.add(t)
                    continue
                cited.setdefault(t, set()).add(src)

    missing = []
    in_bundle = in_git = 0
    for token, srcs in sorted(cited.items()):
        p = token.rstrip("/")
        if "*" in p:
            ok = any(fnmatch.fnmatch(e, p) for e in entries) or any(
                fnmatch.fnmatch(e, p) for e in tracked
            )
        elif under(p, entries) or any(e.startswith(p) for e in entries):
            ok = True
            in_bundle += 1
        elif under(p, tracked) or any(e.startswith(p) for e in tracked):
            ok = True
            in_git += 1
        else:
            ok = False
        if not ok:
            missing.append((token, sorted(srcs)))

    print(
        "artifact-check: %d cited paths (%d in bundle, %d in git only); "
        "%d template(s), %d command output path(s) skipped"
        % (len(cited), in_bundle, in_git, len(templates), len(outputs))
    )
    if absolutes:
        print("artifact-check: FAIL — absolute home-directory path cited (use a repo-relative out/... path):")
        for token, srcs in sorted(absolutes.items()):
            print("  %s  (%s)" % (token, ", ".join(srcs)))
    if missing:
        print("artifact-check: FAIL — cited but not in the bundle or git:")
        for token, srcs in missing:
            print("  %s  (%s)" % (token, ", ".join(srcs)))
    if absolutes or missing:
        return 1
    print("artifact-check: OK — every cited path is in the bundle or git")
    return 0


if __name__ == "__main__":
    sys.exit(main())
