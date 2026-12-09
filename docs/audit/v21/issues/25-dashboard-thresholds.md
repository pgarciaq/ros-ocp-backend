---
title: The success-ratio panels cannot render a failure as red — thresholdsStyle is off and the red step sits above the green base, while the guard asserts the axis range instead of the colour (P2)
issue: 1184
labels: bug, correctness, severity/P2, audit
---

## What happens

Both success-ratio panels in the general dashboard store their thresholds as absolute steps — `green` at the base, `red` at `0.8` — and set `thresholdsStyle.mode: "off"`.

The panel's unit is `percentunit` with `min: 0`, `max: 1`, so the red interval is **≥ 0.8, i.e. the top of the range**: a ratio of 0.75 renders **green**. Turning the style back on would not fix the shading either, because the step order is the wrong way round for a ratio — red has to be the *lower* band, below the green base.

The regression test (`scripts/dashboard_contract_test.go:184`, `TestDashboard_ThresholdStepsWithinUnitRange`) asserts that the steps fall inside the panel's unit range — which they do. It never resolves the colour at a value (`V21-LEG5-MISC-06-S36`, **P2**).

Sites: `dashboards/grafana-dashboard-insights-rosocp-general.configmap.yaml:1048-1068` and the namespace twin at `:1280-1298`.

## Why

Mechanism 10: **the instrument is not the outcome.** The panel exists so an on-call engineer can see ingest health; at a 75% success ratio it reports healthy. This is the only finding in the operations set where the wrong output is read by a human during an incident rather than by a script.

P2 because the consequence is a missed page, not lost data — but it is the dashboard the runbook points at first.

This is one of four independent repairs split out of #1176 on 2026-12-09.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-MISC-06-S36` | **P2** | `dashboards/grafana-dashboard-insights-rosocp-general.configmap.yaml:1048-1068`, `:1280-1298` | `thresholdsStyle: off`; red is the top interval |

## Acceptance cases

- [ ] A ratio of `0.75` resolves to the **red** colour, and `0.95` to green — assert the resolved colour at a value, not the range the steps live in. If the resolution is done in Go over the parsed configmap, keep it there; if the test can only read JSON, assert the ordering (red step **below** the green base) and that `thresholdsStyle.mode` is not `"off"`.
- [ ] Both panels (general and namespace) are covered; the finding names the pair, and a fix to one is the "fix landed on one of N siblings" shape this review keeps finding.
- [ ] The panel still renders sensibly for a series with no data — the empty-series handling is asserted elsewhere (`TestDashboard_StatPanelsDoNotFakeZeroForMissingSeries`); do not regress it while reordering the steps.

## How to prove closure

```bash
go test ./scripts/... -run Dashboard -count=1
go test ./internal/dashboard/... -count=1
```

`scripts/dashboard_contract_test.go` is a `package main`-style test over the configmap, so it runs with the `scripts` package; the `internal/dashboard` tests parse the same file for structure. Run both — a step reorder can satisfy one and break the other.

## Cost

`Cost: none at runtime`. The dashboard is rendered from the configmap; a threshold change is a few lines of YAML and does not touch the API or the engine.

The one thing to check before changing it: whoever owns the alerting rules may key off the same panel. Grep for the panel title before editing, and note the change in the commit — a threshold flip is the kind of edit that gets reverted by someone who remembers it the other way.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 10 (*the instrument is not the outcome*).
- Records: `docs/audit/v21/findings/leg5/misc.jsonl`.
- Predecessors to cite, not reopen: the dashboard contract tests added with the fleet/savings panels; `#1176` (the parent issue this was split from on 2026-12-09).
