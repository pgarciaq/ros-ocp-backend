---
title: Split into four issues — acknowledged work lost, dashboard thresholds, pre-normalisation batch, money splitter (P2)
issue: 1176
labels: bug, correctness, severity/P2, audit
---

## Split

Per the owner's instruction on 2026-12-09, this issue was **split into four** so each repair travels with the decision it needs.

| Replacement | Records | Scope |
|---|---|---|
| **#1183** | 3 | `internal/services` — HCP tripwire on the fallback path, manifest retry durability, Sources/Kruize replay |
| **#1184** | 1 | both success-ratio panels: red must be the lower band, not the top interval |
| **#1185** | 1 | the pre-normalisation script's `ctid` batch across partitions |
| **#1186** | 1 | `SplitDollarsAndCents` accepting a signed fraction |

All six records moved. Each is claimed exactly once, under the same id, by one of the four replacements — nothing was dropped or re-worded, and the acceptance cases travelled with their record.

Two of these are single-record issues on purpose: `#1184` and `#1185` each carry a decision (which colour is "bad"; one scan or one per partition) that a grouped issue would have left implicit.

This body was narrowed under the split exception in `AGENTS.md`. The full body **as filed** is preserved unchanged at commit `f506e1c1`:

```bash
git -C ~/dev/koku/ros-ocp-backend show f506e1c1:docs/audit/v21/issues/17-operations-observability.md
```

The split comment on this issue records the reason; the four replacements carry the work.
