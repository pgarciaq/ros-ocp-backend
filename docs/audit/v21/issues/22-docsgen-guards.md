---
title: The docsgen guards only see blocks someone registered — unregistered markers are never opened, one pass is not idempotent, two plugins are missing from the page map, feature-page tables sit outside every scan, and CONTRIBUTING lists six fewer families than the generator rewrites (P3)
issue: 1181
labels: bug, correctness, severity/P3, audit
---

## What happens

`cmd/docsgen` rewrites marker-delimited regions of `docs-site/` and `docs/`, and `scripts/check-generated-docs.sh` gates the result in CI. Five of its six guards cannot fail for the reason they name, and the operator-facing description of the same mechanism is out of date.

**A. A page carrying a marker nobody registered is never opened.**

`Generate` builds `paths` **from `blockRegistry`** and calls `os.ReadFile` only inside that loop (`internal/docsgen/apply.go:345-368`). A page with a `<!-- docsgen:begin … -->` marker whose slug is not in the registry is never read, so `checkMarkers` never runs on it — contradicting the registry comment that an unlisted marker fails generation. `cmd/docsgen -check`, the byte-compare test and the workflow all stay green while that block drifts (`V21-LEG1-S39-01`, P3, with a reproduction).

**B. `applyBlock` picks inline vs block form from the current content.**

`between := text[start:stop]`, then `if !strings.Contains(between, "\n")` chooses the inline form (`apply.go:430-435`). The decision is made from what is *there*, not from the rendered output's shape: one pass on a newline-free region holding a multi-line table writes the inline form, and the second pass rewrites it to block form. `-check` therefore reports the just-regenerated page stale (`V21-LEG1-S39-02`, P3, probe at `/tmp/opencode/v21-leg1-s39-idempotency`).

**C. The page map hardcodes 9 of the 11 plugins.**

`TestPluginPageTermRowsMatchRegistry`'s `pages` literal (`docsgen_test.go:287-297`) omits `quota` and `cluster-quota` — the only two pages that in fact carry no `| TermProvider |` row. The test's stated purpose is that every plugin page carries the row; the two that violate it are the two it does not look at (`V21-LEG1-S39-03`, P3).

**D. Feature-page notification tables are outside every scan.**

`TestPluginReferenceCodeTablesAreGenerated` reads only `docs-site/plugin-reference` and only pages mentioning `filter[plugin]` (`docsgen_test.go:243-272`). The VM page's 35-row notification table, and the quota and idle tables on feature pages, are copies of the catalog that no guard covers — a `Definitions` severity change drifts them silently. Currently in sync, so this one is latent (`V21-LEG1-S39-04`, P3).

**E. The overlay `area` is never validated against the plugin set.**

`LoadCatalog` takes `area` from the overlay unconditionally (`docsgen.go:137-141`; `areaFor(plugins)` only when empty), and `validateGuidance` never compares it to `pluginsOf`. The one field naming the emitting surface can contradict the code set with no failure (`V21-LEG1-S39-05`, P3).

**F. `CONTRIBUTING.md` names five of the block families the generator rewrites.**

`CONTRIBUTING.md:1173-1178` lists "the notification-code catalog and per-plugin tables, the by-feature code sentences, the plugin trait matrix and the ADR count". It omits the six **term-block** families `render.go:229-300` actually rewrites — 60 `term:` markers plus 7 `term-windows` markers and the rest, across 8 pages. An author following the page hand-edits a generated block and loses the edit at the next `make docs-generate` (`V21-LEG2-S33-01`, P3). `docs-site/contributing.md` is derived from this file, so the omission publishes too.

## Why

Review mechanism 2: **a guard that cannot fail.** Every one of these guards asks "is what I looked at consistent?" and never "did I look at all of it?" — the registry-driven file list, the literal page map, the single-directory scan, and the unvalidated overlay field are four forms of the same omission.

P3 because the generated pages are currently in sync: nothing served is wrong. The cost is a future edit that silently escapes both the generator and its gate — and the gate's whole value is that authors trust it.

This is the docsgen third of the guard sweep; #1175 was split on 2026-12-09.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S39-01` | P3 | `internal/docsgen/apply.go:345-368` | paths come from the registry; an unregistered marker is never read |
| `V21-LEG1-S39-02` | P3 | `internal/docsgen/apply.go:430-435` | inline/block chosen from current content, not rendered shape |
| `V21-LEG1-S39-03` | P3 | `internal/docsgen/docsgen_test.go:287-297` | page map omits `quota` and `cluster-quota` |
| `V21-LEG1-S39-04` | P3 | `internal/docsgen/docsgen_test.go:243-272` | feature-page code tables outside every scan |
| `V21-LEG1-S39-05` | P3 | `internal/docsgen/docsgen.go:137-141` | overlay `area` never compared to `pluginsOf` |
| `V21-LEG2-S33-01` | P3 | `CONTRIBUTING.md:1173-1178` | generated-block list omits the term families |

## Acceptance cases

- [ ] `V21-LEG1-S39-01` — a page carrying a `docsgen:begin` marker with an unregistered slug fails `-check`, naming the page and slug. (The registry comment already promises this; make the code true or delete the comment.)
- [ ] `V21-LEG1-S39-02` — two `applyBlock` passes over the same page are byte-identical, including a region that starts newline-free and renders multi-line.
- [ ] `V21-LEG1-S39-03` — `quota.md` and `cluster-quota.md` are in the map and fail until they carry the row (or the guard derives its page list from the registry).
- [ ] `V21-LEG1-S39-04` — a `Definitions` severity change fails a feature-page check, or those tables become generated. The second is the durable fix; the first is the minimum.
- [ ] `V21-LEG1-S39-05` — an `area` naming a plugin outside `pluginsOf` fails `-check`.
- [ ] `V21-LEG2-S33-01` — the list matches what `render.go` registers (derive it from the registry, or generate the paragraph). Remember the page is derived: edit `CONTRIBUTING.md` and run `make docs-generate`.

## How to prove closure

```bash
go test ./internal/docsgen/... -count=1
make docs-generate docs-check-generated
make docs-check-generated   # twice: the second run proves idempotency (S39-02)
```

`docs-check-generated` is not part of `docs-lint`/`docs-drift`; it is the only gate that catches a stale derived page, and `S33-01` is exactly that class. Run it after touching `CONTRIBUTING.md`.

Every case is a mutation check: introduce the defect and confirm the failure message names it (`docs/agents/adversarial-fixtures.md`). For `S39-01`, a green `-check` on a page the run never read is the defect — assert the read count, not just the exit status.

## Cost

`Cost: none at runtime`. All changes are in `internal/docsgen`, one test file and one Markdown paragraph.

Authoring cost: deriving the page list from the registry makes the suite fail when a plugin is added, which is the point but appears in unrelated PRs. Generating the `CONTRIBUTING` paragraph removes a hand-written sentence from a page that is already derived — say so in the commit.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 2 (*a guard that cannot fail*).
- Records: `docs/audit/v21/findings/leg1/S39.jsonl`; `leg2/S33.jsonl`.
- Predecessors to cite, not reopen: `#1116` and `#1154` (the generated-block work this extends), `#872` (the `docs-check-generated` gate that was added because a derived page went stale).
- Split from: **#1175** (2026-12-09); siblings are the `internal/api` docs guards, the engine guards and the migration/CI guardrails.
