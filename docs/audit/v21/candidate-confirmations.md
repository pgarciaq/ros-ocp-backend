# V20 fix register — candidate confirmations

**Last verified:** 2026-12-09. Companion to `fix-register.md`.

The register lists 9 findings with status `cited-candidate`: no commit message
names the issue, so the shas quoted in its thread are *offered*, never counted.
This file records the coordinator's attribution check for each — **which commit
is the fix** — so leg 5 opens with a located fix rather than a search.

Attribution is not a disposition. Leg 5 still decides complete / partial /
bypassed / reverted by reading the code; this file only says where to read.

| Finding | Fix commit | Repo | Evidence | The evidence |
|---|---|---|---|---|
| #1018 | `f9cafc97` | backend | **file overlap** | touches `internal/engine/savings_recalculate.go` and `librobne/pgrec/quota.go` — both files the finding names; subject "store and price freed CPU in millicore" is the finding's mechanism |
| #1035 | `9eec087a` | koku-ui | **file overlap** | touches `…/optimizationsOcpBreakdown/optimizationsOcpBreakdown.tsx`, the file the finding names |
| #1036 | `9eec087a` | koku-ui | **file overlap (basename)** | touches `optimizationsProjectsDataTable.tsx` + its test; the finding's claim is about that table's OCP column |
| #1037 | `860d747b` | koku-ui | **subject** | "render an error state on failed detail" is the finding, stated as the fix; 19 files including the detail pages |
| #1038 | `c8e921ed` | koku-ui | **subject** | "stop locked terms from failing every save, keep stored min_data_days" names both halves of #1038 |
| #1040 | `c8e921ed` | koku-ui | **subject** | same commit keeps `min_data_days`, which is #1040's whole claim |
| #1041 | `9eec087a` | koku-ui | **file overlap** | touches `routes/utils/filter.ts` + `filter.test.ts` — the `'*'` filter path |
| #1045 | `9eec087a` | koku-ui | **subject** | "PVC back link" is #1045's claim; `nodeBreakdown.tsx` is in the commit |
| #1061 | `3484828d` | backend | **file overlap (basename)** | "make the contract, keyset and cache tests fail" — the finding is the mutation-surviving test set; `582d7ae6`/`137ce946` are sibling waves |

Rejected candidates: `29334d9c` (cited for #1018) touches no file the finding
names — it is "keep the native answer when the legacy fallback…", a different
finding. It stays in the register as a candidate, not as the fix.

## What this changes

The register's honest count was 79 located + 9 offered. After this check the
input to leg 5 is **88 located + 1 duplicate** (#1034 → #1087, fixed by
`7f2bee59`), with zero findings whose fix is still unknown.

The distinction that stays in force: a *subject* match means the commit
announces the finding; a *file overlap* means it edits the code the finding
names. Neither proves the mechanism is closed — that is leg 5's read.
