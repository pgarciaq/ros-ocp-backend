#!/usr/bin/env python3
"""Slice resolver for the V20 adversarial review campaign (#995).

The manifest (``slices.tsv``) is an ordered list of rules; the first rule that
matches a changed path claims it.  This script is the single source of truth for
"which files belong to slice S09", so a reviewer, the diff emitter and the
coverage gate can never disagree.

Subcommands::

    slices.py list                 # slice ids with file/line counts
    slices.py coverage             # per-slice counts + fail on unmapped files
    slices.py files <slice>        # changed paths in the slice, one per line
    slices.py diff  <slice>        # the pinned diff for the slice

Every subcommand works from the pinned base..head range in ``PINS``, never from
the working tree, so two legs reviewing "S13" are reviewing the same bytes even
if the checkout moves.
"""

import argparse
import fnmatch
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = Path(__file__).with_name("slices.tsv")

PINS = {
    "ros-ocp-backend": {
        "path": ROOT,
        "base": "9632aa16d75a907d003b2ed73ce0c782aa10fcc3",
        "head": "1a5a9e4e8268934c87b91058e48f751906e1c39e",
    },
    "koku-ui": {
        "path": ROOT.parent / "koku-ui",
        "base": "2b167201c5e99d31708da70728e250cd7202b572",
        "head": "a909df3f3540226393744f5cc4730efe40f2c387",
    },
}

# Not reviewed anywhere: generated third-party trees and lock files.  Recorded
# here, in one place, so an exclusion cannot be invented per leg.
EXCLUDED = ("vendor/*", "*lock.json", "package-lock.json", "*.pdf")


def load_rules():
    rules = []
    for lineno, line in enumerate(MANIFEST.read_text().splitlines(), 1):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        parts = line.split("\t")
        if len(parts) != 3:
            sys.exit(f"{MANIFEST}:{lineno}: expected 'slice<TAB>repo<TAB>rule'")
        slice_id, repo, rule = parts
        if repo not in PINS:
            sys.exit(f"{MANIFEST}:{lineno}: unknown repo {repo!r}")
        rules.append((slice_id, repo, rule))
    return rules


def is_excluded(path):
    return any(fnmatch.fnmatch(path, pat) for pat in EXCLUDED)


def repo_of(slice_id, rules):
    for sid, repo, _ in rules:
        if sid == slice_id:
            return repo
    sys.exit(f"unknown slice {slice_id!r}")


def changed_file_stats(repo):
    """path -> added lines, for the pinned range."""
    pin = PINS[repo]
    out = subprocess.run(
        ["git", "-C", str(pin["path"]), "diff", "--numstat", "--no-renames",
         f"{pin['base']}..{pin['head']}"],
        check=True, capture_output=True, text=True,
    ).stdout
    stats = {}
    for line in out.splitlines():
        added, _deleted, path = line.split("\t", 2)
        if is_excluded(path):
            continue
        stats[path] = 0 if added == "-" else int(added)
    return stats


def resolve(path, repo, rules):
    for slice_id, rule_repo, rule in rules:
        if rule_repo == repo and fnmatch.fnmatch(path, rule):
            return slice_id
    return None


def coverage(rules):
    rows = defaultdict(lambda: {"repo": "", "files": 0, "lines": 0})
    unmapped = []
    for repo in PINS:
        for path, added in changed_file_stats(repo).items():
            slice_id = resolve(path, repo, rules)
            if slice_id is None:
                unmapped.append(f"{repo}:{path}")
                continue
            rows[slice_id]["repo"] = repo
            rows[slice_id]["files"] += 1
            rows[slice_id]["lines"] += added
    return rows, unmapped


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("command", choices=("list", "coverage", "files", "diff"))
    parser.add_argument("slice", nargs="?")
    args = parser.parse_args(argv)

    rules = load_rules()

    if args.command in ("list", "coverage"):
        rows, unmapped = coverage(rules)
        for slice_id in sorted(rows):
            r = rows[slice_id]
            print(f"{slice_id}\t{r['repo']}\t{r['files']} files\t{r['lines']} lines")
        if unmapped:
            print(f"\nUNMAPPED ({len(unmapped)}):", file=sys.stderr)
            for item in unmapped:
                print(f"  {item}", file=sys.stderr)
            return 1
        return 0

    if not args.slice:
        parser.error(f"{args.command} needs a slice id")
    repo = repo_of(args.slice, rules)
    paths = sorted(p for p in changed_file_stats(repo)
                   if resolve(p, repo, rules) == args.slice)
    if not paths:
        sys.exit(f"slice {args.slice} has no changed files")

    if args.command == "files":
        print("\n".join(paths))
        return 0

    pin = PINS[repo]
    result = subprocess.run(
        ["git", "-C", str(pin["path"]), "diff", "--no-renames",
         f"{pin['base']}..{pin['head']}", "--", *paths],
        capture_output=True, text=True,
    )
    if result.returncode != 0:
        sys.exit(result.stderr)
    sys.stdout.write(result.stdout)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
