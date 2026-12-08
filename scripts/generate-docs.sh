#!/usr/bin/env bash
set -euo pipefail

# generate-docs.sh — Assembles a few site pages that are sourced outside docs-site/
# before mkdocs build (CI and local).
#
# Source of truth:
#   - Most pages under docs-site/ are hand-maintained and committed (including
#     plugin-reference/, architecture/, features/, operations/).
#   - This script must NOT overwrite those curated trees.
#   - It only refreshes:
#       CONTRIBUTING.md       → docs-site/contributing.md  (with path rewrites)
#       CHANGELOG.md          → docs-site/changelog.md     (repo links → GitHub blob)
#       docs-site/development.md stub when missing
#   - cmd/docsgen rewrites only the text between <!-- docsgen:begin <slug> -->
#     and <!-- docsgen:end <slug> --> markers inside the curated pages (the
#     public, internal and per-plugin notification catalog tables, the internal
#     reserved-code table, the plugin trait matrix, the ADR count). It never
#     touches a page without a marker (#1116).
#
# docs/known-issues.md is an internal stub; docs-site/known-issues.md is the
# canonical page and is hand-maintained. Never copy one over the other (#777).
#
# Note: docs-site/changelog.md must be a real file (not a symlink to CHANGELOG.md).
# Root CHANGELOG.md keeps relative docs/ links for GitHub; the site copy rewrites
# those to blob/{{ git_branch }} so Pages does not 404.
#
# Optional (maintainers only — overwrites curated plugin-ref pages):
#   DOC_GENERATE_GOMARKDOC=1 ./scripts/generate-docs.sh
#   Writes gomarkdoc output for plugin.md / kruize.md / example.md. Prefer editing
#   the curated pages instead; see docs-site/plugin-reference/index.md.
#
# Usage:
#   ./scripts/generate-docs.sh
#   make docs-generate

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
DOCS_DIR="$ROOT_DIR/docs-site"
PLUGIN_REF_DIR="$DOCS_DIR/plugin-reference"

export PATH="${PATH}:$(go env GOPATH)/bin"

# Rewrite hardcoded GitHub branch links to use the current branch at mkdocs build time.
rewrite_github_links() {
    local file="$1"
    sed -i \
        -e 's|https://github.com/RedHatInsights/ros-ocp-backend/blob/main/|https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/|g' \
        -e 's|https://github.com/RedHatInsights/ros-ocp-backend/tree/main/|https://github.com/pgarciaq/ros-ocp-backend/tree/{{ git_branch }}/|g' \
        -e 's|https://github.com/pgarciaq/ros-ocp-backend/blob/main/|https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/|g' \
        -e 's|https://github.com/pgarciaq/ros-ocp-backend/tree/main/|https://github.com/pgarciaq/ros-ocp-backend/tree/{{ git_branch }}/|g' \
        "$file"
}

if [ "${DOC_GENERATE_GOMARKDOC:-}" = "1" ]; then
    if ! command -v gomarkdoc &>/dev/null; then
        echo "Installing gomarkdoc..."
        go install github.com/princjef/gomarkdoc/cmd/gomarkdoc@latest
    fi

    echo "WARNING: DOC_GENERATE_GOMARKDOC=1 — overwriting curated plugin-reference pages with gomarkdoc"
    mkdir -p "$PLUGIN_REF_DIR"

    gomarkdoc --output "$PLUGIN_REF_DIR/plugin.md" \
        --template-file file="$ROOT_DIR/scripts/docs-templates/package.gotxt" \
        ./internal/plugin/ 2>/dev/null || \
    gomarkdoc --output "$PLUGIN_REF_DIR/plugin.md" ./internal/plugin/

    for pkg in kruize example; do
        echo "  → internal/plugins/$pkg"
        gomarkdoc --output "$PLUGIN_REF_DIR/$pkg.md" "./internal/plugins/$pkg/" 2>/dev/null || \
        gomarkdoc --output "$PLUGIN_REF_DIR/$pkg.md" "./internal/plugins/$pkg/"
    done

    for generated in "$PLUGIN_REF_DIR/plugin.md" "$PLUGIN_REF_DIR/kruize.md" "$PLUGIN_REF_DIR/example.md"; do
        [ -f "$generated" ] && rewrite_github_links "$generated"
    done
else
    echo "Skipping gomarkdoc (plugin-reference is hand-maintained)."
    echo "  To regenerate dumps intentionally: DOC_GENERATE_GOMARKDOC=1 $0"
fi

echo "Assembling site content (contributing, changelog)..."

# Generated reference blocks inside curated pages (#1116). Requires the Go
# toolchain; the docs-pdf workflow has none, so it renders the committed blocks
# and the docs workflow's check-generated step is what verifies them.
if command -v go >/dev/null 2>&1; then
    echo "Rendering generated reference blocks (cmd/docsgen)..."
    (cd "$ROOT_DIR" && go run ./cmd/docsgen -root "$ROOT_DIR")
else
    echo "Skipping cmd/docsgen (no go toolchain) — 'make docs-check-generated' verifies the blocks"
fi

# Do not copy docs/architecture or docs/operations over docs-site/ — those trees
# are curated and committed under docs-site/ (see #415–#417).

if [ -f "$ROOT_DIR/CONTRIBUTING.md" ]; then
    sed -e 's|(docs/architecture/|(architecture/|g' \
        -e 's|(docs/operations/|(https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/|g' \
        -e 's|(docs-site/|(|g' \
        -e 's|(scripts/|(https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/scripts/|g' \
        -e 's|(openapi\.json)|(openapi.md)|g' \
        -e 's|(LICENSE)|(https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/LICENSE)|g' \
        -e 's|(AGENTS.md)|(https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/AGENTS.md)|g' \
        -e 's|(docs/agents/|(https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/agents/|g' \
        "$ROOT_DIR/CONTRIBUTING.md" > "$DOCS_DIR/contributing.md"
fi

# Changelog: materialize a Pages-safe copy (never keep a symlink to CHANGELOG.md).
if [ -f "$ROOT_DIR/CHANGELOG.md" ]; then
    # Remove symlink if present so we write a regular file.
    if [ -L "$DOCS_DIR/changelog.md" ]; then
        rm -f "$DOCS_DIR/changelog.md"
    fi
    python3 - "$ROOT_DIR/CHANGELOG.md" "$DOCS_DIR/changelog.md" <<'PY'
import re
import sys
from pathlib import Path

src, dst = Path(sys.argv[1]), Path(sys.argv[2])
gh = "https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}"
link_re = re.compile(r"(?<!!)\[([^\]]*)\]\(([^)]+)\)")
repo_prefixes = (
    "docs/",
    "scripts/",
    "deploy/",
    ".github/",
    "internal/",
    "migrations/",
    "cmd/",
    "openapi.json",
    "CONTRIBUTING.md",
    "LICENSE",
)


def rewrite(url: str) -> str | None:
    raw = url.strip()
    title = ""
    if '"' in raw:
        i = raw.find('"')
        raw, title = raw[:i].strip(), raw[i:]
    if not raw or raw.startswith(("#", "http://", "https://", "mailto:")):
        return None
    if "{{" in raw:
        return None
    path = raw
    while path.startswith("../"):
        path = path[3:]
    if path.startswith("./"):
        path = path[2:]
    frag = ""
    if "#" in path:
        path, frag = path.split("#", 1)
        frag = "#" + frag
    if path.startswith("docs-site/"):
        # A docs-site/ path targets a MkDocs-rendered page, not a repo file —
        # link it site-relatively (docs-site/x/y.md → x/y.md), as ../-prefixed
        # site links already do (#800: the verbatim passthrough published 404s).
        return path[len("docs-site/"):] + frag + ((" " + title) if title else "")
    if not path.startswith(repo_prefixes) and path not in ("openapi.json", "CONTRIBUTING.md", "LICENSE"):
        return None
    return f"{gh}/{path}{frag}" + ((" " + title) if title else "")


def repl(m: re.Match[str]) -> str:
    label, url = m.group(1), m.group(2)
    new = rewrite(url)
    if new is None:
        return m.group(0)
    return f"[{label}]({new})"


text = src.read_text(encoding="utf-8")
# Skip fenced code
out, fence, buf = [], False, []
for line in text.splitlines(keepends=True):
    if line.startswith("```"):
        if buf and not fence:
            out.append(link_re.sub(repl, "".join(buf)))
            buf = []
        out.append(line)
        fence = not fence
        continue
    if fence:
        out.append(line)
    else:
        buf.append(line)
if buf:
    out.append(link_re.sub(repl, "".join(buf)))
dst.write_text("".join(out), encoding="utf-8")
print(f"  → docs-site/changelog.md (from CHANGELOG.md, repo links → GitHub blob)")
PY
fi

# Development guide stub when missing (hand-maintained file takes precedence)
if [ ! -f "$DOCS_DIR/development.md" ]; then
    cat > "$DOCS_DIR/development.md" << 'EOF'
# Local Development

See the [Contributing Guide](contributing.md) for full setup instructions.

## Quick Start

```bash
# Prerequisites
go install (see go.mod for version)
podman run -d --name ros-test-db -p 5432:5432 -e POSTGRES_PASSWORD=postgres postgres:16

# Run
cp .env.example .env  # edit as needed
go run . start

# Test
go test ./...                    # unit tests (short)
go test -count=1 ./...           # all tests including integration
```

## Environment Variables

ROS-OCP uses [Viper](https://github.com/spf13/viper) for configuration.
Create a `.env` file at the repository root (see `.env.example`).

Key variables:

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_DB_HOST` | `localhost` | PostgreSQL host |
| `ROS_DB_PORT` | `5432` | PostgreSQL port |
| `ROS_DB_NAME` | `ros_ocp` | Database name |
| `ROS_DB_USER` | `postgres` | Database user |
| `ROS_DB_PASSWORD` | `postgres` | Database password |
| `ROS_KAFKA_BROKERS` | `localhost:9092` | Kafka bootstrap servers |
| `ROS_ENABLED_PLUGINS` | (all) | Comma-separated plugin allowlist |
| `ROS_DISABLED_PLUGINS` | (none) | Comma-separated plugin denylist |

## Plugin Development

See the [Plugin Architecture](architecture/plugin-architecture.md) and
[example plugin](plugin-reference/example.md) for how to add new recommendation domains.
EOF
fi

echo "Done. Preview with: make docs-serve   (or: mkdocs serve --config-file mkdocs.yml)"
