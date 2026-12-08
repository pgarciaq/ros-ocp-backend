#!/usr/bin/env bash
# robne release preflight (#1143): one verdict line, and the exit code says what
# it means.
#
#   cut:  robne-0.<phase>.<stamp>-<sha7>   0   safe to run make robne-release
#   skip: <reason>                        10   nothing to do; not a failure
#   stop: <reason>                         2   needs a human
#
# Why this exists: the nightly procedure used to live only in a scheduled
# task's prompt, so these decisions were prose no test could reach. The branch
# shape and the clean-tree rule are not re-implemented here — this script runs
# robne-release-version.sh and adopts its verdict, so the preflight and the cut
# cannot disagree about whether a release is allowed.
#
# Three decisions the cut cannot make for itself:
#   - HEAD detached: a tag would describe no branch.
#   - the checkout is behind the fork: fast-forward it first, so the tag lands on
#     the fork's HEAD. Divergence, or a local branch ahead of the fork, is a stop
#     — an unattended run must not pick which history to release.
#   - every change since the latest robne-* tag is documentation: there is no
#     binary content to publish.
#
# The #1107 guard (a previous tag with no published release) stays where it is,
# inside make robne-release: it queries GitHub, and the cut must run it anyway.
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
remote="${ROBNE_RELEASE_REMOTE:-pgarciaq}"

verdict() { printf '%s: %s\n' "$1" "$2"; }

case "${1:-}" in
	-h | --help)
		sed -n '2,32p' "$0"
		exit 0
		;;
	"") ;;
	*)
		echo "robne-release-check: unknown argument '$1'" >&2
		exit 2
		;;
esac

# Detached first: the version script would report it as branch 'HEAD', and the
# verdict should say what is actually wrong.
branch="$(git rev-parse --abbrev-ref HEAD)"
if [[ "$branch" == "HEAD" ]]; then
	verdict "stop" "HEAD is detached; the tag would describe no branch"
	exit 2
fi

# The version script owns the branch shape, the clean-tree rule and the version
# format. Its failure is this script's stop, with the same words.
if ! version_out="$("${script_dir}/robne-release-version.sh" 2>&1)"; then
	reason="$(printf '%s\n' "$version_out" | sed 's/^robne-release-version: //' | head -1)"
	verdict "stop" "${reason:-robne-release-version.sh failed}"
	exit 2
fi
version="${version_out%%$'\n'*}"

if ! fetch_err="$(git fetch --quiet "$remote" "$branch" 2>&1)"; then
	if [[ "$fetch_err" == *"remote ref"* ]]; then
		verdict "stop" "branch ${branch} is not on ${remote}; push it first"
	else
		verdict "stop" "cannot fetch ${remote}: ${fetch_err}"
	fi
	exit 2
fi

head="$(git rev-parse HEAD)"
upstream="$(git rev-parse FETCH_HEAD)"
if [[ "$head" != "$upstream" ]]; then
	if git merge-base --is-ancestor HEAD FETCH_HEAD; then
		if ! git merge --ff-only --quiet FETCH_HEAD; then
			verdict "stop" "cannot fast-forward to ${remote}/${branch}"
			exit 2
		fi
		echo "robne-release-check: fast-forwarded to ${remote}/${branch} at $(git rev-parse --short HEAD)" >&2
		version_out="$("${script_dir}/robne-release-version.sh")"
		version="${version_out%%$'\n'*}"
	elif git merge-base --is-ancestor FETCH_HEAD HEAD; then
		verdict "stop" "local ${branch} is ahead of ${remote}/${branch} (unpushed commits)"
		exit 2
	else
		verdict "stop" "local ${branch} has diverged from ${remote}/${branch}"
		exit 2
	fi
fi

released="$(git tag --points-at HEAD --list 'robne-*' | sort -V | tail -1)"
if [[ -n "$released" ]]; then
	verdict "skip" "HEAD already released (${released})"
	exit 10
fi

latest="$(git describe --tags --abbrev=0 --match 'robne-*' HEAD 2>/dev/null || true)"
if [[ -n "$latest" ]]; then
	changed="$(git diff --name-only "${latest}..HEAD")"
	if [[ -z "$changed" ]]; then
		verdict "skip" "nothing committed since ${latest}"
		exit 10
	fi
	while IFS= read -r path; do
		[[ -n "$path" ]] || continue
		case "$path" in
			docs/* | docs-site/* | mkdocs.yml | *.md) ;;
			*)
				verdict "cut" "robne-${version}"
				exit 0
				;;
		esac
	done <<<"$changed"
	verdict "skip" "docs-only since ${latest}"
	exit 10
fi

verdict "cut" "robne-${version}"
exit 0
