---
title: Namespace fallback answers 406 for CSV, re-serves page 1 for a finished cursor, and returns projection siblings the request excluded (P2)
issue: 1169
labels: bug, correctness, severity/P2, audit
---

## What happens

`GET /recommendations/openshift/namespaces` serves two populations: native rows and legacy Kruize rows. When the native query returns zero rows, the handler falls back to the legacy list. The gate that decides whether fallback is legitimate inspects **`rule.Filters` only** — never `rule.Params` — so three request shapes that the native path honours are silently re-dispatched to a handler that cannot.

**1. `format=csv` on an empty page → 406.** For an org whose rows live only in the legacy tables (or a filter-honoured request with no native match), the fallback reaches `GetNamespaceRecommendationSetList`, whose CSV branch is a `TODO` returning `406 "CSV format is not supported"` (`internal/api/handlers.go:215-224`). The same URL returns `200` with a CSV header for a populated org (`V21-LEG1-S07-01`).

**2. `after=<cursor>` past the native end → page 1 again.** `applyNamespaceListCursor` mutates the options on the native path and is skipped by the fallback. `listoptions.ListAPIOptions` reads only limit, offset, format and order_by — it has **no `after` reader** — so the legacy query starts at offset 0 and returns the organization's first page as `200`. A client walking pages duplicates data (`V21-LEG1-S07-02`).

**3. `short`/`cost` projection → excluded siblings returned.** The gate treats the pair as honoured because the legacy query pins the page keys to it, but the second fetch loads **every sibling** for those keys with no projection predicate and synthesises the response from the whole set. Performance and longer-term blocks the caller excluded come back in the body (`V21-LEG5-API-A-06`).

A fourth, in the same fallback family: an out-of-range or non-numeric `?days` on the hourly routes is silently replaced by the default window and answered `200`, while an out-of-enum `?term` on the same route is a `400`. `openapi.json` declares `days` as integer 1–90 (`V21-LEG1-S07-03`, P3).

## Why

The fallback gate was written as "is this a filter the legacy path understands?", and `format` and `after` are not filters — they are transport. Because the gate is a filter allowlist, every non-filter parameter passes by default, and the legacy handler then re-derives its own options from a different reader. The two paths disagree about what a request *is* before they disagree about what to return.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S07-01` | P2 | `internal/api/namespace_fallback.go:65` | gate reads `rule.Filters`, not `rule.Params`; CSV reaches a `TODO` 406 |
| `V21-LEG1-S07-02` | P2 | `internal/api/namespace_fallback.go:65` | cursor is a param; legacy path has no `after` reader and restarts at offset 0 |
| `V21-LEG5-API-A-06` | P2 | `internal/model/namespace_recommendation_set.go:159` | sibling fetch has no projection predicate |
| `V21-LEG1-S07-03` | P3 | `internal/api/hourly_window.go:143` | invalid `days` treated as "not requested" (200), unlike `?term` (400) |

## Acceptance cases

- [ ] `V21-LEG1-S07-01` — CSV on an org with zero native rows returns `200` and a header row, identical to the populated-org response shape.
- [ ] `V21-LEG1-S07-02` — `after=<end-of-set cursor>` returns an **empty page**, not the first page; walking to exhaustion terminates.
- [ ] `V21-LEG5-API-A-06` — a `short`/`cost` request over fallback data contains no performance or longer-term blocks.
- [ ] `V21-LEG1-S07-03` — `?days=0`, `?days=abc` and `?days=500` answer `400`, matching the `?term` behaviour on the same route and the `openapi.json` bounds.

## How to prove closure

```bash
go test ./internal/api/... ./internal/model/... -count=1 -run 'Namespace|Fallback|Hourly'
make test-short
```

Each case needs a **zero-native-row fixture** — the existing tests exercise populated orgs, which is why none of these fired. Build the fixture from the legacy tables only, then request the three shapes. For the cursor case, assert the second page is empty *and* that the first page is byte-identical on a repeat call (a non-empty second page is the bug).

## Cost

`Cost: none at runtime` — the gate adds parameter checks that already exist in the option struct; the cursor case removes a redundant full-page query. The 400 on invalid `days` rejects work earlier than today.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 6 (the served contract drifts from the handler).
- Records: `docs/audit/v21/findings/leg1/S07.jsonl`, `docs/audit/v21/findings/leg5/api-a.jsonl`.
- The fallback exists for the Kruize→robne migration window; its legacy twin is scheduled for retirement, so this issue is scoped to making the fallback *honest* while it lives, not to adding features to it.
