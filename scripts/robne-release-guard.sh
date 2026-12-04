#!/usr/bin/env bash
# Refuse to cut a robne release when the previous tag never published (#1107).
#
# `make robne-release` pushes the tag before anything is built, so a tag whose
# publish run was cancelled or failed exists with no release object. Release
# notes now start at the previous published release and would absorb those
# commits, but a night that ends with a hole in the release history should say
# so at cut time rather than publish a release that quietly spans it.
#
# Allowed: published (normal), inflight (a publish still running is not a hole
# yet — its commits merge into the next release's range, see
# robne-release-state.sh), and no previous tag at all (first release ever).
#
# Usage: robne-release-guard.sh [--repo owner/repo]
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"

# Command substitution, not a process substitution: a hard error from the
# state script (auth, network, no gh) must stop the cut, not read as "no
# previous tag".
state_out="$("${script_dir}/robne-release-state.sh" "$@")"
first="${state_out%%$'\n'*}"

case "$first" in
	missing\ *)
		read -r _ tag run_url conclusion <<<"$first"
		{
			echo "robne-release-guard: refusing to cut a release — previous tag ${tag} has no published release (#1107)."
			echo "robne-release-guard: its release-robne run $([[ "$run_url" == "-" ]] && echo "<none found>" || echo "$run_url") concluded ${conclusion}."
			echo "robne-release-guard: fix the hole first — publish that release (re-run its release job, or create the release for the tag) or delete the tag — then cut again."
			echo "robne-release-guard: its commits would be absorbed by the next release's merged range, but a release history with an unreported gap is the defect this guard exists to stop."
		} >&2
		exit 1
		;;
esac
