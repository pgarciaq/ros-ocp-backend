---
title: SplitDollarsAndCents still accepts a sign in the fraction — "12.+5" returns ($12, 5) and renders $12.05 (P3)
issue: 1186
labels: bug, correctness, severity/P3, audit
---

## What happens

`SplitDollarsAndCents` normalises the fraction to two digits and then parses it with `ParseInt`, which accepts a leading sign:

```
"12.+5"  →  fraction "+5"  →  len 2, no padding  →  ParseInt("+5") = 5  →  (12, 5)  →  "$12.05"
```

(`internal/money/format.go:140-155`.) The rendered value differs from anything an operator typed, and the caller has no way to tell it was invented: `err` is `nil`.

`#1079` closed the tenfold one-digit error and the ignored-`ParseInt` path. The signed fraction slipped through the same length checks, because `"+5"` passes `len(fraction) <= 2` and the padding branch never runs (`V21-LEG5-MISC-05-S28`, P3, with a one-file probe reproduction).

## Why

Mechanism 9 in its smallest form: the guard (length, then parse) checks two properties that a sign defeats while satisfying both. The consequence is a displayed dollar amount that no input produces — P3 only because the input comes from a parsed report field, not from a user form; no privacy or loss-of-money path was demonstrated.

This is one of four independent repairs split out of #1176 on 2026-12-09.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-MISC-05-S28` | P3 | `internal/money/format.go:140-155` | `ParseInt` accepts a signed fraction |

## Acceptance cases

- [ ] `"12.+5"` is an error; `"12.-5"` is an error.
- [ ] `"-12.50"` stays `(-12, 50)` — the sign belongs on dollars only, and the function's doc comment says so.
- [ ] `"12.5"` stays `(12, 50)`, `"+12.50"` keeps its current behaviour (decide and pin it; `ParseInt` accepts the leading `+` on dollars today and the doc comment does not say whether that is intended).
- [ ] A fraction of `"+0"`/`"-0"` is an error rather than `0`, so the rule is "digits only" and not "value must differ from zero".

## How to prove closure

```bash
go test ./internal/money/... -count=1
make test-short
```

Add the signed-fraction cases to the existing table in `TestSplitDollarsAndCents` (`format.go`'s table test, `:206`), with `wantErr: true`. A fix that special-cases `"12.+5"` rather than rejecting non-digits fails the `"-5"` and `"+0"` cases — which is why they are listed.

## Cost

`Cost: none at runtime`. One extra validation before an existing parse; the function is on the formatting path, not in a loop over rows.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 9 (*the guard is on the wrong variable*).
- Records: `docs/audit/v21/findings/leg5/misc.jsonl`.
- Predecessors to cite, not reopen: `#1079` (the tenfold fraction and ignored-`ParseInt` fix this slips past), `#1176` (the parent issue this was split from on 2026-12-09).
