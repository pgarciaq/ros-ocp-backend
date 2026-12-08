---
name: cut-robne-cli-release
description: Cut, verify, or inspect a robne CLI release. Use when asked to cut a release, when a nightly release run fires, or when a robne release tag did not publish. Runs the preflight, acts on its verdict, verifies the published release.
---

# Cut a robne CLI release

The scripts own the rules. This skill owns the order, the reading of verdicts,
and what an unattended run may not do. Never restate a rule here — if a step
below needs a fact, a command produces it.

## Procedure

1. Run `make robne-release-preflight`. It prints exactly one verdict line and
   its exit code is the verdict.
2. Act on the verdict:
   - **0** — the line reads `cut: <tag>`. Run `make robne-release`, which
     guards, tags, and pushes the tag. Only the tag is pushed.
   - **10** — the line reads `skip: <reason>`. Nothing is wrong. Report the
     reason and the tag it names, then stop.
   - **2** — the line reads `stop: <reason>`. Something needs a human. Report
     the reason verbatim and stop. Do not work around it.
3. On `cut`, run `make robne-release-verify TAG=<tag>` with the tag from step 1.
   It waits for the publish run, then checks the release object and its assets.
   On `verified: <tag> …` report success. On `stop: …` report the reason.
4. Report: the verdict, the tag, the run URL, and the release URL.

## Unattended runs

A scheduled run has no human to ask. It may only push the release tag.

- Never commit, stage, stash, clean, reset, or check out anything.
- Never push a branch, force anything, or retry a failed push.
- Never delete or re-tag a release, and never edit a published release.
- Never run `make robne-release` unless step 1 printed `cut:`.
- On `stop:`, end the run with the reason. On `skip:`, end quietly.
- Never report success from the tag alone — a pushed tag is not a published
  release. Success is step 3's `verified:` line.

## Doubt

`make robne-release-verify` is safe to re-run and safe to run late: it reads
GitHub, pushes nothing. When a tag is in doubt, run it before anything else.

The mechanics live in `scripts/robne-release-check.sh`,
`scripts/robne-release-verify.sh`, `scripts/robne-release-version.sh`,
`scripts/robne-release-guard.sh`, and the `release-robne.yml` workflow. Read
them rather than asking this file what a rule is.
