#!/usr/bin/env bash
# Print the pinned diff for one review slice (#995 V20, #1159 V21).
#
# The range and the file list both come from the campaign's manifest
# (slices.tsv / slices-v21.tsv), so a reviewer, the coverage gate and this
# command can never disagree about what "slice S09" contains.
#
#   slice-diff.sh S09          # V20 pins
#   slice-diff.sh S09 v21      # V21 pins (same slice id, different range)
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
slice="${1:?usage: slice-diff.sh <slice-id> [v20|v21]}"
campaign="${2:-${REVIEW_CAMPAIGN:-v20}}"
exec python3 "${SCRIPT_DIR}/slices.py" diff "${slice}" --campaign "${campaign}"
