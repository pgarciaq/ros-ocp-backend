# V21 coverage gate — slices, scope and the fix register

**Last verified:** 2026-12-09 (commands below re-run and their output pasted).
Campaign tracker: #1159. Plan: `docs/plans/v21-phase17-polish-review.md`.

This file records the two mechanical gates Task 0 owes the campaign: every
changed file resolves to exactly one slice, and every V20 finding has a located
fix (or a recorded reason there is none). Neither is asserted from memory; both
are the output of a command in §4.

## 1. Pinned ranges

| Repository | Base | Head | Changed files (excl. `vendor/`, lock files, PDFs) |
|---|---|---|---|
| ros-ocp-backend | `1a5a9e4e8268934c87b91058e48f751906e1c39e` | `4b9ef1f2` | 880 |
| koku-ui | `a909df3f3540226393744f5cc4730efe40f2c387` | `f1efa6d0` | 195 |

Total **1,075** changed files. Exclusions live in one place
(`scripts/review/slices.py:EXCLUDED`) so a leg cannot invent its own.

## 2. The gate

`python3 scripts/review/slices.py coverage --campaign v21` exits **0** with
**47 slices mapped and 0 unmapped**.

V20's manifest left **7** paths in this range unmapped; the V21 manifest claims
them before V20's rules (first match wins):

| Path | Slice | Why a new rule rather than a catch-all |
|---|---|---|
| `internal/docsgen/{apply,docsgen,docsgen_test,render}.go` | **S39** (new) | Go code that enforces the docs contracts — a deep read, not tooling config |
| `internal/plugintest/register.go` | **S39** (new) | test scaffolding for the plugin set |
| `.opencode/skills/cut-robne-cli-release/SKILL.md` | S37 | shared tooling/config |
| apps/koku-ui-ros/`fed-modules.manifest.js` | K8 | module-exposure config, beside `fec.modules.js`/`fec.config.js` |

**Scope: 43 slices in scope, 4 mapped but not dispatched** (884 files /
65,825 added lines in scope; 191 files / 12,985 lines out).

Out of scope, with the reason recorded in `slices.py:CAMPAIGNS["v21"]`:

| Slice | Content | Reason |
|---|---|---|
| S34 | `docs/plans`, `docs/superpowers`, `docs/archive` | T3 internal prose — drift only |
| S35 | `docs/audit`, `docs/operations`, `docs/performance`, … | T3 internal prose — drift only (it is V20's own output) |
| S36 | `dashboards/*` | T3 — drift only |
| K7 | koku-ui hccm shell / onprem / libs | not ROS-consumed; read only where a K7 path serves ROS (plan §2.1) |

**Correction to the plan's §5 arithmetic.** The plan said "reuse V20's 41-slice
map (S01–S36, K1–K5)" and scoped "38 slices". The manifest on disk is larger
than V20's *plan text* described: it gained S37 (shared config/CI), S38
(`cmd/compare`, `cmd/newplugin`, `cmd/bench`) and K6–K8 during V20's own
remediation. Applying the same decision — code and contracts in, T3 prose out —
gives **43**, not 38. The five extra slices are code, not prose; dropping them
to preserve the number would have excluded the CLI tooling and the ROS module
exposure config from a review whose subject is our code.

## 3. Fix register — all 89 V20 findings located

`docs/audit/v21/fix-register.json` (machine) and `fix-register.md` (table).
Built from each issue's **closing comments as well as** commit messages, because
`git log` alone finds only the fixes whose commit names the issue.

| Status | Count | Meaning |
|---|---|---|
| `delta-fix` | 79 | a commit names the issue and is inside the V21 range — leg 5 reads it directly |
| `cited-candidate` | 9 | no commit names the issue; shas quoted in its thread are listed for **confirmation**, never counted |
| `duplicate` | 1 | closed as a duplicate; the successor issue carries the fix (#1034 → #1087) |
| `no-fix-found` | 0 | nothing located — acceptable only if the close comment says why |
| `unresolved-sha` | 0 | a quoted sha that does not resolve in either repository |
| `pre-delta-fix` | 0 | fixed before V20's head; verified at the branch head, not in the delta |

The `disposition` column (complete / partial / bypassed / reverted /
no-fix-found) is **written by leg 5**; the register never infers it.

### Three defects the register had, and how each was caught

| Defect | Symptom | Caught by |
|---|---|---|
| Searched only the backend | the 12 koku-ui findings all read `no-fix-found` | reading the distribution, not the total |
| Treated a cited sha as a fix | #996 attributed a commit that names **#995** (the tracker); 109 of 217 attributions were inferred | reading the subjects of the cited-only rows |
| Reported a duplicate as unfixed | #1034 read `no-fix-found` | reading its close comment: "duplicate of #1087" |

Each is now a regression test that fails for the named mechanism
(`TestFixRegister_SearchesTheIssuesOwnRepository`,
`TestFixRegister_IgnoresACommitThatNamesAnotherIssue`,
`TestFixRegister_ReportsDuplicateSuccessor`,
`TestFixRegister_DoesNotTreatARangeReferenceAsAFix`).

The 9 `cited-candidate` rows were spot-checked: `9eec087a5` fixes #1035/#1036/
#1041/#1045, `c8e921ed9` fixes #1038/#1040. They are offered to leg 5 as
candidates, not as facts.

## 4. Reproduce

```bash
python3 scripts/review/slices.py coverage --campaign v21      # exit 0, no UNMAPPED
python3 scripts/review/slices.py list --campaign v21          # 43 in-scope / 4 out
scripts/review/slice-diff.sh S39 v21 | head                   # the S39 diff
python3 scripts/review/v20_fix_register.py \
  --out docs/audit/v21/fix-register.json --md docs/audit/v21/fix-register.md
go test ./scripts/ -run 'TestSlicesCoverageV21|TestSlicesV21|TestFixRegister|TestValidateFindingsV21'
```

Mutation checks run before this file was written (each restored afterwards):
dropping the S39 rules → `coverage` exits 1 naming the five files; ignoring
shas quoted in comments → `TestFixRegister_FindsFixQuotedInComment` fails with
`no-fix-found`; accepting only issue-naming shas → the koku-ui test fails;
hardcoding the V20 prefix → `TestValidateFindingsV21_RejectsV20Prefix` fails.

## 5. Per-slice inventory

| Slice | Repo | Files | Added lines | Scope |
|---|---|---|---|---|
| K1 | koku-ui | 9 | 211 | in-scope |
| K2 | koku-ui | 47 | 1237 | in-scope |
| K3 | koku-ui | 33 | 1195 | in-scope |
| K4 | koku-ui | 13 | 1458 | in-scope |
| K5 | koku-ui | 32 | 1170 | in-scope |
| K6 | koku-ui | 7 | 1793 | in-scope |
| K7 | koku-ui | 42 | 1088 | out-of-scope |
| K8 | koku-ui | 12 | 648 | in-scope |
| S01 | ros-ocp-backend | 39 | 2234 | in-scope |
| S02 | ros-ocp-backend | 14 | 908 | in-scope |
| S03 | ros-ocp-backend | 13 | 541 | in-scope |
| S04 | ros-ocp-backend | 9 | 4196 | in-scope |
| S05 | ros-ocp-backend | 32 | 4523 | in-scope |
| S06 | ros-ocp-backend | 22 | 1232 | in-scope |
| S07 | ros-ocp-backend | 20 | 1935 | in-scope |
| S08 | ros-ocp-backend | 16 | 506 | in-scope |
| S09 | ros-ocp-backend | 13 | 928 | in-scope |
| S10 | ros-ocp-backend | 29 | 2023 | in-scope |
| S11 | ros-ocp-backend | 34 | 3411 | in-scope |
| S12 | ros-ocp-backend | 2 | 217 | in-scope |
| S13 | ros-ocp-backend | 21 | 816 | in-scope |
| S14 | ros-ocp-backend | 23 | 2793 | in-scope |
| S15 | ros-ocp-backend | 6 | 224 | in-scope |
| S16 | ros-ocp-backend | 13 | 617 | in-scope |
| S17 | ros-ocp-backend | 15 | 1048 | in-scope |
| S18 | ros-ocp-backend | 16 | 1157 | in-scope |
| S19 | ros-ocp-backend | 10 | 483 | in-scope |
| S20 | ros-ocp-backend | 12 | 1161 | in-scope |
| S21 | ros-ocp-backend | 14 | 251 | in-scope |
| S22 | ros-ocp-backend | 31 | 527 | in-scope |
| S23 | ros-ocp-backend | 24 | 741 | in-scope |
| S24 | ros-ocp-backend | 7 | 467 | in-scope |
| S25 | ros-ocp-backend | 11 | 409 | in-scope |
| S26 | ros-ocp-backend | 14 | 1007 | in-scope |
| S27 | ros-ocp-backend | 16 | 1065 | in-scope |
| S28 | ros-ocp-backend | 15 | 1422 | in-scope |
| S29 | ros-ocp-backend | 1 | 8975 | in-scope |
| S30 | ros-ocp-backend | 33 | 810 | in-scope |
| S31 | ros-ocp-backend | 29 | 690 | in-scope |
| S32 | ros-ocp-backend | 118 | 375 | in-scope |
| S33 | ros-ocp-backend | 4 | 3308 | in-scope |
| S34 | ros-ocp-backend | 10 | 505 | out-of-scope |
| S35 | ros-ocp-backend | 138 | 11327 | out-of-scope |
| S36 | ros-ocp-backend | 1 | 65 | out-of-scope |
| S37 | ros-ocp-backend | 40 | 4443 | in-scope |
| S38 | ros-ocp-backend | 10 | 1108 | in-scope |
| S39 | ros-ocp-backend | 5 | 1562 | in-scope |
