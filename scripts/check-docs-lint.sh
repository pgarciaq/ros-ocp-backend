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
# Renderer gate: --page-budget-only runs only the bounded no-follow discovery
# and snapshot reader over docs-site/. It performs no content lint and always
# exits 1 on an unsafe/oversize page, even with DOCS_LINT_SOFT=1 or --soft.
#
# Keep scripts/check-docs-drift.sh for Class A footguns; this does not replace it.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

SOFT=0
PAGE_BUDGET_ONLY=0
for arg in "$@"; do
  case "$arg" in
    --soft) SOFT=1 ;;
    --page-budget-only) PAGE_BUDGET_ONLY=1 ;;
  esac
done
if [[ "${DOCS_LINT_SOFT:-}" == "1" ]]; then
  SOFT=1
fi
if [[ "$PAGE_BUDGET_ONLY" == "1" ]]; then
  SOFT=0
fi

python3 - "$SOFT" "$PAGE_BUDGET_ONLY" <<'PY'
from __future__ import annotations

import bisect
import os
import re
import stat
import sys
import unicodedata
from array import array
from collections.abc import Iterator
from functools import lru_cache
from pathlib import Path
from urllib.parse import unquote, urlparse

soft = sys.argv[1] == "1"
page_budget_only = len(sys.argv) > 2 and sys.argv[2] == "1"
if page_budget_only:
    soft = False
REPO_ROOT = Path(os.getcwd())
ROOT_FD = os.open(REPO_ROOT, os.O_RDONLY | getattr(os, "O_DIRECTORY", 0))
docs_site = Path("docs-site")
docs_site_root = REPO_ROOT / docs_site

# A PR can add a directory entry that is not a regular file, or a regular file
# whose size is only a hint (a sparse/growing file). Bound both the accepted
# size and the bytes read, and open every path component without following a
# symlink. 1 MiB leaves over 2x headroom for the generated changelog while
# keeping a hostile input's allocation and scan work within the CI budget.
MAX_MARKDOWN_BYTES = 1024 * 1024
READ_CHUNK_BYTES = 1024 * 1024
DIR_OPEN_FLAGS = (
    os.O_RDONLY | getattr(os, "O_DIRECTORY", 0)
    | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
)
FILE_OPEN_FLAGS = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)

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

unsafe_markdown: list[str] = []
_unsafe_seen: set[str] = set()
# Lexical pages present at discovery. Anchor probing uses this to distinguish
# an ordinarily missing link target from a page that disappeared mid-pass.
docs_path_keys: set[str] = set()


def snapshot_key(path: Path) -> str:
    return os.path.abspath(os.fspath(path))


def _unsafe(path: Path, reason: str) -> None:
    # A path is read by several passes. Report its unsafe boundary once.
    key = snapshot_key(path)
    if key in _unsafe_seen:
        return
    _unsafe_seen.add(key)
    unsafe_markdown.append(f"{path}: {reason}")


def _file_kind(mode: int) -> str:
    if stat.S_ISDIR(mode):
        return "directory"
    if stat.S_ISLNK(mode):
        return "symbolic link"
    if stat.S_ISFIFO(mode):
        return "FIFO"
    if stat.S_ISSOCK(mode):
        return "Unix socket"
    if stat.S_ISCHR(mode):
        return "character device"
    if stat.S_ISBLK(mode):
        return "block device"
    return "non-regular file"


def _path_parts(path: Path) -> tuple[str, ...] | None:
    """Lexical path below REPO_ROOT, without resolving any symlinks."""
    return _path_parts_cached(os.fspath(path))


@lru_cache(maxsize=65536)
def _path_parts_cached(raw: str) -> tuple[str, ...] | None:
    if os.path.isabs(raw):
        root = os.fspath(REPO_ROOT)
        if raw == root:
            raw = ""
        elif raw.startswith(root + os.sep):
            raw = raw[len(root) + 1 :]
        else:
            return None
    parts = tuple(part for part in raw.split(os.sep) if part not in ("", "."))
    if ".." in parts:
        return None
    return parts


def _stat_or_none(path) -> os.stat_result | None:
    """Path.stat() semantics: any OSError means 'not stat-able'."""
    try:
        return os.stat(path)
    except OSError:
        return None


def _is_dir_path(path) -> bool:
    info = _stat_or_none(path)
    return info is not None and stat.S_ISDIR(info.st_mode)


def _is_file_path(path) -> bool:
    info = _stat_or_none(path)
    return info is not None and stat.S_ISREG(info.st_mode)


def _has_suffix(path: str) -> bool:
    """Exact bool(Path(path).suffix) without constructing a Path per link.

    splitext() is fast but ignores a suffix made from the final dot of a
    leading-dot run: Path("..md").suffix == ".md", while splitext reports
    none. Handle that shape explicitly and retain pathlib for empty/trailing
    lexical forms so the helper itself stays semantics-preserving.
    """
    ext = os.path.splitext(path)[1]
    if ext not in ("", "."):
        return True
    name = os.path.basename(path)
    if name.startswith(".."):
        dot = name.rfind(".")
        return 0 < dot < len(name) - 1
    if name in ("", "."):
        return bool(Path(path).suffix)
    return False


def _open_directory_parts(
    parts: tuple[str, ...] | None, display: Path, missing_ok: bool = False
) -> int | None:
    """Open a directory beneath REPO_ROOT one dirfd-relative component at a time.

    O_NOFOLLOW applies only to the final component of a normal path lookup, so
    checking a pathname and then opening it leaves ancestor symlinks and swaps
    in the resolution path. Walking with dirfds makes every component the final
    component of its own O_NOFOLLOW open.
    """
    if parts is None:
        _unsafe(display, "path escapes the repository")
        return None
    fd = os.dup(ROOT_FD)
    opened_ok = False
    try:
        for component in parts:
            try:
                before = os.stat(component, dir_fd=fd, follow_symlinks=False)
            except FileNotFoundError:
                if not missing_ok:
                    _unsafe(display, "cannot open directory (No such file or directory)")
                return None
            except OSError as exc:
                _unsafe(display, f"cannot open directory ({exc.strerror or exc})")
                return None
            if not stat.S_ISDIR(before.st_mode):
                _unsafe(
                    display,
                    f"path component {component!r} is {_file_kind(before.st_mode)}, "
                    "not a directory",
                )
                return None
            try:
                next_fd = os.open(component, DIR_OPEN_FLAGS, dir_fd=fd)
            except OSError as exc:
                _unsafe(
                    display,
                    f"cannot open directory component {component!r} "
                    f"({exc.strerror or exc})",
                )
                return None
            try:
                opened = os.fstat(next_fd)
            except OSError as exc:
                os.close(next_fd)
                _unsafe(
                    display,
                    f"cannot stat directory component {component!r} "
                    f"({exc.strerror or exc})",
                )
                return None
            if (opened.st_dev, opened.st_ino) != (before.st_dev, before.st_ino):
                _unsafe(
                    display,
                    f"directory component {component!r} changed while being opened",
                )
                os.close(next_fd)
                return None
            os.close(fd)
            fd = next_fd
        opened_ok = True
        return fd
    finally:
        if not opened_ok:
            os.close(fd)


def _open_discovered_directory(
    parent_fd: int, name: str, display: Path, expected: os.stat_result
) -> int | None:
    """Open a directory found by scandir, pinned to its dirent metadata."""
    try:
        fd = os.open(name, DIR_OPEN_FLAGS, dir_fd=parent_fd)
    except OSError as exc:
        _unsafe(display, f"cannot open directory ({exc.strerror or exc})")
        return None
    try:
        opened = os.fstat(fd)
    except OSError:
        os.close(fd)
        raise
    if (opened.st_dev, opened.st_ino) != (expected.st_dev, expected.st_ino):
        _unsafe(display, "directory changed while being opened")
        os.close(fd)
        return None
    return fd


def _scan_discovered_directory(
    directory_fd: int, prefix: Path
) -> list[tuple[str, os.stat_result]] | None:
    """Read dirents and their no-follow metadata while the dirfd is open."""
    try:
        with os.scandir(directory_fd) as entries:
            entries = list(entries)
    except OSError as exc:
        _unsafe(prefix, f"cannot list directory ({exc.strerror or exc})")
        return None
    scanned: list[tuple[str, os.stat_result]] = []
    for entry in entries:
        try:
            info = entry.stat(follow_symlinks=False)
        except OSError as exc:
            _unsafe(prefix / entry.name, f"cannot stat ({exc.strerror or exc})")
            continue
        scanned.append((entry.name, info))
    return scanned


def _walk_markdown_directory(
    directory_fd: int, prefix: Path, paths: list[Path], recursive: bool
) -> None:
    """Iterative dirfd walk; owns and closes directory_fd.

    A frame keeps the scanned entries needed to resume a parent after a child.
    The child is opened relative to the parent, then the parent descriptor is
    closed. On return, ``..`` is opened relative to the child and its dev/inode
    is compared with the frame before scanning resumes. This avoids both
    Python's call-stack limit and one retained descriptor per directory level.
    """
    fd = directory_fd
    try:
        root_info = os.fstat(fd)
    except OSError as exc:
        _unsafe(prefix, f"cannot stat directory ({exc.strerror or exc})")
        os.close(fd)
        return

    # frame: lexical prefix, scanned entries, next index, dev, inode
    stack: list[tuple[Path, list[tuple[str, os.stat_result]], int, int, int]] = []
    current_prefix = prefix
    current_entries: list[tuple[str, os.stat_result]] | None = None
    current_index = 0
    current_dev, current_ino = root_info.st_dev, root_info.st_ino
    try:
        while True:
            if current_entries is None:
                current_entries = _scan_discovered_directory(fd, current_prefix)
                if current_entries is None:
                    current_entries = []
            if current_index >= len(current_entries):
                if not stack:
                    break
                parent_prefix, parent_entries, parent_index, parent_dev, parent_ino = stack[-1]
                try:
                    parent_fd = os.open("..", DIR_OPEN_FLAGS, dir_fd=fd)
                    parent_info = os.fstat(parent_fd)
                except OSError as exc:
                    _unsafe(
                        current_prefix,
                        f"cannot return to parent directory ({exc.strerror or exc})",
                    )
                    break
                if (parent_info.st_dev, parent_info.st_ino) != (parent_dev, parent_ino):
                    os.close(parent_fd)
                    _unsafe(current_prefix, "parent directory changed while being traversed")
                    break
                os.close(fd)
                fd = parent_fd
                current_prefix, current_entries, current_index = (
                    parent_prefix,
                    parent_entries,
                    parent_index,
                )
                current_dev, current_ino = parent_dev, parent_ino
                stack.pop()
                continue

            name, info = current_entries[current_index]
            current_index += 1
            relative = current_prefix / name
            if stat.S_ISLNK(info.st_mode):
                # A symlink can hide a Markdown subtree from this walk or make
                # link resolution select a different page. Reject the entry
                # itself; the reader still handles *.md symlinks it names.
                _unsafe(relative, "not a regular file (symbolic link)")
            if stat.S_ISDIR(info.st_mode):
                # rglob("*.md") yields a matching directory itself and still walks
                # it. A symlink to a directory is a matching entry but is not walked.
                if name.endswith(".md"):
                    paths.append(relative)
                if recursive:
                    child = _open_discovered_directory(fd, name, relative, info)
                    if child is None:
                        continue
                    try:
                        child_info = os.fstat(child)
                    except OSError as exc:
                        os.close(child)
                        _unsafe(relative, f"cannot stat directory ({exc.strerror or exc})")
                        continue
                    stack.append((
                        current_prefix,
                        current_entries,
                        current_index,
                        current_dev,
                        current_ino,
                    ))
                    os.close(fd)
                    fd = child
                    current_prefix = relative
                    current_entries = None
                    current_index = 0
                    current_dev, current_ino = child_info.st_dev, child_info.st_ino
            elif name.endswith(".md"):
                paths.append(relative)
    finally:
        os.close(fd)


def discover_markdown(root: Path, recursive: bool) -> list[Path]:
    """Bounded-discovery candidate paths; the reader rechecks every one."""
    paths: list[Path] = []
    directory_fd = _open_directory_parts(
        _path_parts(root), root, missing_ok=True
    )
    if directory_fd is None:
        return paths
    _walk_markdown_directory(directory_fd, root, paths, recursive)
    return sorted(paths)


def _too_large_reason(actual: int) -> str:
    return (
        f"too large ({actual:,} bytes; limit {MAX_MARKDOWN_BYTES:,} bytes); "
        "split this page into smaller pages"
    )


def read_markdown_snapshot(path: Path, decode_contents: bool = True) -> str | None:
    """The one bounded, race-safe reader used by every Markdown consumer.

    Discovery names a path, not a stable object. The walk and final-file open
    are dirfd-relative with O_NOFOLLOW on every component, so an ancestor swap
    cannot redirect the read through a symlink. Descriptor metadata and a
    dev/inode comparison reject substitutions, and reads stop at
    MAX_MARKDOWN_BYTES + 1 rather than trusting st_size. Callers keep only the
    current file's snapshot: retaining every decoded page would turn the
    per-file bound into a corpus-sized one. decode_contents=False is the
    renderer gate: validate and drain the same bounded snapshot, but skip UTF-8
    decoding and universal-newline allocation.
    """
    parts = _path_parts(path)
    if parts is None:
        _unsafe(path, "path escapes the repository")
        return None
    if not parts:
        _unsafe(path, "not a regular file (directory)")
        return None
    directory_fd = _open_directory_parts(parts[:-1], path)
    if directory_fd is None:
        return None

    text: str | None = None
    fd: int | None = None
    try:
        name = parts[-1]
        before = os.stat(name, dir_fd=directory_fd, follow_symlinks=False)
        if not stat.S_ISREG(before.st_mode):
            _unsafe(path, f"not a regular file ({_file_kind(before.st_mode)})")
            return None
        if before.st_size > MAX_MARKDOWN_BYTES:
            _unsafe(path, _too_large_reason(before.st_size))
            return None
        fd = os.open(name, FILE_OPEN_FLAGS, dir_fd=directory_fd)
        opened = os.fstat(fd)
        if not stat.S_ISREG(opened.st_mode):
            _unsafe(path, f"not a regular file ({_file_kind(opened.st_mode)})")
        elif opened.st_size > MAX_MARKDOWN_BYTES:
            _unsafe(path, _too_large_reason(opened.st_size))
        elif (opened.st_dev, opened.st_ino) != (before.st_dev, before.st_ino):
            _unsafe(path, "file changed while being opened")
        else:
            data = bytearray()
            while len(data) <= MAX_MARKDOWN_BYTES:
                chunk = os.read(
                    fd, min(READ_CHUNK_BYTES, MAX_MARKDOWN_BYTES + 1 - len(data))
                )
                if not chunk:
                    break
                data.extend(chunk)
            if len(data) > MAX_MARKDOWN_BYTES:
                _unsafe(
                    path,
                    f"exceeds the {MAX_MARKDOWN_BYTES:,}-byte read bound "
                    f"(actual size is greater than {MAX_MARKDOWN_BYTES:,} bytes); "
                    "split this page into smaller pages",
                )
            elif not decode_contents:
                text = ""
            else:
                # Path.read_text() used universal-newline mode: CRLF and bare CR
                # both became '\n'. Preserve that contract with the bounded read.
                text = data.decode("utf-8", errors="replace")
                text = text.replace("\r\n", "\n").replace("\r", "\n")
    except OSError as exc:
        _unsafe(path, f"cannot read ({exc.strerror or exc})")
    except MemoryError:
        _unsafe(path, "cannot read within the scanner memory bound")
    finally:
        if fd is not None:
            os.close(fd)
        os.close(directory_fd)
    return text


def run_page_budget_only() -> None:
    """Renderer gate: reject unsafe Markdown without parsing page contents."""
    for page in discover_markdown(docs_site, recursive=True):
        read_markdown_snapshot(page, decode_contents=False)
    print("docs-lint: page budget (bounded metadata/read pass)")
    print(f"  unsafe Markdown inputs:       {len(unsafe_markdown)}")
    for finding in unsafe_markdown:
        print(f"  {finding}")
    if unsafe_markdown:
        print("docs-lint: page budget failed", file=sys.stderr)
        sys.exit(1)
    print("docs-lint: page budget passed")
    sys.exit(0)


if page_budget_only:
    run_page_budget_only()


# Anchors are validated with the renderer's own slugger (#802 Option B, where
# mkdocs.yml pins pymdownx.slugs.slugify so the site publishes GitHub ids).
try:
    from pymdownx.slugs import slugify as _pymdownx_slugify_factory

    _pymdownx_slugify = _pymdownx_slugify_factory(case="lower")
except ImportError:  # docs-lint's CI job installs only Python — fall back below.
    _pymdownx_slugify = None

INLINE_CODE_RE = re.compile(r"`([^`]*)`")


def strip_inline_html(text: str) -> str:
    """Linear equivalent of re.compile(r"</?[^>]+>").sub("", text)."""
    out: list[str] = []
    cursor = 0
    search = 0
    length = len(text)
    while True:
        start = text.find("<", search)
        if start < 0:
            break
        if start + 1 < length and text[start + 1] == ">":
            search = start + 2
            continue
        end = text.find(">", start + 1)
        if end < 0:
            break
        out.append(text[cursor:start])
        cursor = end + 1
        search = end + 1
    out.append(text[cursor:])
    return "".join(out)


def _renderer_slug_input(text: str) -> str:
    """Prepare text for pymdownx without its quadratic RE_TAGS pass.

    The input is NFC-normalized first, exactly where pymdownx strips tags.
    A matched tag becomes a tab: it blocks cross-tag composition during
    pymdownx's second normalization, is stripped at boundaries like the
    removed tag's absence, and is deleted by RE_INVALID_SLUG_CHAR. An
    unmatched '<' becomes '@', which likewise blocks composition and is
    deleted later, but remains non-whitespace so strip() keeps the same
    boundary as the original '<'. No '<' reaches pymdownx's RE_TAGS.
    """
    normalized = unicodedata.normalize("NFC", text)
    out: list[str] = []
    cursor = 0
    search = 0
    while True:
        start = normalized.find("<", search)
        if start < 0:
            break
        end = normalized.find(">", start + 1)
        if end < 0:
            break
        out.append(normalized[cursor:start])
        out.append("\t")
        cursor = end + 1
        search = end + 1
    out.append(normalized[cursor:])
    return "".join(out).replace("<", "@")


def iter_text_links(text: str):
    """Yield (label, target) with LINK_RE semantics in linear time.

    The regular expression restarted at every ``[`` and rescanned the remaining
    suffix looking for ``]``. A failed candidate can instead skip past the
    first closing bracket: every opener before that bracket shares the same
    label terminator and therefore the same fate. If the target has no closing
    parenthesis, no later candidate can succeed either.
    """
    index = 0
    length = len(text)
    while index < length:
        index = text.find("[", index)
        if index < 0:
            break
        if index > 0 and text[index - 1] == "!":
            index += 1
            continue
        close = text.find("]", index + 1)
        if close < 0:
            break
        if close + 1 >= length or text[close + 1] != "(":
            index = close + 1
            continue
        end = text.find(")", close + 2)
        if end < 0:
            break
        target = text[close + 2 : end]
        if target:
            yield text[index + 1 : close], target
        # LINK_RE requires a non-empty target. Either way, every opener before
        # this same ``]`` fails too, and there is no target content to scan.
        index = end + 1


def _inline_link_spans(text: str):
    """(start, end, label) for INLINE_LINK_RE's image-aware substitution.

    A match must contain ``[``. Looking only for brackets keeps the scan linear
    on runs of ``!``; an immediately preceding bang is the optional image marker
    the regex would have consumed. If that image form cannot complete, the
    non-image form at the same bracket sees the same ``]`` and ``)`` and cannot
    complete either, so both forms can skip past the same closing bracket.
    """
    index = 0
    length = len(text)
    while index < length:
        bracket = text.find("[", index)
        if bracket < 0:
            break
        close = text.find("]", bracket + 1)
        if close < 0:
            break
        if close + 1 >= length or text[close + 1] != "(":
            index = close + 1
            continue
        end = text.find(")", close + 2)
        if end < 0:
            break
        start = bracket - 1 if bracket > index and text[bracket - 1] == "!" else bracket
        yield start, end + 1, text[bracket + 1 : close]
        index = end + 1


def strip_inline_links(text: str) -> str:
    out: list[str] = []
    previous = 0
    for start, end, label in _inline_link_spans(text):
        out.append(text[previous:start])
        out.append(label)
        previous = end
    out.append(text[previous:])
    return "".join(out)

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
_ids_cache: dict[str, set[str]] = {}


def rendered_heading(raw: str) -> str:
    """Text a renderer puts inside the heading: code spans and link labels only."""
    text = INLINE_CODE_RE.sub(r"\1", raw)
    text = strip_inline_links(text)
    return strip_inline_html(text)


def heading_slug(raw: str) -> str:
    text = rendered_heading(raw)
    if _pymdownx_slugify is not None:
        # pymdownx 10.x strips tags with re.compile(r"</?[^>]*>"). On a run of
        # unmatched '<' that regex rescans every suffix. Reproduce its NFC +
        # tag-strip steps linearly, then replace remaining '<' with an invalid
        # non-whitespace sentinel. The sentinel preserves strip() boundaries
        # and is removed by the same RE_INVALID_SLUG_CHAR as '<', so pymdownx
        # never sees the quadratic shape and the rest of its slugger stays
        # authoritative.
        return _pymdownx_slugify(_renderer_slug_input(text), "-")
    out = re.sub(r"[^\w\- ]", "", text.strip()).lower()
    return out.replace(" ", "-")


def _lexical_docs_site_page(path: Path) -> str | None:
    """Absolute lexical path confined to docs-site, without resolving symlinks."""
    return _lexical_docs_site_page_cached(os.fspath(path))


@lru_cache(maxsize=65536)
def _lexical_docs_site_page_cached(raw: str) -> str | None:
    candidate = os.path.abspath(raw)
    root = os.fspath(docs_site_root)
    if candidate != root and not candidate.startswith(root + os.sep):
        return None
    return candidate


def _anchor_stat_unavailable(path: Path, reason: str) -> None:
    """Fail closed when a discovered page cannot be probed later."""
    if snapshot_key(path) in docs_path_keys:
        _unsafe(path, f"changed while checking anchors ({reason})")


def _stat_lexical_path(path: Path) -> os.stat_result | None:
    """No-follow metadata for an anchor target, without following indirection.

    Missing paths and non-directory components ordinarily mean "not a page";
    the link pass reports those. A symlink component is different: it can hide
    a Markdown subtree from discovery or redirect anchor resolution, so it is
    unsafe input. A page present at discovery that later cannot be statted is a
    race and must not silently disable the anchor check either.
    """
    parts = _path_parts(path)
    if not parts:
        return None
    fd = os.dup(ROOT_FD)
    try:
        for component in parts[:-1]:
            try:
                before = os.stat(component, dir_fd=fd, follow_symlinks=False)
            except (FileNotFoundError, NotADirectoryError):
                _anchor_stat_unavailable(path, "path disappeared while checking")
                return None
            except OSError as exc:
                _unsafe(
                    path,
                    f"cannot stat path component {component!r} "
                    f"({exc.strerror or exc})",
                )
                return None
            if stat.S_ISLNK(before.st_mode):
                _unsafe(path, f"path component {component!r} is a symbolic link")
                return None
            if not stat.S_ISDIR(before.st_mode):
                return None
            try:
                next_fd = os.open(component, DIR_OPEN_FLAGS, dir_fd=fd)
            except OSError as exc:
                _unsafe(
                    path,
                    f"cannot open path component {component!r} "
                    f"({exc.strerror or exc})",
                )
                return None
            try:
                opened = os.fstat(next_fd)
            except OSError as exc:
                os.close(next_fd)
                _unsafe(
                    path,
                    f"cannot stat path component {component!r} "
                    f"({exc.strerror or exc})",
                )
                return None
            if (opened.st_dev, opened.st_ino) != (before.st_dev, before.st_ino):
                os.close(next_fd)
                _unsafe(path, f"path component {component!r} changed while being opened")
                return None
            os.close(fd)
            fd = next_fd
        try:
            info = os.stat(parts[-1], dir_fd=fd, follow_symlinks=False)
        except (FileNotFoundError, NotADirectoryError):
            _anchor_stat_unavailable(path, "target disappeared while checking")
            return None
        except OSError as exc:
            _unsafe(path, f"cannot stat anchor target ({exc.strerror or exc})")
            return None
        if stat.S_ISLNK(info.st_mode):
            _unsafe(path, "not a regular file (symbolic link)")
            return None
        return info
    finally:
        os.close(fd)


def page_ids(md: Path) -> set[str]:
    """Ids the renderer publishes for a page, duplicate suffixes included."""
    # Defense in depth: callers resolve anchor targets lexically, but this
    # reader must never be handed a page outside the published tree.
    if _lexical_docs_site_page(md) is None:
        return set()
    key = snapshot_key(md)
    cached = _ids_cache.get(key)
    if cached is not None:
        return cached
    ids: set[str] = set()
    seen: dict[str, int] = {}
    snapshot = read_markdown_snapshot(md)
    if snapshot is None:
        # A transient unsafe read must not poison later anchor checks for this
        # lexical page. The unsafe finding is reported by the snapshot reader.
        return ids
    text = strip_fenced_code(snapshot)
    for m in HEADING_RE.finditer(text):
        base = heading_slug(m.group(2))
        if base in seen:
            seen[base] += 1
            ids.add(f"{base}_{seen[base]}")
        else:
            seen[base] = 0
            ids.add(base)
    _ids_cache[key] = ids
    return ids


def _resolve_link_path_uncached(url: str) -> str | None:
    raw = url.strip().split()[0].strip("<>")
    if '"' in raw:
        raw = raw.split('"', 1)[0].strip()
    path = unquote(urlparse(raw).path)
    if not path or path.startswith("/"):
        return None
    return path


@lru_cache(maxsize=8192)
def _resolve_link_path_cached(url: str) -> str | None:
    return _resolve_link_path_uncached(url)


def _resolve_link_path(url: str) -> str | None:
    if len(url) <= 512:
        return _resolve_link_path_cached(url)
    return _resolve_link_path_uncached(url)


def _fragment_parts_uncached(url: str) -> tuple[str, str]:
    parsed = urlparse(url)
    return unquote(parsed.path), parsed.fragment


@lru_cache(maxsize=8192)
def _fragment_parts_cached(url: str) -> tuple[str, str]:
    return _fragment_parts_uncached(url)


def _fragment_parts(url: str) -> tuple[str, str]:
    if len(url) <= 512:
        return _fragment_parts_cached(url)
    return _fragment_parts_uncached(url)


def fragment_page(src: Path, url: str, src_dir: str | None = None) -> str | None:
    """Markdown page a fragment belongs to, or None when out of scope.

    Resolve lexically, never through a live symlink. The bounded snapshot reader
    rechecks every component; a path that names a symlink is unsafe input, not a
    different page whose headings should satisfy this link.
    """
    if url.startswith("#"):
        return _lexical_docs_site_page(src)
    path, _ = _fragment_parts(url)
    if not path or path.startswith("/"):
        return None
    if src_dir is None:
        src_dir = os.path.dirname(os.fspath(src))
    target = _lexical_docs_site_page(os.path.join(src_dir, path))
    if target is None:
        return None  # escaped the published tree
    target_text = target
    info = _stat_lexical_path(target_text)
    if info is not None and stat.S_ISDIR(info.st_mode):
        target_text = os.path.join(target_text, "index.md")
    if not _has_suffix(target_text):
        target_text += ".md"
    info = _stat_lexical_path(target_text)
    return target_text if info is not None and stat.S_ISREG(info.st_mode) else None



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


def resolve_target(src: Path, url: str, base: str | None = None) -> Path | None:
    path = _resolve_link_path(url)
    if path is None:
        return None
    # Symlinks (e.g. docs-site/changelog.md → ../CHANGELOG.md): resolve
    # relative links from the real file's directory so repo paths like
    # docs/adr/... are escapes, not false "broken in-site" hits.
    if base is None:
        src_text = os.fspath(src)
        if os.path.islink(src_text):
            base = os.path.dirname(os.path.realpath(src_text))
        else:
            base = os.path.dirname(src_text)
    # Keep a per-occurrence Path.resolve(): the availability probes use it as
    # the boundary between resolving a link and the stat checks that follow.
    return Path(os.path.join(base, path)).resolve()


# Discovery names candidates only. Every pass reads through the same bounded
# snapshot function and releases the current page before the next one; retaining
# decoded text for the whole corpus would defeat the per-file memory bound.
docs_paths = discover_markdown(docs_site, recursive=True)
docs_path_keys.update(snapshot_key(path) for path in docs_paths)

escaped: list[str] = []
escaped_skipped: list[str] = []
broken: list[str] = []

for md in docs_paths:
    snapshot = read_markdown_snapshot(md)
    if snapshot is None:
        continue
    rel = str(md)
    skip_file = rel in SKIP_ESCAPE_FILES
    src_text = os.fspath(md)
    if os.path.islink(src_text):
        link_base = os.path.dirname(os.path.realpath(src_text))
    else:
        link_base = os.path.dirname(src_text)
    text = strip_fenced_code(snapshot)
    for _, url in iter_text_links(text):
        if is_external(url):
            continue
        target = resolve_target(md, url, link_base)
        if target is None:
            continue
        target_text = os.fspath(target)
        root_text = os.fspath(docs_site_root)
        if target_text == root_text or target_text.startswith(root_text + os.sep):
            in_site = True
        else:
            in_site = False
        if not in_site:
            line = f"{rel}: {url}"
            if skip_file:
                escaped_skipped.append(line)
            else:
                escaped.append(line)
            continue
        if _is_dir_path(target_text):
            if _is_file_path(os.path.join(target_text, "index.md")):
                continue
            if skip_file:
                escaped_skipped.append(f"{rel}: {url} (dir)")
            else:
                broken.append(f"{rel}: {url} (dir without index.md)")
            continue
        if _is_file_path(target_text):
            continue
        if not _has_suffix(target_text) and _is_file_path(target_text + ".md"):
            continue
        cwd_text = os.fspath(Path.cwd())
        if target_text == cwd_text:
            missing = "."
        elif target_text.startswith(cwd_text + os.sep):
            missing = target_text[len(cwd_text) + 1 :]
        else:
            missing = target_text
        if skip_file:
            escaped_skipped.append(f"{rel}: {url} (missing {missing})")
        else:
            broken.append(f"{rel}: {url} (missing {missing})")

print("docs-lint: relative links in docs-site/ (fenced code skipped)")

# Fragment pass (#802): every in-page anchor must be an id the renderer
# publishes. Separate from the loop above because is_external() deliberately
# skips "#..." (same-page) links there.
anchors: list[str] = []
for md in docs_paths:
    snapshot = read_markdown_snapshot(md)
    if snapshot is None:
        continue
    rel = str(md)
    src_dir = os.path.dirname(os.fspath(md))
    text = strip_fenced_code(snapshot)
    for _, url in iter_text_links(text):
        if url.startswith("#"):
            # md is the already-discovered lexical path. Resolving it again
            # would let a transient ancestor swap select an outside page.
            page = _lexical_docs_site_page(md)
            if page is None:
                continue
            frag = url[1:]
        else:
            if is_external(url):
                continue
            page = fragment_page(md, url, src_dir)
            if page is None:
                continue
            frag = _fragment_parts(url)[1]
        if not frag:
            continue
        if unquote(frag) not in page_ids(page):
            root_text = os.fspath(docs_site_root)
            if page == root_text:
                page_display = "."
            elif page.startswith(root_text + os.sep):
                page_display = page[len(root_text) + 1 :]
            else:
                page_display = page
            anchors.append(
                f"{rel}: {url} (no heading #{unquote(frag)} in {page_display})"
            )

# ADR file references (#1141). Scope: links in docs/adr/*.md whose target ends
# in a code or document extension. The ADR convention allows two resolutions —
# `internal/...` from the repo root and `../../internal/...` from docs/adr/ —
# and both must keep working after this pass (existing ADRs use both).
ADR_DIR = Path("docs/adr")
ADR_ROOT = Path.cwd()
ADR_SUFFIXES = (".go", ".md", ".sql", ".yaml", ".yml", ".json", ".sh")
adr_dead: list[str] = []
for adr in discover_markdown(ADR_DIR, recursive=False):
    snapshot = read_markdown_snapshot(adr)
    if snapshot is None:
        continue
    text = strip_fenced_code(snapshot)
    for _, url in iter_text_links(text):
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
for md in docs_paths:
    text = read_markdown_snapshot(md)
    if text is None:
        continue
    in_fence = False
    block_start = 0
    block: list[str] = []
    for number, line in enumerate(text.splitlines(), 1):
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
# TABLE_CODE_SPAN_RE was r"(?<!\\)(`+)(.+?)(?<!`)\1(?!`)"; code_span_spans()
# below computes the same matches without its quadratic backtracking.
TABLE_DELIM_CELL_RE = re.compile(r"^[|:\- ]*$")
TABLE_ATX_RE = re.compile(r"^ {0,3}#{1,6}(?:\s|$)")
TABLE_HR_RE = re.compile(r"^ {0,3}(?:(?:\* *){3,}|(?:- *){3,}|(?:_ *){3,})$")
TABLE_COMMENT_RE = re.compile(r"^ {0,3}<!--.*--!?\>$")


TableLines = tuple[array, list[str]]


def table_unfenced(text: str) -> TableLines:
    """(1-based source line numbers, line text) outside fenced code.

    A tuple of Python ints and strings per line costs roughly 100 bytes; two
    parallel compact containers keep the same index near 30 bytes and leave
    multi-line documents at the 1 MiB accepted ceiling inside the scanner's
    memory budget.
    """
    numbers = array("i")
    lines: list[str] = []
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
        numbers.append(number)
        lines.append(line)
    return numbers, lines


def table_line(lines: TableLines, index: int) -> tuple[int, str]:
    return lines[0][index], lines[1][index]


def code_span_spans(text: str) -> Iterator[tuple[int, int]]:
    """Yield exact TABLE_CODE_SPAN_RE matches without its backtracking.

    The regex tries every opening-run prefix and lazily rescans the suffix for
    a matching run, which is quadratic on an unmatched run. Its match can be
    computed from maximal backtick runs instead: an opening at a run start may
    use any prefix length, and a closing run must be maximal and have exactly
    that length. A run start that fails cannot be rescued by starting inside
    the run (the available lengths and closing positions are both subsets), so
    only a backslash-escaped run needs one interior attempt. Total opening
    lengths examined is the sum of run lengths, with a binary search per
    length.

    Runs live in compact integer arrays and spans are yielded, not retained:
    a valid line at the 1 MiB accepted ceiling can contain hundreds of
    thousands of them.
    """
    if "`" not in text:
        return
    run_starts = array("i")
    run_lengths = array("i")
    starts_by_length: dict[int, array] = {}
    index = 0
    length = len(text)
    while index < length:
        if text[index] == "`":
            end = index + 1
            while end < length and text[end] == "`":
                end += 1
            run_length = end - index
            run_starts.append(index)
            run_lengths.append(run_length)
            starts_by_length.setdefault(run_length, array("i")).append(index)
            index = end
        else:
            index += 1

    run_index = 0
    run_count = len(run_starts)
    while run_index < run_count:
        start = run_starts[run_index]
        run_length = run_lengths[run_index]
        if start == 0 or text[start - 1] != "\\":
            open_start, max_length = start, run_length
        elif run_length >= 2:
            # The lookbehind rejects only the first backtick; the next position
            # is preceded by a backtick and can open a shorter span.
            open_start, max_length = start + 1, run_length - 1
        else:
            run_index += 1
            continue
        matched = False
        for span_length in range(max_length, 0, -1):
            starts = starts_by_length.get(span_length)
            if not starts:
                continue
            at = bisect.bisect_left(starts, open_start + span_length + 1)
            if at == len(starts):
                continue
            close = starts[at]
            yield open_start, close + span_length
            run_index = bisect.bisect_left(run_starts, close) + 1
            matched = True
            break
        if not matched:
            run_index += 1


def _code_span_pipe_mask(text: str) -> bytearray:
    """One byte per offset, set only for pipes inside paired code spans."""
    masked = bytearray(len(text))
    for start, end in code_span_spans(text):
        index = text.find("|", start, end)
        while index >= 0:
            masked[index] = 1
            index = text.find("|", index + 1, end)
    return masked


def iter_table_pipe_positions(row: str) -> Iterator[int]:
    """Yield offsets of unescaped pipes outside paired backtick spans."""
    code_pipes = _code_span_pipe_mask(row)
    index = 0
    length = len(row)
    while index < length:
        if row[index] == "\\":
            index += 2
            continue
        if row[index] == "|" and not code_pipes[index]:
            yield index
        index += 1


def table_pipe_positions(row: str) -> list[int]:
    return list(iter_table_pipe_positions(row))


def table_pipe_count(row: str) -> int:
    return sum(1 for _ in iter_table_pipe_positions(row))


def table_has_end_border(row: str) -> bool:
    return TABLE_END_BORDER_RE.search(row.rstrip(" ")) is not None


def _table_row_after_borders(raw: str, bordered: bool) -> str:
    row = raw.strip(" ")
    if bordered:
        if row.startswith("|"):
            row = row[1:]
        if table_has_end_border(row):
            row = TABLE_END_BORDER_RE.sub("", row)
    return row


def table_cell_count(raw: str, bordered: bool) -> int:
    """Number of cells after border stripping, without retaining them."""
    row = _table_row_after_borders(raw, bordered)
    return 1 + sum(1 for _ in iter_table_pipe_positions(row))


def table_delimiter(raw: str, bordered: bool) -> bool:
    """Whether the delimiter row's cells are renderer-valid, without retaining them.

    Python-Markdown accepts blank delimiter cells; only the character set
    matters. Matching that keeps a renderer-valid one-column table from
    becoming an orphan finding.
    """
    row = _table_row_after_borders(raw, bordered)
    start = 0
    for position in iter_table_pipe_positions(row):
        if TABLE_DELIM_CELL_RE.match(row[start:position]) is None:
            return False
        start = position + 1
    return TABLE_DELIM_CELL_RE.match(row[start:]) is not None


def table_bordered(row: str) -> bool:
    stripped = row.strip(" ")
    return stripped.startswith("|") or table_has_end_border(stripped)


def table_boundary(lines: TableLines, index: int) -> bool:
    """Block starts this corpus uses before a table."""
    if index == 0:
        return True
    previous_number, previous = table_line(lines, index - 1)
    number, _ = table_line(lines, index)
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
        title_number, title = table_line(lines, index - 2)
        return title_number == previous_number - 1 and bool(title.strip(" "))
    return False


def table_at(lines: TableLines, index: int):
    """(width, bordered, indent) for a valid table start, else None."""
    if index + 1 >= len(lines[1]) or not table_boundary(lines, index):
        return None
    number, header = table_line(lines, index)
    delimiter_number, delimiter = table_line(lines, index + 1)
    if delimiter_number != number + 1:
        return None
    if not header.strip(" ") or not delimiter.strip(" "):
        return None
    bordered = table_bordered(header)
    header_cells = table_cell_count(header, bordered)
    delimiter_cells = table_cell_count(delimiter, bordered)
    if header_cells != delimiter_cells or not header_cells:
        return None
    if header_cells == 1 and not bordered:
        return None
    if not table_delimiter(delimiter, bordered):
        return None
    indent = len(header) - len(header.lstrip(" "))
    return header_cells, bordered, indent


def table_row_start(line: str) -> bool:
    stripped = line.lstrip(" ")
    return len(line) - len(stripped) <= 3 and stripped.startswith("|")


def table_location(md: Path, start: int, end: int) -> str:
    lines = str(start) if start == end else f"{start}-{end}"
    return f"{md}:{lines}"


def table_joined_delimiter(line: str) -> bool:
    """True when one physical line holds a header and its delimiter row.

    The old form called table_split_row() on both sides of every ``||``, which
    rescanned the line per candidate. Delimiter validity is a character-set
    property of the suffix, and cell counts come from pipe prefix sums, so each
    candidate is O(1) after one linear pass.
    """
    if not (table_row_start(line) or table_has_end_border(line)):
        return False
    if "||" not in line:
        return False
    length = len(line)

    # Effective pipes (unescaped, outside code spans) for header prefixes.
    code_pipes = _code_span_pipe_mask(line)
    effective_pipes = array("i", [0]) * (length + 1)
    index = 0
    while index < length:
        if line[index] == "\\":
            for following in (index + 1, index + 2):
                if following <= length:
                    effective_pipes[following] = effective_pipes[index]
            index += 2
            continue
        effective_pipes[index + 1] = effective_pipes[index] + (
            1 if line[index] == "|" and not code_pipes[index] else 0
        )
        index += 1

    # A delimiter cell may contain only these characters. Separator pipes are
    # removed by the split, so this is also the raw suffix's allowed set.
    bad_prefix = array("i", [0]) * (length + 1)
    literal_pipes = array("i", [0]) * (length + 1)
    for index, char in enumerate(line):
        bad_prefix[index + 1] = bad_prefix[index] + (
            0 if char in "|:- " else 1
        )
        literal_pipes[index + 1] = literal_pipes[index] + (
            1 if char == "|" else 0
        )

    lead = length - len(line.lstrip(" "))
    lead_is_pipe = lead < length and line[lead] == "|"
    last_non_space = len(line.rstrip(" ")) - 1

    odd_backslash = bytearray(length)
    parity = 0
    for index, char in enumerate(line):
        odd_backslash[index] = parity
        parity = parity ^ 1 if char == "\\" else 0

    # The end-border regex strips an even trailing backslash run with the final
    # pipe. The delimiter starts at a pipe, so its row always contains that run.
    final_run_start = last_non_space
    if last_non_space >= 0 and line[last_non_space] == "|":
        cursor = last_non_space - 1
        while cursor >= 0 and line[cursor] == "\\":
            cursor -= 1
        final_run_start = cursor + 1

    index = 0
    while index < length - 1:
        if line[index] == "|" and line[index + 1] == "|":
            header_end_border = odd_backslash[index] == 0
            bordered = lead_is_pipe or header_end_border
            pipes = effective_pipes[index + 1]
            if bordered:
                if lead_is_pipe:
                    pipes -= 1
                    if index == lead:
                        header_end_border = False
                if header_end_border:
                    pipes -= 1
            header_cells = pipes + 1

            start = index + 1
            end = last_non_space + 1
            if bordered:
                start += 1  # the delimiter's leading border pipe
                if (
                    last_non_space >= start
                    and line[last_non_space] == "|"
                    and odd_backslash[last_non_space] == 0
                ):
                    end = final_run_start
            if bad_prefix[end] - bad_prefix[start] == 0:
                delimiter_cells = literal_pipes[end] - literal_pipes[start] + 1
                if header_cells == delimiter_cells and (
                    header_cells > 1 or bordered
                ):
                    return True
            index += 2
        else:
            index += 1
    return False


def table_structure_findings(md: Path, text: str) -> list[str]:
    lines = table_unfenced(text)
    line_count = len(lines[1])
    findings: list[str] = []
    index = 0
    while index < line_count:
        number, line = table_line(lines, index)
        if not line.strip(" "):
            index += 1
            continue
        valid = table_at(lines, index)
        if valid is not None:
            width, bordered, indent = valid
            end_index = index + 2
            previous_number = number + 1
            while end_index < line_count:
                body_number, body = table_line(lines, end_index)
                if body_number != previous_number + 1 or not body.strip(" "):
                    break
                if TABLE_COMMENT_RE.match(body):
                    break
                end_index += 1
                previous_number = body_number

            if bordered and width > 1:
                for body_index in range(index + 2, end_index - 1):
                    previous_number, previous = table_line(lines, body_index)
                    continuation_number, continuation = table_line(
                        lines, body_index + 1
                    )
                    if continuation_number != previous_number + 1:
                        continue
                    if not table_row_start(previous) or table_has_end_border(previous):
                        continue
                    if table_cell_count(previous, True) != width:
                        continue
                    continuation_indent = len(continuation) - len(
                        continuation.lstrip(" ")
                    )
                    if continuation_indent <= indent or table_row_start(continuation):
                        continue
                    if not table_has_end_border(continuation):
                        continue
                    if table_cell_count(previous + " " + continuation, True) != width:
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
            while end_index < line_count:
                body_number, body = table_line(lines, end_index)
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

        if table_row_start(line) and table_pipe_count(line) >= 2:
            end = number
            end_index = index + 1
            previous_number = number
            while end_index < line_count:
                body_number, body = table_line(lines, end_index)
                if (
                    body_number != previous_number + 1
                    or not table_row_start(body)
                    or table_pipe_count(body) < 2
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
for md in docs_paths:
    text = read_markdown_snapshot(md)
    if text is None:
        continue
    table_findings.extend(table_structure_findings(md, text))

print(f"  unsafe Markdown inputs:       {len(unsafe_markdown)}")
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

show("UNSAFE Markdown inputs — regular files only, bounded reads", unsafe_markdown)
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
    snapshot = read_markdown_snapshot(p)
    if snapshot is None:
        missing_stamps.append(f"{rel} (unsafe Markdown input)")
        continue
    if not STAMP_RE.search(snapshot):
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
    + len(table_findings) + len(unsafe_markdown)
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
