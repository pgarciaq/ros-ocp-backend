#!/usr/bin/env bash
# Verify a published robne release (#1143): wait for its release-robne.yml run,
# then assert the release object and its assets.
#
#   verified: <tag> (<n> assets, <run-url>)   exit 0
#   stop: <reason>                            exit 2
#
# "Tag pushed" is not "release published": the tag is pushed before anything is
# built, so a cancelled or failed leg leaves the tag with no release (#1107),
# and that is exactly the state an unattended run used to report as success.
#
# The asset check is driven by SHA256SUMS, the file the release job generates
# from the archives it gathered: every file it lists must be attached, and every
# attached archive must be listed. That catches a partial upload without copying
# the platform matrix out of .github/workflows/release-robne.yml here.
#
# Usage: robne-release-verify.sh <tag> [--repo owner/repo]
#        ROBNE_VERIFY_TIMEOUT=120 robne-release-verify.sh <tag>
#        ROBNE_VERIFY_APPEAR_TIMEOUT=120 robne-release-verify.sh <tag>
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
repo="${ROBNE_RELEASE_REPO:-}"
release_remote="${ROBNE_RELEASE_REMOTE:-pgarciaq}"
timeout="${ROBNE_VERIFY_TIMEOUT:-900}"
interval="${ROBNE_VERIFY_INTERVAL:-20}"
# #1238: a tag push registers its workflow run in the actions API a few
# seconds after the push returns, and this script runs immediately after
# `make robne-release` in the nightly flow. "No run found" inside this window
# is registration lag, not a missing run; past it, the workflow truly did not
# trigger.
appear_timeout="${ROBNE_VERIFY_APPEAR_TIMEOUT:-120}"
tag=""

verdict() { printf '%s: %s\n' "$1" "$2"; }

while [[ $# -gt 0 ]]; do
	case "$1" in
		--repo)
			repo="$2"
			shift 2
			;;
		-h | --help)
			sed -n '2,18p' "$0"
			exit 0
			;;
		-*)
			echo "robne-release-verify: unknown argument '$1'" >&2
			exit 2
			;;
		*)
			tag="$1"
			shift
			;;
	esac
done

if [[ -z "$tag" ]]; then
	echo "robne-release-verify: usage: robne-release-verify.sh <tag>" >&2
	verdict "stop" "no tag given"
	exit 2
fi
if [[ ! "$tag" =~ ^robne-0\.[0-9]+\.[0-9]{8}-[0-9]{4}-[0-9a-f]{7}$ ]]; then
	verdict "stop" "tag '${tag}' does not match robne-0.<phase>.YYYYMMDD-HHMM-<sha7>"
	exit 2
fi

if [[ -z "$repo" ]]; then
	# The release lives on the fork the tag was pushed to — never assume
	# `origin`, which is upstream here.
	url="$(git remote get-url "$release_remote" 2>/dev/null || true)"
	slug="${url%.git}"
	slug="${slug#*github.com[:/]}"
	slug="${slug##*:}"
	if [[ ! "$slug" =~ ^[^/]+/[^/]+$ ]]; then
		verdict "stop" "cannot derive owner/repo from remote '${release_remote}' ('${url:-<no such remote>}'); pass --repo owner/repo"
		exit 2
	fi
	repo="$slug"
fi

if ! command -v gh >/dev/null 2>&1; then
	verdict "stop" "gh is required — the release object lives on GitHub"
	exit 2
fi

if ! sha="$(git rev-parse "${tag}^{commit}" 2>/dev/null)"; then
	verdict "stop" "tag ${tag} is not in this checkout; fetch the tags first"
	exit 2
fi

run_jq='[.workflow_runs[] | select(.path == ".github/workflows/release-robne.yml")] | sort_by(.created_at) | last // {} | ((.status // "") + "|" + (.conclusion // "") + "|" + (.html_url // ""))'
start="$(date +%s)"
seen_run=""
while :; do
	if ! run="$(gh api "repos/${repo}/actions/runs?head_sha=${sha}&per_page=100" --jq "$run_jq" 2>&1)"; then
		verdict "stop" "cannot query the workflow runs for ${tag}: ${run}"
		exit 2
	fi
	status="${run%%|*}"
	rest="${run#*|}"
	conclusion="${rest%%|*}"
	run_url="${rest#*|}"
	if [[ -z "$status" ]]; then
		# Not registered yet — or never triggered (#1238). Wait out the
		# appear window before declaring the run missing; a broken trigger
		# is diagnosed no later than the window.
		if (( $(date +%s) - start >= appear_timeout )); then
			verdict "stop" "no release-robne run found for ${tag} (${sha:0:7}) after ${appear_timeout}s — the workflow may not have triggered"
			exit 2
		fi
		echo "robne-release-verify: waiting for the publish run to register" >&2
		sleep "$interval"
		continue
	fi
	if [[ -z "$seen_run" ]]; then
		# The completion budget starts at first sighting, so a run that
		# registers late still gets its full timeout.
		seen_run=1
		start="$(date +%s)"
	fi
	[[ "$status" == "completed" ]] && break
	if (( $(date +%s) - start >= timeout )); then
		verdict "stop" "publish run still ${status} after ${timeout}s (${run_url})"
		exit 2
	fi
	echo "robne-release-verify: waiting for ${status} (${run_url})" >&2
	sleep "$interval"
done
if [[ "$conclusion" != "success" ]]; then
	verdict "stop" "publish run concluded ${conclusion} (${run_url})"
	exit 2
fi

if ! state="$(gh release view "$tag" --repo "$repo" --json isDraft,isPrerelease --jq '"\(.isDraft)|\(.isPrerelease)"' 2>&1)"; then
	verdict "stop" "no release object for ${tag}: ${state}"
	exit 2
fi
if [[ "$state" == true\|* ]]; then
	verdict "stop" "release ${tag} is a draft; the publish never completed"
	exit 2
fi
if [[ "$state" == *\|true ]]; then
	verdict "stop" "release ${tag} is marked prerelease"
	exit 2
fi

if ! assets="$(gh release view "$tag" --repo "$repo" --json assets --jq '.assets[].name' 2>&1)"; then
	verdict "stop" "cannot list the assets of ${tag}: ${assets}"
	exit 2
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
if ! dl_err="$(gh release download "$tag" --repo "$repo" --pattern SHA256SUMS --dir "$tmp" 2>&1)"; then
	verdict "stop" "release ${tag} carries no readable SHA256SUMS: ${dl_err}"
	exit 2
fi

listed="$(awk '{print $2}' "${tmp}/SHA256SUMS" | sed 's/^\*//' | grep -v '^$' | sort -u)"
carried="$(printf '%s\n' "$assets" | grep -vx 'SHA256SUMS' | grep -v '^$' | sort -u)"
missing="$(comm -23 <(printf '%s\n' "$listed") <(printf '%s\n' "$carried") | xargs -r)"
extra="$(comm -13 <(printf '%s\n' "$listed") <(printf '%s\n' "$carried") | xargs -r)"
if [[ -n "$missing" ]]; then
	verdict "stop" "release ${tag} is missing assets SHA256SUMS lists: ${missing}"
	exit 2
fi
if [[ -n "$extra" ]]; then
	verdict "stop" "release ${tag} carries assets SHA256SUMS does not list: ${extra}"
	exit 2
fi

count="$(printf '%s\n' "$carried" | grep -c .)"
verdict "verified" "${tag} (${count} assets, ${run_url})"
exit 0
