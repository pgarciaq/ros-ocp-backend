# Success-Ratio Threshold Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make both recommendation success-ratio panels shade a failing ratio red and a healthy ratio green, with a regression test that resolves the configured colour at concrete values.

**Architecture:** Keep the existing `percentunit` scale, `0.8` cut-over and `palette-classic` series colouring. In each panel, make the base threshold red and the `0.8` step green, and switch `thresholdsStyle` from `off` to `area` so the red lower band is actually shaded. Extend `scripts/dashboard_contract_test.go` with a small resolver over the parsed steps, so the test observes the same threshold semantics rather than only their numeric range.

**Tech Stack:** Grafana dashboard JSON embedded in a YAML ConfigMap; Go contract tests using `encoding/json`, `testify`, and `gopkg.in/yaml.v3`.

**Spec:** `docs/audit/v21/issues/25-dashboard-thresholds.md` (tracking issue #1184).

## Global Constraints

- Work only on `pgarciaq-rosocp-superpowers-phase17`; push only to `pgarciaq/ros-ocp-backend`, never upstream; do not perform the #944 rebase.
- `Cost: none at runtime` — the change is two static threshold blocks and their tests; it touches no API, engine, database, ingestion, or allocation path.
- TDD: the new regression test must fail on the current ConfigMap for the stated mechanism (threshold style disabled and red is the upper interval), before the JSON is repaired.
- Change only the two named success-ratio panels. Preserve their PromQL, `palette-classic` colour mode, units, min/max, mappings, and absent `noValue`; do not sweep the other 29 `thresholdsStyle: off` panels.
- `CHANGELOG.md` is the source; regenerate `docs-site/changelog.md` with `make docs-generate`.
- No commit or push without explicit instruction for this change. The repository approval gate overrides skill-directed commits.
- Alert ownership check: grep both panel titles and their success expressions before editing. No alert rule may key off a panel title; the example alert in `docs/operations/monitoring.md` is an independent PromQL rule and is not rewritten here.

## Review Focus

1. **The nil base value is `-infinity`, not zero or “unset”** — the resolver must treat the red base as active for every value below the green step; pin `0.75` red and the exact `0.8` boundary green.
2. **The finding names a sibling pair** — the test must require both exact panel titles and fail if only one is found or fixed.
3. **A non-`off` style is what makes the threshold visible** — assert the style is enabled; the implementation uses `area`, not merely a coloured threshold line.
4. **Absent series must stay absent** — neither success-ratio panel may gain a `noValue` zero; retain and run the existing stat-panel no-data guard.
5. **The old `green`-base/`red`-`0.8` configuration must fail at the colour resolver** — mutation-check each panel independently, so a fix to only one sibling cannot pass.

---

### Task 1: Resolve success-ratio colours at failure and healthy values

**Files:**
- Modify: `scripts/dashboard_contract_test.go:36-55,181-217`
- Modify: `dashboards/grafana-dashboard-insights-rosocp-general.configmap.yaml:1048-1064,1280-1296`

**Interfaces:**
- Consumes: `loadDashboard(t) loadedDashboard`, the flattened `d.panels`, and `dashboardThresholdStep{Color string; Value *float64}`.
- Produces: `dashboardThresholdColorAt(steps []dashboardThresholdStep, value float64) string` and `TestDashboard_SuccessRatioThresholdsResolveFailureRed(t *testing.T)`.

- [ ] **Step 1: Check alert ownership before touching the panels**

Search for `Container recommendation success ratio`, `Namespace recommendation success ratio`, `rosocp_recommendation_success_total`, and `rosocp_namespace_recommendation_success_total` outside the dashboard. Record that no alert rule references either panel title. The independent alert example in `docs/operations/monitoring.md` remains unchanged.

- [ ] **Step 2: Write the failing colour-resolution test**

Add `Custom.ThresholdsStyle.Mode` to `dashboardFieldDefaults`:

```go	Custom struct {
		ThresholdsStyle struct {
			Mode string `json:"mode"`
		} `json:"thresholdsStyle"`
	} `json:"custom"`
```

Add a resolver beside the existing threshold test. Iterate the configured steps in their stored order; a nil value is the always-active base, and a valued step applies when `value >= *step.Value`. Return the last applicable colour and `""` if no step applies:

```go	func dashboardThresholdColorAt(steps []dashboardThresholdStep, value float64) string {
		color := ""
		for _, step := range steps {
			if step.Value != nil && *step.Value > value {
				continue
			}
			color = step.Color
		}
		return color
	}
```

Add `TestDashboard_SuccessRatioThresholdsResolveFailureRed`. It must:

- key a `seen` map by the exact titles `Container recommendation success ratio` and `Namespace recommendation success ratio`;
- fail if either panel is absent;
- require `FieldConfig.Defaults.Thresholds != nil`;
- require `FieldConfig.Defaults.Custom.ThresholdsStyle.Mode != "off"`;
- assert `dashboardThresholdColorAt(steps, 0.75) == "red"`;
- assert `dashboardThresholdColorAt(steps, 0.8) == "green"` (the boundary belongs to the upper band);
- assert `dashboardThresholdColorAt(steps, 0.95) == "green"`;
- assert `FieldConfig.Defaults.NoValue == nil`, so a missing series remains no-data rather than becoming a measured zero;
- name the panel ID/title in every failure.

- [ ] **Step 3: Run the test and verify the mechanism fails**

Run:

```bash
go test ./scripts/... -run 'TestDashboard_SuccessRatioThresholdsResolveFailureRed' -count=1
```

Expected: FAIL on the current ConfigMap. Each panel reports `thresholdsStyle.mode == "off"`; the resolver returns `green` at `0.75` and `red` at `0.8` and `0.95` because the green base is the lower interval and red starts at `0.8`.

- [ ] **Step 4: Repair both threshold blocks and nothing else**

At `dashboards/grafana-dashboard-insights-rosocp-general.configmap.yaml:1048-1064` and `:1280-1296`, change each panel to:

```json
"thresholdsStyle": {
  "mode": "area"
}
```

and:

```json
"thresholds": {
  "mode": "absolute",
  "steps": [
    {
      "color": "red"
    },
    {
      "color": "green",
      "value": 0.8
    }
  ]
}
```

Keep `color.mode: "palette-classic"`, `unit: "percentunit"`, `min: 0`, `max: 1`, the PromQL expressions, mappings, and all other panels byte-for-byte unchanged.

- [ ] **Step 5: Run both dashboard suites**

Run:

```bash
go test ./scripts/... -run Dashboard -count=1
go test ./internal/dashboard/... -count=1
```

Expected: PASS, including `TestDashboard_ThresholdStepsWithinUnitRange` and `TestDashboard_StatPanelsDoNotFakeZeroForMissingSeries`.

- [ ] **Step 6: Mutation-check each sibling independently**

Temporarily restore the old `green`-base/`red`-`0.8` steps and `thresholdsStyle: off` on the container panel only. Run the new test and confirm it names `Container recommendation success ratio`. Revert, then apply the same old block to the namespace panel only and confirm the failure names `Namespace recommendation success ratio`. Revert the mutation and confirm both panels are repaired in the final diff.

### Task 2: Changelog and generated site page

**Files:**
- Modify: `CHANGELOG.md`
- Modify (generated): `docs-site/changelog.md`

- [ ] **Step 1: Add the fixed entry**

Under `## [Unreleased]` → `### Fixed`, add a concise `#1184` entry: both success-ratio panels now shade a red lower band below the green `0.8` threshold, so a `0.75` ratio cannot read as healthy; the Go contract test resolves `0.75`/`0.8`/`0.95` for both panels. Mention that `palette-classic` series identity and no-data behaviour are unchanged.

- [ ] **Step 2: Regenerate and verify**

Run:

```bash
make docs-generate
make docs-lint docs-drift docs-sync-check docs-pdf-nav-check docs-check-generated
```

Expected: PASS, with `docs-site/changelog.md` regenerated from `CHANGELOG.md`.

### Task 3: Final verification and delivery evidence

**Files:**
- No new files beyond Tasks 1–2.

- [ ] **Step 1: Run the repository gates**

```bash
go test ./scripts/... -run Dashboard -count=1
go test ./internal/dashboard/... -count=1
make test-short
make lint
git diff --check
```

Expected: all PASS. `make test-short` is the repository's local Go gate; the two dashboard commands are the issue's required targeted gates.

- [ ] **Step 2: Review the final diff against the acceptance cases**

Confirm the diff contains exactly two dashboard threshold repairs, the resolver test, the changelog source and regenerated page. Verify the final JSON parses via both test suites. Record the pre-fix failure and both mutation checks as evidence. No runtime performance measurement is needed because the configuration serves the same dashboard bytes apart from the threshold fields; response size is unchanged.

- [ ] **Step 3: Complete the issue only after CI is green**

After the authorized commit and push, wait for all push-triggered workflows for the pushed head. Post the completion report on #1184 with the CI run IDs, both panel titles, the pre-fix failure and mutation evidence, and an IQE classification note on #1159 (dashboard-only rendering configuration; no gateway route, RBAC grant, processor outcome, API response, or koku-ui flow). Close #1184 only after the green runs are observed.