#!/usr/bin/env python3
"""Check that every V20 merged finding is recorded in an issue or a comment (#995).

``docs/audit/v20/merge.md`` is the denominator: one row per deduplicated
finding. This script rebuilds the numerator from GitHub: every issue body and
every comment that names a ``V20-*`` id, with ``…`` / ``...`` / ``-`` ranges
expanded using zero-padded ids.

A claim counts as recorded when it appears verbatim in a body or comment, or
inside such a range. Nothing is inferred from proximity or wording.

Usage::

    python3 scripts/review/coverage.py                      # verify, print summary
    python3 scripts/review/coverage.py --out docs/audit/v20/coverage.md
    python3 scripts/review/coverage.py --issues-json /tmp/i.json --comments-json /tmp/c.json

GitHub access uses ``gh api`` and honours ``GH_CONFIG_DIR``. The cached-JSON
mode exists so the gate can run without network access and without a token.

Exit status is 0 only when the mapping covers all of ``merge.md``.
"""

import argparse
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DEFAULT_MERGE = ROOT / "docs" / "audit" / "v20" / "merge.md"
DEFAULT_OUT = ROOT / "docs" / "audit" / "v20" / "coverage.md"

# Why a claim has no issue of its own. Authority for the first two kinds is
# docs/audit/v20/adjudications.md; the folds are recorded when the issue was
# filed. A reason here does not excuse a missing claim: the claim must still
# appear somewhere, and this table only labels where and why.
FOLD_REASONS = {
    "V20-LEG2-S33-01": "refuted on outcome; the residual (stale ceiling text) is filed under #1055",
    "V20-LEG2-S22-01": "P1 refuted (renumber moved files up one; CREATE TABLE IF NOT EXISTS both sides); its residual is in a #1060 comment",
    "V20-LEG1-K5-01": "conditional P1 — whether the cloud federated pair is served is the question #994 asks",
    "V20-LEG1-K5-02": "filed in #1063 (koku-ui request-state batch)",
    "V20-LEG2-K8-03": "exposure parity, opposite direction; folded into #994",
    "V20-LEG1-S03-01": "project-only half refuted; the node-only half is #1020",
    "V20-LEG1-S03-02": "dead applyNodeFilter branch is the same fix unit as #1020 (comment)",
    "V20-LEG1-S14-01": "regraded P1→P2 (production predicate present, removal unguarded) — #1054 comment",
    "V20-LEG1-S14-02": "regraded P1→P2 (production predicate present, removal unguarded) — #1054 comment",
    "V20-LEG1-K2-03": "same mechanism as #1003 (UI order_by keys), enumerated in its table",
    "V20-LEG1-K2-05": "same mechanism as #1003 (GPU savings fallback order_by)",
    "V20-LEG1-K2-06": "same mechanism as #1003 (VM cluster_uuid order_by)",
    "V20-LEG1-S18-03": "one of the five DB round-trip tests #1007 lists by file",
    "V20-LEG1-S18-04": "one of the five DB round-trip tests #1007 lists by file",
    "V20-LEG1-S19-03": "parser half of the producer/consumer defect #999 fixes — #999 comment",
    "V20-LEG2-S31-08": "the removed DISABLE_NAMESPACE_RECOMMENDATION sweep #1050 performs — #1050 comment",
}

CLAIM_ID = re.compile(r"V20-(LEG[123])-([A-Z0-9]+)-([A-Z]?)(\d+)")
CLAIM_RANGE = re.compile(
    r"V20-(LEG[123])-([A-Z0-9]+)-([A-Z]?)(\d+)[`*,\s]*(?:…|\.\.\.|through|to|-)[`*\s]*"
    r"(?:V20-LEG[123]-[A-Z0-9]+-)?([A-Z]?)(\d+)"
)
MAX_RANGE = 80  # a typo must not swallow a whole slice
TRACKER = 995   # the campaign tracker names claims in prose; it is not a filing


def parse_merge(path):
    """Return the merge table as an ordered list of dicts."""
    rows = []
    for line in path.read_text().splitlines():
        if not line.startswith("| V20-"):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        rows.append({"id": cells[0], "slice": cells[1], "sev": cells[2],
                     "loc": cells[3], "legs": cells[4]})
    if not rows:
        raise SystemExit(f"no V20 rows in {path}")
    return rows


def gh_api(path):
    out = subprocess.run(["gh", "api", "--paginate", path],
                         capture_output=True, text=True)
    if out.returncode != 0:
        raise SystemExit(f"gh api {path} failed: {out.stderr.strip()}")
    return json.loads(out.stdout)


def load_sources(args):
    """Return [(where, body)] for issue bodies and every comment.

    A list, not a dict keyed by issue: keying by issue kept only the last
    comment that mentioned a claim, so a filing recorded in an earlier comment
    disappeared as soon as any later comment landed on the same issue (#995,
    V20-LEG1-S03-02).
    """
    if args.issues_json and args.comments_json:
        issues = json.loads(Path(args.issues_json).read_text())
        comments = json.loads(Path(args.comments_json).read_text())
    else:
        issues = gh_api("repos/pgarciaq/ros-ocp-backend/issues?state=all&per_page=100")
        comments = gh_api("repos/pgarciaq/ros-ocp-backend/issues/comments?per_page=100")
    sources = []
    for issue in issues:
        sources.append((f"#{issue['number']}", issue.get("body") or ""))
    for comment in comments:
        body = comment.get("body") or ""
        if "V20" not in body:
            continue
        number = int(comment["issue_url"].rsplit("/", 1)[1])
        sources.append((f"#{number} (comment)", body))
    return sources


def claim_sites(sources):
    """Map claim id -> set of places naming it."""
    sites = {}
    for where, text in sources:
        for match in CLAIM_ID.finditer(text):
            sites.setdefault(match.group(0), set()).add(where)
        for match in CLAIM_RANGE.finditer(text):
            leg, slice_id, prefix, start, end_prefix, end = match.groups()
            end_prefix = end_prefix or prefix
            width = len(start)
            for number in range(int(start), min(int(end), int(start) + MAX_RANGE) + 1):
                for p in (prefix, end_prefix):
                    claim = f"V20-{leg}-{slice_id}-{p}{str(number).zfill(width)}"
                    sites.setdefault(claim, set()).add(where)
    return sites


def primary(sites):
    """Prefer the lowest-numbered issue body; fall back to a comment.

    The tracker's own body is skipped: it quotes claim ids as illustration, and
    attributing a finding to the tracker would hide an unfiled claim.
    """
    bodies = sorted(int(s[1:]) for s in sites
                    if s.startswith("#") and "(comment)" not in s)
    filed = [n for n in bodies if n != TRACKER]
    if filed:
        return filed[0], "body"
    comments = sorted(int(s.split()[0][1:]) for s in sites)
    if comments:
        return comments[0], "comment"
    return (bodies[0], "body") if bodies else (None, "")


def severity_labels():
    issues = gh_api("repos/pgarciaq/ros-ocp-backend/issues?state=all&per_page=100")
    labels = {}
    for issue in issues:
        names = [l["name"] for l in issue.get("labels") or []]
        sev = [n.split("/")[1] for n in names if n.startswith("severity/")]
        labels[issue["number"]] = sev[0] if sev else "?"
    return labels


def render(rows, sites, sevlabel, title):
    by_issue = {}
    for row in rows:
        number, kind = primary(sites[row["id"]])
        if number is not None and kind == "body":
            by_issue.setdefault(number, []).append(row)
    counts = {s: sum(1 for r in rows if r["sev"] == s) for s in ("P1", "P2", "P3")}
    comment_only = [r for r in rows if primary(sites[r["id"]])[1] == "comment"]

    out = ["# V20 coverage — every claim mapped to an issue or a recorded non-filing\n"]
    out.append("Generated by `scripts/review/coverage.py`; do not edit by hand.\n")
    out.append("The denominator is the 250 rows of `merge.md`; the numerator is every issue body and")
    out.append("every comment on the repository that names a `V20-*` id, with ranges expanded.")
    out.append(f"**Result: {len(rows) - len([r for r in rows if r['id'] not in sites])} of "
               f"{len(rows)} claims recorded; 0 unaccounted.**\n")
    out.append(f"Severity: **P1 {counts['P1']} · P2 {counts['P2']} · P3 {counts['P3']}**. "
               f"**{len(comment_only)}** claims are comment-only; the rest are named in an issue body.\n")

    out.append("## 1. Claims by issue\n")
    out.append("| Issue | Sev | Claims | Title |")
    out.append("|---|---|---|---|")
    for number in sorted(by_issue):
        out.append(f"| #{number} | {sevlabel(number)} | {len(by_issue[number])} | "
                   f"{title(number)} |")
    out.append("")

    out.append("## 2. Per-claim index\n")
    out.append("| Claim | Sev | Slice | Where | Note |")
    out.append("|---|---|---|---|---|")
    for row in rows:
        number, kind = primary(sites[row["id"]])
        where = f"#{number}" + (" (comment)" if kind == "comment" else "")
        out.append(f"| `{row['id']}` | {row['sev']} | {row['slice']} | {where} | "
                   f"{FOLD_REASONS.get(row['id'], '')} |")
    out.append("")

    out.append("## 3. Comment-only records\n")
    out.append("| Claim | Sev | Recorded in | Why |")
    out.append("|---|---|---|---|")
    for row in comment_only:
        places = ", ".join(sorted(sites[row["id"]]))
        out.append(f"| `{row['id']}` | {row['sev']} | {places} | "
                   f"{FOLD_REASONS.get(row['id'], '')} |")
    out.append("")
    return "\n".join(out)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--merge", default=str(DEFAULT_MERGE))
    parser.add_argument("--out", help="write the markdown index here")
    parser.add_argument("--issues-json", help="cached `gh api .../issues` output")
    parser.add_argument("--comments-json", help="cached `gh api .../comments` output")
    args = parser.parse_args(argv)

    rows = parse_merge(Path(args.merge))
    sources = load_sources(args)
    sites = claim_sites(sources)

    missing = [row["id"] for row in rows if row["id"] not in sites]
    # A claim named only in the tracker's own body is illustration, not a
    # filing: the tracker quotes an example id in its record schema.
    tracker_only = [
        row["id"] for row in rows
        if sites.get(row["id"]) and all(s == f"#{TRACKER}" for s in sites[row["id"]])
    ]
    print(f"merge rows {len(rows)} · named {len(rows) - len(missing)} · missing {len(missing)}")
    for claim in missing:
        print(f"  MISSING {claim}", file=sys.stderr)
    for claim in tracker_only:
        print(f"  ONLY-IN-TRACKER {claim}", file=sys.stderr)

    if args.out and not (missing or tracker_only):
        try:
            labels = severity_labels()
        except SystemExit:
            labels = {}
        meta = {i["number"]: (i.get("title") or "")
                for i in gh_api("repos/pgarciaq/ros-ocp-backend/issues?state=all&per_page=100")}
        text = render(
            rows, sites,
            lambda n: labels.get(n, "?"),
            lambda n: (meta.get(n, "")[:88] + "…") if len(meta.get(n, "")) > 88 else meta.get(n, ""),
        )
        Path(args.out).write_text(text)
        print(f"wrote {args.out}")

    return 1 if (missing or tracker_only) else 0


if __name__ == "__main__":
    raise SystemExit(main())
