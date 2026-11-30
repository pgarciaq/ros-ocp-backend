#!/usr/bin/env bash
# Print the pinned diff for one V20 review slice (#995).
#
# The range and the file list both come from scripts/review/slices.tsv, so a
# reviewer, the coverage gate and this command can never disagree about what
# "slice S09" contains.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec python3 "${SCRIPT_DIR}/slices.py" diff "${1:?usage: slice-diff.sh <slice-id>}"
