#!/usr/bin/env python3
"""Slice resolver for the adversarial review campaigns (#995, #1159).

The manifest (``slices.tsv`` for V20, ``slices-v21.tsv`` for V21) is an ordered
list of rules; the first rule that matches a changed path claims it.  This
script is the single source of truth for "which files belong to slice S09", so a
reviewer, the diff emitter and the coverage gate can never disagree.

Subcommands::

    slices.py list                 # slice ids with file/line counts
    slices.py coverage             # per-slice counts + fail on unmapped files
    slices.py files <slice>        # changed paths in the slice, one per line
    slices.py diff  <slice>        # the pinned diff for the slice

Every subcommand works from the pinned base..head range in ``PINS``, never from
the working tree, so two legs reviewing "S13" are reviewing the same bytes even
if the checkout moves.

``--campaign v21`` (or ``REVIEW_CAMPAIGN=v21``) selects the V21 pins and
manifest.  V20 stays the default so the V20 artifacts, tests and report appendix
keep resolving against the ranges they were written for.
"""

import argparse
import fnmatch
import os
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

CAMPAIGNS = {
    "v20": {
        "prefix": "V20",
        "manifest": "slices.tsv",
        "findings": ("docs", "audit", "v20", "findings"),
        "out_of_scope": {},
        "pins": {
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
        },
    },
    # V21 (#1159) reads the delta since V20's head, not the branch: the same
    # rule ids where the area is the same, so a slice result stays comparable.
    "v21": {
        "prefix": "V21",
        "manifest": "slices-v21.tsv",
        "findings": ("docs", "audit", "v21", "findings"),
        # Mapped but not dispatched: every changed file still resolves (the gate
        # is complete), while these slices are recorded as read-by-mechanism or
        # out of review scope (plan §4, §5).
        "out_of_scope": {
            "S34": "T3 internal prose (plans/superpowers/archive) — drift only, plan §4",
            "S35": "T3 internal prose (audit/operations/performance/…) — drift only, plan §4",
            "S36": "T3 dashboards — drift only, plan §4",
            "K7": "koku-ui non-ROS surfaces (hccm shell, onprem, libs); read only where a K7 path serves ROS (§2.1, §2.3)",
        },
        "pins": {
            "ros-ocp-backend": {
                "path": ROOT,
                "base": "1a5a9e4e8268934c87b91058e48f751906e1c39e",
                "head": "4b9ef1f2",
            },
            "koku-ui": {
                "path": ROOT.parent / "koku-ui",
                "base": "a909df3f3540226393744f5cc4730efe40f2c387",
                "head": "f1efa6d0",
            },
        },
    },
}

CAMPAIGN = "v20"
PREFIX = CAMPAIGNS[CAMPAIGN]["prefix"]
MANIFEST = Path(__file__).with_name(CAMPAIGNS[CAMPAIGN]["manifest"])
PINS = CAMPAIGNS[CAMPAIGN]["pins"]


def configure(campaign=None):
    """Bind PINS/MANIFEST/PREFIX to one campaign. Default from the environment."""
    global CAMPAIGN, PREFIX, MANIFEST, PINS
    name = campaign or os.environ.get("REVIEW_CAMPAIGN") or "v20"
    if name not in CAMPAIGNS:
        sys.exit(f"unknown campaign {name!r}; known: {sorted(CAMPAIGNS)}")
    CAMPAIGN = name
    PREFIX = CAMPAIGNS[name]["prefix"]
    MANIFEST = Path(__file__).with_name(CAMPAIGNS[name]["manifest"])
    PINS = CAMPAIGNS[name]["pins"]
    return name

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
    """The repository a slice belongs to, or None when there is no such slice.

    Returning None instead of exiting matters: validate-findings looks this up
    per record, and one mistyped slice id must fail that record rather than
    abort the run for every other session's output.
    """
    for sid, repo, _ in rules:
        if sid == slice_id:
            return repo
    return None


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
    parser.add_argument("--campaign", choices=sorted(CAMPAIGNS),
                        help="pinned range and manifest to resolve (default: $REVIEW_CAMPAIGN or v20)")
    args = parser.parse_args(argv)

    configure(args.campaign)
    rules = load_rules()

    if args.command in ("list", "coverage"):
        rows, unmapped = coverage(rules)
        oos = CAMPAIGNS[CAMPAIGN].get("out_of_scope") or {}
        for slice_id in sorted(rows):
            r = rows[slice_id]
            mark = f"\t{'out-of-scope' if slice_id in oos else 'in-scope'}" if oos else ""
            print(f"{slice_id}\t{r['repo']}\t{r['files']} files\t{r['lines']} lines{mark}")
        if unmapped:
            print(f"\nUNMAPPED ({len(unmapped)}):", file=sys.stderr)
            for item in unmapped:
                print(f"  {item}", file=sys.stderr)
            return 1
        return 0

    if not args.slice:
        parser.error(f"{args.command} needs a slice id")
    repo = repo_of(args.slice, rules)
    if repo is None:
        sys.exit(f"unknown slice {args.slice!r}")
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
