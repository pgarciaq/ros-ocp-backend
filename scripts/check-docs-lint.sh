#!/usr/bin/env bash
# check-docs-lint.sh — Light docs-site linter (#419).
#
# Tooling choice: custom relative-link checker (stdlib Python; no lychee install).
# Primary value: catch MkDocs docs_dir escapes — e.g. ../../docs/design/foo.md
# becomes /docs/design/foo.md on GitHub Pages and 404s (only docs-site/ is published).
#
# Also validates in-page fragments against the ids the published renderer
# produces (#802). mkdocs.yml pins GitHub's slug rule via
# pymdownx.slugs.slugify, so a heading has the same anchor on GitHub and on the
# site; this script re-implements that rule (and uses pymdownx directly when it
# is installed) plus Python-Markdown's duplicate suffixes.
#
# External http(s) and {{ git_branch }} GitHub URLs are skipped (checked elsewhere
# or resolve at MkDocs build). Class A Last-verified presence is checked.
#
# ADR file references are gated too (#1141). docs/adr/*.md is a record tree
# that check-internal-links.sh deliberately excludes from its anchor/prose
# checks, but an ADR's References section is the only pointer back to the code
# the decision governs: the librobne extraction relocated the engine and 157 of
# 1,717 references rotted with no gate to notice. This pass resolves each
# in-scope file target the two ways the ADR convention allows — relative to
# docs/adr/ or to the repo root — and fails when it exists at neither. Fenced
# code is skipped: snippets are quoted artifacts, not links.
#
# Table structure is gated too (#1232). A small fence-aware line check catches
# rows outside a table, a header and delimiter joined on one physical line,
# and a bordered row wrapped onto a continuation line. It is intentionally not
# a Markdown parser or a general column-width lint.
#
# Hard mode (CI and `make docs-lint`): omit DOCS_LINT_SOFT → exit 1 on findings.
# Soft mode (report-only): DOCS_LINT_SOFT=1 or --soft, exposed as
# `make docs-lint-soft`, exits 0 after printing the same findings. CI runs the
# hard mode, so a finding blocks the PR.
#
# Keep scripts/check-docs-drift.sh for Class A footguns; this does not replace it.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

SOFT=0
if [[ "${1:-}" == "--soft" ]] || [[ "${DOCS_LINT_SOFT:-}" == "1" ]]; then
  SOFT=1
fi

python3 - "$SOFT" <<'PY'
from __future__ import annotations

import re
import sys
from pathlib import Path
from urllib.parse import unquote, urlparse

soft = sys.argv[1] == "1"
docs_site = Path("docs-site")
docs_site_root = docs_site.resolve()

LINK_RE = re.compile(r"(?<!!)\[([^\]]*)\]\(([^)]+)\)")
FENCE_RE = re.compile(r"^```")
STAMP_RE = re.compile(r"^> \*\*Last verified:\*\* \d{4}-\d{2}-\d{2}", re.M)

CLASS_A_STAMP_REQUIRED = [
    "docs-site/configuration.md",
    "docs-site/quickstart.md",
    "docs-site/architecture/configurability.md",
    "docs-site/architecture/recommendation-engines.md",
    "docs-site/architecture/cost-integration.md",
    "docs-site/architecture/plugin-architecture.md",
    "docs-site/architecture/native-migration.md",
    "docs-site/ui-integration-guide.md",
    "docs-site/operations/upgrade-runbook.md",
]

# Files whose relative-link findings are ignored (empty = none).
# Changelog is generated from CHANGELOG.md with GitHub blob rewrites — not allowlisted.
SKIP_ESCAPE_FILES: set[str] = set()

# Anchors are validated with the renderer's own slugger (#802 Option B, where
# mkdocs.yml pins pymdownx.slugs.slugify so the site publishes GitHub ids).
try:
    from pymdownx.slugs import slugify as _pymdownx_slugify_factory

    _pymdownx_slugify = _pymdownx_slugify_factory(case="lower")
except ImportError:  # docs-lint's CI job installs only Python — fall back below.
    _pymdownx_slugify = None

INLINE_CODE_RE = re.compile(r"`([^`]*)`")
INLINE_LINK_RE = re.compile(r"!?\[([^\]]*)\]\([^)]*\)")
INLINE_HTML_RE = re.compile(r"</?[^>]+>")

# (heading markdown, expected id) pairs read from the built site. Guards the
# stdlib fallback against drifting from the renderer.
SLUG_CORPUS = {
    "Idle / zombie detection": "idle--zombie-detection",
    "VM — admin-only (no Settings API field)": "vm--admin-only-no-settings-api-field",
    "List API — Node recommendations": "list-api--node-recommendations",
    "6.1 Ingestion (`report_processor.go`)": "61-ingestion-report_processorgo",
    "1.0.0 Phase16 — 2026-07-02 — Phase 16: multi-GPU awareness and node GPU count":
        "100-phase16--2026-07-02--phase-16-multi-gpu-awareness-and-node-gpu-count",
}

HEADING_RE = re.compile(r"^(#{1,6})\s+(.*?)\s*$", re.M)
_ids_cache: dict[Path, set[str]] = {}


def rendered_heading(raw: str) -> str:
    """Text a renderer puts inside the heading: code spans and link labels only."""
    text = INLINE_CODE_RE.sub(r"\1", raw)
    text = INLINE_LINK_RE.sub(r"\1", text)
    return INLINE_HTML_RE.sub("", text)


def heading_slug(raw: str) -> str:
    text = rendered_heading(raw)
    if _pymdownx_slugify is not None:
        return _pymdownx_slugify(text, "-")
    out = re.sub(r"[^\w\- ]", "", text.strip()).lower()
    return out.replace(" ", "-")


def page_ids(md: Path) -> set[str]:
    """Ids the renderer publishes for a page, duplicate suffixes included."""
    cached = _ids_cache.get(md)
    if cached is not None:
        return cached
    ids: set[str] = set()
    seen: dict[str, int] = {}
    text = strip_fenced_code(md.read_text(encoding="utf-8", errors="replace"))
    for m in HEADING_RE.finditer(text):
        base = heading_slug(m.group(2))
        if base in seen:
            seen[base] += 1
            ids.add(f"{base}_{seen[base]}")
        else:
            seen[base] = 0
            ids.add(base)
    _ids_cache[md] = ids
    return ids


def fragment_page(src: Path, url: str) -> Path | None:
    """Markdown page a fragment belongs to, or None when out of scope."""
    if url.startswith("#"):
        return src
    path = unquote(urlparse(url).path)
    if not path or path.startswith("/"):
        return None
    base = src.resolve().parent if src.is_symlink() else src.parent
    target = (base / path).resolve()
    if target.is_dir():
        target = target / "index.md"
    if not target.suffix:
        target = Path(str(target) + ".md")
    try:
        target.relative_to(docs_site_root)
    except ValueError:
        return None  # symlinked out of the tree (generated changelog) or escaped
    return target if target.is_file() else None



def strip_fenced_code(text: str) -> str:
    out = []
    in_fence = False
    for line in text.splitlines(keepends=True):
        if FENCE_RE.match(line.strip() if False else line) or line.startswith("```"):
            in_fence = not in_fence
            out.append("\n" if line.endswith("\n") else "")
            continue
        if in_fence:
            out.append("\n" if line.endswith("\n") else "")
            continue
        out.append(line)
    return "".join(out)


def is_external(url: str) -> bool:
    u = url.strip()
    if not u or u.startswith("#"):
        return True
    if u.startswith(("http://", "https://", "mailto:", "tel:")):
        return True
    if "{{" in u:
        return True
    return False


def resolve_target(src: Path, url: str) -> Path | None:
    raw = url.strip().split()[0].strip("<>")
    if '"' in raw:
        raw = raw.split('"', 1)[0].strip()
    parsed = urlparse(raw)
    path = unquote(parsed.path)
    if not path:
        return None
    if path.startswith("/"):
        return None
    # Symlinks (e.g. docs-site/changelog.md → ../CHANGELOG.md): resolve
    # relative links from the real file's directory so repo paths like
    # docs/adr/... are escapes, not false "broken in-site" hits.
    base = src.resolve().parent if src.is_symlink() else src.parent
    return (base / path).resolve()


escaped: list[str] = []
escaped_skipped: list[str] = []
broken: list[str] = []

for md in sorted(docs_site.rglob("*.md")):
    rel = str(md)
    # Changelog is a symlink to root CHANGELOG.md — keep repo-relative docs/
    # links for GitHub; allowlist all relative-link findings on that file.
    skip_file = rel in SKIP_ESCAPE_FILES
    text = strip_fenced_code(md.read_text(encoding="utf-8", errors="replace"))
    for m in LINK_RE.finditer(text):
        url = m.group(2)
        if is_external(url):
            continue
        target = resolve_target(md, url)
        if target is None:
            continue
        try:
            target.relative_to(docs_site_root)
            in_site = True
        except ValueError:
            in_site = False
        if not in_site:
            line = f"{rel}: {url}"
            if skip_file:
                escaped_skipped.append(line)
            else:
                escaped.append(line)
            continue
        if target.is_dir():
            if (target / "index.md").is_file():
                continue
            if skip_file:
                escaped_skipped.append(f"{rel}: {url} (dir)")
            else:
                broken.append(f"{rel}: {url} (dir without index.md)")
            continue
        if target.is_file():
            continue
        if not target.suffix and Path(str(target) + ".md").is_file():
            continue
        try:
            missing = target.relative_to(Path.cwd())
        except ValueError:
            missing = target
        if skip_file:
            escaped_skipped.append(f"{rel}: {url} (missing {missing})")
        else:
            broken.append(f"{rel}: {url} (missing {missing})")

print("docs-lint: relative links in docs-site/ (fenced code skipped)")

# Fragment pass (#802): every in-page anchor must be an id the renderer
# publishes. Separate from the loop above because is_external() deliberately
# skips "#..." (same-page) links there.
anchors: list[str] = []
for md in sorted(docs_site.rglob("*.md")):
    rel = str(md)
    text = strip_fenced_code(md.read_text(encoding="utf-8", errors="replace"))
    for m in LINK_RE.finditer(text):
        url = m.group(2)
        if url.startswith("#"):
            page, frag = md.resolve(), url[1:]
        else:
            if is_external(url):
                continue
            page = fragment_page(md, url)
            if page is None:
                continue
            frag = urlparse(url).fragment
        if not frag:
            continue
        if unquote(frag) not in page_ids(page):
            anchors.append(
                f"{rel}: {url} (no heading #{unquote(frag)} in {page.relative_to(docs_site_root)})"
            )

# ADR file references (#1141). Scope: links in docs/adr/*.md whose target ends
# in a code or document extension. The ADR convention allows two resolutions —
# `internal/...` from the repo root and `../../internal/...` from docs/adr/ —
# and both must keep working after this pass (existing ADRs use both).
ADR_DIR = Path("docs/adr")
ADR_ROOT = Path.cwd()
ADR_SUFFIXES = (".go", ".md", ".sql", ".yaml", ".yml", ".json", ".sh")
adr_dead: list[str] = []
for adr in sorted(ADR_DIR.glob("*.md")):
    text = strip_fenced_code(adr.read_text(encoding="utf-8", errors="replace"))
    for m in LINK_RE.finditer(text):
        url = m.group(2)
        if is_external(url):
            continue
        target = unquote(urlparse(url).path)
        if not target or not target.endswith(ADR_SUFFIXES):
            continue
        if (adr.parent / target).exists() or (ADR_ROOT / target).exists():
            continue
        adr_dead.append(f"{adr}: {target}")

slug_drift = [
    f"{markdown!r} -> {heading_slug(markdown)!r}, expected {expected!r}"
    for markdown, expected in SLUG_CORPUS.items()
    if heading_slug(markdown) != expected
]

# NISE command blocks (#825 follow-up). `-w` is `--write-monthly`, a store_true
# switch, so `-w /tmp/out` makes nise exit 2 with `unrecognized arguments`.
# Nothing executes these blocks — this static rule is the only thing that would
# have caught the 12 occurrences that shipped with a fabricated `--write-dir`
# flag row. Scans fenced blocks only; prose about the failure is not a command.
NISE_SWITCH_FLAGS = ("-w", "--write-monthly")
# Ends a command inside a fenced block: shell operators, redirects, comments.
NISE_COMMAND_END = {"#", ";", "&&", "||", "|", "&", ">", ">>", "<", "2>&1", "2>", "&>"}
# Verified against nise 5.4.2: this flag does not exist. The recipes page once
# documented it as the output-directory flag, which produced the broken commands.
NISE_NONEXISTENT_FLAGS = ("--write-dir", "--output-dir")


def scan_nise_block(md: Path, block_start: int, block: list[str]) -> list[str]:
    """Findings for one fenced block, or [] when it holds no nise command."""
    joined = " ".join(part.rstrip("\\") for part in block)
    tokens = joined.split()
    start = next(
        (
            index
            for index in range(len(tokens) - 1)
            if tokens[index] == "nise" and tokens[index + 1] == "report"
        ),
        None,
    )
    if start is None:
        return []
    # Only the command itself matters. A following comment, redirect or next
    # command (`--write-monthly &`, `--write-monthly` then `# 2. Package`) is
    # not a value for the flag — scanning past the command was the first
    # version's false-positive source.
    command: list[str] = []
    for token in tokens[start:]:
        if token in NISE_COMMAND_END or token.startswith("#"):
            break
        command.append(token)
    found: list[str] = []
    for index, token in enumerate(command):
        if token in NISE_NONEXISTENT_FLAGS:
            found.append(
                f"{md}: {token} does not exist in nise (block starting line {block_start})"
            )
        if token in NISE_SWITCH_FLAGS and index + 1 < len(command):
            value = command[index + 1]
            if not value.startswith("-"):
                found.append(
                    f"{md}: {token} is a switch and takes no value, got {value!r} "
                    f"(block starting line {block_start})"
                )
    return found


nise_flags: list[str] = []
for md in sorted(docs_site.rglob("*.md")):
    in_fence = False
    block_start = 0
    block: list[str] = []
    for number, line in enumerate(
        md.read_text(encoding="utf-8", errors="replace").splitlines(), 1
    ):
        if line.startswith("```"):
            if in_fence:
                nise_flags.extend(scan_nise_block(md, block_start, block))
                block = []
            else:
                block_start = number + 1
            in_fence = not in_fence
            continue
        if in_fence:
            block.append(line)

# Malformed table structures (#1232). This is deliberately a small
# line-oriented check for the three observed publish failures, not a Markdown
# parser: fenced examples are skipped, and only source-adjacent rows form a
# table. Ambiguous Markdown is left alone rather than re-implementing the
# renderer's block grammar.
TABLE_FENCE_RE = re.compile(r"^ {0,3}(`{3,}|~{3,})(.*)$")
TABLE_END_BORDER_RE = re.compile(r"(?<!\\)(?:\\\\)*\|$")
TABLE_CODE_SPAN_RE = re.compile(r"(?<!\\)(`+)(.+?)(?<!`)\1(?!`)")
TABLE_DELIM_CELL_RE = re.compile(r"^[|:\- ]*$")
TABLE_ATX_RE = re.compile(r"^ {0,3}#{1,6}(?:\s|$)")
TABLE_HR_RE = re.compile(r"^ {0,3}(?:(?:\* *){3,}|(?:- *){3,}|(?:_ *){3,})$")
TABLE_COMMENT_RE = re.compile(r"^ {0,3}<!--.*--!?\>$")


def table_unfenced(text: str) -> list[tuple[int, str]]:
    """(1-based source line, line) outside backtick/tilde fenced code."""
    out: list[tuple[int, str]] = []
    fence_char = ""
    fence_len = 0
    for number, line in enumerate(text.splitlines(), 1):
        match = TABLE_FENCE_RE.match(line)
        if fence_char:
            if (
                match
                and match.group(1)[0] == fence_char
                and len(match.group(1)) >= fence_len
                and not match.group(2).strip()
            ):
                fence_char = ""
                fence_len = 0
            continue
        if match:
            fence_char = match.group(1)[0]
            fence_len = len(match.group(1))
            continue
        out.append((number, line))
    return out


def table_pipe_positions(row: str) -> list[int]:
    """Offsets of unescaped pipes outside paired backtick spans."""
    masked = list(row)
    for match in TABLE_CODE_SPAN_RE.finditer(row):
        for index in range(match.start(), match.end()):
            if masked[index] == "|":
                masked[index] = "\0"
    positions: list[int] = []
    index = 0
    while index < len(masked):
        if masked[index] == "\\":
            index += 2
            continue
        if masked[index] == "|":
            positions.append(index)
        index += 1
    return positions


def table_has_end_border(row: str) -> bool:
    return TABLE_END_BORDER_RE.search(row.rstrip(" ")) is not None


def table_split_row(raw: str, bordered: bool) -> list[str]:
    row = raw.strip(" ")
    positions = table_pipe_positions(row)
    if bordered:
        if row.startswith("|"):
            row = row[1:]
            positions = [position - 1 for position in positions if position > 0]
        if table_has_end_border(row):
            row = TABLE_END_BORDER_RE.sub("", row)
            positions = [position for position in positions if position < len(row)]
    cells: list[str] = []
    start = 0
    for position in positions:
        cells.append(row[start:position])
        start = position + 1
    cells.append(row[start:])
    return cells


def table_bordered(row: str) -> bool:
    stripped = row.strip(" ")
    return stripped.startswith("|") or table_has_end_border(stripped)


def table_delimiter(cells: list[str]) -> bool:
    # Python-Markdown accepts blank delimiter cells; only the character set
    # matters. Matching that keeps a renderer-valid one-column table from
    # becoming an orphan finding.
    return bool(cells) and all(
        TABLE_DELIM_CELL_RE.match(cell) is not None for cell in cells
    )


def table_boundary(lines: list[tuple[int, str]], index: int) -> bool:
    """Block starts this corpus uses before a table."""
    if index == 0:
        return True
    previous_number, previous = lines[index - 1]
    number, _ = lines[index]
    if number != previous_number + 1:
        return True  # a removed fence is not adjacency
    stripped = previous.strip(" ")
    if not stripped:
        return True
    if (
        TABLE_ATX_RE.match(previous)
        or TABLE_HR_RE.match(previous)
        or TABLE_COMMENT_RE.match(previous)
    ):
        return True
    if re.match(r"^ {0,3}(?:=+|-+)[ \t]*$", previous) and index >= 2:
        title_number, title = lines[index - 2]
        return title_number == previous_number - 1 and bool(title.strip(" "))
    return False


def table_at(lines: list[tuple[int, str]], index: int):
    """(width, bordered, indent) for a valid table start, else None."""
    if index + 1 >= len(lines) or not table_boundary(lines, index):
        return None
    number, header = lines[index]
    delimiter_number, delimiter = lines[index + 1]
    if delimiter_number != number + 1:
        return None
    if not header.strip(" ") or not delimiter.strip(" "):
        return None
    bordered = table_bordered(header)
    header_cells = table_split_row(header, bordered)
    delimiter_cells = table_split_row(delimiter, bordered)
    if len(header_cells) != len(delimiter_cells) or not header_cells:
        return None
    if len(header_cells) == 1 and not bordered:
        return None
    if not table_delimiter(delimiter_cells):
        return None
    indent = len(header) - len(header.lstrip(" "))
    return len(header_cells), bordered, indent


def table_row_start(line: str) -> bool:
    stripped = line.lstrip(" ")
    return len(line) - len(stripped) <= 3 and stripped.startswith("|")


def table_location(md: Path, start: int, end: int) -> str:
    lines = str(start) if start == end else f"{start}-{end}"
    return f"{md}:{lines}"


def table_joined_delimiter(line: str) -> bool:
    """True when one physical line holds a header and its delimiter row."""
    if not (table_row_start(line) or table_has_end_border(line)):
        return False
    for match in re.finditer(r"\|\|", line):
        header = line[: match.start() + 1]
        delimiter = line[match.start() + 1 :]
        bordered = table_bordered(header)
        header_cells = table_split_row(header, bordered)
        delimiter_cells = table_split_row(delimiter, bordered)
        if (
            header_cells
            and len(header_cells) == len(delimiter_cells)
            and (len(header_cells) > 1 or bordered)
            and table_delimiter(delimiter_cells)
        ):
            return True
    return False


def table_structure_findings(md: Path) -> list[str]:
    lines = table_unfenced(md.read_text(encoding="utf-8", errors="replace"))
    findings: list[str] = []
    index = 0
    while index < len(lines):
        number, line = lines[index]
        valid = table_at(lines, index)
        if valid is not None:
            width, bordered, indent = valid
            end_index = index + 2
            previous_number = number + 1
            while end_index < len(lines):
                body_number, body = lines[end_index]
                if body_number != previous_number + 1 or not body.strip(" "):
                    break
                if TABLE_COMMENT_RE.match(body):
                    break
                end_index += 1
                previous_number = body_number

            if bordered and width > 1:
                for body_index in range(index + 2, end_index - 1):
                    previous_number, previous = lines[body_index]
                    continuation_number, continuation = lines[body_index + 1]
                    if continuation_number != previous_number + 1:
                        continue
                    if not table_row_start(previous) or table_has_end_border(previous):
                        continue
                    if len(table_split_row(previous, True)) != width:
                        continue
                    continuation_indent = len(continuation) - len(
                        continuation.lstrip(" ")
                    )
                    if continuation_indent <= indent or table_row_start(continuation):
                        continue
                    if not table_has_end_border(continuation):
                        continue
                    if len(table_split_row(previous + " " + continuation, True)) != width:
                        continue
                    findings.append(
                        f"{md}:{continuation_number}: row split across a line break"
                    )
            index = end_index
            continue

        if table_joined_delimiter(line) and table_boundary(lines, index):
            end = number
            end_index = index + 1
            previous_number = number
            while end_index < len(lines):
                body_number, body = lines[end_index]
                if body_number != previous_number + 1 or not table_row_start(body):
                    break
                end = body_number
                previous_number = body_number
                end_index += 1
            findings.append(
                f"{table_location(md, number, end)}: "
                "header and delimiter joined on one line"
            )
            index = end_index
            continue

        if table_row_start(line) and len(table_pipe_positions(line)) >= 2:
            end = number
            end_index = index + 1
            previous_number = number
            while end_index < len(lines):
                body_number, body = lines[end_index]
                if (
                    body_number != previous_number + 1
                    or not table_row_start(body)
                    or len(table_pipe_positions(body)) < 2
                ):
                    break
                end = body_number
                previous_number = body_number
                end_index += 1
            findings.append(f"{table_location(md, number, end)}: rows outside a table")
            index = end_index
            continue

        index += 1
    return findings


table_findings: list[str] = []
for md in sorted(docs_site.rglob("*.md")):
    table_findings.extend(table_structure_findings(md))

print(f"  nise switch-flag misuse:      {len(nise_flags)}")
print(f"  malformed table blocks:       {len(table_findings)}")
print(f"  escaped (Pages 404 risk):     {len(escaped)}")
print(f"  escaped (allowlisted files):  {len(escaped_skipped)}  [{', '.join(sorted(SKIP_ESCAPE_FILES)) or 'none'}]")
print(f"  broken in-site targets:       {len(broken)}")
print(f"  broken in-page anchors:       {len(anchors)}")
print(f"  dead ADR file references:     {len(adr_dead)}")

def show(title: str, rows: list[str], limit: int = 40) -> None:
    if not rows:
        return
    print(f"\n{title} ({len(rows)}):")
    for line in rows[:limit]:
        print(f"  {line}")
    if len(rows) > limit:
        print(f"  ... and {len(rows) - limit} more")

show("ESCAPED — rewrite to GitHub blob/{{ git_branch }} or in-site path", escaped)
show("NISE flag misuse — see the recipes page flag table", nise_flags)
show("MALFORMED tables — repair the three structural forms (#1232)", table_findings)
show("BROKEN in-site — fix path or remove", broken)
show("BROKEN anchors — point at an existing heading (ids follow GitHub's slug rule)", anchors)
show("DEAD ADR references — repoint to the current path or drop the link (#1141)", adr_dead)
show("SLUG DRIFT — check-docs-lint's fallback disagrees with the published rule", slug_drift)

missing_stamps = []
for rel in CLASS_A_STAMP_REQUIRED:
    p = Path(rel)
    if not p.is_file():
        missing_stamps.append(f"{rel} (file missing)")
        continue
    if not STAMP_RE.search(p.read_text(encoding="utf-8", errors="replace")):
        missing_stamps.append(rel)

if missing_stamps:
    print(f"\nClass A missing Last verified ({len(missing_stamps)}):")
    for line in missing_stamps:
        print(f"  {line}")
else:
    print("\ndocs-lint OK: Class A Last verified stamps present")

findings = (
    len(escaped) + len(broken) + len(anchors) + len(slug_drift)
    + len(missing_stamps) + len(nise_flags) + len(adr_dead)
    + len(table_findings)
)
if findings == 0:
    print("\ndocs-lint: all checks passed")
    sys.exit(0)

print(f"\ndocs-lint: {findings} finding(s) (plus {len(escaped_skipped)} allowlisted escapes)")
if soft:
    print("docs-lint: SOFT mode — exiting 0 (set DOCS_LINT_SOFT=0 for hard fail)")
    sys.exit(0)
print("docs-lint: HARD fail — fix findings or run with --soft / DOCS_LINT_SOFT=1", file=sys.stderr)
sys.exit(1)
PY
