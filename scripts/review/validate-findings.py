#!/usr/bin/env python3
"""Validate adversarial-review findings files (#995, #1159).

The output contract exists so that dozens of slices produced by several models
compile into one report instead of several prose essays.  Every rule here is
mechanical; nothing is judged on wording.

A findings file is JSON Lines, one object per line:

    {"id": "V20-LEG1-S09-01", "slice": "S09", "leg": "leg1",
     "model": "glm-5-3", "lens": "saboteur", "severity": "P2",
     "title": "...", "file": "internal/engine/correlate/sleep.go",
     "line_start": 214, "line_end": 243,
     "claim": "When <condition>, <observable wrong outcome>",
     "mechanism": "why the code produces it",
     "evidence_kind": "code-path", "reproduction": "...",
     "verification": "asserted", "supersedes": null}

Usage::

    validate-findings.py docs/audit/v20/findings           # walk a tree
    validate-findings.py path/to/S09.jsonl                 # one file
    validate-findings.py --campaign v21                    # the V21 tree + ranges

Exit status is 0 only when every record is valid.
"""

import json
import os
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import slices as slicelib  # noqa: E402  (sibling module, resolved by path)

REQUIRED = {
    "id": str, "slice": str, "leg": str, "model": str, "lens": str,
    "severity": str, "title": str, "file": str, "line_start": int,
    "line_end": int, "claim": str, "mechanism": str, "evidence_kind": str,
    "reproduction": str, "verification": str,
}
SEVERITIES = {"P1", "P2", "P3"}
EVIDENCE = {"code-path", "executed", "doc-only"}
VERIFICATIONS = {"asserted", "reproduced", "refuted"}
PLACEHOLDERS = {"", "n/a", "na", "none", "todo", "tbd", "not run", "-"}
# Legs that audit findings rather than a slice. They read wherever a fix landed,
# so they file against a file and name their batch in `slice` ("api-a"). The
# mapping invariant is not waived: the file must still resolve to a real slice,
# and that slice — not the label — is what the report counts.
BATCH_LEGS = {"leg5"}

MAX_FILE_LINES = {}


def blob_lines(repo, path):
    key = (repo, path)
    if key not in MAX_FILE_LINES:
        pin = slicelib.PINS[repo]
        result = subprocess.run(
            ["git", "-C", str(pin["path"]), "show", f"{pin['head']}:{path}"],
            capture_output=True, text=True,
        )
        MAX_FILE_LINES[key] = -1 if result.returncode != 0 else len(result.stdout.splitlines())
    return MAX_FILE_LINES[key]


def validate_record(rec, where, rules, errors):
    def fail(msg):
        errors.append(f"{where}: {msg}")

    for field, kind in REQUIRED.items():
        if field not in rec:
            fail(f"missing field {field!r}")
        elif not isinstance(rec[field], kind):
            fail(f"field {field!r} must be {kind.__name__}")
    if errors:
        return

    if rec["severity"] not in SEVERITIES:
        fail(f"severity {rec['severity']!r} not in {sorted(SEVERITIES)}")
    if rec["evidence_kind"] not in EVIDENCE:
        fail(f"evidence_kind {rec['evidence_kind']!r} not in {sorted(EVIDENCE)}")
    if rec["verification"] not in VERIFICATIONS:
        fail(f"verification {rec['verification']!r} not in {sorted(VERIFICATIONS)}")

    slice_id = rec["slice"]
    repo = slicelib.repo_of(slice_id, rules)
    derived = False
    if repo is None:
        if rec["leg"] not in BATCH_LEGS:
            fail(f"slice {slice_id!r} is not a slice id")
            return
        repo = next((r for r in slicelib.PINS
                     if slicelib.resolve(rec["file"], r, rules)), None)
        if repo is None:
            fail(f"file {rec['file']!r} belongs to no slice in any repository")
            return
        slice_id = slicelib.resolve(rec["file"], repo, rules)
        derived = True

    batch = rec.get("batch") or (rec["slice"] if derived else None)
    if "batch" in rec and not isinstance(rec["batch"], str):
        fail("field 'batch' must be str")
    if not rec["id"].startswith(f"{slicelib.PREFIX}-"):
        fail(f"id {rec['id']!r} must start with '{slicelib.PREFIX}-'")
    elif derived and batch:
        if batch.lower() not in rec["id"].lower():
            fail(f"id {rec['id']!r} must name the batch {batch!r}")
    elif slice_id not in rec["id"]:
        fail(f"id {rec['id']!r} must contain the slice id {slice_id!r}")

    if len(rec["claim"]) < 40:
        fail("claim must state a condition and an observable wrong outcome (>= 40 chars)")
    if len(rec["mechanism"]) < 20:
        fail("mechanism must explain why the code produces the claim (>= 20 chars)")

    if rec["line_start"] < 1 or rec["line_end"] < rec["line_start"]:
        fail("line_start must be >= 1 and <= line_end")
        return

    total = blob_lines(repo, rec["file"])
    if total < 0:
        fail(f"file {rec['file']!r} does not exist at {repo} {slicelib.PINS[repo]['head'][:8]}")
        return
    if rec["line_end"] > total:
        fail(f"line_end {rec['line_end']} past end of {rec['file']!r} ({total} lines)")

    mapped = slicelib.resolve(rec["file"], repo, rules)
    if mapped != slice_id:
        fail(f"file {rec['file']!r} belongs to slice {mapped!r}, not {slice_id!r}")

    if rec["verification"] == "reproduced":
        if rec["reproduction"].strip().lower() in PLACEHOLDERS or len(rec["reproduction"]) < 10:
            fail("verification 'reproduced' requires a runnable reproduction")
        if rec["evidence_kind"] == "doc-only":
            fail("verification 'reproduced' cannot rest on doc-only evidence")
    if rec["verification"] == "refuted":
        if not rec.get("supersedes"):
            fail("verification 'refuted' requires the superseded finding id")
    return derived


def iter_jsonl(path):
    for lineno, line in enumerate(path.read_text().splitlines(), 1):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        try:
            yield lineno, json.loads(line)
        except json.JSONDecodeError as exc:
            yield lineno, exc


def main(argv):
    args = list(argv[1:])
    campaign = None
    if "--campaign" in args:
        idx = args.index("--campaign")
        if idx + 1 >= len(args):
            print("--campaign needs a value", file=sys.stderr)
            return 2
        campaign = args[idx + 1]
        del args[idx:idx + 2]
    slicelib.configure(campaign or os.environ.get("REVIEW_CAMPAIGN"))

    targets = [Path(a) for a in args]
    if not targets:
        targets = [slicelib.ROOT.joinpath(*slicelib.CAMPAIGNS[slicelib.CAMPAIGN]["findings"])]
    files = []
    for target in targets:
        files.extend(sorted(target.rglob("*.jsonl")) if target.is_dir() else [target])
    if not files:
        print("no findings files found", file=sys.stderr)
        return 1

    rules = slicelib.load_rules()
    errors, total, derived = [], 0, 0
    for path in files:
        for lineno, rec in iter_jsonl(path):
            total += 1
            where = f"{path}:{lineno}"
            if isinstance(rec, Exception):
                errors.append(f"{where}: invalid JSON: {rec}")
                continue
            derived += bool(validate_record(rec, where, rules, errors))

    for err in errors:
        print(err, file=sys.stderr)
    note = f" ({derived} cross-slice records resolved to their file's slice)" if derived else ""
    print(f"validated {total} findings in {len(files)} files: "
          f"{'OK' if not errors else f'{len(errors)} errors'}{note}")
    return 1 if errors else 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
