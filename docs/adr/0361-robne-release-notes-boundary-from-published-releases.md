# ADR-0361: robne release notes start at the previous published release, and a cut refuses when the previous tag never published

## Status

Accepted (implements [#1107](https://github.com/pgarciaq/ros-ocp-backend/issues/1107))

## Phase

Build / Release — robne CLI release history

## Context

`make robne-release` pushes the `robne-0.<phase>.YYYYMMDD-HHMM-<sha7>` tag
*before* anything is built, and publishing is a separate job in
`release-robne.yml` (`guard` → `build` matrix → `release`). A cancelled or
failed build leg therefore leaves a tag whose `release` job was skipped: the tag
and its commits exist, the release object does not.

The notes' range came from the previous **tag**
(`git tag -l 'robne-*' | sort -V | … | tail -1`), so the next successful release
started *after* the unpublished tag and its commits appeared in no release at
all. That happened on 2026-12-02 (`robne-0.17.20261202-0920-f63d435`, run
[46874398860](https://github.com/pgarciaq/ros-ocp-backend/actions/runs/46874398860)
— macOS runner acquisition, `release` skipped): 8 commits, absent from the
release history until they were appended by hand to
`robne-0.17.20261203-1055-61107d8` with `gh release edit` on 2026-12-03 — the
manual form of the merged range this decision automates.

Nothing reported the hole: the release page looked normal, the next run was
green, and only comparing `meta` tag-by-tag showed the gap.

## Decision

**The notes boundary is the previous release object, not the previous tag.**

- `scripts/robne-release-state.sh` classifies the `robne-*` tags newest-first
  and stops at the first one with a published release:
  `published <tag>` (terminal), `missing <tag> <run-url> <conclusion>` (publish
  concluded without a release), or `inflight <tag> <run-url>` (publish still
  queued/running). No output means no previous tag.
- `scripts/robne-release-notes.sh` takes the first `published` line as its
  boundary and keeps #910's byte-for-byte shape: header, `This release carries`
  bullets for `<boundary>..HEAD` (reverse chronological), then the release's own
  subject. `missing` and `inflight` tags are walked past, so their commits ride
  this release in one merged range. First release ever: header + subject.
- **An in-flight publish is not a boundary.** If it later fails, a boundary-based
  range would drop its commits — the same defect in a narrower window. Merging
  them means they can appear in two consecutive releases once that run
  publishes: duplicated bullets are recoverable noise, omitted commits are not.
- **The cut refuses while the newest tag is `missing`.** `make robne-release`
  runs `scripts/robne-release-guard.sh` after computing the version and before
  `git tag`, and exits non-zero naming the tag and the release-robne run that
  concluded without publishing (with the ways to repair the hole and re-cut).
  Published, in-flight, and first-release-ever states cut normally.
- **A query failure is not a hole and not a pass.** `gh release view` failing for
  any reason other than "release not found" (auth, network) is a hard error in
  both scripts: the release job fails rather than publishing notes computed from
  a guessed boundary, and the guard stops the cut rather than reading a failed
  query as "no previous tag".

The 2026-12-03 retrofit is the recorded precedent for the merged-range shape:
the automated range for the same release spans
`robne-0.17.20261201-0720-d3d6817..HEAD` and carries exactly the 8 commits of
the skipped tag plus the 18 of the 2026-12-03 release.

## Alternatives Considered

### B — keep the tag boundary, detect or annotate the hole
Cheapest, but a note is only discovered by reading that release, and after an
unpublished tag exists there is no way to un-skip its content without editing a
published release. It leaves the class in place.

### C alone — guard before tagging
Prevents a release from silently spanning a hole, but after the operator repairs
the previous tag the next range would still start at it, so the repair has to
reconstruct the missing release. With A the repair and the automation agree on
one shape.

### Treat a tag with an in-flight publish as a boundary
Keeps the notes narrower and avoids duplicate bullets, at the cost of dropping
those commits if the in-flight run fails — the exact failure mode this ADR is
about, triggered by a race instead of by a completed failure. Rejected on that
asymmetry.

### Derive the boundary from the releases API only in the workflow (no guard)
Fixes the notes but still ships a night whose release history has an unreported
gap. The guard is the loud half; both halves were the issue's recommendation.

## Consequences

- A night whose publish fails is a loud failure on the *next* cut until the hole
  is repaired (re-run that release job, create the release for the tag, or
  delete the tag) — the nightly task does not silently paper over it.
- Release notes can duplicate bullets across two consecutive releases when a cut
  races an in-flight publish; they can never omit commits.
- The scripts depend on `gh` and `GH_TOKEN`/`contents: write`: the guard needs it
  at cut time (the nightly task's environment has an authenticated `gh`), the
  release job already had it.
- `git tag -l` is still the tag inventory; only the *boundary* moved to the
  release history.

## References

- [scripts/robne-release-state.sh](../../scripts/robne-release-state.sh)
- [scripts/robne-release-notes.sh](../../scripts/robne-release-notes.sh)
- [scripts/robne-release-guard.sh](../../scripts/robne-release-guard.sh)
- [.github/workflows/release-robne.yml](../../.github/workflows/release-robne.yml)
- [scripts/robne_release_notes_test.go](../../scripts/robne_release_notes_test.go)
- Issue #910 (the "This release carries" shape), #1098 (darwin cross-compile,
  which removed the 2026-12-02 failure cause but not the class)
