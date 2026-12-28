#!/usr/bin/env bash
# Release notes body for a robne CLI release (#910, #1107).
#
# The shape is #910's, unchanged except that a robne CLI identifying line now
# leads it: that line, the built-from header, a "This release carries" bullet
# list, then the release's own subject. The range starts at the previous
# *published* release (see robne-release-state.sh), not the previous tag: a tag
# whose publish never happened carries no release, and a tag-based boundary
# silently dropped its commits from every later release's notes (#1107). With
# the published boundary those commits ride the next release in one merged
# range, newest first — the shape the 2026-12-03 retrofit applied by hand to
# robne-0.17.20261203-1055-61107d8, which had to absorb the 8 commits of
# robne-0.17.20261202-0920-f63d435 after that tag's release job was skipped.
#
# First release ever (no previous tag): header + subject, as before.
#
# Usage: robne-release-notes.sh --version <0.phase.stamp-sha7> [--sha <sha>]
#                               [--repo owner/repo] [--exclude-tag <tag>]
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
version=""
sha=""
repo="${ROBNE_RELEASE_REPO:-}"
exclude_tag=""

while [[ $# -gt 0 ]]; do
	case "$1" in
		--version)
			version="$2"
			shift 2
			;;
		--sha)
			sha="$2"
			shift 2
			;;
		--repo)
			repo="$2"
			shift 2
			;;
		--exclude-tag)
			exclude_tag="$2"
			shift 2
			;;
		-h | --help)
			sed -n '2,20p' "$0"
			exit 0
			;;
		*)
			echo "robne-release-notes: unknown argument '$1'" >&2
			exit 2
			;;
	esac
done

phase="${version#0.}"
phase="${phase%%.*}"
if [[ -z "$version" || ! "$phase" =~ ^[0-9]+$ ]]; then
	echo "robne-release-notes: --version 0.<phase>.<stamp>-<sha7> is required (got '${version}')" >&2
	exit 2
fi
sha="${sha:-$(git rev-parse HEAD)}"

state_args=()
[[ -n "$repo" ]] && state_args+=(--repo "$repo")
[[ -n "$exclude_tag" ]] && state_args+=(--exclude-tag "$exclude_tag")

# Boundary: the newest tag that actually has a published release. `missing`
# and `inflight` lines are walked past — their commits belong to this range.
# Command substitution, not a process substitution: a hard error from the
# state script must fail the release job, never produce first-release notes.
state_out="$("${script_dir}/robne-release-state.sh" ${state_args[@]+"${state_args[@]}"})"
boundary=""
while read -r state tag _rest; do
	[[ "$state" == "published" ]] || continue
	boundary="$tag"
	break
done <<<"$state_out"

# Plain string concatenation, not printf format strings: command substitution
# strips trailing newlines, which glued the subject onto the last bullet in the
# first draft (caught by local verification against the real tags).
notes="This is a **robne CLI** release: the standalone offline/batch recommendations binary — not the ros-ocp-backend service or its container image."
notes+=$'\n\n'
notes+="Built from commit ${sha} on the phase ${phase} branch."
notes+=$'\n\n'
if [[ -n "$boundary" ]]; then
	notes+=$'This release carries:\n\n'
	notes+="$(git log --format='- %s' "${boundary}..HEAD")"
	notes+=$'\n\n'
fi
notes+="$(git log -1 --format=%s)"
printf '%s\n' "$notes"
