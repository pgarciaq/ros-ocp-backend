# V21 observations — seen by a leg, filed by none

**Last verified:** 2026-12-09. Campaign #1159.

Mechanisms a leg verified and recorded in its read log but did **not** file,
because the defect sat outside that leg's slice or an adjacent mechanism in the
same file already carries a finding. Listed so the fix track can weigh them;
they are **not** counted in the findings totals, and nothing here is a claim
that has been adjudicated.

| Where | Mechanism | Seen by | Why it is not a filed record |
|---|---|---|---|
| `internal/docsgen/apply.go:390` | The page write is a truncating `os.WriteFile` with no temp-file-and-rename, inside the per-page loop, and the loop returns on the first error — a failure mid-run leaves the docs tree half-rewritten with one page truncated. Combined with `V21-LEG1-S39-02` (one `applyBlock` shape is not idempotent), a plain re-run does not necessarily heal it. | leg 1 (S39 — filed five P3s in this file, none of them this) and leg 4 (S38 — read `internal/docsgen` as runtime context, recorded it as an observation) | S39 owns the file, so leg 4 could not file there under the cross-slice rule; leg 1 had already filed the adjacent idempotency finding and did not read the write path as a separate defect. |

**Why this is recorded rather than dropped.** Two legs with different lenses
touched this function and the record fell between them. The honest handling is
to say so, with the line and the pairing, instead of either inflating leg 4's
findings with a file it did not own or silently losing the observation.

## A relation the merger cannot see

`V21-LEG5-ENGINE-05-S09` (P3) and `V21-LEG1-S09-01` (P2) describe **two write
paths onto one digest key**: leg 5 says the hourly headroom writer can still
replace a daily sleep advisory; leg 1 says the new `WHERE verdict =
EXCLUDED.verdict` guard silences the sleep rule permanently when
`window_h = 24 × sleep_window_days`. The fix for one is the mechanism for the
other.

Both are filed, so this is not an observation — it is a **batching instruction**
for the report: they must be presented as one mechanism with two directions,
never as two independent rows, and any repair that changes one guard re-opens
the other. `merge-findings.py` groups only on same-file-within-5-lines, so it
will list them separately; the report must not.
