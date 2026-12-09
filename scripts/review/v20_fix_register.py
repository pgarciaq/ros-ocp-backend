#!/usr/bin/env python3
"""Build the V20 finding -> fix commit -> files register for the V21 review (#1159).

V20 filed 250 findings as 89 issues (#996-#1084). All 89 are closed, and V21's
first leg has to answer one question per issue: **is the mechanism in the
finding's claim closed in today's code?**

The register exists because `git log` alone cannot answer it. Only 75 of the 89
issue numbers appear in commit messages inside the V21 range: the rest either
landed before V20's head (`1a5a9e4e`) or are referenced only in the issue
thread. So the register is rebuilt from each issue's closing comment as well —
and a SHA named in a comment that does not resolve in this repository is
reported as `unresolved-sha`, never silently dropped. A fix register that
quietly omits a fix would make leg 5 review the wrong tree.

Usage::

    # live: fetch the 89 issues from GitHub, search the branch, write the register
    v20_fix_register.py --out docs/audit/v21/fix-register.json

    # offline: join pre-collected fixtures (no network, used by the tests)
    v20_fix_register.py --issues-json F --comments-json F --commits-json F --out F

The register is *input* to leg 5, not a verdict: it records which commits a
finding's fix is claimed to be in and whether they fall inside the V21 range.
The `disposition` field is written by the reviewer (complete / partial /
bypassed / reverted / no-fix-found), never inferred from a commit message.
"""

import argparse
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
FIRST, LAST = 996, 1084
REPO = "pgarciaq/ros-ocp-backend"
# V20 covered both repositories, so its findings split across them: 12 of the 89
# fixes live in koku-ui. A register that searched only the backend would report
# those 12 as "no-fix-found" — a false green in exactly the place leg 5 trusts.
REPOS = {
    "ros-ocp-backend": {
        "path": ROOT,
        "branch_base": "9632aa16d75a907d003b2ed73ce0c782aa10fcc3",
        "delta_base": "1a5a9e4e8268934c87b91058e48f751906e1c39e",
        "delta_head": "4b9ef1f2",
    },
    "koku-ui": {
        "path": ROOT.parent / "koku-ui",
        "branch_base": "2b167201c5e99d31708da70728e250cd7202b572",
        "delta_base": "a909df3f3540226393744f5cc4730efe40f2c387",
        "delta_head": "f1efa6d0",
    },
}
DELTA_BASE = REPOS["ros-ocp-backend"]["delta_base"]
DELTA_HEAD = REPOS["ros-ocp-backend"]["delta_head"]
BRANCH_BASE = REPOS["ros-ocp-backend"]["branch_base"]
# A range reference is not a fix: comments cite the reviewed head to locate the
# finding. Attributing those to the issue would invent a fix commit.
RANGE_REFS = ("9632aa16", "1a5a9e4e", "4b9ef1f2", "2b167201", "a909df3f", "f1efa6d0")
SHA = re.compile(r"\b([0-9a-f]{7,40})\b", re.IGNORECASE)
# A closed-as-duplicate issue has no fix of its own; its successor does. Reporting
# it as "no-fix-found" would send leg 5 to read the wrong code (#1034 is a
# duplicate of #1087, filed after V20's range).
DUPLICATE = re.compile(r"(?:duplicate of|duplicates|superseded by)\s*#(\d+)", re.IGNORECASE)


def is_range_ref(candidate):
    return any(candidate.lower().startswith(ref) for ref in RANGE_REFS)


def sh(args, **kw):
    return subprocess.run(args, capture_output=True, text=True, check=True, **kw).stdout


def collect_issues():
    issues = []
    for number in range(FIRST, LAST + 1):
        out = sh(["gh", "issue", "view", str(number), "--repo", REPO,
                  "--json", "number,title,state,closedAt,body,comments,labels"])
        issues.append(json.loads(out))
    return issues


def collect_commits():
    """Every commit on each repository's phase17 span, with the files it touched."""
    commits = []
    for repo, pin in REPOS.items():
        if not Path(pin["path"]).exists():
            sys.exit(f"{repo}: checkout missing at {pin['path']} — the register cannot "
                     "search a repository it cannot see")
        raw = sh(["git", "-C", str(pin["path"]), "log", f"{pin['branch_base']}..HEAD",
                  "--format=%x1e%H%x1f%s", "--name-only"])
        delta = set(sh(["git", "-C", str(pin["path"]), "rev-list",
                        f"{pin['delta_base']}..{pin['delta_head']}"]).split())
        for record in raw.split("\x1e"):
            lines = [line for line in record.splitlines() if line.strip()]
            if not lines:
                continue
            sha, subject = lines[0].split("\x1f", 1)
            commits.append({"sha": sha, "subject": subject, "files": lines[1:],
                            "repo": repo, "in_delta": sha in delta})
    return commits


def resolve_sha(prefix, known):
    """Full sha for a comment-quoted prefix, or None when it is not a commit here."""
    if len(prefix) < 7:
        return None
    for commit in known:
        if commit["sha"].startswith(prefix.lower()):
            return commit["sha"]
    return None


def repo_hint(issue):
    """Which repository a finding belongs to, from its title prefix."""
    title = (issue.get("title") or "").lower()
    return "koku-ui" if title.startswith("koku-ui") else "ros-ocp-backend"


def build(issues, commits):
    known = {}
    for commit in commits:
        known.setdefault(commit["sha"].lower(), commit)
    rows = []
    for issue in issues:
        number = issue["number"]
        hint = repo_hint(issue)
        # 1. commits whose message names the issue ("(#1042)", "fixes #1042").
        named = [c for c in commits if f"#{number}" in c["subject"]]
        named_shas = {c["sha"] for c in named}
        # 2. shas quoted in the issue body or its comments — the only path for a
        #    fix that landed before V20's head or was recorded only in the thread.
        #    A quoted sha counts when it names the issue, or when it lives in the
        #    issue's own repository; a range reference never counts.
        texts = [issue.get("body") or ""] + [c.get("body") or ""
                                             for c in issue.get("comments") or []]
        cited, quoted, candidates, unresolved, range_refs = [], [], [], [], []
        for text in texts:
            for candidate in SHA.findall(text):
                if is_range_ref(candidate):
                    range_refs.append(candidate)
                    continue
                full = resolve_sha(candidate, commits)
                if full is None:
                    # 7+ hex chars that resolve to nothing: a truncated sha, a
                    # foreign repository, or prose that looks like one. Recorded
                    # so it can be checked, not discarded.
                    if len(candidate) >= 10 and not candidate.isdigit():
                        unresolved.append(candidate)
                    continue
                if full not in cited:
                    cited.append(full)
        # A cited sha is only a *candidate*: threads cite the reviewed head, the
        # commit that introduced the defect, and the tracker's commit as often as
        # the fix. Promoting those to fix commits would manufacture an
        # attribution (#996 picked up a commit naming #995 this way), so a
        # candidate is recorded, never counted, until a reader confirms it.
        for sha in cited:
            commit = known.get(sha.lower())
            if commit is None:
                continue
            if f"#{number}" in commit["subject"]:
                quoted.append(commit)
            elif commit["repo"] == hint:
                candidates.append(commit)

        picks = named + [c for c in quoted if c["sha"] not in named_shas]
        candidates = [c for c in candidates if c["sha"] not in named_shas
                      and c["sha"] not in {x["sha"] for x in picks}]
        delta = [c["sha"] for c in picks if c["in_delta"]]
        duplicate_of = None
        for text in texts:
            match = DUPLICATE.search(text)
            if match:
                duplicate_of = int(match.group(1))
                break

        if delta:
            status = "delta-fix"
        elif picks:
            status = "pre-delta-fix"
        elif candidates:
            status = "cited-candidate"
        elif unresolved:
            status = "unresolved-sha"
        elif duplicate_of:
            status = "duplicate"
        else:
            status = "no-fix-found"

        rows.append({
            "issue": number,
            "title": issue.get("title", ""),
            "state": issue.get("state", ""),
            "closed_at": issue.get("closedAt"),
            "repo_hint": hint,
            "labels": [l["name"] if isinstance(l, dict) else l
                       for l in issue.get("labels") or []],
            "status": status,
            "fix_commits": [{"sha": c["sha"], "repo": c["repo"], "subject": c["subject"],
                             "in_delta": c["in_delta"]} for c in picks],
            "candidates": [{"sha": c["sha"], "repo": c["repo"], "subject": c["subject"],
                            "in_delta": c["in_delta"]} for c in candidates],
            "needs_confirmation": not picks,
            "delta_commits": delta,
            "files": sorted({f for c in picks for f in c["files"]}),
            "duplicate_of": duplicate_of,
            "unresolved_shas": sorted(set(unresolved)),
            "cited_range_refs": sorted(set(range_refs)),
            "disposition": None,   # written by the reviewer, never inferred
            "note": "",
        })
    return rows


def render_md(rows):
    counts = {}
    for row in rows:
        counts[row["status"]] = counts.get(row["status"], 0) + 1
    lines = [
        "# V20 fix register — 89 findings, before the V21 read",
        "",
        "Generated by `scripts/review/v20_fix_register.py`; `disposition` is "
        "filled in by leg 5, never inferred from a commit message.",
        "",
        f"Range: `{DELTA_BASE[:8]}..{DELTA_HEAD}` for `in_delta`; the whole "
        f"phase17 span `{BRANCH_BASE[:8]}..HEAD` is searched for each fix.",
        "",
        "| status | count |",
        "|---|---|",
    ]
    for status in ("delta-fix", "pre-delta-fix", "cited-candidate", "duplicate",
                   "unresolved-sha", "no-fix-found"):
        lines.append(f"| `{status}` | {counts.get(status, 0)} |")
    lines += [
        "",
        "A `cited-candidate` row has no commit that names the issue; the shas "
        "quoted in its thread are listed for a reader to confirm, and are never "
        "counted as fixes.",
        "",
        "| issue | repo | status | fix commits | candidates | duplicate of | in delta | files | disposition |",
        "|---|---|---|---|---|---|---|---|---|",
    ]
    for row in rows:
        shas = ", ".join(f"`{c['sha'][:8]}`" for c in row["fix_commits"]) or "—"
        cands = ", ".join(f"`{c['sha'][:8]}`" for c in row["candidates"]) or "—"
        lines.append(
            f"| #{row['issue']} | {row['repo_hint']} | `{row['status']}` | {shas} | {cands} | "
            f"{('#' + str(row['duplicate_of'])) if row['duplicate_of'] else '—'} | "
            f"{len(row['delta_commits'])} | {len(row['files'])} | "
            f"{row['disposition'] or '—'} |")
    return "\n".join(lines) + "\n"


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--out", help="write the JSON register here")
    parser.add_argument("--md", help="write the markdown view here")
    parser.add_argument("--issues-json", help="pre-collected issues (offline)")
    parser.add_argument("--commits-json", help="pre-collected commits (offline)")
    args = parser.parse_args(argv)

    if args.issues_json and args.commits_json:
        issues = json.loads(Path(args.issues_json).read_text()) or []
        commits = json.loads(Path(args.commits_json).read_text()) or []
    elif args.issues_json or args.commits_json:
        parser.error("offline mode needs both --issues-json and --commits-json")
    else:
        issues, commits = collect_issues(), collect_commits()

    rows = build(issues, commits)
    payload = json.dumps(rows, indent=2) + "\n"
    if args.out:
        Path(args.out).parent.mkdir(parents=True, exist_ok=True)
        Path(args.out).write_text(payload)
    else:
        sys.stdout.write(payload)
    if args.md:
        Path(args.md).parent.mkdir(parents=True, exist_ok=True)
        Path(args.md).write_text(render_md(rows))

    counts = {}
    for row in rows:
        counts[row["status"]] = counts.get(row["status"], 0) + 1
    print(f"{len(rows)} issues: " + ", ".join(f"{k}={v}" for k, v in sorted(counts.items())),
          file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
