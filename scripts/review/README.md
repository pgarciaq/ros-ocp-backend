# Review tooling (#995 V20, #1159 V21)

Mechanical substrate for the adversarial review campaigns. The plans are
`docs/plans/v20-full-delta-review.md` and
`docs/plans/v21-phase17-polish-review.md`; the trackers are #995 and #1159.

V20 reviews the branch (`9632aa16..1a5a9e4e` in ros-ocp-backend). V21 reviews
the **delta since V20**, plus every V20 finding's fix. Both campaigns share this
tooling; `--campaign` selects the pins and manifest, and **V20 stays the
default** so V20's artifacts, tests and report appendix keep resolving against
the ranges they were written for.

The point of this directory is that **"which files are in slice S09"** and
**"is this finding well formed"** have exactly one answer, shared by the
reviewer, the diff emitter and the gate. Without it, 40+ slices produced by
three models yield 40+ formats and the synthesis degrades into arbitration.

## Commands

```bash
python3 scripts/review/slices.py list        # slice ids, file and line counts
python3 scripts/review/slices.py coverage    # gate: every changed file resolves
python3 scripts/review/slices.py files S09   # changed paths in one slice
scripts/review/slice-diff.sh S09             # the pinned diff for one slice

# V21: same subcommands, the delta range and slices-v21.tsv
python3 scripts/review/slices.py coverage --campaign v21   # exit 0, no UNMAPPED
scripts/review/slice-diff.sh S39 v21
python3 scripts/review/v20_fix_register.py \
  --out docs/audit/v21/fix-register.json --md docs/audit/v21/fix-register.md

python3 scripts/review/validate-findings.py docs/audit/v20/findings
python3 scripts/review/merge-findings.py docs/audit/v20/findings --out docs/audit/v20/merge.md
python3 scripts/review/coverage.py          # gate: every merged claim is recorded in an issue or comment

go test ./scripts/ -run 'TestValidateFindings|TestMergeFindings|TestSlices|TestSlicesCoverage|TestSliceDiff|TestReportAppendix|TestFixRegister'
```

## Pinned revisions

Ranges live in `slices.py:PINS`, not in a branch name. Two legs reviewing "S13"
therefore review the same bytes even if the checkout moves.

| Campaign | Repository | Base | Head |
|---|---|---|---|
| v20 (default) | ros-ocp-backend | `9632aa16` | `1a5a9e4e` |
| v20 (default) | koku-ui | `2b167201` | `a909df3f3` |
| v21 | ros-ocp-backend | `1a5a9e4e` | `4b9ef1f2` |
| v21 | koku-ui | `a909df3f` | `f1efa6d0` |

`vendor/` and lock files are excluded in one place (`slices.py:EXCLUDED`) so a
leg cannot invent its own exclusion.

## Slice manifest

`slices.tsv` / `slices-v21.tsv` are **ordered** rule lists — first match wins, so
specific rules must precede general ones. Coverage is complete: every changed
file in both campaigns' pinned ranges resolves to exactly one slice, and
`coverage` fails on anything that does not.

V21 keeps V20's slice ids (S13 is `internal/model` in both) so results are
comparable slice by slice, and adds the paths V20's manifest left unmapped in
the delta. A campaign may also declare `out_of_scope` slices: those still
resolve (the gate stays complete) but are not dispatched. See
`docs/audit/v21/coverage.md` for V21's 43 in-scope / 4 out split.

## Fix register

`v20_fix_register.py` answers "which commit fixed this V20 finding?" for all 89
issues. It reads **closing comments as well as commit messages**, because only
75 of the 89 are named by a commit in the V21 range. A sha quoted in a thread is
recorded as a `cited-candidate`, never counted as a fix: threads also cite the
reviewed head, the commit that introduced the defect, and the tracker's commit.
`disposition` is written by the reviewer, never inferred.

## Findings record

One JSON object per line; the schema is enforced by `validate-findings.py`,
which also checks that:

* the file exists at the pinned head, and `line_end` is inside it
* the file actually belongs to the declared slice (a finding cannot claim S09
  while naming a file that lives in S27)
* `verification: "reproduced"` carries a runnable reproduction — `"n/a"` and
  friends are rejected, and doc-only evidence cannot be called reproduced
* `verification: "refuted"` names the finding it supersedes
* the claim states a condition and an observable wrong outcome, and the
  mechanism explains why the code produces it

A refutation is the same record shape with `"verification": "refuted"` and
`"supersedes": "<finding id>"`, so one schema covers candidates and refutations.

## Merge

`merge-findings.py` groups claims by `(same file, line ±5, claim-token
Jaccard ≥ 0.30)` or `(same file, Jaccard ≥ 0.65)` and emits three buckets:
found by 2+ legs, contested, found once. Dedupe is by claim, never by vote.

## Report appendix

Every earlier adversarial review in `docs/audit/` listed its findings inside the
document. V20's 250 findings are filed across 89 issues, so instead of a second
hand-kept table `report_appendix.py` projects two appendices from the artifacts
that are already generated and already gated — `merge.md` (§3) supplies the claim
text and locations, `coverage.md` (§1, §2) supplies the issue rows and mapping:

* **Appendix A** — one row per issue, with the ids it fixes
* **Appendix B** — one row per claim, with its `file:line` and the adjudicated
  text, so an id from Appendix A resolves inside the report

```bash
python3 scripts/review/report_appendix.py          # gate: the block matches the artifacts
python3 scripts/review/report_appendix.py --write  # regenerate the block in place
```

The block is delimited by `<!-- report-appendix:begin -->` / `:end` and is not
edited by hand. The gate fails on a claim dropped from the report, an edited row
or claim sentence, a report without the block, a `merge.md` row `coverage.md`
never mapped, and a claim that moves from one issue to another.

## Two deviations from the approved plan

Recorded here and in the tracker, not silently applied:

1. **S38 exists.** Build, CI and tooling files changed in the range and the
   plan's slices did not cover them. S38 covers `cmd/compare`, `cmd/newplugin`,
   `cmd/bench` and the root command files; S37 keeps build/CI/docs tooling.
2. **koku-ui needed 8 slices, not 5.** `apps/koku-ui-ros/src` alone is 38,708
   changed lines, so the optimizations surface split into tables (K2),
   breakdowns (K3) and quality/settings (K4), with the remaining src tree (K5).

## Incidental finding recorded at setup

Three files at the koku-ui repository root have Python source as their
*filename* (they start with `".join(`), apparently written by a script whose
quoting broke. They are committed in the pinned range and are claimed by K8 so
they are not lost. Not filed separately yet — it is P3 hygiene, and this
campaign files findings only after verification.
