---
title: Four internal documents still carry superseded facts — two ADR links land on the snapshot classifier, the archive repeats a claim its own correction retracts, and configuration.md has a five-plugin hole and a wrong burst fallback (P3)
issue: 1178
labels: bug, documentation, severity/P3, audit
---

## What happens

Four `docs/` pages (internal, not published). Each is read by someone making a change or an operational decision, and each states something the tree contradicts.

**A. Two ADRs cite the wrong `classify.go` — and the link gate cannot see it.**

> `- [internal/plugins/pvc/classify.go](../../librobne/snapshot/classify.go)`
> — `docs/adr/0253-pvc-four-way-classification-healthy-orphaned.md:54`
>
> `- [internal/plugins/quota/classify.go](../../librobne/snapshot/classify.go)`
> — `docs/adr/0252-*.md:48`

Both files were named `classify.go` before a path sweep; the only surviving `classify.go` is `librobne/snapshot/classify.go`, whose single entry point is `ClassifySnapshotInventory` and whose codes are the snapshot set. The decisions these ADRs record live elsewhere: PVC classification (including `PVCRecTypeOrphaned` / `NotifPVCOrphaned=20`) is `librobne/pvc/recommend.go:144-147`, and the quota used-only arithmetic is `librobne/quota/recommend.go` with `librobne/quota/cluster.go:98-163`. The link *resolves*, which is why the exists-only link gate passes while the citation is false (`V21-LEG2-S32-03`, P3). An ADR is supposed to be the durable pointer to its implementation; two now point at unrelated code.

**B. The archive repeats a claim its own correction retracts.**

> `KruizeWaitTime` and `CSV_STREAM_INTERVAL` are declared in `internal/config/config.go` but never referenced in any Go code.
> — `docs/archive/performance-analysis.md:1325`

Two paragraphs earlier the same page carries the inline correction added on 2026-12-08 (`#1060`): *"both are read at head — `CSVStreamInterval` flushes every N rows in `internal/api/utils.go`, and `RecordLimitCSV` is the list-handler cap"*. The page's own preamble says overtaken claims are corrected inline — so §15.14 is the one section the correction policy missed. `internal/api/utils.go:1447` is the live read (`V21-LEG5-MISC-03-S34`, P3).

**C. The internal configuration reference lists 7 of 12 plugins.**

> **Available plugins:** `container`, `namespace`, `node`, `gpu`, `pvc`, `snapshot`, `kruize`
> — `docs/operations/configuration.md:252`

The registry has twelve (`internal/plugins/plugins.go`): the seven above plus `quota`, `cluster-quota`, `vm`, `hcp`, `slo`. An operator building `ROS_ENABLED_PLUGINS` from this page concludes five valid plugins do not exist. The guard that would catch it (`internal/plugins/plugin_docs_test.go:32,46`) reads **only** `docs-site/operations/configuration.md` — the public page was fixed, the internal one was not, and the test cannot see the difference (`V21-LEG5-SVC-B-02`, P3).

**D. The burst fallback is described for the wrong condition.**

> `ROS_API_RATE_LIMIT_BURST` … `30` … When unset or `≤ 0`, it falls back to `RPM / 2` (minimum 1).
> — `docs/operations/configuration.md:382-386`

Only a value at or below zero reaches the `RPM/2` branch (`internal/config/config.go:1136`); **unset** takes the registered default `30` (`config.go:760`). With `RPM=120` and burst unset the prose predicts 60 and the service configures 30 — and the table's own Default cell says 30, so the row contradicts its prose. The default-table guard checks the value cell, not the sentence beside it (`V21-LEG5-SVC-B-03`, P3).

## Why

Same mechanism as the public-docs twin: **the document is a second implementation of a fact the tree owns.** The two pairs are worth naming together:

- `A` and `C` are both *dangling indirection* — a link that resolves to the wrong module, a list that stops at the subset someone happened to know. Both pass every existing gate because the gate checks existence, not correctness.
- `B` and `D` are *the correction that missed a copy* — the same edit landed in one place and not the sibling, which is the repository's most common documentation defect.

Severity P3: no served behaviour changes. `C` is the one with operational consequence — an operator cannot enable a plugin the page omits, and will not know to ask.

## Where

| Finding | Sev | Page | What the tree says |
|---|---|---|---|
| `V21-LEG2-S32-03` | P3 | `docs/adr/0253-…:54`, `docs/adr/0252-…:48` | only `librobne/snapshot/classify.go` matches the filename; both decisions live elsewhere |
| `V21-LEG5-MISC-03-S34` | P3 | `docs/archive/performance-analysis.md:1325` | corrected at `:1257`; live read at `internal/api/utils.go:1447` |
| `V21-LEG5-SVC-B-02` | P3 | `docs/operations/configuration.md:246-257` | 12 registered plugins; the guard reads only the public page |
| `V21-LEG5-SVC-B-03` | P3 | `docs/operations/configuration.md:382-386` | unset → `30` (`config.go:760`); `≤ 0` → `RPM/2` (`:1136`) |

## Acceptance cases

- [ ] `V21-LEG2-S32-03` — both ADR reference bullets point at the module that implements the decision (PVC → `librobne/pvc/`, quota → `librobne/quota/`). If the is-a-link gate is to catch this class, it needs to join the link **label** to the target's exported surface; at minimum, do not leave two ADRs citing a snapshot classifier.
- [ ] `V21-LEG5-MISC-03-S34` — §15.14 carries the same inline correction as §15.1, or is deleted. Check `KruizeWaitTime` separately before repeating the sentence's second half in the correction — the finding covers `CSV_STREAM_INTERVAL` only.
- [ ] `V21-LEG5-SVC-B-02` — the list matches the registry exactly, and `plugin_docs_test.go` scans **both** configuration pages (derive the list; a literal will drift again).
- [ ] `V21-LEG5-SVC-B-03` — the prose separates "unset" (default 30) from "≤ 0" (`RPM/2`), and matches the Default cell.

## How to prove closure

```bash
go test ./internal/plugins/... ./internal/config/... -count=1
make docs-lint docs-drift
```

`SVC-B-02` is the one that needs a guard change, not just a page edit: extend `plugin_docs_test.go` to both pages, and make the assertion compare against the registry rather than a literal. Without that, the internal page drifts again the next time a plugin is added — which is exactly how it got here.

## Cost

`Cost: none at runtime`. `S32-03` and `MISC-03-S34` are prose and links; `SVC-B-03` is a sentence. `SVC-B-02` extends a test that walks a directory — one more file read per run, in a test.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 2 (*a guard that cannot fail*) and the docs-truth cluster.
- Records: `docs/audit/v21/findings/leg2/S32.jsonl`, `leg5/misc.jsonl`, `leg5/svc-b.jsonl`.
- Predecessors to cite, not reopen: `#1060` (the correction §15.14 missed), `#1050` (the env-name guard pattern this extends to the manifest), `#1154` (term-block generation).
- Siblings: **#1165** (the first docs-truth pass, same ADR family) and the public-docs twin filed alongside it.
