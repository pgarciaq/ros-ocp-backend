#!/usr/bin/env python3
"""Merge V20 review findings into one adjudication table (#995).

Dedupe is by **claim**, never by vote: three models agreeing is not three pieces
of evidence when two of them share priors with each other and with the author.
A claim found by one leg and refuted by nobody outranks a claim found by three
that a refutation half-answered.

Grouping rule (mechanical, reproducible):

    same file  AND  |line_start delta| <= 5  AND  claim-token Jaccard >= 0.30
      or
    same file  AND  claim-token Jaccard >= 0.65

A refutation is a findings record with ``"verification": "refuted"`` and
``"supersedes": "<finding id>"``.

Usage::

    merge-findings.py docs/audit/v20/findings --out docs/audit/v20/merge.md
"""

import argparse
import json
import sys
from collections import Counter, defaultdict
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import slices as slicelib  # noqa: E402

STOPWORDS = {
    "a", "an", "the", "and", "or", "of", "to", "in", "on", "for", "with", "is",
    "are", "be", "been", "it", "its", "this", "that", "when", "then", "but",
    "not", "no", "do", "does", "did", "so", "as", "at", "by", "from", "than",
    "which", "while", "if", "any", "all", "one", "two", "same", "into", "we",
}


def tokens(text):
    cleaned = "".join(ch.lower() if ch.isalnum() else " " for ch in text)
    return {t for t in cleaned.split() if len(t) > 2 and t not in STOPWORDS}


def jaccard(a, b):
    if not a or not b:
        return 0.0
    return len(a & b) / len(a | b)


def load_findings(paths):
    records = []
    for path in paths:
        for lineno, line in enumerate(path.read_text().splitlines(), 1):
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            rec = json.loads(line)
            rec["_origin"] = f"{path.name}:{lineno}"
            rec["_tokens"] = tokens(rec["claim"])
            records.append(rec)
    return records


def near(a, b):
    if a["file"] != b["file"]:
        return False
    delta = abs(a["line_start"] - b["line_start"])
    score = jaccard(a["_tokens"], b["_tokens"])
    return (delta <= 5 and score >= 0.30) or score >= 0.65


def group(records):
    parent = list(range(len(records)))

    def find(i):
        while parent[i] != i:
            parent[i] = parent[parent[i]]
            i = parent[i]
        return i

    for i, a in enumerate(records):
        for j in range(i + 1, len(records)):
            if near(a, records[j]):
                parent[find(j)] = find(i)

    grouped = defaultdict(list)
    for i, rec in enumerate(records):
        grouped[find(i)].append(rec)
    return list(grouped.values())


def fmt_group(members):
    first = min(members, key=lambda r: r["line_start"])
    legs = sorted({m["leg"] for m in members})
    ids = ", ".join(m["id"] for m in members)
    models = ", ".join(sorted({m["model"] for m in members}))
    return (f"| {ids} | {first['slice']} | {first['severity']} | "
            f"`{first['file']}:{first['line_start']}` | {len(legs)} ({models}) | "
            f"{first['claim']} |")


HEADER = ("| id | slice | sev | location | legs (models) | claim |\n"
          "|---|---|---|---|---|---|")


def render(records, out_path):
    candidates = [r for r in records if r["verification"] != "refuted"]
    refutations = [r for r in records if r["verification"] == "refuted"]
    by_id = {r["id"]: r for r in candidates}

    refuted_ids = set()
    for ref in refutations:
        target = ref.get("supersedes")
        if target:
            refuted_ids.add(target)

    groups = group(candidates) if candidates else []
    multi, single, contested = [], [], []
    for members in groups:
        ids = {m["id"] for m in members}
        legs = {m["leg"] for m in members}
        if ids & refuted_ids:
            contested.append(members)
        elif len(legs) >= 2:
            multi.append(members)
        else:
            single.append(members)

    sev = Counter(r["severity"] for r in candidates)
    lines = [
        "# V20 findings — merged adjudication table",
        "",
        f"Records: {len(records)} · candidates {len(candidates)} · "
        f"refutations {len(refutations)} · groups {len(groups)}",
        "",
        f"Severity among candidates: P1 {sev.get('P1', 0)} · "
        f"P2 {sev.get('P2', 0)} · P3 {sev.get('P3', 0)}",
        "",
        "## 1. Found by 2+ legs, unrefuted",
        "",
        "Highest signal: independent legs with different reading orders converged.",
        "",
        HEADER,
    ]
    lines += [fmt_group(m) for m in sorted(multi, key=lambda g: (g[0]["severity"], g[0]["slice"]))]
    if not multi:
        lines.append("| — | | | | | none |")

    lines += ["", "## 2. Contested (a refutation names a member)", "",
              "Adjudicate by reading the code, never by preferring a model.", "",
              HEADER]
    lines += [fmt_group(m) for m in sorted(contested, key=lambda g: g[0]["slice"])]
    if not contested:
        lines.append("| — | | | | | none |")

    lines += ["", "## 3. Found once, unrefuted", "", HEADER]
    lines += [fmt_group(m) for m in sorted(single, key=lambda g: (g[0]["severity"], g[0]["slice"]))]
    if not single:
        lines.append("| — | | | | | none |")

    if refutations:
        lines += ["", "## 4. Refutations", "",
                  "| refutation | target | verdict evidence |\n|---|---|---|"]
        for ref in refutations:
            lines.append(f"| {ref['id']} | {ref.get('supersedes')} | {ref['mechanism']} |")

    text = "\n".join(lines) + "\n"
    if out_path:
        out_path.parent.mkdir(parents=True, exist_ok=True)
        out_path.write_text(text)
        print(f"wrote {out_path} ({len(groups)} groups)")
    else:
        sys.stdout.write(text)
    return len(groups)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("paths", nargs="+")
    parser.add_argument("--out")
    args = parser.parse_args(argv)

    files = []
    for raw in args.paths:
        p = Path(raw)
        files.extend(sorted(p.rglob("*.jsonl")) if p.is_dir() else [p])
    if not files:
        print("no findings files found", file=sys.stderr)
        return 1

    records = load_findings(files)
    render(records, Path(args.out) if args.out else None)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
