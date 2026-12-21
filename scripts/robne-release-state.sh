#!/usr/bin/env bash
# Release state of the robne tags, newest first (#1107).
#
# Prints one line per tag, newest first, stopping AT the first tag with a
# published release — that tag is the range boundary for release notes:
#
#   published <tag>                                   # the release object exists
#   missing   <tag> <run-url|-> <conclusion|->        # publish concluded without a release
#   inflight  <tag> <run-url|->                       # publish run still queued/running
#
# No output means there is no previous tag at all (the first release ever).
#
# Why the release object and not the tag: `make robne-release` pushes the tag
# before anything is built, and publishing is a separate job. A cancelled or
# failed build leaves a tag with no release, and a tag-based boundary then
# silently drops that tag's commits from every later release's notes (#1107).
# `missing` lines are the tags a merged-range release has to absorb.
#
# `inflight` is deliberately not a boundary: treating a publish that is still
# running as done would drop its commits if that run then fails — the same
# defect, narrower window. Merging those commits means they may appear in two
# consecutive releases once the other run publishes; duplicated bullets are
# recoverable noise, omitted commits are not.
set -euo pipefail

repo="${ROBNE_RELEASE_REPO:-}"
release_remote="${ROBNE_RELEASE_REMOTE:-pgarciaq}"
exclude=()

while [[ $# -gt 0 ]]; do
	case "$1" in
		--repo)
			repo="$2"
			shift 2
			;;
		--exclude-tag)
			exclude+=("$2")
			shift 2
			;;
		-h | --help)
			sed -n '2,28p' "$0"
			exit 0
			;;
		*)
			echo "robne-release-state: unknown argument '$1'" >&2
			exit 2
			;;
	esac
done

if [[ -z "$repo" ]]; then
	# The tag lives on the release remote (ROBNE_RELEASE_REMOTE, the fork the
	# tag is pushed to) — never assume `origin`, which is upstream here.
	url="$(git remote get-url "$release_remote" 2>/dev/null || true)"
	slug="${url%.git}"
	slug="${slug#*github.com[:/]}"
	slug="${slug##*:}"
	if [[ ! "$slug" =~ ^[^/]+/[^/]+$ ]]; then
		echo "robne-release-state: cannot derive owner/repo from remote '${release_remote}' ('${url:-<no such remote>}'); pass --repo owner/repo" >&2
		exit 2
	fi
	repo="$slug"
fi

if ! command -v gh >/dev/null 2>&1; then
	echo "robne-release-state: gh is required — the release history lives on GitHub, not in tags (#1107)" >&2
	exit 2
fi

is_excluded() {
	local t
	for t in ${exclude[@]+"${exclude[@]}"}; do
		[[ "$t" == "$1" ]] && return 0
	done
	return 1
}

while read -r tag; do
	[[ -n "$tag" ]] || continue
	is_excluded "$tag" && continue
	sha="$(git rev-parse "${tag}^{commit}")"

	# Published when the release object exists. A non-zero exit counts as
	# `missing` only when gh says the release is not found; an auth or network
	# failure is a hard error — silently treating it as missing would merge
	# ranges that are already published.
	if err="$(gh release view "$tag" --repo "$repo" --json tagName 2>&1 >/dev/null)"; then
		echo "published ${tag}"
		exit 0
	fi
	if [[ "$err" != *"release not found"* && "$err" != *"Not Found"* ]]; then
		echo "robne-release-state: cannot query the release for ${tag}: ${err}" >&2
		exit 2
	fi

	# The tag's publish run: the latest release-robne run for its commit.
	run="$(gh api "repos/${repo}/actions/runs?head_sha=${sha}&per_page=100" \
		--jq '[.workflow_runs[] | select(.path == ".github/workflows/release-robne.yml")] | sort_by(.created_at) | last // {} | ((.status // "") + "|" + (.conclusion // "") + "|" + (.html_url // ""))')"
	if [[ -z "$run" ]]; then
		# Accepted residual (#1238): `- -` here is ambiguous — the run never
		# triggered, or it has not registered in the actions API yet (the lag
		# robne-release-verify.sh waits out). Unreachable in the nightly flow
		# — the guard runs before the new tag exists, so the newest existing
		# tag is at least hours old — and it fails safe: the cut is refused
		# and a re-run self-heals once the run registers.
		echo "missing ${tag} - -"
		continue
	fi
	status="${run%%|*}"
	rest="${run#*|}"
	conclusion="${rest%%|*}"
	run_url="${rest#*|}"
	case "$status" in
		queued | in_progress | requested | waiting | pending)
			# Reported, but not a boundary: keep walking to the last tag that
			# actually published, so a run that fails later cannot leave a hole.
			echo "inflight ${tag} ${run_url:--}"
			continue
			;;
	esac
	echo "missing ${tag} ${run_url:--} ${conclusion:--}"
done < <(git tag -l 'robne-*' | sort -V -r)
