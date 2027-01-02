# Changelog

All notable API and behavioral changes to ROS-OCP-Backend are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added

- **Compile-time plugin build sets, inspection, and incremental-only
  enablement ([#1239](https://github.com/pgarciaq/ros-ocp-backend/issues/1239)):**
  the aggregator is now one import file per plugin
  (`ros_plugin_<name> || !ros_plugins_minimal`). `make build PLUGINS=vm,gpu`,
  `PLUGIN_TAGS=`, and the Dockerfile `PLUGIN_TAGS` build arg select a reduced
  set in which excluded plugins are physically absent; `container` and
  `namespace` are always compiled in. A per-plugin tag without the
  `ros_plugins_minimal` base builds the full catalog (design point 6), so
  reduced sets must always pair the base with additions — `PLUGINS=` does that
  for you. Untagged builds, `make test`, and images built without the arg remain
  full builds and are non-breaking. New `rosocp plugins` prints
  `{"compiled_in":[...],"unavailable":[...]}` without a database (and startup
  logs `compiled_in_plugins`). An allowlist naming a known-but-omitted plugin is
  fatal before DB access and points at `rosocp plugins`; typos still warn and a
  compiled-out denylist entry is benign. Per-file core fallback writers for
  `pvc`, `snapshot`, `cluster-quota`, and `vm` are now suppressed when their
  plugin is compiled out (full builds are unchanged even when env-disabled); the
  HCP fallbacks stay unconditional per #1240. Enablement is incremental-only: build
  and env sets only ever gain plugins; rollback/DR restore require a compatible
  build AND env set; decremental support is
  [#1260](https://github.com/pgarciaq/ros-ocp-backend/issues/1260). Docs targets
  reject a tag-bearing `GOFLAGS` so `cmd/docsgen` cannot emit a partial matrix.
  The fork's lab-image publish workflow now builds, verifies, and pushes each
  arch separately, then assembles the multi-arch manifest from verified
  digests; this verify-then-push redesign drops Buildx's default provenance
  attestation for those dev-only lab images (accepted), while Konflux/SaaS
  attestation is unaffected.

- **Quota used presence preserves `omitted`, `null`, and observed zero
  ([#1233](https://github.com/pgarciaq/ros-ocp-backend/issues/1233)):**
  namespace ResourceQuota and ClusterResourceQuota reads, reprojection, grouping,
  history, trends, CSV, and the `robne` CLI now distinguish a resource that does
  not apply from an applicable-but-unknown observation and an explicit zero.
  Unknown participating evidence fails closed (`recommendation_type` and
  `risk_level` gain `unknown`) instead of fabricating utilization, capacity,
  savings, notifications, or an `optimal` verdict. Object count remains internal:
  it can provide an independent high-risk signal, but it cannot create the
  public `quota_used` object, enter public utilization/savings maxima or
  ordering, or be emitted as a public field. Nullable known-max ordering keeps
  unknown utilization/risk/savings last in both directions, keyset cursors carry
  exact integer keys above `2^53` plus null/order/mode metadata, and quota
  savings use one shared integer implementation for API and CLI parity. The
  additive migration `000243` records observation provenance and separates
  schema expansion/validation from the operational writer cutover.

- **Per-cluster views: `GET /clusters` and `GET /clusters/{cluster}
  ([#978](https://github.com/pgarciaq/ros-ocp-backend/issues/978)):** the
  cluster dimension could only be assembled client-side from the container,
  node, PVC, snapshot and VM lists plus the one-row fleet rollup, which carried
  savings per cluster but no counts, status, alias ordering or paging. The two
  routes put the cluster where the namespace already was. The list returns one
  row per readable cluster — recommendation, stale and no-cost counts, the
  rolled-up namespace `idle_state` and `category`, last report time, and
  `estimated_monthly_savings` summed from the same five persisted plugin
  columns as `savings-summary.by_cluster`, so the two agree for the same
  engine, term and stale filter. The detail route adds `by_plugin`, `by_status`
  and the cluster's top namespaces (the same rows
  `~/namespaces?filter[cluster]=<uuid>` serves, plus `namespaces_total`; deep
  paging stays on that route). Both honour the three cluster-filter modes, RBAC
  grants (a partial or absent grant stays a non-disclosing `200` empty page),
  tag filters, `filter[stale|idle_state|category|engine|term]`, the seven-key
  `order_by` allowlist with `cluster_uuid` as the final tiebreak, offset and
  keyset paging (`meta.next_cursor`) and `format=csv`. `openapi.json`, the
  query-parameter and savings pages, and the CSV/tag tables document them. The
  cluster rollup is dominant-by-count with the severity orders
  `zombie > idle > active` and
  `zombie > idle > undersized > oversized > optimized`; a cluster without
  namespaces reads `active`/`""`.

- **`/instance-types` accepts the cluster alias and the three cluster-filter
  modes ([#979](https://github.com/pgarciaq/ros-ocp-backend/issues/979)):** the
  catalog route read only a flat canonical `cluster_uuid`, so the alias every
  list surface returns was a `400 invalid cluster_uuid`, and the query gate
  rejected `filter[cluster]`, `filter[exact:cluster]` and `exclude[cluster]` —
  while the cluster-filter contract page promises those modes on every surface
  that accepts a cluster filter, and the validation guide told testers to send
  `filter[cluster]`. The route now resolves the identity and the three modes
  through the shared resolver and applies the one-cluster rule: an alias that
  matches exactly one readable cluster is served, several matches are the shared
  `400` naming the count and the way out, and a request that resolves to nothing
  readable keeps the route's `200` empty shape (also the node-only identity of
  #1119). `openapi.json` documents the three parameters, and the flat alias,
  `cluster` spelling, `filter[cluster_uuid]` and the bracket forms all compose.

- **Tag-filter semantics are single-sourced in `librobne/tags`
  ([#975](https://github.com/pgarciaq/ros-ocp-backend/issues/975)):** the rules
  for tag filtering (key existence via `?`, the both-shapes scalar-or-array
  value match from #814 D2, any-of within a key, AND across keys, exact
  case-sensitive comparison, and exclude keeping rows that never carried the
  key) existed only as JSONB operators inside `internal/model`, plus two
  server-flavoured parsers. A CLI or operator that wanted tag filtering would
  have grown a second and third reading of those rules with no way to notice
  divergence. `librobne/tags` now holds `TagFilter`, `ParseLegacy`,
  `ParseQueryParams`, `Merge`, `SplitDirections` and `Match` with no database,
  config or `internal/` import (enforced by an import guard), and
  `internal/model` delegates its parsers and merge/direction helpers to it.
  A shared fixture matrix (`librobne/tags/tagstest`) runs against both the Go
  predicate and the SQL predicate the server pushes down, so drift fails a
  test. CLI `--tag` flags remain out of scope until #807 supplies the label
  column.

- **The parity harness now compares GPU/MIG recommendations
  ([#1130](https://github.com/pgarciaq/ros-ocp-backend/issues/1130)):**
  `cmd/compare` selected only CPU/memory columns from the nise CSV, so
  `accelerator_model_name`, the frame-buffer and SM/DRAM/tensor-pipe metrics and
  `gpu_uuid` never reached the native parser, `gpu_container_digests` stayed
  empty, and the harness compared container sizing only — a GPU regression could
  not fail it. The transform now passes the operator GPU columns through,
  reports when a source carries none instead of leaving "no MIG rows" to be read
  as a defect, and runs both MIG writers on the same input: the server path
  (`PersistGPUMIGRecommendationSets`, now anchored at the data's end date via
  `PersistGPUMIGRecommendationSetsAt` so historical payloads are not outside the
  lookback) and the CLI path (`librobne/csv` + `librobne/gpu` +
  `pgrec.WriteGPURecs`, under a separate cluster UUID). `comparison.csv` gains
  `row_kind=gpu_mig` rows with both sides' model, profile, classification,
  confidence and workload type, plus `mig_match` (`match`, `profile_mismatch`,
  `server_only`, `cli_only`); any non-match exits non-zero. Kruize has no MIG
  model, so this is a server-vs-CLI check, and the new integration test runs the
  real CSV end to end against testcontainers.

- **Container quality summary for the dashboard header
  ([#1039](https://github.com/pgarciaq/ros-ocp-backend/issues/1039)):**
  `GET /recommendations/openshift/quality/summary` returns
  `recommendation_count`, `stability_pct`, `adoption_pct`, `oom_events_total`
  and one `buckets[]` entry per UTC day, aggregated over the **whole filtered
  population** the quality list pages through. The dashboard's three KPI cards
  and its trend lines were computed from the current page of at most 50 rows, so
  they changed value on every page and every re-sort. The endpoint reads no
  pagination, ordering or `format` argument, applies the same filters, `cost`
  engine default and RBAC scope as `/quality/containers`, and weights the mean
  stability by row count (a mean of daily means would over-weight quiet days).
  An empty population returns count 0 with `null` rates instead of a fake 0.0%.

- **robne releases gain a preflight verdict and a publish verifier
  ([#1143](https://github.com/pgarciaq/ros-ocp-backend/issues/1143)):** the
  unattended release procedure lived only in an OpenChamber scheduled task's
  prompt — seven inline steps, still telling the runner to stop "while #877 is
  not implemented" long after `make robne-release` existed, and contradicting
  itself on whether to fast-forward from the fork or stop when it is newer. The
  rules it encoded were untestable prose. `make robne-release-preflight`
  (`scripts/robne-release-check.sh`) now prints one verdict line and exits with
  its meaning: `cut: <tag>` / `0`, `skip: <reason>` / `10` (documentation-only
  changes since the last tag, nothing committed, HEAD already released) and
  `stop: <reason>` / `2` (dirty tree, non-phase branch, detached HEAD, branch
  missing from the fork, or a checkout ahead of or diverged from it). It adopts
  `robne-release-version.sh`'s verdict instead of re-deriving the branch shape
  and clean-tree rule, so the preflight and the cut cannot disagree, and it
  fast-forwards only when the checkout is strictly behind the fork.
  `make robne-release-verify TAG=…` (`scripts/robne-release-verify.sh`) waits
  for `release-robne.yml` and then asserts the release object is published and
  carries exactly the archives `SHA256SUMS` lists — a pushed tag is not a
  published release, which is the failure mode #1107 documents. The procedure
  itself is `.opencode/skills/cut-robne-cli-release/SKILL.md`, discovered by
  OpenCode and read by path from `AGENTS.md`; a test pins that every `make`
  target and script it names exists and that it does not restate the rules the
  scripts own.

- **Snapshot settings gain a narrow cost-rate clear
  ([#1092](https://github.com/pgarciaq/ros-ocp-backend/issues/1092)):** `DELETE
  /recommendations/openshift/settings/snapshot/cost-rate` removes only the org's
  `cost_per_gib_month_usd` override, so snapshot savings fall back to the
  `ROS_SNAPSHOT_COST_PER_GIB_MONTH` lock or each cluster's cost-model storage
  rate while the age thresholds the tenant tuned stay in place. `GET` then
  reports `null` with `cost_per_gib_month_usd_source: "unset"`. PUT could not
  express this: an absent field means "keep", an explicit `null` binds to the
  same nil pointer, and the stored unset sentinel is outside the accepted range,
  so clearing one field needed its own endpoint — the same shape koku uses for
  single settings overrides and business-hours already uses for cluster
  overrides. `DELETE /settings/snapshot` remains the full reset, and both
  trigger the snapshot recalculation.

### Changed

- **The `slo` plugin name retires into `hcp` — breaking configuration change
  ([#1240](https://github.com/pgarciaq/ros-ocp-backend/issues/1240)):** `hcp`
  now owns both hosted-control-plane CSV claims (`slo` →
  `ros-openshift-slo-*.csv`, `hcp-capacity` →
  `ros-openshift-hcp-capacity-*.csv`) with type-aware dispatch, the HCP API and
  the container observer, and declares both history-retention tables
  (`hosted_api_bucket_rollups`, `hcp_capacity_history`). `slo` is no longer a
  registered plugin: an exact `slo` entry in `ROS_ENABLED_PLUGINS` or
  `ROS_DISABLED_PLUGINS` is now **fatal** (the message names the retired
  plugin and `hcp`), because a stale allowlist would otherwise silently drop
  both fused CSV claims' plugin dispatch and `hcp`'s history-retention
  declaration; the core fallback still ingests both payloads and still sweeps
  both declared tables (they are core-listed), and the correlator-owned
  `hcp_correlation_advisories` keeps its `expires_at` self-clean either way.
  `slox`/`slo2` still warn. `/settings/capabilities` loses the `slo`
  row. Disabling `hcp` removes both registry claims, but the core per-type
  fallback writers keep ingesting both payloads — the documented boundary, not
  a behavior change. The `slo` payload type and both CSV prefixes are
  unchanged.

- **`cluster-quota` serves `capacity_freed.cpu_millicores`, not a truncated
  `cpu_cores_freed` ([#1224](https://github.com/pgarciaq/ros-ocp-backend/issues/1224)):**
  breaking. Every cluster-quota surface (list, `group_by[cluster]`, detail, and
  the engine-recomputed projection) divided the stored millicore count by 1000
  into an integer core count, so a 1,201 mC saving was served as 1 core and a
  999 mC saving as 0 — while the container-quota surface in the same package
  already served `cpu_millicores` and the shipped `koku-ui-ros` type for the
  cluster response is `QuotaCapacityFreed`, whose only CPU key is
  `cpu_millicores`. The cluster response now uses that same type and serves the
  stored unit; consumers divide by 1000 for cores. The CSV column
  `capacity_freed_cpu_cores` becomes `capacity_freed_cpu_millicores`, matching
  the container export. Presence is now one rule for both quota families: a row
  whose freed capacity is all zero omits `capacity_freed` instead of serving an
  object of zeros. No migration and no engine change — `#1164` had already made
  the stored column millicores.

- **The document lists both spellings, and three guards hold it to the code
  ([#1193](https://github.com/pgarciaq/ros-ocp-backend/issues/1193)):**
  [#1136](https://github.com/pgarciaq/ros-ocp-backend/issues/1136) taught one
  spelling per filter and, on the same reading, deleted the 76 flat rows the
  document used to carry. The reading was wrong in both directions: no flat
  parameter had ever been removed from the *API* (a measurement of the route
  vocabulary against the handler sources found 0 excess and 0 under-declared
  keys across 112 of 112 resolved routes), and 133 bracket parameters across 41
  operations (30 distinct keys) the gate accepts and the handlers read were
  documented nowhere, so a client generated from the document could not
  discover them. `openapi.json` now documents every accepted bracket filter and
  lists each filter's flat spelling beside it (76 flat rows restored on 19
  operations),
  described as the compatibility form with the same effect — the form clients
  written against the pre-bracket API already send. Where the legacy word
  differs (`cluster_uuid` for `cluster`, `namespace` for `project`, `node_name`
  for `node`), the bracket entry carries `x-flat-aliases` naming every spelling
  `queryparams.FilterParamNames` binds, so the alias is learned from the entry
  rather than from a second row nobody reads. Every documented term parameter
  carries the same six spellings (`short`/`short_term`, …) on all 55 documented
  occurrences, which is what `NormalizeRecommendationTermFilter` accepts
  everywhere. Three guards now join the document to a second source instead of
  to itself: the documented bracket set equals the route vocabulary's accepted
  set; every documented filter is read by a handler that route registers (the
  source census follows a function passed as an argument — 17 container filters
  read as "none" until it did — and unions every registered handler rather than
  the first); and each route's pinned term family is a family literal its
  handler loads, with `"none"` reserved for the routes that document
  `filter[term]` but narrow nothing by it and asserted to load no term family
  ([#1198](https://github.com/pgarciaq/ros-ocp-backend/issues/1198),
  [#1199](https://github.com/pgarciaq/ros-ocp-backend/issues/1199)). Both
  spellings are proven equivalent end-to-end, not just documented as such: a
  DB-backed test asserts identical `data` and `meta` for `container`, `project`,
  `engine` and `gpu_model`, with each filter required to narrow the set (or,
  for the engine pin, to change the served projection) so two ignored spellings
  cannot agree. Cost: none at runtime for the guards (test-only); the served
  document grows 633,574 → 715,026 bytes (+12.9%) from the 209 added parameters
  (133 bracket, 76 flat) and the alias declarations, and the response byte count
  is otherwise unchanged.

- **An hourly heatmap follows the term's own evidence window, down to one week
  ([#1150](https://github.com/pgarciaq/ros-ocp-backend/issues/1150)):** #1147
  widened a series to the selected term's lookback but kept the endpoint's
  14-day default as a floor, so `short_term` — the term the UI labels "Last
  24 hrs (24h)" — was drawn from 14 days: twice the 7 days the VM engine
  computed it from, and fourteen times the 1 day the container family uses (the
  node heatmap). The floor is now one week (`minHourlyDays`), so a term sets
  the width on its own: VM `short`/`medium`/`long` → 7 / 15 / 30 days, node
  (container family) → 7 / 7 / 15. One week rather than the term's own 1 day
  because the grid is day-of-week × hour: a 24-cell single row is not a pattern
  view. A request with no `term` keeps the 14-day default, an explicit `days`
  still wins outright, and the 90-day cap is unchanged. Cost: at most half the
  hourly rows per VM request on `short_term` and a seventh per node request
  (7×24 vs 14×24), no change on `medium`/`long` or for `days` callers.

- **The OpenAPI document teaches one spelling per filter
  ([#1136](https://github.com/pgarciaq/ros-ocp-backend/issues/1136)):** the
  served spec listed a filter twice — 23 operations carried a flat alias beside
  the bracket spelling they already documented (`cluster`, `container`,
  `project`, `term`, `engine`, `has_gpu`; `/quality*` described some of them as
  "Legacy flat alias for `filter[term]`"), and 49 other entries taught only the
  flat form. A client could not tell which spelling was contract and which was
  compatibility. The answer is **canonical-only**: every filter is documented
  once, as `filter[<field>]`, and the flat spellings keep answering at runtime
  as compatibility forms without appearing in the document. Two consequential
  fixes rode along: `/recommendations/openshift/{recommendation-id}` now
  documents `filter[term]` and `filter[engine]`, which its handler has always
  read (`listResponseOptions` folds the detail by them, exactly as the HCP
  detail route already documented), and `/pvcs`, `/snapshots`, `/nodes` and
  `/nodes/utilization` no longer list a second `filter[cluster]` entry beside
  the shared component. `info.description` now states the rule. Three guards
  hold it: a vocabulary-derived check that refuses a documented flat filter, a
  pinned per-operation spelling set
  (`internal/api/testdata/openapi_query_parameters.golden`) that turns any
  spelling change into a reviewed diff, and a detail-route consistency check.
  The flat compatibility forms stay documented for clients that already send
  them in
  [costmgmt-api-cheatsheet](https://github.com/pgarciaq/costmgmt-api-cheatsheet);
  #1193 later restored them to `openapi.json` as well, beside each bracket
  filter rather than in place of it.

### Fixed

- **`manifest_hcp_snapshots` is now swept by a reader-aware purge
  ([#1263](https://github.com/pgarciaq/ros-ocp-backend/issues/1263)):** the
  table is written per-manifest-delivery by the HCP topology persistence path
  and, until this fix, was deleted by nothing — while migration 000199's
  comment claimed it was "swept with digest retention housekeeping." The
  unbounded growth also inflated the hourly zombie candidate scan
  (`zombieCandidatesSQL`'s incarnations CTE reads the whole table). The
  purge preserves what the readers need: the effective retention window is
  the **longer** of `ROS_RETENTION_MONTHS` and `ROS_MAX_LOOKBACK_DAYS` (the
  HCP API's evidence lookback must never be capped by retention), and each
  incarnation group's oldest complete row is kept forever — the zombie
  evaluation derives `incarnationStart` as the group's `MIN(observed_at)`
  and bounds its idle-evidence attribution to days after it, so deleting
  the group minimum (the sparse-snapshot case: one old row, a gap in
  management reports, fresh guest digests) would silence a valid advisory.
  Incomplete rows are always deletable — no reader touches them. Growth is
  bounded by delivery count within the window plus one row per incarnation
  ever seen. The first sweep's backlog rides the shared date-purge counter
  series. Cost: one DELETE query per retention cycle (processor startup +
  24h).
- **`daily_namespace_quota_digests` is now swept at the digest-month cutoff
  ([#1262](https://github.com/pgarciaq/ros-ocp-backend/issues/1262)):** the
  table is written unconditionally by the namespace ingest path and, until
  this fix, was deleted by nothing — unbounded growth in every deployment
  regardless of plugin enablement. The sweep is a core date-based DELETE
  (not tied to any plugin's lifecycle) and attests the #1233 quota-used-writer
  fence when it is active, so it runs under the same contract as the quota
  plugin's own sweeps; with the fence inactive it falls back to a plain
  delete, matching the triggers' semantics. The first sweep deletes the
  accumulated backlog in one transaction; those row counts ride the existing
  `rosocp_retention_partitions_dropped_total` counter (the shared
  date-purge series, as `hcp_sleep_evidence` already does). Cost: one DELETE
  query per retention cycle (processor startup + every 24h).
- **A later, less-complete digest delivery no longer shrinks a more complete
  day ([#1231](https://github.com/pgarciaq/ros-ocp-backend/issues/1231)):**
  the digest writes are replacements (#1166 PVC, #758/#1005 container and
  namespace), and a replacement had no notion of how much of a day a
  delivery covers: a second manifest carrying fewer samples of the same day
  overwrote a more complete one, so the day lost samples and
  `usage_bytes_max` could drop to the lower coverage's peak — the value the
  PVC recommendation keys on, so the error pointed toward under-provisioning
  advice. Koku refuses this shape with its `reportnumhours` rule
  ([koku #6549](https://github.com/project-koku/koku/pull/6549) is the
  multi-day drop class it guards; [koku #6481](https://github.com/project-koku/koku/pull/6481)
  the split-sibling drop class — the #1230 lane's territory); ROS now carries
  the same rule as one
  predicate on the `DO UPDATE` of all five digest upserts — the processor's
  PVC and namespace writers (`internal/ingestion`) and the librobne
  container, namespace and PVC writers (`librobne/pgdigest` — the container
  writer shared by the processor and the `robne` CLI, the namespace and PVC
  writers CLI-only; the CLI logs the same skip counts): the
  stored row is replaced only when `sample_count <= EXCLUDED.sample_count`.
  Equal-or-larger deliveries keep their month-to-date and full-day
  replacement semantics; a smaller one is refused, leaves the stored day
  untouched, and counts in `rosocp_digest_shrink_skips_total{grain}`
  (`pvc`, `container`, `namespace`), incremented only after the batch
  commits so a deadlock-retried attempt cannot double-count. Deliberately,
  there is no migration and no transition window — the predicate compares
  live `sample_count` values that already exist, unlike koku's file-identity
  replace ([#6521](https://github.com/project-koku/koku/pull/6521)), which
  shipped a NULL-`source_file` window for rows written before the guard —
  and no feature flag: the guard is always on. Cost: one indexed
  conflict-row comparison per upsert, no new statement, preserving #1166's
  one-transaction write; the counter increments only on skips.

- **`POST /internal/backfill-gpu-timeslicing` reports per-cluster outcomes
  instead of reporting success it did not achieve
  ([#1242](https://github.com/pgarciaq/ros-ocp-backend/issues/1242)):**
  the backfill loops per-cluster with log-and-continue, but the response
  answered `200` with `status: "completed"` and only the clusters that
  succeeded — a run in which every attempted cluster failed was
  indistinguishable from a clean one, and a caller retrying on the response
  risked either repeating completed work or leaving failed clusters
  unrepaired. The response now carries `clusters_attempted` and the
  `failed_clusters` list of `{org_id, cluster_uuid}` pairs — always a JSON
  array (`[]` on success), never error strings, so per-cluster failure
  detail stays in the engine's Warn logs — and `status` is `"partial"`
  whenever any attempted cluster failed, `"completed"` only when none did
  (a run that matched no clusters stays `"completed"` with zero counts).
  HTTP remains `200` for partial: the job-level outcome is body data, and a
  non-2xx would trigger blind full retries; the handler-visible
  auth/validation/discovery classifications (#1197) are unchanged, as is the
  pre-existing 500-path error echo, whose hygiene is tracked separately in
  [#1252](https://github.com/pgarciaq/ros-ocp-backend/issues/1252). Every
  attempted cluster also counts in
  `rosocp_gpu_timeslicing_backfill_clusters_total{outcome}` — no org/cluster
  labels, incremented exactly once per attempted cluster on both outcomes.
  Cost: one counter increment per attempted cluster; response bytes grow
  only on failure paths, bounded by the failed-cluster count.

- **Internal sync/status routes distinguish dependency failures from handler
  defects ([#1197](https://github.com/pgarciaq/ros-ocp-backend/issues/1197)):**
  the two `GET /internal/tags/status` reads, `POST /internal/tags/sync`,
  `POST /internal/cost-groups/sync`, and handler-visible org/cluster discovery
  in `POST /internal/backfill-gpu-timeslicing` now answer `503` when the
  wrapped error is a retryable dependency failure (network/connection failure,
  timeout, selected PostgreSQL availability SQLSTATEs). Validation,
  configuration, invariant, mapping, cancellation, generic SQL, and unknown
  errors remain `500`; the GPU backfill's dependency body stays
  `{"status":"error","message":"database connection unavailable"}` and its
  non-dependency body keeps the underlying error. The affected internal
  operations remain outside public `openapi.json`; their internal contract is
  documented in `docs-site/openapi.md` and the API cheatsheet. Per-cluster GPU
  log-and-continue behavior is unchanged.

- **Cluster detail keeps nested namespace errors in their own class
  ([#1225](https://github.com/pgarciaq/ros-ocp-backend/issues/1225)):**
  `GET /clusters/{cluster}` flattened every namespace-read failure to `503
  unable to fetch cluster`. A malformed namespace value such as
  `start_date=abc` now returns the same `400` body as `GET /namespaces`; an
  actual namespace-row read failure remains `503` with the distinct message
  `unable to fetch cluster namespaces`, so a client can tell a bad filter from
  an unavailable store. `clusterNamespaces`, its return contract,
  `namespaces_limit`, and every other route's error mapping are unchanged.

- **Hourly `days` rejects malformed values instead of changing the window
  ([#1220](https://github.com/pgarciaq/ros-ocp-backend/issues/1220)):** the VM
  hourly-activity and node hourly-utilization routes treated a present
  non-numeric, zero, negative, fractional, empty or whitespace-only `days` /
  `filter[days]` as absent, answering `200` with the default or term-derived
  window. Both spellings are now validated as positive integers before
  precedence is applied; any invalid supplied spelling returns `400` naming the
  parameter and accepted range. Valid values retain the effective flat-first
  precedence, absent values retain default/term behavior, and values above 90
  remain capped at the hourly retention rather than rejected. Repeated
  instances of one spelling keep the existing first-value behavior.

- **Namespace full-list responses now carry the stored monitoring timestamp
  ([#1241](https://github.com/pgarciaq/ros-ocp-backend/issues/1241)):** the full
  namespace list passed a zero time to the shared detail builder, which emitted
  `recommendations.monitoring_end_time: ""` even though the native row already
  carried the RFC3339 value; generated typed clients reject that empty value.
  The builder now falls back to the same native timestamp helper the slim list
  uses, while an explicit detail timestamp remains authoritative. This covers
  the full namespace list on both its keys and `DISTINCT` query paths and the
  C2 cluster-detail namespace list, with no schema or response-shape change.

- **Namespace recommendations now consume container OOM evidence
  ([#1234](https://github.com/pgarciaq/ros-ocp-backend/issues/1234)):** for each
  tenant, cluster, namespace, UTC day, and schedule, the server and CLI
  PostgreSQL paths aggregate `SUM(daily_container_digests.oom_count_sum)`, merge
  it onto existing namespace digest rows, sum the daily evidence once per term,
  and apply the existing logarithmic memory bump once per namespace × term ×
  cost/performance profile. For CLI CSV input, `robne` instead aggregates raw
  container CSV `OOMCount` values with equivalent namespace/day and
  schedule-retention semantics; that path does not query
  `daily_container_digests`. `all_hours` includes every sample. Weighted/BH
  aggregation retains a container/day when any sample has positive schedule
  weight, but only positive-weight samples contribute OOM: zero-weight
  off-hours samples contribute none, while positive `off_hours_weight` samples
  still contribute. CLI-persisted BH container digests follow the same rule,
  matching server BH ingestion. This is not a sum of per-container bumps.
  `all_hours` and `business_hours`
  evidence never mix or fall back; BH remains a GET-time detail nest, not a
  persisted recommendation stream. Missing container rows are successful zero
  evidence, query/scan/iteration failures propagate, and late container-only
  OOM data converges on the next namespace recommendation run or threshold
  recalculation without a new trigger. Existing `expl_oom_count_sum` /
  `expl_oom_bump_applied` fields may now populate for namespaces, with no
  response-shape or namespace-schema change. `robne` also resolves
  `ROS_OOM_BASE_BUMP` / `ROS_OOM_MAX_BUMP` through the server's shared validator
  and bounds for both container and namespace paths; there are no
  namespace-specific OOM YAML keys, and `librobne` stays env-free.

- **Docsgen guards now inspect the pages and families they claim to cover
  ([#1181](https://github.com/pgarciaq/ros-ocp-backend/issues/1181)):** marker
  discovery now walks every Markdown page under `docs/` and `docs-site/`, so an
  unregistered page or slug fails `cmd/docsgen -check` by name instead of
  escaping the registry-driven read list; fenced and inline-code examples stay
  prose, and the scan count is asserted so an unread probe cannot pass. A
  multi-line renderer now always selects block form, making a first write and
  the following check byte-identical even when the old region was one line.
  Plugin-page coverage is derived from the registry (with legacy `kruize` as
  the explicit exception), adding the missing `quota` and `cluster-quota`
  `TermProvider` rows. A feature-page table guard now validates every code,
  `CodeNames` name and displayed severity/type against `Definitions` across all
  nine tables on seven pages, including the four VM tables; it exposed the
  retired quota constant names and VM codes **37**/**51** as `info` instead of
  `warning`. Overlay `area` values are checked against the code's emitting
  plugin set while parenthetical response-location prose remains valid, and
  `CONTRIBUTING.md` now carries one complete generated-family list checked
  against `blockRegistry`. Cost: documentation tooling and tests only; no
  served-runtime path changes.

- **Migration guardrails now cover the change shapes they exist for
  ([#1182](https://github.com/pgarciaq/ros-ocp-backend/issues/1182)):** the
  large-table index lint accepts legal whitespace around a schema qualifier's
  dot (`public . "node_recommendations"`) without widening the table-name
  suffix boundary; migration-only PRs and pushes run the docs drift gate, so a
  reserved Draft/Planned migration number cannot land unobserved; `rosocp db
  migrate up` forwards PostgreSQL warnings to stderr, making `000152`'s
  large-rewrite advisory and its batched pre-step visible while preserving the
  golang-migrate advisory-lock identity; and the narrowing-down index names
  `000235` as an indeterminate-survivor CHECK narrowing with its engine and
  API coverage. Regression tests cover all four shapes. Cost: shell/CI/docs
  and one lib/pq notice callback while migrations run; no steady-state API or
  processor path.

- **Public docs now state the VM, legacy-flag, and robne envelope contracts
  ([#1177](https://github.com/pgarciaq/ros-ocp-backend/issues/1177)):** VM
  `decay_halflife_hours` range failures are `400 Bad Request` while the
  administrator lock remains a distinct `422`; the dedicated
  `/settings/vm/terms` route and generic
  `/settings/terms?recommendation_type=vm` are documented as two vocabularies
  over the same `org_recommendation_terms` rows, so DELETE on either clears
  the same VM overrides; legacy `DISABLE_NAMESPACE_RECOMMENDATION` is no longer
  read and setting it has no effect; and the public robne page, Cobra help,
  and generated man output name envelope **11** when node, GPU, or VM is on
  with business hours, between 10 and the 12/13 HCP rungs. Regression tests
  pin the inclusive VM boundaries, cross-route deletion with a surviving
  container sentinel, both legacy-env consumer paths, and the prose/Cobra
  anchors. No runtime API behavior changed. Removing the legacy ClowdApp
  deployment parameter is deferred to the transition tracked in
  [#944](https://github.com/pgarciaq/ros-ocp-backend/issues/944#issuecomment-7931994836)
  and [#1118](https://github.com/pgarciaq/ros-ocp-backend/issues/1118). Cost:
  docs, tests, and CLI help only; no production runtime path.
- **`robne-release-verify` waits out the workflow-run registration lag
  instead of stopping ([#1238](https://github.com/pgarciaq/ros-ocp-backend/issues/1238)):**
  a tag push registers its `release-robne.yml` run in the actions API a few
  seconds after the push returns, and the nightly flow runs the verifier
  immediately after `make robne-release` — so the 2026-12-21 release ended
  its unattended run with `stop: no release-robne run found` while the run
  was already in flight (a re-run a minute later verified). "No run found"
  inside a new `ROBNE_VERIFY_APPEAR_TIMEOUT` window (default 120s, ~10× the
  observed lag) is now registration lag the script polls through; only past
  the window does it stop, naming the window and warning that the workflow
  may not have triggered. The completion timeout starts at first sighting,
  so a run that registers late still gets its full `ROBNE_VERIFY_TIMEOUT`.
  The fake-`gh` test harness gained a registration-lag mode whose regression
  test fails pre-fix with the exact live stop reason. The same-class `- -`
  ambiguity in `robne-release-state.sh` stays as a documented residual:
  unreachable in the nightly flow (the guard inspects tags hours old) and
  fails safe. Cost: release tooling only; the happy path is unchanged (zero
  extra API calls once the run is visible), and a genuinely broken trigger
  is diagnosed at most 120s later.
- **Markdown pages over 1 MiB stop before parsing or HTML/PDF rendering
  ([#1237](https://github.com/pgarciaq/ros-ocp-backend/issues/1237)):** #1236
  made Markdown reads bounded and no-follow; this tightens its original 2 MiB
  accepted ceiling to **1 MiB (1,048,576 bytes), inclusive**. An over-limit
  page is rejected before content parsing with its path, comma-formatted actual
  size and limit, and the guidance `split this page into smaller pages`.
  Inline-HTML stripping, renderer-equivalent slug protection, and dense-link
  lexical/path handling are now linear without changing their match or link
  semantics. A hard `make docs-page-budget` mode reuses the same bounded reader
  without decoding or content lint parsing; `docs-build`, `docs-serve`, both
  renderer workflows, and `docs-pdf.sh` (including `SKIP_GENERATE=1`) run it
  before any renderer. A PDF matrix section intentionally checks twice (the
  workflow gate and the script guard), a local section once, and
  `docs-pdf.sh all` once total. Cost: CI/developer tooling only; the maximum
  accepted page is half its previous size and each HTML/PDF entry point adds
  the measured bounded metadata/read pass, with no production runtime path.
- **Docs lint fails closed on hostile Markdown inputs instead of hanging or
  crashing ([#1236](https://github.com/pgarciaq/ros-ocp-backend/issues/1236)):**
  a pull request can carry a symlink such as `docs-site/zero.md -> /dev/zero`;
  direct FIFOs, Unix sockets, oversized sparse files, and disappearing or
  unreadable files reached the same unbounded read path. Every Markdown
  consumer now uses the same bounded snapshot reader: Markdown inputs must be
  regular files, every directory component is opened relative to a trusted
  directory descriptor without following symlinks, descriptor metadata is
  checked, and reads stop at 2 MiB rather than trusting `st_size`. Decoded
  snapshots are not retained across passes, so the per-file
  bound does not become an all-corpus allocation. Unsafe inputs produce a
  normal lint finding and a failing exit status. The unmatched-backtick,
  joined-delimiter, and unmatched-`[` scans no longer rescan suffixes
  quadratically; EOF-sentinel fixtures cover the old paths under a
  process-group-killing 5-second budget. Valid regular-file semantics are
  unchanged. Cost: CI tooling only; only the current file's decoded text is
  resident per read, while anchor-ID sets and findings scale with their own
  output. The measured before/after CPU and peak-RSS table is on #1236.
- **Every VM environment pin is validated, and legitimate zeros keep their
  meaning ([#1235](https://github.com/pgarciaq/ros-ocp-backend/issues/1235)):**
  all 61 `ROS_VM_*` variables now share one range contract with the tenant
  Settings API. Raw syntax and ranges are checked before Viper decodes the
  configuration, so an invalid pin stops startup naming the variable and
  accepted range instead of surfacing as a generic unmarshal failure or a
  silent zero. A second startup pass validates the complete effective settings,
  including cross-field ordering and unrounded GPU fractions.
  `ROS_VM_REC_HISTORY_RETENTION_DAYS` is covered too (`1..3650`). Empty
  assignments stay unset; the 15 numeric pins whose tenant contract accepts
  zero apply that zero with tenant-equivalent semantics. Two runtime fallbacks
  used to break that equivalence: `ROS_VM_NETWORK_DROP_RATIO_BP=0` restored
  10 BP, and `ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD=0` restored 0.01. Both
  now honour zero, while the SR-IOV hint additionally requires an observed
  drop so zero cannot fire on a no-drop day. The public configurability and VM
  pages document the full zero-valid set. Cost: fixed startup-only lookups;
  no request-path change.
- **Malformed documentation tables are now a lint failure
  ([#1232](https://github.com/pgarciaq/ros-ocp-backend/issues/1232)):** the
  HCP correlator-settings table had its header and delimiter on one line, and
  the OpenAPI `fleet-savings-summary` row wrapped into a second rendered row.
  `make docs-lint` now recognizes those two structures and rows orphaned
  outside a table, while leaving fenced examples, code-span pipes and escaped
  pipes alone. The two live pages are repaired; the ADR orphan-row mechanism
  repaired by #1165 remains covered by a fixture.
- **Recommendation success-ratio panels shade a failure red
  ([#1184](https://github.com/pgarciaq/ros-ocp-backend/issues/1184)):** both the
  container and namespace panels had a green base and a red `0.8` step on a
  0–1 `percentunit` axis with threshold shading off, so a 75% success ratio
  read as healthy and the red band was the healthy top of the range. The base
  is now red, green starts at `0.8`, and `thresholdsStyle: area` makes the
  lower band visible. Series identity (`palette-classic`) and absent-series
  no-data behaviour are unchanged; a Go contract test resolves the colour at
  `0.75`, `0.8`, and `0.95` for both panels.
- **The plugin authoring path matches the `IngestResult` contract
  ([#1168](https://github.com/pgarciaq/ros-ocp-backend/issues/1168)):** `make
  new-plugin TRAITS=csv` now emits `IngestCSV(...) (plugin.IngestResult, error)`
  and the matching `IngestHook` method, so the generated package's interface
  assertions pass `go vet`. The architecture and plugin
  reference pages distinguish retained `Rows` from bounded streaming
  `Coverage`, name the streaming pipeline as the GPU/node digest writer, and
  state that an empty result is a successful ingest. The disabled-GPU
  integration test now calls the production `plugin.DispatchCSV` instead of a
  private copy of the retired row gate. Golden guards join the published
  signature and digest-ownership text to the canonical implementation.
- **The settings layer stopped answering success for values it did not apply
  ([#1173](https://github.com/pgarciaq/ros-ocp-backend/issues/1173)):** ten
  findings — one P2 and nine P3 — across the settings API and its env locks.
  - A business-hours PUT that omits `enabled` no longer overwrites a
    concurrent administrator's committed flag: the decision moved into the
    upsert (`COALESCE`), so the lost update is gone, and an explicit
    `"enabled": null` is a `400` because a null names no state (an absent key
    stays unchanged).
  - A term may be named once per request: `short` and `short_term` in one body
    is a `400` naming both, and the administrator lock is probed with the
    stored ord spelling — the display spelling used to read "not locked" and
    bypassed it on both the generic and VM routes.
  - The idle `thresholds` object validates against its own vocabulary, so
    `thresholds.enabled` (which had been lifted into the flat body and applied
    under an undocumented spelling) is a `400`; the flat `exclude_*` lists,
    which had no validation at all, now get the nested rules.
  - `ROS_OOM_BASE_BUMP` is bounded to `(0, 1.0]` and `ROS_OOM_MAX_BUMP` to
    `[1.0, 5.0]` at startup: `ROS_OOM_MAX_BUMP=16` used to reach a served 16×
    memory request.
  - The snapshot cost-rate lock follows the value in force. A stored tenant
    rate beats the env, so the field is no longer reported locked while the
    tenant's own rate is the one applied, and `DELETE …/cost-rate` is accepted
    so the org can be released onto the administrator's value.
  - An exported but empty environment variable is not an admin pin: every
    settings env lock (threshold, VM, quota, cluster-quota, idle, snapshot,
    HCP) now uses one `config.EnvPinned` predicate in both the overlay and the
    lock report, so `ROS_…=` can no longer refuse a tenant a value it did not
    replace.
  - The deleted Unleash surface (docs table, compose service, `.env.example`,
    Makefile target, ClowdApp pointer) is gone, the docs guards now fail on a
    mixed-case viper key with no `Config` field, and the housekeeper flags are
    bound once instead of through package vars nothing read.
- **Two surfaces, two identities: the pinned variation row, exclude arity, UUID
  identity, fractional restart counts and a sub-scale weight
  ([#1174](https://github.com/pgarciaq/ros-ocp-backend/issues/1174)):** fifteen
  V21 audit finding IDs (five P2, ten P3) across the tag-filter, list, ingest
  and digest paths.
  - Container and namespace lists ordered by a per-term variation key now sort
    on that term and engine's own stored row — both `medium` and the legacy
    `medium_term` spellings the kruize poller wrote — so the order matches the
    variation each row displays; the HCP container list follows the same pin.
    The dormant `recommendation_sets` reader keeps its divergent pin, now
    pinned by a test instead of a hardcoded route, so re-routing it cannot
    silently drop containers the count keeps.
  - Two exclude tag filters now mean "carries neither": each filter is negated
    on its own, matching the container and namespace lists, so the node, VM,
    PVC and cluster-quota endpoints drop a row carrying only one excluded
    value. The API exclude subqueries keep their org predicate, with a
    cross-org negative control.
  - `POST /internal/tags/sync` compares `cluster_uuid` as a UUID: two spellings
    of one cluster are a 400 duplicate instead of two competing tag maps for
    one namespace, a non-UUID value is a 400 rather than a 500, and the writer
    trims exactly what the validator trims.
  - A finite fractional `restart_count` — the metrics operator averages the
    samples — is rounded and kept instead of dropping the VM's whole row, and
    a non-finite container count parses as absent (0) instead of an
    implementation-defined extreme.
  - A positive off-hours weight below the fixed-point quantum no longer rounds
    the digest to zero and empty; node GPU groups report `data_days` only from
    containers that measured coverage, so an observed zero is coverage and an
    unset field cannot raise the group; an out-of-range PVC term window falls
    back to the documented default instead of reporting a saturated PVC
    healthy; and a keyset continuation seeks in the direction its page was
    sorted with.
  - CLI GPU digest writes persist the container's real workload kind, so a
    server-side recompute of `/gpu/mig` hashes item ids that join the container
    recommendation; the reship dedup reset is covered as tenant-scoped.

- **HCP advisory verdicts now follow one precedence order instead of cycle
  order, and two hosted-cluster reads stop merging unrelated farms
  ([#1170](https://github.com/pgarciaq/ros-ocp-backend/issues/1170)):** seven
  V21 audit findings on the W2/W3/W8 correlator and its read path:
  - `hcp_correlation_advisories` is unique on a key that carries no verdict, so
    when two rules claimed one window the last writer won. `window_h = 24 ×
    sleep_window_days` is a legal tuning, and for runs in `[00:00, 01:00)` UTC
    it made headroom's hourly window and sleep's daily window share one
    `window_start`; headroom wrote first, sleep's conditional update never
    matched, and headroom's 24h expiry outlived the day, so the sleep verdict
    was dropped again every day. Every ranked writer now goes through one
    guarded upsert with the order
    `review_unused_hosted_cluster > schedule_nonprod_sleep > do_not_add_workers_first`.
    The order is the key-grain asymmetry: sleep and zombie hold one day-key
    each, headroom holds 24 hour-keys re-served hourly, so the hour-keyed
    verdict yields to the day-keyed ones, and the more specific day-keyed
    finding keeps the window. `tune_noisy_webhook` stays outside the order
    (management-cluster-scoped, `hc_cluster_id = ''`). A withheld write is
    counted on `rosocp_hcp_advisory_verdict_collisions_total{kept,dropped}`,
    logged, and **is not counted as a firing** on `rosocp_hcp_advisories_total`.
    A stored verdict the running binary cannot rank is never displaced (it
    expires instead), so a rollback cannot clobber a newer deployment's output.
  - Zombie's corroborating `api_max_daily_requests` read and the H-leg sample
    read both omitted `cluster_uuid`, which is in the rollup's primary key, so
    one hosted cluster reported by two farms had both farms' counter bases
    appended into one series — `delta = last - first` then spanned two
    unrelated bases and a negative delta was clamped to `last`. Both reads are
    scoped to the candidate's own reporting cluster.
  - The same read ran before the still-known-and-on early-out, so every idle
    candidate that was going to be silent anyway paid for one org-prefix scan
    of `hosted_api_bucket_rollups` per hourly cycle. The early-out now precedes
    the read; migration `000242` adds an
    `(org_id, cluster_uuid, hc_cluster_id, le, collected_at)` index with
    `INCLUDE (source, verb_group, bucket_count)` so the read is index-only
    (the primary key's trailing `le` equality still forced a heap visit for
    every projected column).
  - The zombie candidate enumeration's incarnation bound was a correlated
    `MIN(observed_at)` subquery re-evaluating the snapshot table once per
    candidate per hour; it is one grouped aggregate joined once.
  - `zombie_api_source_1069_test.go` seeded only the current month's rollup
    partition while its fixture's window landed in the previous month for runs
    on the 1st before 18:00 UTC, so a single-test run then had nothing to read.

- **A deferred recommendation run now survives a restart, and a destroyed
  cluster's Kruize experiments are no longer orphaned
  ([#1183](https://github.com/pgarciaq/ros-ocp-backend/issues/1183)):** three
  V21 audit findings, each fixed at its mechanism:
  - The container digest fallback (`processContainerDigestFallback`) discarded
    the coverage `ParseAndDigestCSV` returns and never dispatched the container
    `IngestHook`s, so the HCP pin-miss tripwire read zero for a whole ingest
    path. It now dispatches the same hook set with the per-file coverage, and
    `production_requires_test.go` pins `hcp` requires-container (the omission
    that made the unsupported `hcp`-without-`container` combination look
    supported). Note: that combination cannot boot — `validatePluginDAG` fatals
    — so this is an invariant repair, not a reachable-defect repair.
  - A synthesized manifest's deferred run was owed by an in-memory timer alone.
    ADR-0165 commits the Kafka offset at the pipeline tail, so a restart between
    a failed attempt and its retry lost the cycle until an unrelated upload.
    The obligation is now a `pending_manifest_recommendations` row written when
    the run is deferred and rehydrated at startup; it also covers the case that
    armed no retry at all — a manifest still incomplete when the quiet period
    expired — which used to look like success. Rows clear on success and are
    abandoned after an hour without renewal.
  - `cleanupClusterAnalytics` deletes in independently-committed batches and the
    experiment names come from the `workloads` rows it deletes last. Names were
    resolved before the cleanup (#1008) but only into memory, so a failure
    inside the `workloads` step, or process death before the delete loop, left
    the experiments in Kruize forever: the replayed destroy event could not
    resolve names whose rows were already gone. Resolved names are now staged in
    `kruize_experiment_deletions` before the cleanup, read back after it, and
    cleared once the deletes have run. Staging failure fails the attempt (the
    destroy is replayed) rather than running a cleanup whose names are
    unrecoverable.

- **Batch ingest no longer loses a file's data to auxiliary work, a disabled
  domain, or a re-drive
  ([#1171](https://github.com/pgarciaq/ros-ocp-backend/issues/1171)):** twelve
  findings from the V21 audit, each fixed at its mechanism:
  - The business-hours prune in both manifest batch constructors runs on a
    best-effort path, but its failure aborted construction — so a cluster with
    no enabled schedule lost the whole file's container/namespace digests, the
    file stayed un-done, and the retry repeated the loss. The prune failure is
    now auxiliary: the primary digests commit, the files are marked done, and
    the degradation is recorded on `ingest_hooks_failed` (including on the
    all-files-done replay and no-rows exits, where nothing else would surface
    it).
  - `ROS_DISABLED_PLUGINS=namespace` did not stop namespace ingestion: the
    batch gate skipped, then the per-file native path ingested the same files
    and kept only the last part of a split day. The gate now sits in the
    per-file entry point, so a disabled domain writes no digest and no quota
    snapshot for any server path.
  - A container or namespace CSV whose rows were ALL rejected looked like a
    successful empty file — the day vanished from recommendations with no
    error. It is now a parse failure naming the rejected count; header-only
    files stay a no-op.
  - The namespace quota writer issued one autocommit upsert per key in map
    order with no retry, so a 40P01 from concurrent flushes failed the whole
    flush. It now sorts by the unique index and retries (see
    `docs/agents/db-upsert-safety.md`).
  - Staged-run cleanup rode as a removable domain instead of failing the file;
    it now rides the fatal cause so a failed delete is retried, not ignored.
  - Staging cleared the sample maps but not the coverage set or the namespace
    quota aggregate, so both grew with the file set rather than the batch.
    Coverage is now cleared at the boundary and rebuilt from the staged rows
    finalize already streams (no extra query); quota aggregates flush at each
    boundary, exact under the writer's `GREATEST`.
  - Business-hours digests were exempt from the duplicate-interval collapse, so
    a re-uploaded or overlapping part double-counted the BH digest while the
    all-hours digest collapsed it and the two schedules disagreed. Both dedupe
    now, and the stream path dedupes ahead of both schedule appends.
  - The staging log printed the per-chunk `queued` count, which resets every
    1000 rows, so a 1,500-row boundary logged 500.
  - A node re-drive without `gpu_uuid` erased a previously captured
    `node_gpu_cards`/`node_gpu_cards_physical` in both writers (server and
    `librobne/pgdigest`, i.e. `robne ingest`). Both keep the stored count and
    only clear the physical marker when the incoming row supplies its own.
  - The four hosted rollup upserts (`hosted_api_tax_rollups`,
    `hosted_api_bucket_rollups`, `hosted_nodepool_rollups`,
    `hosted_worker_pressure`) accepted a redelivery of an older snapshot,
    regressing the stored window for every downstream delta/p99 read. Each now
    keeps the freshest (`>=` so a same-instant re-emit still refreshes).

- **Grouped lists answer CSV on every route
  ([#1222](https://github.com/pgarciaq/ros-ocp-backend/issues/1222)):** a
  request carrying both `group_by[...]` and `format=csv` reached the grouped
  branch, which ignored the format and served the grouped JSON body with a
  `200` — so a caller downloading a report received `application/json` from
  `/nodes`, `/nodes/utilization`, `/gpu/timeslicing`, `/gpu/mig`, `/vm` and
  `/hcp`, while `/savings-summary` refused the pair with its own `400`. All
  eleven grouped surfaces now export `text/csv`, one row per group, with the
  group keys as columns plus the group's `count` and its money `value`/`units`
  pair (`/pvcs`, `/quota`, `/cluster-quota` and `/snapshots` keep their flat
  columns because their group row *is* the flat row type). The two grouped
  readers that never raised the export window (`gpu/timeslicing` and the two
  HCP group readers) now widen to `RECORD_LIMIT_CSV` and drop `offset`, so the
  file is the whole set rather than one JSON page, and every early empty
  branch that answered JSON answers a header-only CSV with the grouped header.
  `openapi.json` carries the `text/csv` 200 and the row shape, and the pin
  table in the CSV census now requires each grouped route's disposition to name
  a test that exercises it.

- **Storage digests no longer double-count a re-delivered file
  ([#1166](https://github.com/pgarciaq/ros-ocp-backend/issues/1166)):**
  `daily_pvc_digests` was written one storage CSV at a time with an additive
  `ON CONFLICT` clause (`sample_count + EXCLUDED.sample_count`, the mean
  re-weighted from the stored row), so applying the same file twice doubled the
  day: a file that committed and then died before its done-mark was re-driven as
  two applications (`4 → 8` samples, measured), and a re-upload under a new
  manifest — a KMO uninstall/reinstall delivers the same month again — did the
  same while blending the means. A manifest's storage CSVs now digest in ONE
  batch and the write REPLACES the
  `(cluster_uuid, namespace, persistentvolumeclaim, bucket_date)` row. The
  split-part sum happens in the accumulator before the write, so two files
  carrying disjoint hours of one day still produce the complete day
  (`5 + 7 → 12` samples, mean `1583`). A replay re-processes its files as a set —
  the batch skips only when every file in it is done, because digesting the
  un-done subset alone would replace a complete day with half of it. The robne
  CLI's PVC writer (`librobne/pgdigest`, `--output`) carries the same replacement
  clause, so a CLI re-run and server ingest agree on a day; the quota writers
  keep their `GREATEST`/`LEAST` merge. No schema
  change. Cost: none at runtime — the manifest path makes one digest transaction
  where it previously made one per file, and peak ingest memory is the union of
  `(namespace, pvc, day)` keys across the manifest's storage files, which is the
  key set a split file already spans.

- **The pre-normalization script's batch is bounded by the batch size again
  ([#1185](https://github.com/pgarciaq/ros-ocp-backend/issues/1185)):**
  `scripts/pre-normalize-workload-type.sh` — the operator step `000152`'s own
  warning names, and which `docs/operations/large-table-migrations.md`
  describes as bounded — selected its batch by bare `ctid`. A tuple address is
  local to its physical relation and repeats in every partition, so on the four
  partitioned participants the `BATCH`-row select was joined by an `UPDATE` that
  matched a row at that address in **every** partition: a `BATCH=1` step on a
  two-partition table reported `UPDATE 2`, and the real bound was
  `ROS_NORMALIZE_BATCH_SIZE × populated partitions` — 24× the advertised lock
  footprint on a two-year install. The statement now selects and joins by
  `(tableoid, ctid)` and re-applies `workload_type != lower(workload_type)` to
  the update target, which also stops it rewriting already-normalised rows at a
  colliding address and makes the reported count the rows that actually
  changed. Cost: none at runtime — the script runs once per install, offline,
  and the change trades fewer, wider statements for more, narrower ones
  (measured on a three-partition fixture at `BATCH=1`: 3 batches before, 9
  after; at the default 10000 both are one batch).

- **The snapshot cost rate is served as the decimal the tenant typed
  ([#1216](https://github.com/pgarciaq/ros-ocp-backend/issues/1216)):**
  `GET /recommendations/openshift/settings/snapshot` served
  `cost_per_gib_month_usd: 0.07000000029802322` for a `$0.07`/GiB-month rate.
  The column was the last money column stored in a binary float (`REAL`), and
  the driver widened the float32 to float64 on scan. It is now
  `numeric(12,6)` (migration `000239`, which rounds every stored rate back to
  six decimal places), and the class is the one
  `000074_savings_usd_to_cents` ruled on — a rate needs sub-cent granularity
  that integer cents would lose, so the decimal type is the fix rather than
  cents. The `-1` unset sentinel and a deliberately chosen `0.05` are
  unchanged, and no Go code changed: `numeric` scans into the same `float64`
  the engine already reads. Cost: none at runtime — the column appears in no
  SQL arithmetic and the table holds one row per org.

- **List `notification_codes` arrive in one order
  ([#1193](https://github.com/pgarciaq/ros-ocp-backend/issues/1193)):** the
  merged array on a container recommendation row was built by ranging the
  terms map, so its order was Go's map-iteration order: two identical requests
  for the same row answered `[1, 9, 77]` and `[77, 1, 9]`, and a client diffing
  responses saw a change where nothing changed. The merge now sorts, which is
  the whole contract the field has — the set is the answer, the order never
  was. `notification_codes` is the same set as before; only the order is
  pinned. Cost: one sort over at most a handful of `int16` per row, no change
  to the response bytes.

- **Every settings DELETE answers `204 No Content`
  ([#1192](https://github.com/pgarciaq/ros-ocp-backend/issues/1192)):** the
  settings family split on the delete answer by history rather than by rule.
  `quota`, `cluster-quota`, `idle-detection`, `hcp-correlation`, the generic
  `settings/terms` and `settings/vm/terms` removed the org overrides and then
  read them back, answering `200` with the reset configuration, while
  `snapshot`, `vm`, the threshold routes and business hours answered `204`. The
  public contract already said `204` (the configuration page lists
  `/settings/vm/terms` and `/settings/terms` in its reset table), five of the six
  spec entries said `204`, and koku answers `204` on every DELETE, so the six
  handlers were the deviation, not the document. All six now answer `204` with no
  body; the restored values are read from `GET`, where they were always
  documented. The read-back also disappears from the delete path, so a failed
  response read can no longer answer `503` for a delete that already committed —
  the recalculation each route owes its PUT sibling still fires first. Guards:
  each domain's test asserts `204` and then asserts the reset through `GET`, and
  the settings write-ordering test drops its delete read-back case. Cost: one
  fewer database round trip per settings reset (`2 → 1` queries on the five
  read-back routes) and one settings payload of response bytes fewer; no other
  runtime change. `openapi.json` changes one entry (`settings/terms` DELETE
  `200` → `204`).

- **Every operation documents a status code its handler can answer
  ([#1192](https://github.com/pgarciaq/ros-ocp-backend/issues/1192)):** a body
  that validates against `ErrorResponse` made any `5xx` look reviewed, so the
  documented codes and the returned ones had never been compared. Compared now:
  111 operations, 73 corrected. The `400`/`401`/`403` halves were missing
  almost everywhere — the identity middleware answers `401` on every operation
  and no handler mentions it, the query gate answers `400` before any handler
  runs, so 39 operations gained `400` and 59 gained `401`. Three smaller truths
  surfaced with them: the namespace list has no CSV rendering, so its three
  aliases answer `406`; `PUT /settings/terms` and `PUT /settings/vm/terms`
  answer `422` when a term is locked by an environment variable, and only the
  latter documented it; and six operations lost a `500` no code path produces —
  five whose handler had always answered `503` (`fleet-summary`, `pvcs`,
  `snapshots`, `settings/snapshot` on both verbs), and
  `vms/{vm_name}/history`, whose `500` died in the change below.

  The other direction was the substantive one. Nine handler sites across eight
  operations answered a bare `500` for a failed read — seven of them with the
  family's own message, `unable to fetch records from database`, which fifteen
  sites elsewhere already paired with `503` — and IQE's `test_apispec.py`
  already treated `503` as the acceptable code for a failed read. A read that
  failed because its store is unreachable is a dependency failure, not a handler
  defect — Koku says the same in its own codes (`424 Failed Dependency` from
  middleware when the connection drops, `503` when a settings read fails). Those
  nine sites now answer `503`; `500` survives on exactly two operations where a
  handler really produces it (`/vm` when the pagination cursor cannot be built,
  `/instance-types` when a resolved cluster id is not a UUID). Net: 170 response
  entries added and 6 removed across 73 operations, so each operation's set now
  matches the code.

  Three guards, each derived from the document or the source so a new route is
  covered without editing them: a census joins the route table to each handler's
  reachable status literals (`file:line` evidence) to `openapi.json` and fails in
  both directions — a code the handler can answer and the document omits, and a
  code the document lists with no handler path and no middleware producing it; an
  invariant test refuses `500` beside `unable to fetch records from database`
  anywhere under `internal/`; and a body check requires every documented
  `4xx`/`5xx` to resolve to an `application/json` schema, since an error entry
  that exists without a shape is the disguise this whole change removes. All three
  were mutation-checked, from both sides: reverting one handler fails each for its
  own reason, naming `handlers_namespace_history.go:52` and the operation, the
  document was also tampered with directly — a deleted `503` entry and an added
  dead `500` each fail the census — and stripping one `503` body fails the body
  check naming that operation. The census attributes a route by its handler's
  runtime name where that name is exact, and by the registration site where the
  toolchain names an inlined factory after the function that mounted it (Go
  1.26, the version `go.mod` pins, names all fifteen `/settings/{type}` routes
  after `RegisterThresholdSettingsRoutes`; resolving that would union three
  handlers into every route). Four internal service-account routes keep their
  `500` on purpose and are tracked separately
  ([#1197](https://github.com/pgarciaq/ros-ocp-backend/issues/1197)): their
  error is not a classified read failure, so the answer needs a dependency-error
  check rather than a constant swap. Cost: document only at runtime, no
  per-request work; `openapi.json` grows 596,991 B → 633,574 B (+170 response
  entries, −6, +36.6 KB), and the nine flipped sites answer the same body on the
  same branch one constant later.

- **One term vocabulary on every operation, and a settings enum that matches
  the enabled plugins
  ([#1191](https://github.com/pgarciaq/ros-ocp-backend/issues/1191)):** the
  shared normaliser accepts `short`, `medium`, `long` and the `_term` aliases on
  every route that reads a term, but the document disagreed with itself — four
  operations documented three bare values, two documented three `_term` values
  and eight documented no enum at all — so a client generated from it rejected
  values the server answers `200` for and had no vocabulary on the operations
  the UI opens most. All 21 term parameters now document the same six values in
  the same order, and the descriptions that named only the `_term` spelling name
  both. Separately, `recommendation_type` on `GET`/`PUT`/`DELETE
  /settings/terms` was authored as six plugin names while the handler validates
  against the *enabled* `TermProvider` plugins, so a generated client offered
  names that answer `400` once an operator disables a plugin. Those three
  parameters now carry `x-plugin-enum: term-provider`, and the serve filter
  narrows the served enum to the plugins enabled for that trait, in authored
  order, leaving the cached authored document untouched (an unknown token or a
  malformed enum is served as authored rather than guessed at). Guards: a census
  over the spec and `queryvocab` fails in both directions on a term parameter
  added or dropped, a pin keeps the authored enum equal to the registered
  `TermProvider` names, and a serve-filter walk over each of the six plugin
  states requires the served enum to be exactly the enabled set. Cost: document
  only; `openapi.json` grows 593,982 B → 597,224 B (21 enum values plus two
  prose paragraphs), the served copy is byte-for-byte the authored content when
  every plugin is enabled, and the filter adds one pass over three parameters
  per request with no copies in that state.

- **A path in the served spec is a path the process can answer
  ([#1194](https://github.com/pgarciaq/ros-ocp-backend/issues/1194)):** three
  config switches remove routes while the owning plugin stays enabled —
  `ROS_VISUAL_INSIGHTS_ENABLED` (seven documented paths),
  `ROS_HOURLY_NODE_DIGESTS_ENABLED` (the node hourly-utilization path) and
  `ROS_HOURLY_VM_DIGESTS_ENABLED` (the VM hourly-activity path) — and
  the served OpenAPI document filters only on `x-plugin-required`, so a deployment with a
  switch off advertised paths it did not register. The request reached Echo's
  default `404` page instead of the `not_found` error body the operation
  documents. Those seven operations now carry
  `x-requires-config: [<switch>, ...]`; the serve filter withholds a path when
  any named switch is off (an unknown token withholds, so a typo fails closed
  rather than promising a dead path), and a request that still arrives answers
  the documented `not_found` body with the environment variable named in
  `message`. Both halves are derived, not restated: a guard reads the
  registrations in `internal/api/router.go` and `internal/plugins/*/plugin.go`,
  maps each config accessor to its token, and fails when the source, the
  `configGatedRoutes` table and the spec's `x-requires-config` disagree — so a
  new gated registration cannot ship undeclared. `info.description` documents
  the second marker beside `x-plugin-required`. Cost: document only; the served
  `openapi.json` grows 592,378 B → 593,982 B, and the filter adds one map
  lookup per operation per request to the spec endpoint.

- **Every success schema now describes the body its handler sends
  ([#1190](https://github.com/pgarciaq/ros-ocp-backend/issues/1190)):** twelve
  `PUT`s under `/settings/*` documented their `200` as `{"type": "object"}`, so
  a generated client decoded a successful settings write as an empty type and a
  validator could not reject anything — while each of those handlers answers
  the object its `GET` beside it serves, because it reads the settings back
  after writing them. `savings-summary` typed its `200` as `SavingsSummary`
  alone, but `group_by[idle_state]` answers `FleetSavingsByIdleStateResponse`
  and `group_by[tag:<key>]` answers `FleetSavingsByTagResponse`, neither
  carrying the five required fields; the three bodies are now a `oneOf` with
  `group_by` named as the selector. Two shapes were bare below the top level,
  where the GET-only floor could not see them: the nine VM settings subsections
  (five new schemas, four reused) and the snapshot row's code-keyed
  `notifications` map (`NotificationEntry`). Snapshot settings had also
  drifted — the `PUT` schema omitted `inventory_fresh_hours` and carried a
  description on only one of its seven fields — so both verbs share
  `SnapshotSettings`. Two guards pin it: no
  2xx JSON schema may be a bare object on any verb, and a `PUT` answering `200`
  must describe the same body as its `GET`. Cost: document only; the served
  `openapi.json` grows 585,625 B → 592,378 B.

- **The success-schema guard now follows `$ref`, so nested component fields
  describe their bodies too
  ([#1195](https://github.com/pgarciaq/ros-ocp-backend/issues/1195)):** #1190
  closed the bare object at the operation boundary, but its walker stopped at
  `$ref`, leaving 13 bare fields in eight shared components reached by 12
  operations: node `metrics`, both daily-digest item shapes and seven
  code-keyed `notifications` maps, the two quota explanation objects, and the
  open `HCPAdvisory.details`. The 12 derivable fields now point at
  `NodeUtilizationMetrics`, `NodeDailyDigestItem`, `QuotaExplanationAPI`,
  `ClusterQuotaExplanationAPI` or the existing `NotificationEntry`; `details`
  is explicitly free-form (`additionalProperties: true`) because the handler
  carries per-verdict keys rather than one fixed struct. Required fields match
  the Go `omitempty` tags, the two digest maxima are nullable, and the
  explanations stay optional-by-field rather than acquiring a false `required`
  list. The guard resolves local references with a cycle guard and reports a
  bare field at its canonical `#/components/schemas/...` address; its
  reachable-component floor is measured from the 165-component closure.
  Mutation-checked by restoring the bare node `metrics` object, which fails
  naming `#/components/schemas/NodeUtilizationDetailRec/properties/metrics`.
  Cost: document and tests only; `openapi.json` grows 722,315 B → 727,967 B.

- **The published spec now advertises CSV on all 11 lists that serve it
  ([#1223](https://github.com/pgarciaq/ros-ocp-backend/issues/1223)):** the
  route vocabulary accepted `format` on 27 operations but the document carried
  it on only 16. The eleven omissions were the legacy and singular namespace
  lists, cluster quota, both GPU lists, MachineSets, PVCs, quota,
  `savings-summary`, snapshots, and the VM-history export, so a spec-driven
  client could not discover their CSV surface. Each now uses the established
  `json`/`csv` parameter, naming the `RECORD_LIMIT_CSV` cap and the
  `offset`-ignored rule, and the query-parameter golden records it. A new
  reverse vocabulary→document census fails when any route that accepts
  `format` omits it, while a focused shape test pins the eleven descriptions
  and enums. Cost: document and tests only; `openapi.json` grows
  727,967 B → 731,476 B.

- **The node card-inventory read costs one index probe per node, not the
  cluster's whole window
  ([#1189](https://github.com/pgarciaq/ros-ocp-backend/issues/1189)):** #1163
  made "the latest digest day wins" the rule, and the read that answers it
  scanned every node-day in the term's window — `DISTINCT ON (node)` over the
  window's rows — so its cost grew with the window and the cluster's node count
  at once: 28 ms at 1,000 nodes over 30 days and 95 ms over 90, paid once per
  cluster per node-list page and twice per recommendation cycle. It also read a
  whole cluster to answer for a single node: the detail page's read, and each
  page of node triples. Every caller already holds the nodes it is about to
  price — a page's triples, the recommendation query's container→node map, the
  detail page's one node — so `QueryNodeGPUCards` now takes that set and probes
  each node once with a backward index scan and `LIMIT 1`; an empty set issues
  no query and there is no "every node" mode. Cost: 28.2 ms → 5.5 ms at 1,000
  nodes over 30 days and 95.3 ms → 5.2 ms over a 90-day window, 1.4 ms → 1.2 ms
  at 200 nodes, and on a 5,000-node cluster 157 ms → 0.30 ms when the 16 GPU
  nodes are named (12.5 ms when all 5,000 are); rows touched fall from one per
  node-day to one per node, and the rows touched no longer change with the
  window's length. Measured min-of-20/30 interleaved on a production-shaped
  month partition (150,000 node-days across 20 tenants). No new index, and no
  number changes: the inventory map is only ever read at the nodes passed in.

- **GPU savings are bounded by the cards a node has now, once
  ([#1163](https://github.com/pgarciaq/ros-ocp-backend/issues/1163)):** the
  bound on "how many cards can this node's time-slicing save" had five owners
  and four multipliers. `QueryNodeGPUCards` applied `MAX(node_gpu_cards)` over
  the window, so a node that dropped from four cards to one still reported four
  cards' worth of savings; the node-wide count was copied onto **every** model
  group, so a two-model one-card node claimed a card twice; the whole
  computation ran once **per term** and the grouped cluster list sums the term
  rows, so one node's cap was counted three times; and the same column carried
  physical cards on UUID days and advertised slots — `cards × replicas` on
  exactly the time-sliced nodes the bound exists for — on days without UUIDs, so
  a window straddling that rollout summed two units. The definition now lives in
  one place, `librobne/gpu.NodeGPUCardsNow`, consumed by the persist path, the
  live node list and the robne CLI: the **latest** digest day wins rather than
  the window maximum, only a count the writer marked physical is a card count
  (new column `node_gpu_cards_physical`, migration `000238`, no backfill — the
  UUID set is gone once the day is aggregated, so a pre-upgrade row reads
  unknown rather than as a number that may be slots), an allocatable count is
  never a card count, a MIG day's slice UUIDs are not cards, and an unknown
  inventory bounds to one card. `BoundNodeTimeslicingRecs` then applies that one
  claim per node: it is apportioned across the node's terms by demand and each
  term's share across its models by the same rule, so `Σ_models × Σ_terms` is
  the node's card count instead of six claims on a one-card node, and the
  Tier-B per-card rate divides by verified physical card-days only. A node-day
  whose newest digest has an empty `gpu_model_name` no longer erases the model —
  and the MIG recommendation with it — since the model now comes from the newest
  row that carries one. Cost: the inventory read now touches the whole window
  to find each node's latest day, where the window maximum it replaced
  aggregated two columns without a sort — measured min-of-30 on a
  production-shaped month partition (150,000 node-days across 20 tenants,
  30-day window): 2.1 ms → 2.7 ms for 200 nodes (6,000 node-days) and 8.9 ms →
  27.8 ms for 1,000 nodes (30,000 node-days). A supporting index
  `(org, cluster, schedule_type, node, bucket_date DESC)` was measured and
  rejected: it cannot serve this ordering (a backward scan of it flips
  `bucket_date` too), the planner does not choose it for the ascending
  ordering either, it left the 1,000-node read unchanged and doubled the
  200-node one (2.7 → 5.1 ms), cost no measurable write throughput, and added
  79 B of index per node-day. That whole-window read does not ship: #1189
  replaced it with one index probe per node before the release, so the inventory
  now costs less than the window maximum it replaced. Row-level savings that were
  overstated on multi-model, multi-term or card-removal clusters are now lower,
  which is the point.

- **Freed-CPU savings are re-derived exactly, not from the truncated cores
  000228 repriced
  ([#1164](https://github.com/pgarciaq/ros-ocp-backend/issues/1164)):** the
  cluster-quota writer stored `capacity_freed` as whole cores and divided
  `CapacityFreed.CPUMillicores` before storing it, so a 1500 mC saving recorded
  `1` and a 900 mC saving recorded `0`, which the nullable helper turned into
  `NULL`. `000228` renamed the column to millicores and multiplied the whole
  cores by 1000, which preserved the truncation: repricing that row before the
  next recommendation cycle shows 1000 mC instead of 1500. Both operands —
  `cpu_request_hard` and `cpu_request_recommended` — were written in exact
  millicores all along, so migration `000237` re-derives the saving as their
  delta, which is the identity the writer itself uses (`hard > 0`, `rec > 0`,
  `rec < hard`, `0` → `NULL`). It repairs truncated values and, deliberately,
  the sub-1000 mC savings the truncation destroyed outright, which had been
  reported as no saving at all. The predicate is the writer's own invariant, so
  the migration is a no-op on a fresh install, touches no row the current writer
  produced, and re-running it updates nothing. Rows with an unusable operand
  pair keep their value and are counted by the census documented in the
  migration. The down migration is a deliberate no-op: nothing distinguishes a
  legacy row from a correct one, and re-truncating would restore the defect it
  removes.
- **A completed reship no longer turns its own placeholder into a disabled
  cluster override
  ([#1161](https://github.com/pgarciaq/ros-ocp-backend/issues/1161)):** an
  org-level schedule change marks every cluster reship-pending, and with no
  cluster row to re-arm the marker inserted one. Completing the reship only
  cleared `reship_pending_since`, so the row survived and the settings reader —
  which told a marker from an override by row shape *and* that flag — served it
  as a deliberate `enabled: false` cluster schedule. Every cluster without its
  own override stopped producing **business_hours** digests, and a later cluster
  PUT that omitted `enabled` inherited the false (`202 {"enabled": false}`). The
  new `reship_marker` column records "this row is system state" on the row
  itself: readers ignore it, `ClearReshipPending` deletes it, a customer write
  replaces it, and shape is no longer used as identity anywhere (the #1068
  distinction — a real disabled override wins over an org default — is
  preserved and still covered). Migration `000236` backfills the markers earlier
  releases left behind; on a pre-000236 deployment, re-PUT the org schedule once
  after upgrading so the affected clusters reship their historical
  business-hours digests. Cost: one boolean per scanned row replaces the four-field
  shape comparison on the read path; one PK-indexed delete per cluster at reship
  completion.
- **A VM with one idle and one busy GPU is no longer resized to a CPU-only
  instance ([#1160](https://github.com/pgarciaq/ros-ocp-backend/issues/1160)):**
  `remove_gpu` speaks for the worst-scoring device, and with an idle card beside
  a busy one the idle card wins — but `RequireGPUInstance` was decided from that
  action alone, never from the active count. The recommendation therefore said
  `recommended_gpu_action: remove_gpu` and `gpu_count: 1` while naming a
  CPU-only instance type, so applying it removed the GPU the workload was still
  using. The flag now consults the active count, and the equal-size shortcut
  applies the same rule instead of copying the current GPU type: the
  recommended instance carries a GPU if and only if the recommendation still
  requires one. Applies to the server, the `robne` CLI and the packaged
  `librobne` copy.
- **`duration_in_hours` reports the window the p95 was computed over
  ([#1155](https://github.com/pgarciaq/ros-ocp-backend/issues/1155)):** both
  detail builders read a fixed `24` / `168` / `360` table, so an org or
  `ROS_TERMS_*` override of `/settings/<family>/terms` moved the recommendation
  but not the duration the response described — a medium term computed over 10
  days still said `168`. The container detail, the namespace detail, the
  namespace list's fat rows and the C2 cluster detail now resolve the owning
  family's terms once per request through the existing 60-second
  `LoadTermConfigCached` (falling back to the plugin's own table, never a
  literal) and report `window_days × 24`. The namespace surfaces also stopped
  reading the **container** family: the namespace recommender resolves
  `recommendation_type=namespace`, so `meta.min_data_days` and the per-row
  durations follow namespace overrides too. Shipped values stay
  byte-identical (`24` / `168` / `360`; the map remains the fallback for a
  caller that passes no config), and the field's meaning is now documented as
  effective rather than constant. Cost: none at runtime — one cached term
  read per request on a warm cache (0 extra queries), one small
  `org_recommendation_terms` query on a cold one; response bytes unchanged.

- **The fleet heatmap's `meta.data_window` follows the node term config
  ([#1153](https://github.com/pgarciaq/ros-ocp-backend/issues/1153)):** the
  label came from a fixed 1 / 7 / 15 switch, so an org override of
  `/settings/node/terms` (or a `ROS_TERMS_NODE_*` admin value) moved the p95's
  real window while `data_window` kept describing the shipped one — the field
  claimed 7 days for a p95 computed over 10. One cached
  `LoadTermConfigCached(..., "node")` read per request now derives it from the
  effective term, falling back to the plugin's own table (never a literal) if
  the config is corrupt or partial. Shipped values are byte-identical
  (`1 day` / `7 days` / `15 days`); the cache is the same 60-second org+type
  entry the hourly routes already read, so no new query on a warm cache.

- **Hourly heatmaps follow the term and stop at the data, not the calendar
  ([#1147](https://github.com/pgarciaq/ros-ocp-backend/issues/1147)):** both
  hourly series routes (`/vm/hourly-activity`, `/node/:id/hourly-utilization`)
  read `report_date >= now() - days` with `days` defaulting to 14, and the ROS
  UI sent a hard-coded `days=14` — so a VM on `long_term` was drawn from 14 of
  its 30 evidence days, and any cluster whose hourly write path had stopped
  (a paused lab, an image predating the feature) answered `200` with an empty
  series while the rows sat inside retention: the heatmap showed "no hourly
  data" for entities that had it. Both routes now accept `term` (flat or
  `filter[term]`) and widen the window to that term's lookback — VM 7/15/30,
  container family 1/7/15 — with a floor on the narrow end (one week since
  [#1150](https://github.com/pgarciaq/ros-ocp-backend/issues/1150)), capped at
  the 90-day retention;
  an explicit `days` still wins and an unknown `term` is a `400` naming the
  valid values. When the anchored window is empty and the entity has older
  rows, the same-width window is re-anchored to the entity's newest
  `report_date` instead of returning an empty series. `meta` gains
  `window_start`, `window_end`, `latest_report_date` and `stale` so a client can
  caption a re-anchored window rather than present it as current; the UI renders
  a fetch failure as an error instead of the empty state. The happy path is
  unchanged: one query when the anchored window has rows, and the `max
  (report_date)` probe runs only on the empty path, served by the existing
  `(org_id, cluster_uuid, [namespace,] name, report_date, hour)` unique index.
  Cost: VM heatmap on a 30-day term 408 → 408 rows (unchanged width for the
  `days=30` callers), one extra `max(report_date)` index probe only when the
  window is empty; UI request bytes −14 `days` +`term` unchanged in size.


  ([#1146](https://github.com/pgarciaq/ros-ocp-backend/issues/1146)):** the
  PVC plugin declares `MaxWindowDays() = 365` and the terms route validates
  against it, but the table was created in `000026` with a type-agnostic
  `CHECK (window_days BETWEEN 1 AND 90)` that no later migration relaxed. A
  `PUT /settings/terms?recommendation_type=pvc` of 91–365 days passed
  validation and then failed the `INSERT`, which the handler maps to `503
  {"message":"database error"}` — a 5xx for input the API had just promised was
  valid. Migration `000235` widens the CHECK to the global plugin maximum
  (365); the handler remains the per-type authority and still answers `400`
  naming the plugin's real bound above it. The down migration refuses to
  restore the 90 cap over rows the widening made legal rather than clamping or
  deleting tenant configuration.

- **A term-settings PUT no longer deletes the locked term's stored row
  ([#1145](https://github.com/pgarciaq/ros-ocp-backend/issues/1145)):** both
  term PUTs (`/settings/terms` and `/settings/vm/terms`) began with a `DELETE`
  of every row for the org and recommendation type. A payload may not name an
  administrator-locked term (that is the `422`), so the only save a client could
  make omitted it — and the delete removed the omitted term's row. While the
  lock was in force the loss was invisible, because the env override wins on
  read; it surfaced when the env var was removed and the tenant's window,
  `min_data_days` and decay had become plugin defaults. PUT now upserts only the
  submitted terms; `DELETE` remains the reset verb and still clears every row
  for the type. Both routes behave the same. A regression test locks one term,
  saves the others, and asserts the locked row keeps its seeded values and is
  served again once the lock is removed.

- **The notification catalog names every code the engine emits
  ([#1142](https://github.com/pgarciaq/ros-ocp-backend/issues/1142)):**
  `GET .../notification-codes` and its `filter[plugin]` are derived from two
  hand-kept tables, and both had drifted from the emitters. Code **83**
  `NODE_HOSTED_SCOPE` is appended by the node plugin under hosted topology but
  was missing from `pluginCatalogCodes["node"]`, so `filter[plugin]=node` never
  returned it. Code **78** is appended by the GPU plugin for multi-GPU
  recommendations but had no `Definitions`/`CodeNames` row and no
  `notification_code_definitions` seed, so the API served a code with no name or
  severity and `filter[plugin]=gpu` could not return it at all. 83 is now in the
  node set and 78 is `GPU_MULTI_DEVICE` (INFO) in Go and in the seed data
  (migration `000234`). A source-reading guard resolves every `Notif*` constant
  in the module and fails when a plugin package references a code its catalog
  filter omits, or when a code has no definition — the number-only catalog table
  cannot catch either.

- **The OpenAPI presence model can no longer void a declared `required` field
  ([#1135](https://github.com/pgarciaq/ros-ocp-backend/issues/1135)):**
  `specViolations` subtracted the 53-name optional-field allowlist from every
  schema, so an allowlisted name a component listed in `required` was never
  checked — 41 entries across 28 components, including `count` on
  `QuotaListMeta`, `locked_fields` on `ThresholdSettings`, `id` on
  `Recommendations` and `machineset_name` on `MachineSetRecommendation`. The
  allowlist now applies only where it is needed: to schemas that declare no
  `required` array and so cannot express optionality. An explicit `required`
  always wins, and a present-but-empty `required` array now means "nothing here
  is required" instead of silently falling back to "every declared property is
  required". `TestOpenAPIOptionalPropertyFields_NeverVoidsRequired` walks every
  component and proves each `required` name is reported when missing; the
  nested `meta` objects of the quota, cluster-quota, quota-trend, node-hourly,
  GPU-timeslicing-history, VM-history and namespace-history lists are validated
  too, so 40 of the 41 entries have a live test behind them
  (`TermSettingsRequest.terms` is a request body; request validation stays out
  of scope per #1052). Test-only: no handler or wire change.

- **Pool construction can no longer hang forever on a stalled database peer
  ([#1122](https://github.com/pgarciaq/ros-ocp-backend/issues/1122)):** a
  `go test ./internal/services/` run leaked one goroutine through the
  `goleak` check with no failing test — `createIdleResources.func1` parked in
  `pgconn.(*MultiResultReader).ReadAll` under `setStatementTimeout`. Reading the
  vendored pool against that stack named the mechanism: `ROS_DB_MIN_CONNS=2`
  makes `pgxpool` spawn connection constructors, `initPool` passed
  `context.Background()`, and pgconn applies `ConnectTimeout` to the dial and
  startup handshake but **not** to the `AfterConnect` hook, which runs
  afterwards with the caller's context. A peer that completes startup and then
  stops answering (a paused Postgres, a stalling proxy, a dead port-forward's
  half-open socket) therefore parked the constructor and its socket forever —
  `pool.Close()` could not reclaim them. Both phases are now bounded by
  `ROS_DB_CONNECT_TIMEOUT_SECS` (default `10`, non-positive falls back to the
  default; there is no unbounded setting): the value sets
  `ConnConfig.ConnectTimeout` for dial/TLS/auth and is passed explicitly to the
  session-setup hook. Session setup still costs exactly one round trip — the
  `SET statement_timeout` the hook always sent, with a deadline added. The
  regression tests drive a fake PostgreSQL through the production config
  builder: one server completes startup and swallows the `SET`, one never
  answers startup, and both are released within the bound.

- **The image workflows stop republishing for commits that cannot change the
  image
  ([#1138](https://github.com/pgarciaq/ros-ocp-backend/issues/1138)):**
  `publish-quay.yml` triggered on anything outside `docs/`, `*.md` and
  `mkdocs.yml`, and `image-smoke.yml` on a hand-kept include list that contained
  `internal/**`; neither could distinguish a commit that alters the image from
  one that cannot, so an `internal/api/*_test.go`-only push built and pushed a
  multi-arch (amd64+arm64 via QEMU) image — 14m08s measured for one such commit
  (run 47908041896). Both workflows now trigger on the `.dockerignore` allowlist,
  which is what the build actually consumes: `Dockerfile` decides the context,
  `go build rosocp.go` is the only compile step, and the runtime stage copies
  `migrations/`, `openapi.json` and `resource_optimization_openshift.json`. That
  is why "skip docs and spec changes" was the wrong fix — those two JSON files
  *are* image content (`Dockerfile:27-28`, and `openapi_handler.go` reads
  `openapi.json` from disk per request), so excluding them would serve a stale
  spec. `!**/*_test.go`, `!internal/testutil/**` and `!**/testdata/**` are
  excluded instead, each backed by a guarantee rather than a hope: test files are
  never compiled, `testdata/` is read by tests only, and
  `go list -deps .` shows no production importer of `internal/testutil`.
  `scripts/ci_scaffolding_test.go` derives the input set from `.dockerignore` and
  fails when a workflow misses an input (stale image), when the two workflows
  disagree, when a negation is written before the positive it must narrow, or
  when a production file imports `internal/testutil` and so voids its own
  exclusion.

- **No operation in `openapi.json` presents itself as unable to fail
  ([#1137](https://github.com/pgarciaq/ros-ocp-backend/issues/1137)):** fifteen
  GET operations declared only `200` — the OOM timeline, instance types,
  notification codes, fleet savings, capabilities, the six typed settings reads
  and the deprecated thresholds alias, VM list/detail/history — so a generated
  client had no shape for statuses those routes answer every day. The document
  now declares 242 error answers across all 108 operations (was 194, with 15
  operations declaring none), each resolving to the shared `ErrorResponse`.
  Per-route codes come from the handler bodies, not a blanket rule:
  `notification-codes` is served before the identity middleware, so it declares
  the query-gate `400` and no `401`, while every path behind the v1 group
  declares the middleware's `401`. Contract tests fail on their own mechanism:
  one walks every operation and fails when any declares no 4xx/5xx; the other
  forces 400, 401 and 503 in-process and checks each against the operation it
  came from — including that the pre-auth route does not claim a `401` it never
  sends. Forcing those statuses also found a disabled-plugin `404` drift, fixed
  separately in [#1139](https://github.com/pgarciaq/ros-ocp-backend/issues/1139).

- **A disabled plugin answers the documented `404` on every sub-path, not a
  misleading `400` ([#1139](https://github.com/pgarciaq/ros-ocp-backend/issues/1139)):**
  the guards covered plugin prefixes (`/gpu/*`, `/nodes/*`, …) but not every
  sub-path the plugins register, so eleven documented GET paths fell through to
  `/recommendations/openshift/:recommendation-id` and answered
  `400 bad recommendation_id` while their plugin was off: `/quota/{quota-id}/trend`,
  `/quota/detail`, `/cluster-quota/detail`, `/pvcs/detail`,
  `/snapshots/{summary,cost-by-type,age-distribution}`, `/vms/{vm_name}/history`,
  `/node/{id}/hourly-utilization`, `/machinesets` and
  `/settings/business-hours/effective`. The guards now cover `vms/*`, `quota/*`,
  `cluster-quota/*`, `pvcs/*`, `snapshots/*`, `node/*`, `machinesets` and
  `settings/business-hours/*`, so the disabled state answers the JSON
  `plugin '<name>' is not enabled` contract the spec, ADR-0168 and the API
  cheatsheet already described. A census test enumerates every documented GET
  carrying an `x-plugin-required` marker (including the business-hours feature
  flag) and requires the documented 404 while it is off; it fails with the
  fall-through named when a new plugin route has no guard.

- **`openapi.json` describes what the router serves, so a
  spec-validating client stops getting refused
  ([#1059](https://github.com/pgarciaq/ros-ocp-backend/issues/1059)):** the
  document had drifted from the handlers in every direction a client reads.
  86 error answers carried no body at all and 16 response references pointed at
  components that were never defined, so a generated client saw an undeclared
  content type on exactly the answers a caller must handle. Every 4xx/5xx now
  resolves `application/json` to the shared `ErrorResponse`
  (`{message}` required), with `BadRequest`, `Unauthorized` and
  `ForbiddenEntitlement` as reusable components;
  `SettingsWriteForbidden` keeps its own because the environment lock answers
  `{error, locked}` with no message and its `oneOf` also covers the
  permission-denied shape. Three corrections change what a client may send or
  receives: `workload_type` loses its enum — the validator
  (`validateWorkloadTypeValues`) only rejects empty, `<none>`, whitespace and
  values over 63 characters, so the closed set refused values the server
  accepts, and `GET /workload-types` is the discovery surface;
  `/settings/terms` gains `vm` among the accepted `recommendation_type` values,
  matching `plugin.ByTrait[TermProvider]` and what
  `GET /settings/capabilities` advertises; and `/settings/thresholds` is marked
  `deprecated` on all three operations and documents the required
  `recommendation_type`, matching the `Deprecation` and `Link` headers it has
  been sending. `/nodes/{node}` documents the five parameters the handler
  reads (`term`, `filter[engine]`, `include`, `start_date`, `end_date`) and the
  `400`/`401`/`404`/`503` it can answer instead of `200` alone. 38
  plugin-gated operations gain `x-plugin-required` (28 → 66, 10 markers) so the
  served copy stops listing routes that answer `404` on that deployment, and
  two `container` markers are removed because those routes are core-registered
  and keep answering with the plugin disabled. `info.description` states the
  plugin caveats instead of a list that omitted `vm`, `quota`, `cluster-quota`
  and `hcp`. Contract tests fail on each mechanism — the error envelope per
  answer, the enums against their live validators, the node-detail parameters
  against the handler's reads, and the markers against a census of the real
  route table under 11 disabled-plugin configurations.

- **MIG rows record the workload kind, so the item `id` resolves
  ([#1129](https://github.com/pgarciaq/ros-ocp-backend/issues/1129)):** the GPU
  digest carried `workload_type` all along, but the recommendation query never
  selected it and the persist path never set it, so every server-written
  `gpu_mig_recommendation_sets` row held `''` and `workload_type` could never
  match `filter[workload_type]`. Because a MIG item's `id` is hashed from
  (cluster, namespace, workload, **kind**, container), those items also pointed
  at ids that `GET /recommendations/openshift/{id}` answered `404` for — the
  documented MIG → container detail drill-down. The server now persists the
  digest's kind, and `robne` does too — its GPU digest reader never selected
  `workload_type` either, so the CLI leg carried the same defect — so an item
  `id` is the container recommendation `id` of that kind for rows either writer
  produces. Rows written before this change keep `''` until the next processing
  pass rewrites them; there is no backfill, because a row's own kind is not
  recoverable once it was dropped and a container can hold digest rows under
  several kinds, so any join would guess.

- **MIG list items always carry `workload_type`
  ([#1128](https://github.com/pgarciaq/ros-ocp-backend/issues/1128)):** the
  field was tagged `omitempty`, so a row persisted without a workload kind
  served an item with a *different key set* from one with a kind — and the
  server persist path currently records no kind at all
  ([#1129](https://github.com/pgarciaq/ros-ocp-backend/issues/1129)).
  `workload_type` is now always present (an empty string means "not recorded"),
  matching the container list and detail responses and the documented item
  shape. Fields whose absence is meaningful keep their conditional presence:
  `node_name` when the digest has no node, `total_fb_mib` when the GPU model is
  unknown.

- **The GPU summary reports what its lists serve
  ([#1126](https://github.com/pgarciaq/ros-ocp-backend/issues/1126)):**
  `/recommendations/openshift/gpu` derived `mig.count` from GPU digests, which
  age out by usage-month partition while `gpu_mig_recommendation_sets` ages out
  by write timestamp, so the digest set empties first for recomputed windows and
  an org with 56 persisted MIG rows reported `mig.count: 0` next to
  `/gpu/mig`'s `meta.count: 56`; every GPU IQE test then skipped as "no data".
  MIG now follows
  the time-slicing strategy that already counted its persisted table, falling
  back to the digest-derived count only for orgs with no persisted rows.
  `total_gpus_analyzed` and `clusters_with_gpu_data` now describe the analysed
  inventory across the digests **and** both persisted recommendation tables, so
  devices whose digests aged out still count while their recommendations remain
  available; previously both read `0` alongside non-zero lists.

- **A failed auxiliary digest flush no longer aborts the container ingest
  ([#1009](https://github.com/pgarciaq/ros-ocp-backend/issues/1009)):** a GPU
  or node auxiliary writer's error propagated out of the container ingest and
  discarded the batch already accepted, contradicting the documented plugin
  isolation. Auxiliary flush failures are reported as `AuxiliaryError`,
  recorded and logged, and the primary ingest result stands; the streaming and
  batch paths behave alike.

- **`recommendation_type` is documented as required on `/settings/thresholds`
  ([#1032](https://github.com/pgarciaq/ros-ocp-backend/issues/1032)):** the
  handler already rejected a body without it, but `openapi.json` did not mark
  it required, so generated clients sent the unaccepted shape. The schema now
  marks it required and names the accepted values, and an AST-derived contract
  test reads the handler's own validation so the document cannot drift.

- **Half-cent ties and one-digit fractions format consistently
  ([#1079](https://github.com/pgarciaq/ros-ocp-backend/issues/1079)):**
  `SplitDollarsAndCents` rounded dollars and floored cents separately, so a
  half-cent tie produced a value and a cents count one apart, and a fraction
  such as `1.5` parsed as ten times too few cents. Both paths now derive from
  one rounded cent total. The helper had no callers — `SplitCents` is the live
  one — and is fixed in place rather than deleted.

- **The plugin registry refuses duplicates and keeps testing out of production
  ([#1078](https://github.com/pgarciaq/ros-ocp-backend/issues/1078)):** a
  duplicate plugin name silently replaced the earlier registration, production
  linked the testing registrar, an unknown allowlist name warned about nothing,
  and one retention provider's failure skipped every provider after it.
  Registration now rejects a duplicate name, the testing package is excluded
  from production binaries by a compile-time guard test, unknown allowlist
  entries are named and refused where the allowlist is authoritative, and
  retention continues past one provider's error while recording it.

- **Per-file plugin hooks fire, so the HCP tripwire counters move
  ([#1083](https://github.com/pgarciaq/ros-ocp-backend/issues/1083)):**
  `DispatchCSV` gated every hook on a rows count every plugin returned as nil,
  so the hooks never ran and the counters were permanently zero. Hooks now
  receive an `IngestResult{Rows, Coverage}` on both the streaming and batch
  paths, metrics record the rows, and the tripwire reads coverage instead of
  issuing a second query.

- **The general ROS dashboard renders its panels
  ([#1019](https://github.com/pgarciaq/ros-ocp-backend/issues/1019),
  [#1081](https://github.com/pgarciaq/ros-ocp-backend/issues/1081)):** two
  CloudWatch-only panels were pinned to the app-metrics datasource and never
  rendered, a panel could reference an undeclared datasource variable, two
  success-ratio red thresholds sat at 80 on a 0–1 metric so they could never
  fire, and 31 stat panels rendered a green zero for an absent series. The
  panels now name a CloudWatch-only datasource, the steps are in the metric's
  units, and `noValue` no longer claims a measured zero; a contract test walks
  the dashboard JSON itself.

- **Narrowing down-migrations refuse instead of deleting rows
  ([#1056](https://github.com/pgarciaq/ros-ocp-backend/issues/1056)):** six
  downgrades (000058, 000218, 000033, 000036, 000071, 000110) deleted the rows
  that no longer fit. Each now counts what it would delete and aborts with
  `downgrade <NNN> blocked: <count>`, names the deliberate deduplication step,
  and states the `force <source version>` recovery; a static scan fails if a
  narrowing down-migration deletes without a guard. This supersedes the pinned
  survivor behaviour [#763](https://github.com/pgarciaq/ros-ocp-backend/issues/763)
  recorded.

- **Tag-sync trust matches its allowlist
  ([#1067](https://github.com/pgarciaq/ros-ocp-backend/issues/1067)):**
  short-form allowlist entries matched in any namespace, the TokenReview
  audience was not pinned, duplicate `namespace_tags` collided silently, and
  `X-Forwarded-For` was trusted implicitly so `remote_ip` could be spoofed.
  The audience is pinned, only namespace-qualified entries match, duplicates
  are rejected at config load, and the client IP comes from
  `echo.ExtractIPDirect()` unless `ROS_TRUSTED_PROXIES` is set.

- **The heavy statement timeout engages on window-only lists
  ([#1071](https://github.com/pgarciaq/ros-ocp-backend/issues/1071)):** the
  container list counted window keys as filters, so a request that set only a
  time window never engaged the timeout, and the predicate was triplicated
  between the handler and both query builders. One shared predicate now
  answers (window keys are not filters) and a handler-boundary coupling test
  fails if a second copy reappears; the #853 EXPLAIN guard records through
  gorm's logger on the transactional heavy path.

- **PVC and node/VM digest upserts survive retry and concurrency
  ([#1074](https://github.com/pgarciaq/ros-ocp-backend/issues/1074)):** a
  retried PVC file re-applied part of its samples and double-counted them, and
  the node and VM hourly batches upserted in Go map order so two workers could
  deadlock on the same rows. The PVC digest is now atomic per file, and the
  batches iterate in unique-index order with a bounded deadlock retry.

- **Kafka failures no longer lose the file set or the run
  ([#1075](https://github.com/pgarciaq/ros-ocp-backend/issues/1075)):** the
  DLQ marked a different file set from the manifest's tracked rows, a failed
  debounced run was dropped after its ack, and the producer could initialize
  twice. The DLQ derives its set from the same tracked-row expectation, a
  failed deferred run re-arms with capped exponential backoff (5s to 2min) and
  a counter, and producer construction is mutex-guarded and retryable.

- **Migration 000152 bounds its rewrite and the nodepool readers get their
  index ([#1077](https://github.com/pgarciaq/ros-ocp-backend/issues/1077)):**
  000152 rewrote seven large tables in one transaction, and the only index on
  the rollups could not serve `(org_id, hc_cluster_id, window)`. 000152 now
  measures and warns, naming `scripts/pre-normalize-workload-type.sh`;
  migration 000233 adds `idx_hosted_nodepool_rollups_org_hc_window` and 000209
  creates it for fresh installs.

- **List-contract residuals across the API
  ([#1065](https://github.com/pgarciaq/ros-ocp-backend/issues/1065)):** quota,
  PVC, snapshot and cluster-quota lists now share
  `listoptions.ParsePagination`; the four strict-offset handlers enforce
  `APIMaxOffset`; container `filter[stale]`/`filter[has_gpu]` validate their
  value sets; namespace `filter[project]` is exact; CSV numeric cells keep a
  leading sign; snapshot CSV ships `restored_pvc_count` instead of a
  permanently empty `last_restored_at`; `/nodes?group_by[cluster]` reports the
  medium/cost pair; and a disabled namespace plugin answers `404`. The locked
  `offset=abc → page 1` behaviour is unchanged.

- **Settings writes own their side effects
  ([#1066](https://github.com/pgarciaq/ros-ocp-backend/issues/1066)):**
  `DELETE` now fires the recalculation its `PUT` sibling fired, every `PUT`
  triggers before the response read-back so a failed read cannot cancel it, one
  path-scoped body limit caps settings writes at 1 MiB
  (`ROS_SETTINGS_MAX_BODY_MIB`, `413`) instead of per-handler `io.ReadAll`, and
  an omitted business-hours `enabled` means unchanged rather than enabled.
  Validation stays pure and ahead of every database access, so a malformed body
  is still a `400` with the database down.

- **Resolvers reach every call site
  ([#1068](https://github.com/pgarciaq/ros-ocp-backend/issues/1068)):** OOM
  bump parameters are resolved once per page instead of re-derived, PVC
  notification evaluation uses the org's container thresholds rather than the
  platform defaults, an out-of-range quota env pin refuses startup instead of
  being silently replaced, `MarkAdopted` keys on `workload_type`, and a disabled
  cluster override can no longer inherit the org's reship-pending marker. The
  nested idle-detection item was already fixed at HEAD by `33d27277`.

- **HCP zombie evidence is anchored to the incarnation and one source
  ([#1069](https://github.com/pgarciaq/ros-ocp-backend/issues/1069)):** the
  idle leg mixed days from earlier HostedCluster incarnations, `api_max_daily`
  summed unrelated counter bases, and a short-lane requirement larger than its
  window was clamped down instead of evaluating nothing. The leg is bounded to
  the current `hc_uid`, `api_max_daily` comes from one source by documented
  precedence and is named `api_source:<name>` in the raw evidence, and an
  unsatisfiable short lane evaluates nothing; `librobne/advisory` shares the
  same rule so the CLI cannot drift.

- **Quality and history rows describe what they name
  ([#1070](https://github.com/pgarciaq/ros-ocp-backend/issues/1070)):** the GPU
  MIG quality read targeted `recommendation_sets`, which has no
  `recommended_gpu_profile` column, so the metric was never written; it now
  reads `gpu_mig_recommendation_sets` anchored to the short term. Quota and
  cluster-quota history write `current_used` verbatim, so an observed zero is
  data and `NULL` means "written before this fix", and the managed-tool
  classifier uses an ordered prefix list instead of map iteration.

- **librobne edge math and shared evidence
  ([#1076](https://github.com/pgarciaq/ros-ocp-backend/issues/1076)):** an
  all-idle GPU no longer recommends a GPU instance, one
  `advisory.APITaxTotals` accumulator and one `SleepEvidenceStrings` builder
  serve both the server and the CLI, the time-slicing explanation reports
  observed days instead of the container count, and the PVC window subtracts
  `windowDays-1` so 7d spans exactly seven days. The sub-core cluster-quota
  saving was already fixed by `f9cafc97`.

- **robne CLI contracts align
  ([#1073](https://github.com/pgarciaq/ros-ocp-backend/issues/1073)):** csv and
  table emit a header-only document and exit 0 when every capacity row is
  dropped (matching json, while the #1012 clock-skew diagnosis is kept);
  `short_required_days: 0` disables the short lane instead of falling back to
  3; the sample lists all ten plugins; a relative `XDG_CONFIG_HOME` is warned
  about and ignored; and `explain`, `recommend` and `validate` reject
  positional arguments.

- **A destroyed source deletes its Kruize experiments instead of leaking them
  ([#1008](https://github.com/pgarciaq/ros-ocp-backend/issues/1008)):** the
  Sources `Application.destroy` handler ran the analytics cleanup first — whose
  last step deletes the cluster's `workloads` rows — and only then read those
  rows to find the experiment names to delete, so the loop always saw nothing
  and every destroyed Kruize-era source kept its experiments in Kruize. The
  names are now resolved before the cleanup and the deletions run after it; a
  failed cleanup still returns before any deletion, so the retry keeps the names
  it needs.

- **A VM term window ends on the run date, not on the VM's last data day
  ([#1013](https://github.com/pgarciaq/ros-ocp-backend/issues/1013)):** the
  window filter ended at the newest digest, so a VM whose data stopped — a
  deleted guest, a lost agent, a powered-off VM that emits no rows — was still
  sized from a "7-day short_term window" that ended weeks earlier and stamped
  with the current run time. A window is now
  `[run date - (lookback - 1), run date]`, so such a VM stops qualifying for a
  term once fewer than its minimum data days fall inside the window, and a
  stored row keeps the `last_recommended_at` of the last run that actually
  observed it. Term lengths and minimums are unchanged;
  `librobne/vm.RecommendVM` now takes the run clock explicitly, so the server
  run, the business-hours detail read and the `robne` CLI anchor identically.

- **A node-only OpenShift grant reads no container or namespace rows
  ([#1020](https://github.com/pgarciaq/ros-ocp-backend/issues/1020)):** the
  RBAC helpers treated any affirmative OpenShift grant as data-eligible and
  then, finding neither `openshift.cluster` nor `openshift.project`, emitted no
  `WHERE` clause at all — an identity whose only grant was `openshift.node`
  read every container and namespace recommendation in the org, in both the
  legacy GORM builders and the native ones. Eligibility is now per surface:
  `OpenShiftContainerNamespaceEligible` requires a cluster or project grant, so
  a node-only identity gets the existing `1 = 0` denial on the container list,
  the namespace list (native and keys paths) and the namespace compat list,
  while the node surfaces keep their `gpu_container_digests.node_name`
  filtering and a cluster wildcard still wins. A node grant cannot be mapped
  onto a recommendation row (the native table has no node column), so an empty
  answer is the honest one.

- **`filter[exact:<alias>]` and `exclude[<alias>]` filter instead of answering
  unfiltered ([#1030](https://github.com/pgarciaq/ros-ocp-backend/issues/1030)):**
  the query gate validates every alias of a filter name (`cluster_uuid` for
  `cluster`, `namespace` for `project`, `node_name` for `node`), but
  `ExcludeValues` and `ExactValues` read only the canonical spelling, so
  `filter[exact:cluster_uuid]=X` returned the unfiltered page and
  `exclude[namespace]=ns-a` excluded nothing — both answered `200`. The three
  value readers now iterate one alias set, and the flat legacy
  `exact:<field>` spelling binds too instead of being silently dropped.

- **A filtered namespace request no longer falls back to rows the filter
  excluded ([#1029](https://github.com/pgarciaq/ros-ocp-backend/issues/1029)):**
  the namespace list fell back to the legacy Kruize path whenever the native
  query returned zero rows, but the legacy mapper has no reader for `category`,
  `idle_state`, `engine` or `term` — so `filter[category]=idle` against an org
  with no idle rows answered with every namespace, idle or not. The fallback
  now applies only when the legacy mapper can honour every filter the request
  carries, keeping the legacy-only population (#874) served: `cluster` and
  `project` in every accepted spelling, `stale` in its include spelling only,
  and the `term`/`engine` projection the legacy path pins
  (`short`/`short_term`, `cost`) — which is what the UI sends by default. A
  term or engine outside that projection, or an exact/exclude spelling of
  those filters, keeps the native (empty) answer.

- **robne: `plugin_terms.container` is reachable
  ([#1115](https://github.com/pgarciaq/ros-ocp-backend/issues/1115)):** the
  `terms:` / `plugin_terms.container` ambiguity guard keyed on
  `len(cfg.Terms) > 0`, but the compiled defaults always populate `terms:`, so
  every YAML that set a container term window was rejected with "both set"
  before it could load. The guard now uses the file-presence flag the rest of
  the overlay already tracks: a real `terms:` list plus `plugin_terms.container`
  still errors, and a file without `terms:` loads the override.

- **robne: the zombie advisory fires medium when the association map has no
  namespace for the HC
  ([#1014](https://github.com/pgarciaq/ros-ocp-backend/issues/1014)):**
  librobne returned before the still-on leg whenever the per-HC namespace list
  was empty, so a fresh snapshot plus idle hosted digests produced nothing,
  while the server writes a medium-confidence `review_unused_hosted_cluster`
  advisory for the same evidence. Emptiness is now decided inside the still-on
  leg (unknown → medium), and the offline assembly keeps the server's earlier
  guard: when no complete topology entry resolves any namespace at all, it
  stays silent.

- **robne: weighted percentiles are scale-invariant
  ([#1017](https://github.com/pgarciaq/ros-ocp-backend/issues/1017)):** a
  digest whose samples all carried the same non-1.0 weight (every sample of a
  fully off-hours day) took the weighted nearest-rank path and disagreed with
  the all-hours digest of identical samples. The weighted target now lands on
  the unweighted `pct*(n-1)` index position, so uniform weights of any scale
  reproduce `ComputeDigest` exactly and scaling every weight by a constant
  cannot move a percentile. Business-hours percentiles shift for skewed
  weights: the fixture of 10..20 with 0.2 weights on its tail moves P95 from
  19 to 16.

- **robne: the GPU recommendation describes the current GPU model
  ([#1015](https://github.com/pgarciaq/ros-ocp-backend/issues/1015)):**
  `gpu_model_name` and `current_gpu_profile` came from the oldest digest row in
  the term window, and the time-slicing group keyed on that stale model. Both
  now come from the most recent row, and the CLI JSON and CSV report
  `mixed_gpu_models` when the window held more than one model (a reschedule)
  instead of silently labelling the recommendation with the old hardware.

- **robne: a partial `idle:` block keeps the other compiled defaults
  ([#1011](https://github.com/pgarciaq/ros-ocp-backend/issues/1011)):** `idle:`
  was a whole-key replacement like `sizing:`, but without sizing's completeness
  guard — setting only one field zeroed every omitted threshold and exclusion,
  and omitting `enabled` silently turned idle detection off. `idle:` now merges
  per field over the compiled block: a field present in the file replaces that
  field (an explicit empty list clears the default list), and absent fields
  keep their defaults. An omitted `idle:` key still keeps the whole block.

- **robne: the all-skew-dropped capacity diagnosis fires on the implicit
  plugin path too
  ([#1012](https://github.com/pgarciaq/ros-ocp-backend/issues/1012)):** when
  every HCP capacity row was future-dated beyond the 5-minute tolerance, an
  implicit run auto-enabled the plugin (rows existed at load time), dropped
  them all in the compute step, and exited 0 with an envelope that silently
  omitted `hcp_recommendations`. The clock-skew error is no longer reserved for
  runs that named `hcp`: the operator did not choose to drop the data, so the
  run now exits non-zero with the same diagnosis.

- **robne: an out-of-range `replica_target_utilization_pct` is a validation
  error, not a divide-by-zero
  ([#1016](https://github.com/pgarciaq/ros-ocp-backend/issues/1016)):** the
  field was never validated, so `0` — what an omitted YAML field decodes to —
  reached the replica math as a zero denominator and panicked. Every `terms:`
  and `plugin_terms.container` entry must now name a value in 10..95 (the range
  the Settings API and `ROS_REPLICA_TARGET_UTILIZATION_PCT` use); the bundled
  `librobne` calculation also falls back to the documented 70 for an
  out-of-range value, so an embedding caller cannot divide by zero either.

- **Namespace digests keep every part of a split manifest
  ([#1005](https://github.com/pgarciaq/ros-ocp-backend/issues/1005)):** when
  the operator split a namespace CSV at its packaging threshold, each part was
  digested on its own and the full-replacement upsert kept only the last one —
  the stored namespace-day distribution carried part N's `sample_count`,
  percentiles, peak and ResourceQuota snapshot instead of the day's. Namespace
  files now digest in one batch per manifest (the container and VM family
  batches already did), with the manifest's staging threshold bounding memory;
  a partially-done replay re-processes the whole set rather than replacing the
  complete distribution with the un-done subset. The standalone per-file ingest
  keeps its documented last-writer semantics.

- **A concurrent run for one manifest no longer disturbs staged samples
  ([#1006](https://github.com/pgarciaq/ros-ocp-backend/issues/1006)):** the
  container staging table was keyed by `manifest_id` only and every batch
  construction cleared it, so a duplicate message on another Kafka partition or
  a retry landing on a second processor replica deleted the first run's staged
  samples — and because the finalize read was also manifest-scoped, an overlap
  could instead compute a digest over both runs' samples. Staged rows are now
  run-scoped (`run_id`, `created_at`), every insert/select/count/delete keys on
  the run, and residue from a killed process is swept by age instead of being
  cleared blindly. The new namespace staging table is run-scoped from birth.

- **The GPU time-slicing list sorts by the savings it displays
  ([#1111](https://github.com/pgarciaq/ros-ocp-backend/issues/1111)):** clicking
  the savings header on the time-slicing table returned `400 invalid order_by`
  and replaced the list with its error state. The route accepted
  `estimated_monthly_savings` (with `total_node_savings` and
  `total_node_savings_usd`) but refused it whenever the org had no persisted
  `node_gpu_timeslicing_recommendations` rows, because the compute-at-read
  fallback paginates distinct `(cluster, node, gpu_model)` triples and savings
  only exists after the per-triple aggregation. The fallback now orders those
  computed rows in Go — numeric order on the served value, NULLS LAST in both
  directions, ascending `(cluster_uuid, node_name, gpu_model, term)` tiebreak —
  the same sequence the persisted table's SQL returns, so `recommended_replicas`
  and `confidence` sort there too. Cursors on those numeric keys now compare
  numerically rather than collapsing to the tiebreak.

- **The container list sorts on the columns it serves
  ([#1112](https://github.com/pgarciaq/ros-ocp-backend/issues/1112),
  [#1114](https://github.com/pgarciaq/ros-ocp-backend/issues/1114)):** every
  allowed sort key was accepted, but `cpu_request_current`,
  `memory_request_current` and the twelve
  `cpu_/memory_variation_<term>_<engine>` keys still named legacy columns
  (`cpu_request_current`, `memory_request_current`, and the
  `*_variation_<term>_<engine>_pct` family) that native ingestion never writes.
  Sorting an all-NULL column left PostgreSQL on its `container_id` tiebreak, so
  those headers answered `200` and returned the rows in insertion order — the
  Current-request and Change columns could not be sorted at all. The compat
  container list (`/recommendations/openshift/container` and the HCP list that
  shares its query) now sorts the request pair on
  `current_cpu_request_millicores`/`current_memory_request_kib` and every
  variation key on the collapsed short/cost row's
  `variation_cpu_request_pct`/`variation_memory_request_pct` — exactly the
  values those responses display. The native list keeps its per-term/per-engine
  pin, which already mapped these keys correctly.

- **HCP zombie and sleep advisories can no longer overwrite each other
  ([#1084](https://github.com/pgarciaq/ros-ocp-backend/issues/1084)):** the two
  rules share one advisory key per window and both floors are tenant-tunable, so
  with `z_idle_cpu_floor_mc` above `sleep_bh_activity_floor_mc` a day whose peak
  falls between them matched both rules and the later cycle's verdict silently
  replaced the earlier one. `PUT /settings/hcp-correlation` now cross-validates
  the ordering (equality is legal), and for values that bypass the API through
  `ROS_HCP_*` env overrides the stricter zombie verdict keeps the row while the
  withheld or replaced write is counted on
  `rosocp_hcp_advisory_verdict_collisions_total{kept,dropped}`, so cycle order
  never decides which verdict a tenant sees.

- **GPU savings and the Tier-B GPU rate count physical cards, not advertised
  slots ([#1094](https://github.com/pgarciaq/ros-ocp-backend/issues/1094)):** the
  node digest stored the operator's `nvidia.com/gpu` allocatable count, which on
  a time-sliced node is cards × replicas. Node time-slicing savings were bounded
  by that number, and the Tier-B rate divided the cluster's observed GPU spend by
  it, so a node advertising 8 slots for 2 cards could claim (replicas − 1) × its
  GPU spend while the derived per-GPU rate fell below what koku charged. Node
  digests now carry `node_gpu_cards` — the distinct `gpu_uuid` values observed on
  the node-day, the same cards koku prices `cost_model_gpu_cost` for (one charge
  per `gpu_uuid` usage line, prorated by GPU uptime). Both ingestion writers
  persist it (server and the `robne` CLI; migration 000230), and
  `QueryNodeGPUCards` / `ClusterGPUCountMonths` prefer it, falling back to
  `node_gpu_count` for payloads that carry no UUIDs. `node_gpu_count` remains the
  reported allocatable count in node responses.

- **robne release notes no longer drop a tag whose publish never happened
  ([#1107](https://github.com/pgarciaq/ros-ocp-backend/issues/1107)):** the tag
  is pushed before the build, so a cancelled or failed build leg leaves a tag
  with no release object. The notes' range came from the previous *tag*, so the
  next successful release started after it and its commits appeared in no
  release — 8 commits in the 2026-12-02 overnight cut, only repaired by editing
  the next release by hand. `scripts/robne-release-notes.sh` now starts at the
  previous *published* release and merges any unpublished tags into its range
  (an in-flight publish is deliberately not a boundary: duplicated bullets beat
  dropped commits), and `make robne-release` refuses to cut while the newest tag
  has no published release, naming the tag and its failed run
  (`scripts/robne-release-guard.sh`). Recorded in
  [ADR-0361](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0361-robne-release-notes-boundary-from-published-releases.md).

- **CI and scaffolding stop keeping hand-written copies of facts the tree owns
  ([#1082](https://github.com/pgarciaq/ros-ocp-backend/issues/1082)):**
  six defects where the mechanism meant to catch a problem never ran. The
  docs-lint header said soft mode was the CI default while the workflow runs the
  hard mode, so a contributor was told a finding was non-blocking and CI blocked
  the PR. The ADR reminder watched `internal/db/migrations/**`, a path this
  repository does not have, so a migrations-only PR never triggered it. The
  scaffolder rebuilt `internal/plugins/plugins.go`'s import block from the lines
  its regex recognised, silently deleting any named import, other-module blank
  import or differently indented line while adding the new one (it now edits the
  AST, preserving all of them, and rejects Go keywords such as `type` before
  writing anything). `cmd/compare` joined native and Kruize recommendations
  without `workload_type` — and named its Kruize experiments the same way — so
  two workloads sharing a namespace and name with different kinds collided, and
  its resources leaked when a run ended in `fatal()` (`os.Exit` skips defers,
  and with the testcontainers reaper disabled the next run failed on an existing
  network). Each fix carries a regression test; the ADR-reminder test checks
  every watched path exists and a migrations-only change matches.

- **A VM companion CSV whose every row is rejected now fails the file
  ([#1086](https://github.com/pgarciaq/ros-ocp-backend/issues/1086)):**
  #999 gave the VM usage CSV an all-rejected guard, but the two companion
  parsers (`ros-openshift-vm-gpu-device`, `ros-openshift-vm-pvc`) still
  reported success when every row was skipped: the GPU-device or PVC digests
  were computed from nothing and the file was marked done, so the same format
  drift that discarded a usage file could discard a companion one with only a
  warning. `librobne/csv` gains `ScanVMGPU`/`ScanVMPVC` — parsed, skipped and
  the first rejection, mirroring `ScanVM` — and both ingest paths error when no
  row parsed and rows were skipped, naming the count and the first rejection.
  The `robne` CLI's batch loader had the same hole: its
  "all data rows were unparseable" check listed every other CSV kind but not
  the two VM companions, so the same file loaded as zero rows there too; both
  kinds now fail. A header-only companion stays a no-op on every path.

- **Idle-settings recalculation orders the namespace rollup after the container
  runs it aggregates ([#1109](https://github.com/pgarciaq/ros-ocp-backend/issues/1109)):**
  `PUT`/`DELETE /recommendations/openshift/settings/idle-detection` fired the
  five recalcs as independent goroutines, and the namespace recalc — which
  rolls up container and GPU `idle_state` — is the fastest of them. It could
  write namespace rows from the **pre-change** container states and then stay
  stale until the next recalc or ingest; the lab measured namespace finishing
  ~2.4 s before the container recalc. Namespace is now dispatched only after
  the container and GPU runs have drained, and a trigger that joins an
  in-flight run waits for that run (and the trailing pass it requested) before
  returning, so the ordering holds under rapid settings changes too. `node` and
  `pvc` still run independently, the handler still answers without waiting, and
  the single-type trigger keeps its fire-and-forget contract.

- **A partial snapshot-settings PUT no longer freezes compiled defaults into
  the tenant row ([#1093](https://github.com/pgarciaq/ros-ocp-backend/issues/1093)):**
  `PUT /recommendations/openshift/settings/snapshot` writes only the fields in
  the request, but a new row filled the omitted thresholds from the table
  `DEFAULT`s, so an org that sent only `stale_days` also got
  `orphan_age_days=7`, `never_restored_days=30`, `redundant_threshold=3` and
  `inventory_fresh_hours=6` recorded as its own configuration. Behaviour was
  identical while the table and compiled defaults agreed, but a later default
  change would reach every org with no row and skip every org that ever sent a
  partial update, and the row could not answer "which fields did the tenant
  set?". Unset thresholds are now `NULL` (the columns drop `NOT NULL` and their
  `DEFAULT`s; the resolver is the single source of the compiled default), so
  `GET` still reports the current default and only fields the tenant sent are
  stored. Explicit values and the rate sentinel from #1001 are unchanged.

- **Idle-detection settings reject unknown nested keys
  ([#1108](https://github.com/pgarciaq/ros-ocp-backend/issues/1108)):**
  `PUT /recommendations/openshift/settings/idle-detection` accepted the same
  fields flat or nested under `thresholds`/`exclusions`, but only the flat
  shape was checked against the known key set. A typo nested under
  `thresholds` answered `200` and was written into the tenant row as an inert
  override — the operator believes the threshold is in force while the
  classifier never reads it — and a typo under `exclusions` was dropped
  silently. Both subtrees now validate against the same key set as the flat
  body and return `400` naming the offending field, persisting nothing. The
  accepted key set is unchanged.

- **Snapshot settings report the cost rate they can actually vouch for
  ([#1092](https://github.com/pgarciaq/ros-ocp-backend/issues/1092)):**
  `GET`/`PUT /recommendations/openshift/settings/snapshot` resolved the rate
  with no cluster context, so an org that never set one saw the compiled
  `$0.05` while snapshot savings were priced at that cluster's cost-model
  storage rate (e.g. `$0.10`), and a tenant who saved the displayed number
  pinned pricing at `0.05` — the outcome #1001 removed from the write path.
  The response now carries `cost_per_gib_month_usd_source`
  (`tenant` | `env` | `unset`) and reports `cost_per_gib_month_usd: null` when
  neither the tenant nor `ROS_SNAPSHOT_COST_PER_GIB_MONTH` set a rate, saying
  "priced per cluster" instead of naming a number. `null` (or an omitted
  field) on PUT writes nothing, so echoing the GET payload back cannot
  materialize an explicit rate. Resolution order and pricing are unchanged.

- **Request-scoped effective-rates cache keeps the window
  ([#1091](https://github.com/pgarciaq/ros-ocp-backend/issues/1091)):**
  the per-request memoization of Koku `effective_rates` keyed cost data by
  cluster alone, so the fixed 30-day currency lookup and the GPU/node paths
  (up to 90 days) shared one entry: whichever ran first answered every later
  caller. A failed long-window fetch was also memoized as "no rates", which
  denied the currency fetch a retry and fell back to `USD`. The request cache
  now keys by cluster and the window it was fetched for, using an exported
  `costdata.RateWindowKey` — the same UTC-day identity #1000 applies to the
  process-wide cache, shared rather than copied, so two windows never share an
  entry and two spellings of one window still do.

- **Cluster-quota freed CPU keeps its millicores
  ([#1096](https://github.com/pgarciaq/ros-ocp-backend/issues/1096)):**
  `cluster_quota_recommendation_sets` stored `CPUMillicores / 1000` in a column
  named after cores, so 1500 mC recorded 1 core and 900 mC recorded 0 — which
  the nullable helper turned into `NULL`, losing a real sub-core saving.
  Recalculation read the column back as cores (`×1000`) and repriced 1500 mC as
  1000, and the grouped list summed truncated cores. Migration `000228` renames
  the column to `savings_cpu_millicores_freed` and backfills every existing
  whole-core value (`×1000`), the writer stores raw millicores, the savings
  recalc prices them exactly, and the grouped `SUM` adds millicores before
  dividing once. The `cpu_cores_freed` response field keeps its whole-core
  units, cutting only the displayed number.

- **Nested idle-detection updates honour env locks
  ([#1103](https://github.com/pgarciaq/ros-ocp-backend/issues/1103)):**
  the settings PUT accepts idle fields flat or nested under `thresholds` and
  `exclusions`, but the lock check skipped both subtrees, so
  `{"idle_detection":{"thresholds":{"zombie_cpu_millicores":0}}}` overwrote a
  `ROS_IDLE_ZOMBIE_CPU_MILLICORES`-pinned value and persisted it while GET kept
  echoing the env value. The check now walks both subtrees; nested exclusions
  report the stored names GET uses (`exclude_namespaces`,
  `exclude_workload_types`), and any locked field still rejects the whole
  request with `403` and `locked_fields`.

- **Idle-detection changes recalculate stored recommendations
  ([#1102](https://github.com/pgarciaq/ros-ocp-backend/issues/1102)):**
  `computeThresholdSettingsHash` hashed only sizing settings, so every
  idle-settings PUT compared an unchanged hash and skipped every cluster
  (`clusters_skipped=31` on the lab): the response echoed the new thresholds
  while stored `idle_state` kept its old value until the next ingest. The hash
  now includes the resolved idle-detection settings for the types that read
  them — container, gpu, and the namespace idle rollup. node and pvc idle come
  from their own settings and stay skipped on an idle-only change, as does a
  PUT whose effective settings are unchanged.

- **Node list sorts on the row it displays
  ([#1105](https://github.com/pgarciaq/ros-ocp-backend/issues/1105)):**
  every `sort_*` key in the keys CTE was
  `MAX(CASE WHEN f.term = $t AND f.engine = $e THEN … END)`, so a node with no
  row for the request's term/engine got NULL for every key and landed in the
  `NULLS LAST` region while the response showed a fallback row's
  `classification`/`metrics`/`pod_count`. A node with the requested term but not
  the engine disagreed the same way. Measured on the SNO lab:
  `order_by=category&order_how=asc` served `hcp-mgmt-worker-1` last of 86 with
  `classification.category = "idle"`, which belongs in the first three.

  The keys now come from the row the response displays — the same
  `nodeUtilPrimaryScore` pick (term match +2, engine match +1, ties in the
  detail list's row order), computed as
  `(array_agg(<col> ORDER BY score DESC, term, engine))[1]` — and the cursor
  reads that row too, so the seek and the page order agree. Consequence worth
  knowing: a node without the requested term/engine is ordered by its fallback
  row's value, not last, so a listing can compare values from different terms;
  `filter[term]`/`filter[engine]` still narrow the rows before display.

- **Per-term variation sorts read only the rows the request serves
  ([#1106](https://github.com/pgarciaq/ros-ocp-backend/issues/1106)):**
  `order_by=cpu_variation_<term>_<engine>` pins the sort value to one
  term/engine row, but that pin was the left join's only `ON` predicate. A row
  outside the request's window, or excluded by `filter[term]`/`filter[engine]`,
  still supplied the page order and the cursor's `sv` while the response served
  a different row. Measured on the lab: `filter[term]=short` with
  `order_by=cpu_variation_medium_cost` served four containers displaying
  short-term variations 280, 150, 450, 150 — not in that order — and the cursor
  carried `sv=150` from the excluded medium row.

  The pin now carries every detail predicate (window and row filters) in the
  same `ON` clause on both list paths, so it can only match a served row. The
  join stays LEFT: a workload with no eligible pinned row keeps a NULL sort
  value, sorts with the other nulls, and its cursor carries no `sv`. A pin that
  conflicts with `filter[term]`/`filter[engine]` matches nothing and the list
  falls back to key order — strict NULL rather than silently substituting
  another term's value. Normal UI requests cannot hit that: the `cpu_variation`
  alias expands through the same `filter[term]`/`filter[engine]` values, so pin
  and filter agree.

- **Node list cursor pages no longer duplicate or drop keys
  ([#1099](https://github.com/pgarciaq/ros-ocp-backend/issues/1099)):**
  the page was ordered `<sort> <how> NULLS LAST, nk.node ASC` while the seek
  compared `(nk.cluster_uuid, nk.node)` ascending in both directions. With a
  tied sort value (zero savings is the norm under the default order) or a node
  name repeated across clusters, a key already served could satisfy the seek
  again while an unserved key was excluded: a live walk of 84 keys served 50
  rows with 45 unique and ended at `has_next=false` while `meta.count` stayed
  84.

  The page order now ends at the cursor's tie tuple (`cluster_uuid`, `node`),
  matching the seek in both directions.

- **A final cursor page carries no `links.next`
  ([#1100](https://github.com/pgarciaq/ros-ocp-backend/issues/1100)):**
  the offset link builders computed `next` from `offset+limit < count` and
  copied the request's `after`, and `PaginatedCollectionResponse` never cleared
  a link it did not set. A cursor walk's last page therefore reported
  `has_next=false` and still exposed a next link whose offset skipped on top of
  the cursor, returning rows that had already been served (84/84 on `/vm`).
  `next` is now cleared whenever `has_next` is false, on every paginating route.

- **List sorts take the sort key from the rows the detail query serves
  ([#1101](https://github.com/pgarciaq/ros-ocp-backend/issues/1101)):**
  the container and namespace page-key joins were constrained by the
  term/engine projection only, so a sibling row outside the request's window
  supplied the page order and the cursor's `sv` while the response displayed a
  different row. On the live 256-container dataset `order_by=category` served
  `oversized, zombie, zombie, optimized, oversized`. Both keys paths now join
  through the full detail predicate set (window and row filters), so the sort
  value and the cursor carry the value the served row displays.

- **Node list `order_by=category` sorts instead of failing with 503
  ([#1104](https://github.com/pgarciaq/ros-ocp-backend/issues/1104)):**
  the allowlist entry still carried an `f.` prefix, which the page CTE rewrote
  to `nk.category` — a column `node_keys` does not project — so a documented
  parameter failed with `column nk.category does not exist`. The entry now
  resolves to the keys column, and the cursor carries the category text instead
  of falling back to savings cents.

- **Six narrowing down-migrations refuse instead of failing mid-chain
  ([#1046](https://github.com/pgarciaq/ros-ocp-backend/issues/1046)):**
  A down-migration that recreates a narrower unique key cannot run over data the
  up-migration made legal: PostgreSQL raises a duplicate-key error and the
  rollback stops mid-chain. 000045, 000065, 000068, 000129, 000200 and 000202
  each re-add a key that the corresponding up migration widened.

  Each now opens with the #846 guard: a DO block counts the collision groups and
  raises naming the migration, the count and the remediation. The guard is the
  file's first statement, so a refusal executes no DDL and leaves the schema at
  the source version; the message states the dirty-at-source recovery.
  migrations/README.md lists the six in the indeterminate-survivor family.

- **PVC quality reads the short-term recommendation it documents
  ([#1031](https://github.com/pgarciaq/ros-ocp-backend/issues/1031)):**
  ReadClusterOldPVCRecommendations documented "short term only" but read
  term = 'medium', and BuildPVCQualityRows took the first row returned rather
  than the short/cost one. Stability was compared against a different window
  than the recommendation it describes.

  The reader now selects the short term and the builder selects it explicitly by
  term. An org whose term set omits short gets no PVC quality rows rather than a
  wrong-window row.

- **An idle zombie threshold of 0 disables it end to end
  ([#1010](https://github.com/pgarciaq/ros-ocp-backend/issues/1010)):**
  GET /settings/idle reported the stored zombie threshold, but
  idleConfigFromSettings replaced any non-positive value with the compiled
  default (1/10), so a tenant's explicit 0 had no effect on the classifier.
  The same guard made env-locked keys report as locked while the default still
  applied.

  Resolution is default -> stored overlay -> env lock, copied verbatim, so 0
  reaches librobne and disables the p95/peak threshold branch. An all-zero-usage
  window is still classified zombie by the earlier all-zero rule, which runs
  before the threshold test.

- **CSV exports stream the whole set on all five routes
  ([#1028](https://github.com/pgarciaq/ros-ocp-backend/issues/1028)):**
  format=csv reused the JSON paging window: the VM handler exported 10 rows and
  quota, PVC, cluster-quota and snapshot exported 20, so an export silently
  carried one JSON page instead of the set.

  All five handlers now set limit = RECORD_LIMIT_CSV and offset = 0 before the
  count and row queries, covering the flat and grouped branches, the shape
  handlers_history.go and handlers_machinesets.go already use.

- **Snapshot cursor keeps stored cents across a currency change
  ([#1024](https://github.com/pgarciaq/ros-ocp-backend/issues/1024)):**
  GetSnapshotRecommendations converted EstimatedMonthlyCost to the display
  currency before cutting the page and building the cursor, so the boundary
  encoded display-currency cents while the seek compares the stored
  estimated_cost_cents column. Following the cursor therefore depended on the
  exchange rate and skipped or repeated rows.

  The page is now cut and the cursor built from the scanned row (whose
  MoneyAmount.Cents is the stored value), and only the returned rows are
  converted.

- **Quota cursors encode the integer risk rank on both routes
  ([#1023](https://github.com/pgarciaq/ros-ocp-backend/issues/1023)):**
  /quota and /cluster-quota order on CASE risk_level WHEN 'high' THEN 3 WHEN
  'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END, but both cursors encoded the
  risk_level label. The follow-up request bound text against the integer CASE
  and answered 503.

  Both encoders now return the integer rank through one shared helper, so the
  cursor value round-trips the expression the seek compares.

- **VM savings pagination carries cents and pins a NULL boundary
  ([#1022](https://github.com/pgarciaq/ros-ocp-backend/issues/1022)):**
  Two halves of one cursor. The savings arm divided estimated_savings_cents by
  100 before encoding, so pgx narrowed 20.0 into the BIGINT seek for 2000 cents
  and the page boundary shrank by two orders of magnitude. And a NULL savings
  boundary encoded no sort marker at all, leaving HasSort false: the seek
  degraded to the tie-breaker and page 2 re-served the non-NULL rows.

  The cursor now carries int64 cents, and a NULL boundary is written as an
  explicit JSON null so HasSort stays true and the seek enters the NULLS LAST
  block.

- **Node-utilization cursor reads the requested term and engine
  ([#1021](https://github.com/pgarciaq/ros-ocp-backend/issues/1021)):**
  The node-utilization list binds the request's resolved (term, engine) in
  every sort expression, but nodeUtilSortValue ranged the term map and took the
  first engine block it found. Page 2 therefore seeked against another term's
  savings and served or skipped rows.

  The caller now passes the same (term, engine) pair the SQL binds and the
  encoder indexes RecommendationTerms[term+"_term"], picking Cost or
  Performance explicitly and carrying the stored cents.

- **filter[term] keeps the GPU block on container detail
  ([#1027](https://github.com/pgarciaq/ros-ocp-backend/issues/1027)):**
  ListResponseOptions.TermFilter carries the API key (medium_term) but the GPU
  map is keyed by the DB term spelling (rec.Term -> "medium"), so the
  single-key lookup missed and the omitempty gpu block disappeared under
  filter[term].

  filterGPUByTerm now tries the supplied spelling, then the DB spelling, and
  returns the key that matched so the projected block keeps the unfiltered
  response's key convention.

- **Snapshot quality list scopes RBAC without emitting rs.namespace
  ([#1026](https://github.com/pgarciaq/ros-ocp-backend/issues/1026)):**
  Both ApplyNativeRBAC call sites passed an empty namespace column, which
  falls through to rs.namespace. The quality query joins only q and c, so every
  caller with openshift.project grants got "missing FROM-clause entry for
  table rs" and the endpoint answered 503.

  snapshot_recommendation_quality stores one row per cluster and snapshot and
  has no namespace column (the recommendation_set rows it records are deleted at
  adoption), so "q.namespace" does not exist. The scope is built in the model
  instead, mirroring snapshotRBACClusterFilter: cluster grants narrow, project
  grants neither narrow nor deny, an ineligible identity or an explicitly empty
  cluster grant is denied.

- **Container list serves the row it displays, once
  ([#1025](https://github.com/pgarciaq/ros-ocp-backend/issues/1025)):**
  The DISTINCT ON page selector ordered the sort expression first, so
  ros_container_page_sort came from whichever term/engine sibling row held
  the extreme value, while assembly displays the term/engine-ASC-first row
  (nativeContainerDetailOrder). The keyset seek also ran before deduplication,
  so a sibling row below the cursor revived an already-served container on the
  next page.

  Row selection now orders term/engine first on both container paths, the seek
  runs on the deduplicated page keys, and filter[term]/exclude[term]/
  filter[engine] are applied to the sort join so the ordered value is the
  projected one the response shows.

- **Effective-rates cache is keyed by the date window it was fetched for
  ([#1000](https://github.com/pgarciaq/ros-ocp-backend/issues/1000)):**
  Koku resolves price lists by date (`price_list_effective_on=start_date`) and
  binds `namespace_aggregates` to `[cluster_id, start_date, end_date]`, but the
  in-memory rate cache was keyed by `org × cluster` alone. Two callers ask for
  different windows — the reship resolver for `now..now`, the processor for the
  lookback window — so whichever populated first decided the rate set for the
  next five minutes, and a savings recalculation in that period persisted
  recommendations priced with another window's rates (including a legitimately
  empty set). The key now carries both dates at the request's own UTC-day
  granularity, so two spellings of the same window still share an entry (a
  finer key would silently disable the cache), while a cost-model change
  invalidates every window of the pair by prefix instead of one key. No caller
  changed: the window was already an argument of `GetEffectiveRates`.

- **A partial snapshot-settings PUT no longer pins the storage rate to `$0.05`
  ([#1001](https://github.com/pgarciaq/ros-ocp-backend/issues/1001)):**
  `PUT /settings/snapshot` resolved the current settings with no cost data and
  then wrote all six columns, so any partial update (`{"stale_days": 45}`)
  materialised the compiled `$0.05/GiB-month` default as the tenant's stored
  rate. Because the resolver prefers a stored row, the tenant's cost-model
  storage rate became unreachable from then on and snapshot savings were priced
  at the default. The update now writes only the fields present in the request;
  an org without a row gets the compiled defaults for the rest, except the rate,
  which is stored as `-1` ("never set") so the chain still falls through to the
  env override or the cost-model rate. `-1` is outside the API's accepted range,
  so a deliberate `$0.05` is still stored as `0.05` and still wins. Rows already
  pinned by the old behaviour cannot be told apart from a chosen `$0.05` and are
  left alone; `DELETE /settings/snapshot` remains the way to unpin.

- **GPU time-slicing savings are bounded by the node's GPU inventory
  ([#1002](https://github.com/pgarciaq/ros-ocp-backend/issues/1002)):**
  `total_node_savings` multiplied the per-GPU saving by the number of candidate
  containers with nothing tying it to the node's cards, so a node with one card
  and four candidates reported four times a card's monthly cost — persisted as
  `estimated_savings_cents` and served as `estimated_monthly_savings`. The node
  digest's GPU count now reaches the grouping (`min(candidates, cards)`), which
  is also the rule the field documents. Nodes with no reported count fall back
  to one card, matching the existing per-container fallback, so the total is
  never unbounded. Note the ingested count is the node's advertised
  `nvidia.com/gpu` allocatable: on a time-sliced node that is cards × replicas,
  so the bound is exact for an unsliced node and remains loose on a sliced one
  until the operator reports a physical count.

- **PVC and snapshot lists label the cluster with its farm alias
  ([#1090](https://github.com/pgarciaq/ros-ocp-backend/issues/1090)):**
  `/pvcs`, `/pvcs/detail` and `/snapshots` returned `cluster_uuid` only, so the
  Optimizations PVC and Snapshots tables, their grouped-by-cluster rows and the
  PVC breakdown's *Cluster name* all showed a UUID while every other OpenShift
  surface showed the alias. Those routes now resolve the label the same way the
  VM routes do since
  [#1003](https://github.com/pgarciaq/ros-ocp-backend/issues/1003) —
  `LEFT JOIN LATERAL … ORDER BY last_reported_at DESC NULLS LAST LIMIT 1`, which
  keeps one row per recommendation despite `clusters` having no unique
  `(org_id, cluster_uuid)` — and serve it as `cluster_alias`. A cluster with no
  ingested alias is labelled by its UUID. The grouped-by-cluster view orders by
  the label it displays, with the UUID as the keyset tiebreak, so rows sharing
  an alias still appear exactly once across pages; `cluster_uuid` remains the
  value sent back for filtering and drill-down. Both CSV exports append
  `cluster_alias` as the final column, keeping positional consumers' order.
  The alias SQL now has one definition in `internal/model`, which the VM
  handlers also use instead of their two in-cluster copies.

- **cluster-quota list serves rows whose namespace declares no storage or pod
  quota ([#1089](https://github.com/pgarciaq/ros-ocp-backend/issues/1089)):**
  `quota_recommendation_sets` stores NULL for every hard/used resource a
  namespace never declared, and the list reprojection read those columns
  straight into the snapshot's `int64` fields, so one such row aborted the read
  with `cannot scan NULL into *int64` and
  `GET …/recommendations/openshift/cluster-quota` answered `503 unable to
  project cluster-quota recommendations` for the whole organization — the
  Optimizations summary strip calls that route on every page load. The scan now
  reads nullable columns through `*int64` and maps NULL to the zero the quota
  math already treats as "unset", matching the namespace snapshot reader and
  the quota detail/cluster-quota scans. The columns that are set keep their
  values, so a namespace with a declared storage limit still reports it.

- **VM list/detail serve `cluster_alias` and can sort by it
  ([#1003](https://github.com/pgarciaq/ros-ocp-backend/issues/1003)):**
  every other OpenShift list carries a farm label beside the UUID, but VM rows
  returned `cluster_uuid` only, so the optimizations Cluster column sent
  `order_by=cluster_uuid`, which the route does not declare, and a header click
  replaced the list with the error state. List and detail now join the
  `clusters` alias — `LEFT JOIN LATERAL … LIMIT 1` keeps one row per
  recommendation despite `clusters` having no unique `(org_id, cluster_uuid)` —
  and `cluster_alias` is a sort key alongside the existing ones. The label and
  the sort expression are the same `COALESCE(ca.cluster_alias,
  cluster_uuid::text)`, so a cluster with no ingested alias keeps its UUID as
  the label, cluster-grouped responses order by the same value the list
  returns, and keyset cursors compare the label the client displays.
  `cluster_uuid` is unchanged and remains the filter value; CSV export carries
  the alias too, appended as the final column so positional consumers of the
  export keep their existing order. A backend coverage
  test now fails when an allowlisted VM key is missing from the SQL column map
  or the cursor value, so the next such drift is caught in CI rather than on a
  header click.

- **Quota recommendations honor `openshift.project` grants
  ([#998](https://github.com/pgarciaq/ros-ocp-backend/issues/998)):**
  quota rows are namespace-grain — the same grain as containers and PVCs — but
  every quota route applied cluster scope only, and cluster scope is a no-op
  for an identity that holds `openshift.project` without `openshift.cluster`,
  so a project-scoped role read every namespace's quota in its organization.
  The server-owned project scope now composes with the cluster scope and the
  client `filter[project]` on the list, `group_by`, CSV export, detail and
  trend paths, and an out-of-scope namespace answers `404` on detail and trend,
  indistinguishable from an unknown one. `ClusterResourceQuota` stays
  cluster-grain by design: a CRQ row aggregates every namespace on the cluster
  and carries that list, so a project grant does not imply its parent cluster —
  a project-only identity gets an empty `/cluster-quota` list and a `404` detail
  instead of a cluster-wide row.

- **Operator-formatted VM rows ingest instead of being silently discarded
  ([#999](https://github.com/pgarciaq/ros-ocp-backend/issues/999)):**
  the collector writes every Prometheus value with
  `strconv.FormatFloat(v, 'f', 6, 64)`, so its integer columns arrive as
  `0.000000`; the parser read `restart_count`, `gpu_max_slices` (both the
  usage and the GPU-device companion CSV) with `strconv.ParseInt`, rejected
  every row, and the file still completed — VM recommendations were computed
  from nothing, with only a warning in the log. Those columns now accept a
  decimal value when it is integral and in range, and reject a fractional or
  out-of-range one rather than truncating. A usage file where *every* row was
  rejected is now an error that names the row count and the first rejection
  (an empty file stays a no-op), so the next format drift fails loudly
  instead of looking like an idle cluster.

- **Sorting by a per-term variation column no longer hides rows
  ([#996](https://github.com/pgarciaq/ros-ocp-backend/issues/996)):**
  a `*_variation_*` `order_by` names the term/engine row its sort value comes
  from, and the container and namespace lists applied that pin as a `WHERE` on
  the left-joined recommendation rows — `NULL = 'short'` is not true, so the
  left join behaved as an inner join and every workload without that term (the
  engine skips terms with insufficient data) vanished from all pages while
  `meta.count` still included it. The pin now lives in the join's `ON` clause,
  and the stale-inclusive namespace selector reads it through a `CASE` sort
  value, so such rows stay in the list ordered with the other nulls. The same
  selector now reads the row the alias names instead of the
  term/engine-ascending-first row, and the stale-inclusive namespace list no
  longer errors on `order_by=<variation>`.

- **`exclude[term]` subtracts instead of selecting
  ([#997](https://github.com/pgarciaq/ros-ocp-backend/issues/997)):**
  the term filter merged the include, exact and exclude families into one
  list and bound it as `term IN (…)`, so `exclude[term]=long_term` returned
  exactly the long-term rows the client asked to be rid of — the inverse of
  the documented "Exclude matching values", on both the container and
  namespace lists. Selecting (`filter[term]`, `filter[exact:term]`) and
  subtracting (`exclude[term]`) now bind separately (`term IN` /
  `term NOT IN`), an excluded term no longer sets `meta.min_data_days`, and
  an unknown value in any family is still the shared `400`.

- **The sleep advisory no longer misses one-busy-hour days or rotation
  fleets ([#835](https://github.com/pgarciaq/ros-ocp-backend/issues/835)):**
  the off-window veto read a per-container p95, which by construction
  catches activity only when it covers more than ~1/16 of the window's
  samples — a workload busy for one hour per day reads 0 at both cadences,
  and sixteen containers each busy for a different off-window hour sum to 0
  while the workload runs all night. Both shapes produced high-confidence
  "safe to sleep" advice. The evidence now also carries
  `off_hour_p75_max_mc` (migration 000227), the maximum over the day's
  off-window hours of that hour's nearest-lower-rank p75 — an hour counts
  when most of it is active (two of four samples at the 15-minute
  production cadence; the sole observation at hourly cadence), so a single
  sample never carries one — and the evaluator vetoes when either the p95
  sum or the hour-statistic sum reaches the same outside floor. Server
  ingestion, the robne CSV path and the CLI's DB write compute the same
  statistic. Pre-#835 rows read unmeasured (the #761 gate, as after every
  evidence-column addition) until re-ingestion, and the advisory evidence
  gains `outside_bh_hour_p75_max_mc:N`. See ADR-0348 §5.

- **The goleak gates ignore the expirable cache janitor in both of its resting
  states
  ([#987](https://github.com/pgarciaq/ros-ocp-backend/issues/987)):**
  every gate named the janitor by its *top* function
  (`IgnoreTopFunction(...expirable.NewLRU[...].func1)`), which matches only
  while it is parked on its ticker. Once a bucket has to wait for its entries to
  expire the top frame is `time.Sleep` and the ignore misses, so `internal/api`
  failed at package end — CI run 46304121169 attempt 1 did after 162.6 s while
  attempt 2 on the same SHA passed. The goroutine can never exit (`done` is
  never closed, `Purge()` does not close it, `Close()` is commented out
  upstream), so the only question is which frame to name:
  `IgnoreAnyFunction` on the goroutine body covers both states, whereas
  `deleteExpired` — the method that sleeps — appears only while sleeping and
  would lose the ticker state. The same wrong option sat in all ten gates, not
  just the two that had failed. `internal/testutil` now captures the janitor in
  both states and fails when any gate's ignore does not name a frame present in
  both, so an upstream rename (the name carries Go's `[...]` type elision) or a
  new gate fails a test instead of bringing the flake back.

- **The fleet heatmap keys its cache per cluster filter, not per two spellings
  that look alike
  ([#984](https://github.com/pgarciaq/ros-ocp-backend/issues/984)):**
  `filter[cluster]`, `filter[exact:cluster]` and `exclude[cluster]` were joined
  into the cache-key fragment with unescaped `|` and `=`, so a value containing
  those characters was indistinguishable from the next family's tag:
  `filter[cluster]=a&exclude[cluster]=b` and `filter[cluster]=a|exclude=b`
  produced the same key. A request whose filter matched nothing — documented to
  render an empty `200` — could therefore be served another filter's heatmap for
  as long as the entry lived (five minutes by default). The fragment is now a
  `sha256` digest of the three value sets, so no value can impersonate a
  delimiter, while the key stays independent of parameter order. Both requests
  are in the same org under the same cluster grant, so nothing crossed a tenant
  or an RBAC boundary; the fix removes the wrong answer, not a leak.

- **The published PDF books survive the intermittent Mermaid screenshot hang
  ([#960](https://github.com/pgarciaq/ros-ocp-backend/issues/960)):**
  `docs-pdf.yml` failed in roughly one run in three when Chrome's
  `Page.captureScreenshot` never answered, and because the `publish` job needs
  the build matrix, a hang left the rolling `docs-pdf` release serving the
  previous books. Raising puppeteer's `protocolTimeout` from its 180 s default
  to 600 s only moved the failure from 189 s to 602 s, which established the
  call as a deadlock rather than a slow render — the same page renders in 3–23 s
  when it succeeds. The per-attempt cap is now 120 s and **only** the timeout
  signature is retried, up to three attempts, so a Mermaid parse error, a missing
  browser or a missing input still fails on the first attempt. Each attempt's
  combined output is kept under
  `.docs-pdf-work/<section>/mmdc-logs/` and uploaded when the job fails — and,
  since [#980](https://github.com/pgarciaq/ros-ocp-backend/issues/980), also when
  a retry **recovered**: the marker it leaves makes a green job publish the log
  of the attempt that hung, which is the only evidence of the deadlock. The
  puppeteer config is generated once with
  `protocolTimeout` from `DOCS_PDF_MERMAID_TIMEOUT_MS` and
  `executablePath` set only when a system Chrome exists, so the two former
  branches cannot drift; the checked-in `scripts/docs-pdf/puppeteer.json`, which
  the script never read, is removed rather than left as a misleading answer to
  the issue's own title.

- **Both HCP fleet-capacity routes read the three-mode cluster filter
  ([#965](https://github.com/pgarciaq/ros-ocp-backend/issues/965)):**
  `/recommendations/openshift/hcp/fleet-capacity` and its
  `/hcp/fleet-capacity/history` accepted flat `cluster_uuid`,
  `filter[cluster_uuid]` and `filter[cluster]` only, validated the value with a
  UUID parse, and compared it byte-for-byte against the RBAC grant. An alias
  was therefore a `400 invalid cluster_uuid`; `filter[exact:cluster]` and
  `exclude[cluster]` were ignored (the list returned the unfiltered set); a
  repeated value kept the first; and a valid but non-canonical UUID (uppercase,
  braced, `urn:uuid:`) passed validation and then failed the grant comparison,
  answering an empty `200` for a cluster the caller may read. Both routes now
  resolve the cluster identity (flat `cluster_uuid`/`cluster` or bracket
  `filter[cluster_uuid]`/`filter[cluster]`) as an include in the same family as
  `filter[exact:cluster]` and `exclude[cluster]`: the **list** renders one row
  per cluster, so an alias returns the union of every match, `exact` binds the
  whole alias, `exclude` subtracts, repeats union, and a value both kept and
  dropped is the shared `400`; **history** is a per-cluster trend, so it takes
  the one-cluster rule — an ambiguous alias is a `400` with the match count,
  applied after `exclude` subtraction, and a request resolving to no readable
  cluster stays a non-disclosing `200` with an empty page. The routes now read
  the grant through the same resolver as every other cluster surface, so an
  ungranted cluster remains non-disclosing (`200`, empty data) rather than an
  error. `openapi.json` documents the three cluster parameters on both routes
  and the `queryvocab` rows list `cluster` as a read parameter.

- **The ten single-object and per-cluster history routes read the same
  `filter[cluster]` / `filter[exact:cluster]` / `exclude[cluster]` contract as
  every list surface
  ([#977](https://github.com/pgarciaq/ros-ocp-backend/issues/977)):**
  `/nodes/{node}`, `/gpu/timeslicing/{node}`,
  `/node/{id}/hourly-utilization`, `/vm/hourly-activity`,
  `/vms/{vm_name}/history`, `/gpu/timeslicing/history`, `/pvcs/detail`,
  `/quota/detail`, `/cluster-quota/detail` and `/vm/detail` read one plain
  cluster value and ignored the rest: where a cluster is mandatory an
  `exact`-only or `exclude`-only request answered `400` naming the missing
  `cluster_uuid`, and where it is optional it fell through to the unfiltered
  lookup across every granted cluster; a repeated value kept the first. All ten
  now resolve the object coordinate (flat `cluster_uuid`/`cluster`, or bracket
  `filter[cluster_uuid]`/`filter[cluster]`) as an include in the same family,
  so `filter[exact:cluster]` names a cluster, `exclude[cluster]` subtracts it,
  repeats union, and a value both kept and dropped is the shared `400`. The
  one-cluster rule now covers `/gpu/timeslicing/{node}` and
  `/vm/hourly-activity` too and is applied **after** exclude subtraction; a
  request that resolves to no readable cluster keeps the route's own empty
  outcome (`404 node not found` on the two node routes, `200` with an empty
  series or page elsewhere), never a `400`, so existence is not disclosed. The
  GPU time-slicing live fallback now receives the narrowed set, not the whole
  grant. `openapi.json` documents the three cluster parameters on all ten
  routes (and fills the seven parameter lists that were empty), and the
  `queryvocab` rows accept the bracket spellings the gate had been refusing.

- **Every cluster list and aggregate surface honours `filter[exact:cluster]`,
  `exclude[cluster]` and repeated values
  ([#970](https://github.com/pgarciaq/ros-ocp-backend/issues/970)):** twelve
  surfaces — `/nodes`, `/pvcs`, `/snapshots`, `/snapshots/summary`, `/quota`,
  `/cluster-quota`, `/machinesets`, `/vm`, `/gpu/mig`, `/gpu/timeslicing`,
  `/fleet-heatmap` and the grouped `/savings-summary` — applied only the first
  plain `filter[cluster]` value. They run hand-written SQL or hand the engine a
  set of cluster UUIDs, so they could not reuse the ORM mapper that already had
  the three-mode contract: an `exact`-only or `exclude`-only request answered
  `200` with the **unfiltered** page, and a repeated value kept its first
  instead of unioning. All twelve now resolve the three modes once through a
  shared resolver and apply the result as a SQL predicate
  (`cluster_uuid = ANY($n::uuid[])`, so indexes still apply) or as the engine's
  cluster set. The result composes with the caller's RBAC grant and can only
  narrow it, and it is part of the fleet-heatmap cache key, so a filtered page
  is never served from an unfiltered entry. `filter[exact:cluster]` is now
  case-insensitive everywhere, matching `exclude[cluster]` (#973); an include
  that matches no readable cluster is the surface's empty outcome, an exclude
  that matches nothing subtracts nothing, and a value both kept and dropped is
  the existing `400`. The ungrouped `/savings-summary` is deliberately
  untouched (#966), and the ten single-object/per-cluster-history routes are
  tracked separately in
  [#977](https://github.com/pgarciaq/ros-ocp-backend/issues/977). `openapi.json`
  now documents the three cluster parameters
  once in `components.parameters` and references them from all twelve routes.

- **`/vm` applies `filter[is_power_off_candidate]`, the filter koku-ui-ros
  already sends ([#976](https://github.com/pgarciaq/ros-ocp-backend/issues/976)):**
  the VM list exposed `metadata.is_power_off_candidate` and code **64**, and the
  UI's “Power-off candidate” toolbar filter sent the parameter, but no handler
  or engine clause read it — the filter answered the unfiltered page. It now
  narrows on `category = 'power_off_candidate'` (`true`) or its complement
  (`false`), matching `is_idle` / `is_abandoned` / `is_oversized`, and a
  non-boolean value is the same `400`. The flat spelling
  (`?is_power_off_candidate=true`) works as well as the bracket form, so the UI
  needed no change; `openapi.json` and the `queryvocab` row carry the key, so
  the #961 gate admits it instead of answering `400`.

- **`robne --input <directory>` reads whose `.tar.gz` members it used to drop,
  and refuses a directory that holds both forms
  ([#974](https://github.com/pgarciaq/ros-ocp-backend/issues/974)):** the
  directory loader filtered entries to `.csv` before classifying, so a
  directory of payloads loaded nothing from them and ended as the misleading
  “no ROS … CSV found” — exit `1` for per-cluster tarballs, and worse, exit `0`
  on the extracted CSVs beside a foreign-cluster tarball, which silently
  discarded that payload. A directory of `.tar.gz` / `.tgz` payloads now merges
  their members exactly like members of one payload: per-month tarballs of one
  cluster load as one input, and distinct clusters trip the existing
  single-cluster guard naming both IDs. A directory holding a payload **and**
  its extracted CSVs is rejected with an error naming both sets, because
  loading both would count every row twice and the CLI cannot tell which form
  is current. Cost-only CSV siblings stay harmless (they never load ROS rows),
  and a rejected directory now names what it considered but could not use — a
  skipped companion CSV with its reason, a subdirectory (the loader is one
  level deep), a payload with no ROS CSV inside, or a corrupt payload by
  filename — instead of the bare “no ROS … CSV found”.

- **`/vm` applies the three category filters its clients already send
  ([#961](https://github.com/pgarciaq/ros-ocp-backend/issues/961)):**
  `filter[is_idle]`, `filter[is_abandoned]` and `filter[is_oversized]` were
  documented, exercised by IQE and mapped by koku-ui-ros, but the list handler
  read none of them — every request returned every VM, so `is_idle=true`
  answered with abandoned and oversized rows too. They now narrow on the
  category the response derives the same metadata boolean from (`is_idle=true`
  is exactly `category=idle`; `false` is the complement), and a non-boolean
  value answers the same `400` as `is_network_bound`. The flat spellings the UI
  sends (`?is_idle=true`) work as well as the bracket form. The audit that
  preceded the gate also found `/vm` missing `guest_agent_detected`, `has_gpu`
  and `is_network_bound` from its accepted keys — keys the handler has always
  read — which enforcement would have turned into `400`s; the row is corrected.

- **`/nodes/{node}` reads the documented `filter[cluster]` spelling
  ([#972](https://github.com/pgarciaq/ros-ocp-backend/issues/972)):** the node
  detail handler read only the flat `cluster_uuid` / `cluster` pair, so the
  bracket form every sibling detail route accepts fell through to the
  unfiltered path. A node name that exists in several clusters then answered
  `200` with **another cluster's object**, and an alias resolving to several
  clusters bypassed the shared `400` that tells the caller to narrow the alias —
  the #969 ambiguity rule was unreachable through the documented form. The
  handler now reads `filter[cluster_uuid]` and `filter[cluster]` after the flat
  forms: a UUID binds its cluster, a single-cluster alias resolves, an
  ambiguous alias is the `400` with the match count, and an unknown alias stays
  `404 node not found`. The flat forms are unchanged.
- **`exclude[cluster]` matches the alias case-insensitively
  ([#973](https://github.com/pgarciaq/ros-ocp-backend/issues/973)):** exclude
  compared the value to `cluster_alias` byte-for-byte, while the include form
  is a case-insensitive substring. An alias copied in another case therefore
  excluded **nothing** — the page came back whole, which reads as "the cluster
  has no rows" — and `exclude[cluster]=demo` removed nothing even though
  `filter[cluster]=demo` selected rows on the same route. Exclude is still an
  exact alias match (no substring, so it cannot hide more clusters than the
  caller named); only the case comparison changed. The collision check follows:
  `filter[cluster]=X&exclude[cluster]=x` is now the existing `400` on the
  cluster parameter instead of a silently empty page. Other parameters keep
  their exact, case-sensitive comparison.

- **`filter[cluster]` works on the snapshot summary
  ([#963](https://github.com/pgarciaq/ros-ocp-backend/issues/963)):** the
  filter was bound straight to the `cluster_uuid` column, so every non-UUID
  value — including the alias form the parameter is documented to accept —
  failed Postgres's uuid cast and the whole request answered `503`. It now
  resolves like the rest of the API: a UUID binds exactly, anything else is an
  org-scoped, case-insensitive alias substring, and the summary aggregates
  every matching cluster (each group still carries its `cluster_uuid`). The
  response currency is the one cluster's currency when the filter resolves to
  exactly one, and the org default when it aggregates several.
- **The node hourly series and the GPU time-slicing history accept an alias
  ([#964](https://github.com/pgarciaq/ros-ocp-backend/issues/964)):** the
  hourly series compared the value to a UUID column and dropped anything else,
  so an alias returned an empty series; the time-slicing history had the same
  exact-UUID assumption. History rows carry the cluster, so it now returns the
  **union** of every matching readable cluster. Hourly digests do not carry a
  cluster column — one series cannot interleave two clusters — so an alias
  resolving to several answers the shared `400` (match count plus the way
  out), one that resolves to nothing keeps the empty `200`, and a lookup
  failure is a `503`.
- **The single-object detail routes resolve aliases and refuse to pick a
  cluster ([#967](https://github.com/pgarciaq/ros-ocp-backend/issues/967)):**
  `/vm/detail`, `/pvcs/detail`, `/quota/detail` and `/cluster-quota/detail`
  accepted only an exact UUID; an alias — including the UI's own spelling —
  was indistinguishable from a missing object and answered `404`. All four now
  resolve the filter, and because their response is one object, an alias
  resolving to several readable clusters answers the shared `400` instead of
  returning whichever cluster the query happened to hit. An unresolvable value
  keeps the `404`, a lookup failure is a `503`, and the whole check runs inside
  the caller's RBAC grant. `/vms/{vm}/history` moves to the union contract: its
  rows carry the cluster, so a substring returns every matching cluster's
  history.
- **Node detail refuses an ambiguous alias instead of merging two clusters
  ([#969](https://github.com/pgarciaq/ros-ocp-backend/issues/969)):**
  `/nodes/{node}` shipped in #950 on the union contract, but its response
  carries a single `cluster_uuid` while its `daily_digests` were concatenated
  from every matched cluster. With an alias covering two clusters that both
  report the same node name, the payload mixed one cluster's sizing numbers
  with both clusters' days, labelled as one cluster. It now answers the shared
  `400` when the filter resolves to several readable clusters; a filter naming
  exactly one keeps working, one that resolves to nothing stays `404 node not
  found`, and a lookup failure is `503`.
- **`/history` and the quality endpoints accept a UUID and an alias
  ([#968](https://github.com/pgarciaq/ros-ocp-backend/issues/968)):** these
  six mappers emitted `cluster_alias IN (…)`, comparing the client value to
  the alias **exactly**. A cluster UUID — the shape every other surface binds —
  matched no alias and returned an empty page, and a partial alias did the
  same. All six now share the container lists' atoms: a UUID binds the uuid
  column, anything else is a case-insensitive alias substring, several values
  are OR'd, and the exact-alias key is gone from the native allowlist.
  `exclude[cluster]` and `filter[exact:cluster]` now negate and bind literally
  here too. The boundary is the reader, not the route family: the aggregate
  readers that take a single cluster — `/nodes`, `/pvcs`, `/snapshots`,
  `/snapshots/summary`, `/quota`, `/cluster-quota` — read the plain
  `filter[cluster]` form only and ignore the other two (measured on the bench:
  `/nodes` answers 86 rows unfiltered and 86 for
  `filter[exact:cluster]=<uuid>`).
- **`filter[exact:cluster]=<alias>` filtered nothing on the native lists
  ([#968](https://github.com/pgarciaq/ros-ocp-backend/issues/968)):** the
  exact form builds a `c.cluster_alias = ?` atom, and the native allowlist —
  which `ApplyQueryParams` uses to drop unknown keys instead of failing the
  request — did not carry it. The request answered `200` with every cluster's
  rows: on the bench `/history?filter[exact:cluster]=demo-special` returned
  61,244 rows where that alias owns 960, `/quality/containers` 12,743 where it
  owns 160, `/namespace` 164 where it owns 15, and the container list
  `/recommendations/openshift` 1,783 where it owns 30. The atom is now
  allowlisted for the container and the namespace mapper, and the
  `org_container_keys` / `org_namespace_keys` remap tables carry it as well:
  those two were dropping it from the count and page legs, visible only as a
  false "skipping unknown query key" warning because the detail-eligibility
  predicate happened to mask the dropped clause. The deprecated `/container`
  compat route was never affected — it resolves the filter into
  `recommendation_sets.cluster_uuid IN ?` before the allowlist sees it — and the
  alias-include form was never affected either. A unit test that asserted the
  mapper's map content passed throughout, which is why the end-to-end legs are
  now asserted on rows returned.

- **`filter[cluster]` returns every matching cluster on the surfaces that still
  compared the value to a UUID ([#950](https://github.com/pgarciaq/ros-ocp-backend/issues/950)):**
  the GPU time-slicing **detail** route, the node-utilization **detail** route
  (`/nodes/{node}`), the fleet **heatmap**, `/vm`, `/machinesets` and the
  savings-summary grouped paths (by `idle_state` and by tag)
  compared `filter[cluster]` to cluster UUIDs literally, so an alias that
  the GPU time-slicing and MIG lists accept returned `404 node not found` (the
  detail routes) or a silent `200` with an empty page (the rest). All six now
  share one helper with the #947 lists: a UUID binds exactly, anything else is
  an org-scoped, case-insensitive substring over the cluster alias, and the
  result is the union of matches intersected with the RBAC grant. The
  intersection is explicit — an alias resolving only to ungranted clusters
  returns nothing, and a restricted caller with an empty grant no longer gets
  the union. A lookup failure answers `503`, never an empty `200` (#953's rule,
  now applied here too). The detail routes keep their `404`: they are node
  lookups, and a filter resolving to no readable cluster is an unknown node
  there.
- **Every filter value now matches literally — the ILIKE escaping invariant
  holds repo-wide ([#957](https://github.com/pgarciaq/ros-ocp-backend/issues/957)):**
  `filter[cluster]` was escaped in #956, but four ad-hoc constructions
  remained. `filter[gpu_model]` on the GPU time-slicing list, grouped and
  detail surfaces and `filter[guest_os]` on `/vm` wrapped the raw value as
  `%value%`, so `%` and `_` acted as SQL wildcards (`filter[gpu_model]=%`
  returned every row). The `*`-translation in `filter[machineset_name]` and
  the snapshot summary's `filter[project]` replaced `*` with `%` and left
  metacharacters live inside the generated pattern, so
  `filter[machineset_name]=*_*` matched every name. All four now build their
  pattern through one constructor: `%` and `_` match themselves, and `*`
  remains the only wildcard (`*` alone still means all rows). GPU
  time-slicing history also moves from exact to literal substring model
  matching, so a partial model name works on every `filter[gpu_model]`
  surface instead of returning nothing on one of them.
- **`filter[node]` is one exact identifier on every surface
  ([#958](https://github.com/pgarciaq/ros-ocp-backend/issues/958)):** the GPU
  time-slicing list, grouped and detail handlers compared node names
  case-insensitively while `/nodes` (list and detail), `/vm`, `/machinesets`,
  node hourly and the time-slicing history endpoint compared them exactly. A
  case variant therefore returned rows on one surface and `404 node not
  found` on another. The case-insensitive builder now compares exactly,
  matching the documented contract, so `/nodes?filter[node]=node-ros-a` and
  `/nodes/node-ros-a` agree with `/gpu/timeslicing`. Node names are
  lower-case DNS labels, so no functional index or migration is involved.
- **`filter[term]` accepts the same vocabulary everywhere, and an unknown
  value is a 400 ([#959](https://github.com/pgarciaq/ros-ocp-backend/issues/959)):**
  `/vm` bound the raw value against a column storing `short_term` /
  `medium_term` / `long_term` while every other surface normalised
  `short` / `medium` / `long`. `/vm?filter[term]=short` — the spelling its
  siblings accept and the one `/gpu/timeslicing` emits — returned an empty
  page, and `filter[term]=fortnight` returned `200` with `count: 0` instead
  of a `400`. Every term surface now accepts both spellings in any case,
  `/vm` translates at the bind (no migration, no storage change), and an
  unknown value is a `400` with one shared message. That covers every term
  surface, including the ones that had drifted on their own: `/fleet-heatmap`
  accepted only the bare spelling, the VM detail and history routes bound the
  raw value, `/savings-summary` accepted only the bare spelling, and the
  namespace history route passed the raw value straight into SQL. The
  namespace list's `400` now carries the term message instead of the generic
  parse error.
- **Cluster filters now mean what they say — aliases match literally, UUIDs
  are case-insensitive ([#956](https://github.com/pgarciaq/ros-ocp-backend/issues/956),
  [#951](https://github.com/pgarciaq/ros-ocp-backend/issues/951)):**
  `filter[cluster]` alias matching is an ILIKE *contains* match, so `%` and
  `_` in a filter value acted as SQL wildcards — `filter[cluster]=%`
  matched every cluster in the org. Aliases now match literally (the value
  is escaped, and one constructor builds every such pattern — a claim that
  #957 extended to the rest of the repository's ILIKE parameters). Separately, a
  UUID filter in upper case or without dashes silently returned no rows on
  the GPU time-slicing, MIG and nodes lists, because the value was compared
  as text against the canonical lower-case cluster UUID; UUIDs are now
  canonicalized before every string comparison, including the RBAC grant
  set. Unknown aliases keep the 200 + empty contract.
- **A failed cluster-filter lookup now answers 503, not an empty list
  ([#953](https://github.com/pgarciaq/ros-ocp-backend/issues/953)):** on
  the GPU time-slicing and MIG lists, an error while resolving
  `filter[cluster]` (database unavailable, pool exhausted) was
  indistinguishable from a filter that legitimately matches nothing — the
  request returned a confident `200` with `count: 0`. It now returns `503`
  with a message; the display-currency lookup on the nodes list stays
  best-effort by design, since it only labels currency and degrades to the
  org default with a warning.
- **Substring cluster filters now return the union of matches on the GPU time-slicing and MIG lists ([#947](https://github.com/pgarciaq/ros-ocp-backend/issues/947)):**
  a `filter[cluster]` value matching several clusters by alias substring
  (e.g. `team-a` matching `team-a-frontend` and `team-a-backend`) now
  returns every matching cluster's rows on the GPU time-slicing and MIG
  lists — union semantics, matching koku's alias contract and the main
  list surfaces. Previously those two surfaces resolved a multi-match
  alias to its first-matched cluster only. The display-currency resolution
  for multi-match filters remains first-match, in a deterministic order
  (the lowest matching cluster UUID) (clusters may differ in
  currency; a union rate would be a fiction). Unknown aliases keep the
  200 + empty contract. Other cluster surfaces are covered by
  [#950](https://github.com/pgarciaq/ros-ocp-backend/issues/950).
- **High-rate FX conversions were silently wrong ([#948](https://github.com/pgarciaq/ros-ocp-backend/issues/948)):**
  the integer FX conversion introduced for #462 overflowed its remainder
  term for exchange rates above ~9.2 (JPY ~150, HUF ~400, IDR ~15000),
  producing wrong converted amounts above roughly $600K in those pairs.
  The term now computes in 128-bit arithmetic (math/bits) — verified
  against an arbitrary-precision big.Int oracle across the previously
  broken region. The same fix guards a pathological `math.MinInt64`
  cents value that previously caused infinite recursion (a process
  crash, [#945](https://github.com/pgarciaq/ros-ocp-backend/issues/945)),
  and removes the dead float-rate conversion helper #462 had replaced
  ([#946](https://github.com/pgarciaq/ros-ocp-backend/issues/946)).
- **FX conversion is integer arithmetic; the display currency stops inventing USD ([#462](https://github.com/pgarciaq/ros-ocp-backend/issues/462)):**
  the exchange rate masu sends as a string (to keep Decimal digits) is now
  parsed to integer parts-per-billion and applied with an overflow-safe
  integer conversion — no float64 round-trip, and amounts above ~$92M per
  row (where the naive product would overflow int64) convert exactly. The
  display-currency chain is now **user preference → cost-model currency →
  USD**: when the user's preference is unavailable and the cluster's cost
  model is known (e.g. EUR), savings display in the stored currency instead
  of a phantom USD conversion. USD remains the final fallback, matching
  koku's own cost_units Coalesce. (The unset-preference case needs a
  one-line koku follow-up to be distinguishable from a real USD preference —
  tracked on #462.)
- **Tag sync no longer fails the whole org on high-cardinality keys ([#941](https://github.com/pgarciaq/ros-ocp-backend/issues/941)):**
  one enabled tag key with more than 500 distinct values made the entire
  all-or-nothing org tag sync fail validation (HTTP 400) — koku re-raised,
  the org kept stale tags indefinitely, and the failure repeated every sync
  with nothing visible in ROS. The per-key cap is now 10,000 (20× headroom
  for a high-cardinality key) with a new total budget of 100,000 values
  across the catalog — the worst-case payload stays exactly what it was
  (koku bounds enabled keys at 200, so 200 × 500 was the real ceiling).
  The budget is the bound that does not depend on the producer's key count.
- **GPU savings survive without configured rates — the Tier-B GPU rate ([#942](https://github.com/pgarciaq/ros-ocp-backend/issues/942)):**
  when no `gpu_cost_per_month` is configured, GPU time-slicing and MIG
  recommendations now price their savings from observed spend instead of
  reporting zero: a cluster-level rate derived as (the namespaces' explicit
  GPU charges) ÷ (the cluster's GPU inventory in GPU-count-months, from the
  node digests). The configured rate always wins when present. The rate's
  numerator is `cost_model_gpu_cost` only — infrastructure spend (which on
  OCP-on-cloud carries the cloud's GPU instance cost) never enters, so GPU
  money is counted once; and GPU money still never prices CPU/memory
  container savings (#905's attribution rule). The usage-based refinement
  (gpu-hours, when koku sends them) is tracked separately (#943).
- **Reship: clusters without a koku source are terminal, not retried ([#937](https://github.com/pgarciaq/ros-ocp-backend/issues/937)):**
  a pending cluster whose provider resolution fails permanently (masu
  `effective_rates` 404 — the org has no koku source for it, so the reship
  can never succeed and there is nothing to reship) now clears its pending
  flag on the first attempt with a one-time skip warning, instead of burning
  the retry budget on a failure that can never change. Transient failures
  (5xx, timeout) keep the mark-and-retry semantics. The resolution-failure
  reason `no_cost_model` is renamed `no_provider` — it was a misnomer: a
  provider without a cost model resolves fine (koku's 200 path handles
  missing models); the 404 means provider-not-found (or org-unknown), both
  permanent.
- **Reship poller: bounded exhaustion instead of an eternal warning loop ([#936](https://github.com/pgarciaq/ros-ocp-backend/issues/936)):**
  once a pending cluster's retry budget (`ROS_RESHIP_MAX_RETRIES`, default 10)
  is spent, the poller logs one ERROR at the final attempt (with its metric)
  and then goes quiet — previously it warned on every poll interval (60s)
  forever, because the pending flag only cleared on masu success. The flag
  now deliberately stays set, so a service restart re-arms the budget
  (masu outages correlate with restarts). Additionally fixes a wiring gap:
  `ROS_BUSINESS_HOURS_RESHIP_FORWARD_ONLY_FALLBACK` was never applied to the
  poller — the only path with a retry loop — so the documented option was
  dead; with it enabled, exhaustion now transitions the cluster to
  forward-only BH recommendations (clears the flag). The stale "marked as
  permanently failed" wording in the configuration docs is corrected to the
  real semantics.
- **Node usage plausibility gate: notification code 88 ([#890](https://github.com/pgarciaq/ros-ocp-backend/issues/890)):**
  a node whose summed p95 usage exceeds its allocatable capacity by more than
  a 1% tolerance now carries `NODE_USAGE_OVER_CAPACITY` (88) — physically
  impossible for an honest producer, so the data is implausible (double-counted
  or misattributed pods upstream) and sizing on the node is unreliable until
  corrected. Usage-only by design: requests above allocatable are legitimate
  overcommit and not gated; nodes without a stored allocatable are not checked.
  The code self-clears — node notification codes are recomputed and replaced
  each run, so it disappears once corrected data replaces the window. The 1%
  tolerance is derived, not tuned (rationale on the public notification-codes
  page): the honest noise floor is ~0 (a percentile of values at or below
  capacity cannot exceed capacity; a real cluster measured 99.6% at worst),
  and the band exists to absorb kernel/cgroup accounting artifacts while
  catching the 101–105% double-counting class.
- **db-mode tag catalog values read the label summaries ([#868](https://github.com/pgarciaq/ros-ocp-backend/issues/868)):**
  `DBTagProvider.GetTagValues` read `reporting_ocptags_values` — the table whose
  arrays are rebuilt per summarization run from that run's report periods only,
  so for a key/value shared by two clusters the last-summarized cluster owns
  them (#815's mechanism) and `/internal/tags/status` value lists could be
  stale or incomplete. It now reads the pod and storage label summaries
  joined through the report period with the ADR-0353 month-snapped window —
  the same source and window the #815 filter predicate and the api-mode push
  use, so db mode and api mode report the same catalog. Keys were already
  correct (the enabled-tag-keys table); the api-mode provider is unaffected.
  The month-snapped window helper was relocated to the tags package
  (`LabelSummaryWindow`) so both consumers share one home.
- **`rosocp_recommendation_duration_seconds` buckets span the observed range ([#896](https://github.com/pgarciaq/ros-ocp-backend/issues/896)):**
  the recommendation histogram used `prometheus.DefBuckets`, whose largest
  finite bucket is 10 s — the container phase ran ~15 s per observation
  (~112 s before the DB tuning), so every slow observation landed in `+Inf`
  and the histogram could not answer "how slow, and did it get faster?".
  It now uses the sibling pipeline histograms' exponential ladder
  (`ExponentialBuckets(0.01, 3, 12)`, finite to ~1771 s), keeping every
  duration metric on the same `le`-ladder. Queries are unaffected
  (`histogram_quantile` is bucket-set agnostic; no consumer assumed the old
  set — checked).
- **The reship coalescing guard drains the SET of pending clusters, not the latest slot ([#863](https://github.com/pgarciaq/ros-ocp-backend/issues/863)):**
  concurrent business-hours settings edits at different scopes (an org-level edit
  resolving to all org clusters vs. a cluster/namespace-level edit) pass different
  cluster sets for the same org; the guard's latest-wins replace silently dropped
  the earlier arrival's clusters from the in-memory batch, relying on the
  background poller to recover them, delayed. The guard now merges (unions with
  dedup) coalesced arrivals and the trailing loop consumes the accumulated set —
  #812's pending-set semantics applied to the reship sibling. ADR-0218/0235
  amended; the poller backstop is unchanged. Discovered during the readiness pass:
  the poller's exhaustion path has no terminal state (an eternally-warning tick
  for permanently-failed clusters) — filed separately as #936.

- **Business-hours detail reasons no longer mislabel a sufficient day count as insufficient data ([#934](https://github.com/pgarciaq/ros-ocp-backend/issues/934)):**
  the node, GPU container, GPU timeslicing and VM business-hours detail
  sections used one `insufficient business hours data: N days available, M
  required` reason for two distinct gates — the observed-day gate and the
  missing-recommendation gate — so a row with sufficient days but no sizing
  (no rec for the term/engine, or nothing qualifying to size: no containers,
  a stale node, no candidates after partition, majority below the
  timeslicing threshold) served a self-contradictory "24 days available, 7
  required". Those gates now report separately: the day-count reason only
  appears when the day count is actually failing, and the no-sizing case
  serves `no qualifying business-hours recommendation: N days available, M
  required` — waiting for more observation days does not change that
  outcome. The container (processor-path) reasons were already day-gated
  and are unchanged.

### Documentation

- **Two ADR records asserted contradictory statuses, and the upgrade runbook's
  schema-version step could not report success
  ([#1165](https://github.com/pgarciaq/ros-ocp-backend/issues/1165)):**
  ADR-0322 opened with `Accepted — supersedes ADR-0104 and ADR-0262` above a
  paragraph marking it superseded, and its row in `docs/adr/README.md` repeated
  the stale status. It now names the record that replaces it — the
  [`dual-write plan`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/dual-write-plan.md) status banner of
  2026-08-11 — and states that its temporary supersession of ADR-0104/0262
  never took effect, instead of leaving the reader to reconcile two statuses.
  Step 5 of the upgrade runbook derived the head from the zero-padded filename
  (`000239`) and string-compared it with `schema_migrations.version` (`239`), so
  a correctly migrated database always printed `MISMATCH`; the head is now
  stripped of leading zeros, and an uninitialised or unreadable
  `schema_migrations` is reported as itself rather than as a version mismatch.
  The hand-maintained ADR table on the site was also missing five records:
  0357–0359 had been appended after the page's closing paragraph, where MkDocs
  published them as literal text rather than table rows, and 0360–0361 were
  never added. All five are table rows now.

- **The term-window tables are generated from `DefaultTerms()`, and every
  documented `filter[term]` route pins its settings family
  ([#1154](https://github.com/pgarciaq/ros-ocp-backend/issues/1154)):** each
  per-plugin term table was a hand-typed copy of numbers the code owns (all
  correct, none tied to the code), and `openapi.json` advertised `filter[term]`
  on 21 operations with no statement of which settings family any of them
  reads. `docsgen` now carries each plugin's `window_days` / `min_data_days` /
  `decay_half_life_hours` from its `TermProvider` and renders the tables on the
  engines page, the container/namespace/VM/node feature pages, the container,
  node, VM and PVC plugin pages, the query-parameter reference, the
  expected-value rows of the native-engine verification runbook, and — as one
  cell per row — the 45 per-setting term defaults on the configurability page;
  the pages that only quoted the numbers in prose now describe the shape or
  link to the canonical table instead. A stale block now names
  its page **and** block (`docsgen: stale block: <page> (<slug>)`), and
  `make docs-check-generated` runs that check before the byte comparison.
  `internal/api` pins every documented term operation to a family
  (container / namespace / node / gpu / vm / pvc) and fails on a route that
  advertises the parameter without an entry. The map forces a decision; it does
  not prove the handler reads the parameter — the per-family integration tests
  remain that proof. No runtime change; docs and tests only.

- **The VM term windows now say why they are longer than the container
  family's
  ([#1152](https://github.com/pgarciaq/ros-ocp-backend/issues/1152)):** the
  default table (7 / 15 / 30 days, min data 3 / 7 / 15) was recorded in three
  places and explained in none, so the question the truthful labels now raise
  on the VM page — why not 24h / 7d / 15d like the other tabs — had no answer.
  The VM feature page carries the reason once: VM digests are daily, so a
  one-day term would hold a single row; every term emits only when its window
  holds `min_data_days`; and power-off detection (notification **64**) needs
  14 daily digests inside the term window, so a 1 / 7 / 15 table would drop 64
  from `medium_term` as well. The plugin reference and the configurability
  reference link to that paragraph instead of restating it. No behavior change.

- **Reference tables are generated from the code that owns them
  ([#1116](https://github.com/pgarciaq/ros-ocp-backend/issues/1116)):** the
  notification-code tables, the plugin trait matrix and the ADR count were
  second copies of lists the code owns, and nothing regenerated or counted them.
  They had drifted in both directions: the public catalog presented code **8**
  as a container signal (no engine path emits it — zero-usage containers are
  `idle_state='zombie'` with code **5**), the API page showed `"count": 82` for
  a catalog of **88**, the container page's `filter[plugin]=container` list
  omitted **86** `UNSTABLE_CONTAINER`, and both master tables omitted codes (the
  internal one lacked 64–69, 70–73, 75, 84 and 85). The PVC, snapshot and quota
  pages still named codes by retired constants (`NotifNoCostData`,
  `NotifSnapshotNeverUsed`, `NotifQuotaNearCapacity`) rather than the
  `CodeNames` the API serves; the plugin matrix showed `hcp` as a
  `TermProvider` when it is not one (the same hcp drift #1058 recorded); the
  Quotas section said the ResourceQuota plugins emit no codes while **70–73**
  exist; and the Nodes sentence omitted **84**, **85**, **88** and **91**.
  `cmd/docsgen` now renders the marked regions of eleven committed pages — the
  two catalog tables, the API example and `filter[plugin]` enum, six per-plugin
  code tables, the internal reserved-code table (which had already dropped 8 and
  75), the public page's by-feature `Emitted:`/`Reserved:` sentences, the trait
  matrix and the ADR count — from `internal/notifications` (`Definitions`,
  `CodeNames`, `pluginCatalogCodes`) and `internal/plugin.All()`;
  `make docs-generate` runs it and `make docs-check-generated` fails when a
  committed block is stale, so removing a code, adding a plugin or adding an ADR
  cannot leave the page behind. The rows are the code's: names, severities and
  messages come from the catalog, and the plugin matrix uses the traits each
  plugin's type actually implements. What the code cannot say stays curated in
  `docs/docsgen/notification-guidance.yaml` (remediation, the nested-BH scope
  for 79–82, which codes are reserved and why, and each plugin's own trigger
  text for a code it shares with another plugin); a guidance entry for a code
  the catalog no longer defines, or for a code its plugin's filter does not
  return, fails generation instead of lingering as a phantom row. A test also
  fails when a plugin page next to a `filter[plugin]` claim lists codes without
  a generated block, so a new hand copy cannot appear. Generating the tables
  surfaced two codes the engine emits but the catalog or filter does not cover
  (node **83**, GPU **78**), recorded in
  [#1142](https://github.com/pgarciaq/ros-ocp-backend/issues/1142) because
  changing the catalog is out of scope here. The per-plugin `TermProvider` rows
  stay hand-written because their "No" reasons are prose, so a test now compares
  each one against the registry's terms and `MaxWindowDays` instead.
  `docs/operations/stale-detection.md`, `docs-site/ui-integration-guide.md` and
  the F26 feature note lose the retired code-8 claim, and the ADR page's literal
  352 becomes the directory count.

- **Plans and ADRs stop describing state that head contradicts
  ([#1060](https://github.com/pgarciaq/ros-ocp-backend/issues/1060)):** the
  internal record instructed its readers into defects. Two plans said
  `Status: Planned` for work that had shipped — `recommendation-explanations.md`
  (migration `000146`, and its body cited `000145`, which is the node GPU
  time-slicing migration) and `gpu-time-slicing-persistence.md` (migration
  `000145`) — so a worker following them duplicated schema changes. Two more
  prescribed creating `internal/api/cluster_filter_predicate.go` and a
  `clusterFilterPredicate` helper that #970 had already replaced with
  `resolveClusterFilterScope` in `cluster_filter_scope.go`. A never-implemented
  draft prescribed migrations 000216/000217, which at head are
  `hcp_snapshot_tier` and `container_samples_staging`. All are corrected at the
  header: `Shipped (<migration>)` where the work landed, `Shipped, then
  superseded` with the current symbol where it moved, and renumbered
  (000234/000235) for the draft. `check-docs-drift.sh` now fails when an
  unshipped plan cites a migration file that exists or a migration number that
  is already taken, with a vacuity guard for the status spelling — the manual
  miss is the same class as the two that were found by hand.

  The ADRs are amended rather than backfilled. **ADR-0063** claimed every file
  in `migrations/` carries a `-- plugin: <name>` header; 7 of 233 do, all from
  `000201` onward, and nothing enforces it, so the amendment states the actual
  convention (encouraged, `-- plugin: none (<why>)` for store-only changes) and
  why the other 226 are not defects. **ADR-0285** named
  `scripts/renumber-migrations.sh`, which has never existed; the amendment
  records the manual renumbering steps and why no script. **ADR-0303**'s "P4+
  completed those moves" is true for compute — every entity's `Recommend*`
  delegates to `librobne/` — and the amendment says so, separating the wrappers
  that stay (SQL, persistence, `Apply*`, analytics) from what moved. The
  reference rot the audit actually found there (157 of 1,717 ADR file
  references resolve to nothing, 111 ADRs) is a mechanical sweep with its own
  gate, fixed in
  [#1141](https://github.com/pgarciaq/ros-ocp-backend/issues/1141).

  Two `docs/archive/` pages get `Historical archive` banners, and their
  code-false claims are corrected inline with a date and this issue:
  `CSV_STREAM_INTERVAL` and `RECORD_LIMIT_CSV` are not "never used" (both are
  read at head), and `ROS_USE_NATIVE_ENGINE` does not exist (engine selection is
  `ROS_ENABLED_PLUGINS` / `ROS_DISABLED_PLUGINS`).

- **ADR References locate the code again, and a gate keeps them locating it
  ([#1141](https://github.com/pgarciaq/ros-ocp-backend/issues/1141)):** 157 of
  1,717 markdown file references in `docs/adr/` resolved to no file, across 111
  ADRs — an engineer verifying an accepted decision from the ADR's own
  References section hit a nonexistent path. The librobne extraction (ADR-0303)
  relocated the engine without a gate over earlier ADRs, so the links rotted in
  place; renames added more (`internal/bhschedule/pending.go` →
  `pending_marker.go`, `internal/cost/http_provider.go` →
  `internal/costdata/provider.go`). The sweep recovers 128 references: 68 follow
  the file's own rename history one hop at a time (`recommend_nodes.go` →
  `internal/engine/node/recommend.go`, `gpu_recommender.go` →
  `internal/engine/gpu/recommender.go`, `boxplot.go` →
  `internal/model/percentile_bands.go`) and 60 resolve through a hand-verified
  mapping for paths that never existed in this tree (`registry.go` →
  `internal/plugin/registry.go`, `handlers_list.go` →
  `internal/api/handlers_pagination.go`, the `csv_parser.go`/
  `testutil/migrate.go` moves into `internal/ingestion/` and
  `internal/testutil/`). Where no successor exists — removed features such as
  the partition pre-creation package, the quota `classify.go`, the deferred
  boxplot handler — the 29 remaining references keep the historical path as
  literal text instead of a dead link; ADR prose, decisions and code snippets
  are untouched, and the link label keeps the path the ADR was written against.
  `scripts/check-docs-lint.sh` now fails on any ADR link whose target exists
  neither relative to `docs/adr/` nor to the repo root, reports it as
  `dead ADR file references: N`, and skips fenced blocks because snippets are
  quoted artifacts; `docs/adr` stays excluded from `check-internal-links.sh`'s
  anchor/prose pass, which guards record integrity rather than pointer
  existence. Two tests in `scripts/check_docs_lint_adr_test.go` pin the gate —
  both dead spellings count and are named, live targets and fenced snippets do
  not — and fail only when the gate is removed (count `0` instead of `2`).

- **A design proposal stops reading like shipped configuration
  ([#1117](https://github.com/pgarciaq/ros-ocp-backend/issues/1117)):**
  `docs-site/architecture/requirements.md` §NFR-6 published five connection-pool
  settings — `ROS_DB_POOL_INGESTION_MAX`, `ROS_DB_POOL_COMPUTE_MAX`,
  `ROS_DB_POOL_API_MAX`, `ROS_DB_REPLICA_DSN`, `ROS_DB_CONN_MAX_LIFETIME` — with
  defaults and fallback semantics, in the same `| name | default | purpose |`
  shape and the same table as settings that do ship. None is read by the
  service: connection sizing is the single knob `ROS_DB_MAX_CONNS`, and there is
  no read-replica code path at all, so an operator who set one of them changed
  nothing. All ten rows (the config table and the section's own table) now carry
  a `(planned, not implemented)` qualifier, and the section opens with a status
  banner naming the live knob and the grep that proves the rest is unbound.
  `internal/config/docs_unbound_proposals_test.go` holds the marking in both
  directions: removing a qualifier while the name is still unread fails, and so
  does implementing one of the names without dropping the marker — otherwise the
  page would claim a shipped setting is a proposal. The page's own
  `Historical` banner was not enough: it describes the whole document, while the
  table mixes both kinds of row, which is what the issue was about.

- **The served-spec endpoint is documented with a URL that resolves
  ([#1140](https://github.com/pgarciaq/ros-ocp-backend/issues/1140)):** both
  sides of the business-hours pair pointed at a spec URL missing the
  `/recommendations/openshift` segment, which matches no route — the handler is
  mounted there by `RegisterPreAuthRoutes`, so a reader following either page
  got a 404 while `docs-site/openapi.md` stated the right one. That page's
  non-OpenAPI table now carries the served-spec endpoint and
  `/internal/cost-groups/sync`, and its Authentication section no longer claims
  every endpoint needs `x-rh-identity`: the spec and `notification-codes` are
  mounted before the identity middleware, the probes answer without it, and
  `/internal/*` authenticates the service account with a TokenReview bearer
  token. Why the document stays out of itself is now recorded where the
  exemption lives, and the spec→routes contract test lost an entry for a path
  the spec has never contained. `internal/api/docs_routes_test.go` fails on any
  maintained page that spells the served-spec URL any other way.

- **The published spec stops advertising filter keys two list routes never
  read, and every route's accepted keys are now checked in
  ([#961](https://github.com/pgarciaq/ros-ocp-backend/issues/961)):**
  `openapi.json` listed `filter[has_gpu]`, `filter[category]`, `has_gpu`,
  `gpu_model`, `gpu_classification`, `filter[tag:environment]` and `after` on
  `/recommendations/openshift/container` and `/recommendations/openshift/hcp`,
  but neither handler reads them — the compatibility list keeps the legacy
  query shape and the HCP list has no cursor. Because the API answers `200` to
  an unread key, the spec described filtering that did not happen. The spec now
  lists only what each handler reads. The accepted vocabulary itself is checked
  in at [`internal/api/queryvocab`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/queryvocab/vocab.go), one row
  per route; tests fail if a registered route has no row, if a row names a
  route the server does not serve, or if the spec advertises a key the table
  refuses. That change shipped no request behaviour; rejecting an unknown key is
  the second half of #961, under Changed.

- **The cluster-filter contract is stated once, and the pages that
  contradicted it are corrected
  ([#952](https://github.com/pgarciaq/ros-ocp-backend/issues/952)):**
  [`query-parameters.md`](plugin-reference/query-parameters.md)
  now carries the matching rule every surface implements — UUID exact,
  otherwise an org-scoped case-insensitive alias substring returning the
  union of matches, intersected with RBAC, with a failed lookup as a `5xx`
  rather than an empty page. `gpu-mig.md`, `quota-recommendations.md` and
  `cluster-resource-quota.md` stop describing the filter as UUID-only or
  "limit to one cluster", and the [#947](https://github.com/pgarciaq/ros-ocp-backend/issues/947)
  entry above is narrowed to the two lists it actually changed.

- **The configurability table publishes VM term env spellings the startup
  validator rejects
  ([#1047](https://github.com/pgarciaq/ros-ocp-backend/issues/1047)):**
  [`configurability.md`](architecture/configurability.md) documented
  `ROS_TERMS_VM_SHORT_TERM_WINDOW_DAYS`, `…_MEDIUM_TERM_…`, `…_LONG_TERM_…`
  and two `ROS_TERMS_VM_*_…` families. Those are the VM plugin's
  `DefaultTerms` **display** names; `LoadTermConfig` only ever reads the ord
  names, so `ROS_TERMS_VM_SHORT_*` is the operative spelling and the validator
  rejects the `_TERM_` form as unknown — copying the table was a boot failure.
  The table now lists the twelve concrete names, and says why the display
  names are not env names. `engine.TermEnvTargets()` is exported as the single
  definition of the valid set (the validator and the docs guard both read it)
  so a published spelling and an accepted spelling cannot drift again.

- **The upgrade runbook's "is the API up?" check targets a route that does not
  exist ([#1048](https://github.com/pgarciaq/ros-ocp-backend/issues/1048)):**
  the final verification step curled
  `/api/cost-management/v1/recommendations/openshift/status`, which no static
  route serves — Echo matches `status` as `:recommendation-id`, so a healthy
  stack answered `400 bad recommendation_id`. The step now curls the app-level
  probe `/status` (no identity, no data dependency) and states what each check
  does and does not prove. The probes live in `RegisterHealthRoutes` so a test
  can enumerate the same route set the server registers.

- **The scale-test manifests set DB variables nothing reads
  ([#1049](https://github.com/pgarciaq/ros-ocp-backend/issues/1049)):** the
  perfscale runbook's manifests exported `ROS_DB_HOST`, `ROS_DB_PORT`,
  `ROS_DB_NAME`, `ROS_DB_USER` and `ROS_DB_PASSWORD`. The config layer binds
  the unprefixed `DB_*` names, so every one of those was silently ignored and
  the processor dialled `localhost:15432` while the manifest named
  `postgresql.cost-onprem.svc`. The manifests now use `DB_*`, with a comment
  naming `ROS_DB_MAX_CONNS` as the one ROS_-prefixed database setting.
  `config.BoundEnvNames()` reports the alias registry the bindings are
  recorded in, so the published names are now checkable.

- **The quickstart and its troubleshooting table point at a control that does
  not exist ([#1050](https://github.com/pgarciaq/ros-ocp-backend/issues/1050)):**
  `quickstart.md` set `DISABLE_NAMESPACE_RECOMMENDATION=false` in `.env` and
  told a reader whose namespace CSV was skipped to do the same "plus
  unleash-edge". The variable was documented but never implemented (#187), and
  the plugin system replaced it, so the advice could not work: no code path
  reads it. The quickstart now states the default set (natives on, `kruize` off
  unless allowlisted) and shows the denylist as the way to stop a domain, and
  the troubleshooting row points at the plugin allowlist/denylist, naming the
  processor's `Plugin registry: enabled plugins:` line as the source of truth.
  The same removed Unleash switch (`rosocp.namespace_disabled`) is corrected in
  `known-issues.md`, `historical/feature-status-archive.md` and
  `architecture/requirements.md`.

- **The configuration page's plugin list and allowlist example were both
  incomplete ([#1051](https://github.com/pgarciaq/ros-ocp-backend/issues/1051)):**
  "Available plugins" omitted `hcp` and `slo`, and the
  "disable namespace recommendations" example was
  `ROS_ENABLED_PLUGINS=container,gpu,node,pvc,snapshot`. An allowlist is
  total — `Registry.EnabledFor` returns `allow[name]` whenever it is non-empty
  — so copying that example also switched off `quota`, `cluster-quota`, `vm`,
  `hcp` and `slo`. The list is now the registry, and the example is the whole
  native set minus `namespace` (never `kruize`, which is fatal beside natives),
  with the totality stated.

- **Documentation-derived guards replace the four lies above with four
  failures:** each correction ships a test that reads the published page and
  fails on a reintroduced lie — `ROS_TERMS_*` spellings against
  `engine.TermEnvTargets` (`internal/engine/term_env_docs_test.go`), documented
  `docs-site/operations/` URLs against the registered route census
  (`internal/api/docs_routes_test.go`), env names in the perfscale manifests
  and the quickstart against `config.BoundEnvNames`
  (`internal/config/docs_env_test.go`), and the configuration page's plugin
  lists against `plugin.All()` (`internal/plugins/plugin_docs_test.go`).
  Each guard asserts it found the tokens it audits, so a moved section fails
  loudly instead of passing vacuously.

### Changed

- **The dead compat surface and the Unleash feature-flag package are gone
  ([#1072](https://github.com/pgarciaq/ros-ocp-backend/issues/1072)):**
  `internal/engine/compat.go` carried 84 exported aliases with no qualified
  root-engine caller (the issue counted 9; the V20 greps counted member
  references as root ones), four PVC recommendation-type constants duplicated
  wire literals, and `internal/featureflags` held a dead Unleash client with a
  placeholder dev token. The aliases and constants are deleted, two guard tests
  fail on a new unreferenced alias or a reappearing wire literal, and the
  `Unleash*` config fields, the Clowder `FeatureFlags` block, the placeholder
  defaults and the SDK vendor tree are removed — `ROS_` environment
  configuration is otherwise unchanged.

- **A fleet reduction is withheld when the remaining nodes cannot absorb the
  removed nodes' pods ([#981](https://github.com/pgarciaq/ros-ocp-backend/issues/981)):**
  group consolidation compared summed P95 *usage* against **one** node's
  capacity and never looked at the nodes that must carry the moved pods, so a
  candidate set could pass the per-node pod-headroom gate while the only
  survivor sat at 110/110 pod slots. The engine now screens each candidate
  reduction against the survivors before claiming it: `SUM(max pods of removed
  nodes) <= SUM(pod capacity - max pods)` and `SUM(max requests of removed
  nodes) <= SUM(window-min allocatable - max requests)` for CPU and memory. The
  digests' daily maxima bound the moved load from above and their window minima
  bound survivor capacity from below, so a **pass** holds at every instant of the
  observed window; a **failure** proves nothing, because two nodes' maxima need
  not coincide in time, and the engine therefore keeps the largest reduction that
  does pass instead of guessing. Only `node_count_reduction` is affected — the
  node's right-sizing fields are untouched. Each node whose reduction was
  withheld carries the new notification code **91**
  (`NODE_CONSOLIDATION_BLOCKED`, migration
  [000226](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/migrations/000226_node_consolidation_blocked_notification_code.up.sql)),
  severity INFO, so the change is visible rather than silent. A dimension whose
  inputs are missing (pod capacity, or requests on a node that runs pods) is
  *unknown* and does not block: unknown must never read as infeasible. Required
  affinity/anti-affinity, topology spread, volume binding and PDBs are still not
  modelled — see
  [docs/design/placement-feasibility.md](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/design/placement-feasibility.md).
  Codes 89/90 remain reserved for Tier 2's MachineSet notifications, hence 91.

- **Unknown bracket query keys are rejected with `400`
  ([#961](https://github.com/pgarciaq/ros-ocp-backend/issues/961)):** a
  `filter[...]`, `exclude[...]`, `order_by[...]` or `group_by[...]` key the
  matched route does not read now answers `400` naming the offending keys and
  the set the route accepts, instead of the unfiltered `200` it returned before.
  Enabled by default; no feature flag. Tag keys are never rejected
  ([ADR-0227](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0227-ros-tags-enabled-master-gate-silently-disables-tag-filters.md)),
  `exclude[x]` and `filter[exact:x]` are accepted exactly where `filter[x]` is,
  and values stay the handler's own `400` with its own message. Bare top-level
  parameters and flat legacy aliases keep today's silent ignore. The gate keys
  on the registered route pattern, runs after RBAC so an unauthorized caller
  still sees `403` rather than the accepted set, and fails open for a route with
  no vocabulary row. Two v1 routes answer before the identity middleware
  (`notification-codes`, the served `openapi.json`) and carry the gate per
  route, so the single documented `filter[plugin]` outside the group is covered
  too. A census over the registered routes and a source test over the handler
  call graph keep the table from drifting; both were mutation-checked.

- **Multi-value tags now match every value Koku reports ([#814](https://github.com/pgarciaq/ros-ocp-backend/issues/814)):**
  Koku's tag sync builder now emits the full sorted value union per namespace
  instead of the alphabetically first value, so `api` mode matches every value a
  namespace carries (`filter[tag:environment]=staging` finds a namespace that also
  runs `production`) and the tag-values catalog no longer advertises a value that
  no namespace can match. `db` mode already resolved the union; the two modes now
  agree. List responses still project one value per key until the response change
  is tracked in [#940](https://github.com/pgarciaq/ros-ocp-backend/issues/940).

- **Cost data arrives in integer micro-cents, on a scale negotiated per request ([#461](https://github.com/pgarciaq/ros-ocp-backend/issues/461)):**
  `effective_rates` now answers on the money scale the caller asks for, and ROS
  sends `money_scale=microcents` on every request. `configured_rates` and the
  money columns of `namespace_aggregates` (`cost_model_*`,
  `infrastructure_cost`, `distributed_cost`) arrive as integer micro-cents
  (`1 USD = 100_000_000`); `markup_pct` arrives as integer basis points (`10%`
  → `1000`); the aggregate hour columns keep their `*_hours` names but carry
  integer **milli-hours**. Nothing is quantized on arrival any more — the wire
  integers are what the savings math multiplies, so the float→micro-cent
  conversion that used to sit at the boundary is gone. `rates[]` is unchanged:
  integer micro-cents on either scale, since #467. The Masu half is koku
  `#461`: the producer gained the parameter there, its default remains
  `dollars` for readers that predate the change, and every response now echoes
  the scale it used. ROS requires the echo and refuses anything else by name —
  a missing or `dollars` answer, or a float in a money/hours field, is a
  contract error, so a Masu build older than
  the contract yields `NotifNoCostData` (**25**) with `$0` savings rather than
  a plausible number that is 100,000,000× wrong. **Deploy Masu before ROS**;
  the cost of ignoring that order is visible savings unavailability, not
  mispriced data.
  [ADR-0360](https://github.com/pgarciaq/ros-ocp-backend/blob/pgarciaq-rosocp-superpowers-phase17/docs/adr/0360-effective-rates-money-scale-negotiated.md)
  records the decision and supersedes ADR-0291's "convert once from `float64`
  dollars" clause; ADR-0291's integer micro-cents unit stands.

- **Alias-form cluster filters resolve org-scoped ([#797](https://github.com/pgarciaq/ros-ocp-backend/issues/797)):**
  `parseClusterParams` resolved alias-form `filter[cluster]` values
  through an org-unscoped `clusters` subquery — a residual of the #525
  joins sweep (which covered joins but not subqueries). No rows leaked
  (the outer queries are org-scoped), but when the same `cluster_uuid`
  is registered under two tenants, filtering by the *other* tenant's
  alias resolved the shared UUID and returned this org's row for it —
  revealing the alias's existence across tenants. The exclude form had
  the same channel in boolean form: `filter[exclude:cluster]=<other
  tenant's alias>` *removed* this org's rows for the shared UUID; it no
  longer does (the exclusion now ignores the other tenant's
  registration) — the correct direction, recorded so a future diff
  does not "restore" it. The subqueries now carry the caller's org
  predicate (mirroring #790's `clusterFilterPredicate`): within-org
  alias resolution is unchanged (the predicate is a no-op for
  own-tenant aliases), UUID-form filters are untouched, and an
  identity-less context fails closed. Affected surfaces: the compat
  container list (`/recommendations/openshift` in plugin mode,
  `/container` in both modes) and the HCP list (which reuses the same
  mapper); in native mode `/recommendations/openshift` serves the
  fallback path (direct branch, not vulnerable), and the namespace
  list, history, and quality surfaces filter the alias column directly
  through org-scoped joins (verified by the regression's controls).

- **Tag-warning catalog scopes to the caller's project set ([#834](https://github.com/pgarciaq/ros-ocp-backend/issues/834)):**
  the data-derived half of the tag-warning key catalog (the
  `resolved_tags` scan behind the "not in the known tag catalog" warning)
  now also filters by the caller's `openshift.project` grants, mirroring
  the RBAC query builder's project semantics — an explicit (non-`*`)
  project grant narrows the catalog to those namespaces; an absent or
  wildcard project grant leaves it unchanged; an empty project grant
  scopes to nothing (no access, Koku semantics). A project-restricted
  user can no longer distinguish a tag key observed in another project
  of an accessible cluster from a nonexistent key — the same
  existence-oracle class #828 closed across clusters, closed within a
  cluster. One deliberate asymmetry: the PVC, node-utilization, and GPU
  MIG list results are not project-filtered by their data paths (a
  pre-existing gap, tracked separately), so on those three routes the
  warning catalog is now finer than the results it annotates —
  over-warning only, never a leak. The org-enabled catalog half stays
  org-wide (Koku parity, unchanged), and node grain remains the
  documented limitation (a data-model constraint:
  `org_container_keys` has no node dimension).
  Zero performance delta — no new queries; the namespace list rides the
  existing cluster-filtered scan as one more bind parameter, and the
  lazy scope resolution (happy paths pay nothing) is unchanged.

- **Multi-value tag storage, tolerant reads, any-of filtering ([#814](https://github.com/pgarciaq/ros-ocp-backend/issues/814)):**
  `org_container_keys.resolved_tags` now stores each tag key's values as a
  sorted, de-duplicated JSON array instead of a bare string — the ROS half of
  the multi-value tags contract (the Koku builder emitting the full value
  union is cycle 2; it needs no ROS coordination). The sync endpoint accepts
  both payload shapes (a bare string per key, as the current Koku builder
  sends, or an array of strings) and normalizes whatever arrives; empty
  values and empty-only keys are dropped. Tag filters (`filter[tag:key]` /
  `?tag=`) match a namespace when **any** of the key's stored values matches,
  on array-shaped rows and on pre-update scalar rows alike (both shapes are
  read during the transition — an org's rows convert at its next push).
  `group_by[tag:key]` savings summaries now count a container's savings under
  **each** of its tag key's values. List responses still expose one value per
  key in `tags` (the alphabetically first) — the response shape is unchanged
  for koku-ui and IQE.

- **Request-less container rows ingest with the unset-zero sentinel ([#697](https://github.com/pgarciaq/ros-ocp-backend/issues/697)):**
  the ROS container CSV parser no longer drops rows whose
  `cpu_request_container_avg` / `memory_request_container_avg` cells are
  empty (previously any such row was silently skipped: request-less
  workloads — e.g. ACM agent addons — never produced digest rows or
  recommendations). Empty request cells now parse as 0 with usage preserved,
  the same unset-requests convention the namespace parser already ships
  (ADR-0344); malformed non-empty values still skip the row. The engine
  generates requests/limits from usage percentiles for those rows, giving
  users an indication of what to set instead of silence.

- **HCP capacity header contract is name-based ([#704](https://github.com/pgarciaq/ros-ocp-backend/issues/704)):**
  the capacity CSV parser now locates columns by header name (the family
  convention used by every other ROS CSV parser) instead of requiring the
  exact 25-column name sequence. A reordered header is harmless; an
  operator adding an extra column is tolerated with a reported warning
  (stderr on the CLI, log on ingestion) instead of rejecting the whole
  file; a missing or renamed required column remains a file-level error
  naming the absent columns; `native_model_version` keeps gating the math
  model. KMO writers are unaffected — future column additions no longer
  require coordinated reader changes.

### Added

- **robne CLI identity and release-archive enrichment ([#908](https://github.com/pgarciaq/ros-ocp-backend/issues/908)):**
  the released binary now says what it is. `robne --help` leads with the
  product line and home page; `robne version` follows its (byte-identical,
  script-compatible) version line with the product name, `(c) Copyright 2026
  Red Hat`, and the documentation URL. Every generated manpage — roff and
  markdown — gains BUGS (GitHub Issues), COPYRIGHT, and an enriched SEE ALSO
  (sibling pages plus the docs site) in GNU section order, replacing cobra's
  bare parent reference. Release archives ship `README.md` (a user-facing
  quickstart with the version-format explanation), the Apache-2.0 `LICENSE`,
  and the manpages in both formats alongside the binary and sample configs.
  No runtime banner, on any stream — stdout purity (#904) is preserved and
  the no-banner decision is recorded on the issue.
- **robne CLI release binaries for macOS and Windows ([#906](https://github.com/pgarciaq/ros-ocp-backend/issues/906)):**
  the tag-driven release pipeline (#877) now also publishes
  `darwin/arm64` (`.tar.gz`) and `windows/amd64` (`.zip`) archives alongside
  the linux ones, in the same release with one `SHA256SUMS`. Every platform
  leg builds on its own runner and smoke-tests its binary natively — the
  linux/arm64 leg executes under QEMU binfmt as before, the darwin and
  windows legs run the same bash smoke (self-identification plus a recommend
  over the HCP capacity fixture) under their runners' shells; the Windows
  build invokes `go build` directly because the runners' `make` resolves a
  broken shell (actions/runner-images#7253). A new `.gitattributes` pins
  `*.csv` and `*.sample` to LF so Windows checkouts keep the smoke fixtures
  and packaged samples byte-identical to what is committed.
- **robne CLI GitHub Releases ([#877](https://github.com/pgarciaq/ros-ocp-backend/issues/877)):**
  pushing a `robne-0.<phase>.YYYYMMDD-HHMM-<sha7>` tag (`make robne-release`
  computes and pushes it) builds the CGO-free `linux/amd64` and `linux/arm64`
  binaries on GitHub Actions and publishes them — with `robne.yaml.sample`,
  `rate-card.json.sample`, and `SHA256SUMS` — as a GitHub Release. The version
  is deterministic per commit: the phase comes from the branch, the UTC stamp
  from the commit time, and the first-7 SHA joins the release 1:1 with the
  processor image tag built from the same commit (`publish-quay.yml` uses the
  same `${GITHUB_SHA::7}` convention). Release tags are deliberately not
  `v`-prefixed so the Go module proxy ignores them. The workflow re-asserts
  the stamp and SHA against the commit before building, refuses a dirty
  vendored `librobne` (`make vendor-librobne-check`), and smoke-tests both
  binaries (`robne version` self-identification plus a recommend over the
  HCP capacity fixture) before publishing. One commit = one immutable
  release; re-releasing means deleting the tag and release first. `build.yml`
  now also lints all workflow files with a pinned actionlint at push/PR time —
  a workflow can never catch its own syntax error at run time — which required
  bumping two stale action versions in the inherited `test-ros-kruize-rm.yml`
  and quoting `$GITHUB_OUTPUT` redirects in `update-go-deps.yml`.
- **HCP fleet-capacity advisory API ([#392](https://github.com/pgarciaq/ros-ocp-backend/issues/392)):**
  two new GET endpoints (hcp plugin required) serving the W4 native
  published-sizing advisory for management-cluster fleets.
  `GET /recommendations/openshift/hcp/fleet-capacity` returns the latest
  snapshot per authorized cluster — with no cluster filter, one row per
  cluster (the UI card-list discovery surface); `filter[cluster_uuid]`
  (and the equivalent `filter[cluster]` / bare `cluster_uuid` spellings)
  narrows to that cluster.
  `GET /recommendations/openshift/hcp/fleet-capacity/history` returns
  newest-first snapshots for one cluster — the single-cluster filter is
  required (history is a per-cluster trend), with `limit`/`offset`
  pagination. Rows carry the five native scenarios (`request`, `low_qps`,
  `average_qps`, `medium_qps`, `high_qps`) with serve-time headroom (null
  when occupancy, worker placement, or average QPS is unknown; withheld
  when pressure is affirmed), optional same-scenario MCE reference gauges
  (null = absent, never zero), sample age, HC/placement completeness,
  pressure state, source versions, and warnings: `stale` (age over 2× the
  row's own max cadence), `below_version_floor` (known `ocp_version`
  under 4.17 — data still served, never suppressed), `pressured` /
  `pressure_unknown`, `mce_may_be_stale` (MCE references frozen
  across the freshness window while native inputs moved), and
  `shared_infrastructure` (shared-plane rows). Ingests the operator's
  25-column `ros-openshift-hcp-capacity-*.csv` (KMO emission rides the
  rosocp fork branch; upstream release pending); serve-time derivation
  shared with the robne CLI in `librobne/hcp/serve.go`. Authorization
  is org identity plus cluster RBAC before any read; unauthorized or
  unknown clusters are non-disclosing (200 with empty data). Responses
  are `Cache-Control: no-store`.

- **HCP row `management` flag ([#695](https://github.com/pgarciaq/ros-ocp-backend/issues/695)):**
  HCP list and detail rows now carry `management: true|false` — a topology
  fact sourced read-side from `clusters.cluster_topology = 'management'` (the
  same table the `filter[scope]=management` selector reads). Served as an
  explicit boolean on HCP rows (including `false`) so consumers read the fact
  rather than infer from absence; classic surfaces omit the key. Independent
  from `incomplete` — they answer different questions (which cluster vs is an
  association missing) and both may be true at once.

- **HCP CSV `management` column ([#695](https://github.com/pgarciaq/ros-ocp-backend/issues/695)):**
  the shared flattened recommendation CSV (HCP list `format=csv`; legacy
  classic fallback) gains a `management` column between `hosted_cluster_id`
  and `incomplete`. Classic rows that never fetch clusters facts print
  `false`.

- **HCP detail native-first parity ([#696](https://github.com/pgarciaq/ros-ocp-backend/issues/696)):**
  `GET /recommendations/openshift/hcp/{id}` now resolves through the native
  detail path — the same shape as the container detail: `include=explanation`
  is honored (explanation object on each engine), `filter[term]`/`filter[engine]`
  fold the detail to the selected projection, and plots (percentile bands)
  come from the digests. Rows the native engine has not written fall back to
  the legacy synth shape; the HCP scope gate (404 off-scope) is unchanged,
  and the HCP facts (`hosted_cluster_id`, `management`, `incomplete`) ride
  on the shared native shape.

- **Zombie activity measure: p50 → p95, server and robne ([#747](https://github.com/pgarciaq/ros-ocp-backend/issues/747)):**
  the zombie idle leg's activity measure is now the daily **p95** per
  workload on both sides. The p50 read partial-day activity (daytime
  active, night idle) as idle — the median sample is an off-hours one —
  so on non-BH orgs both sides could fire `review_unused_hosted_cluster`
  on a cluster used 8 hours a day. The p95 reads the active window: a
  used cluster is never a zombie, with or without a business-hours
  stream. Constant-usage and truly-idle workloads are measure-invariant
  (p95 == p50 for constants; 0 for idle) — every existing fixture and
  its expected value carries over unchanged. The floor now means "any
  ~5% of the day above it counts as activity."

- **robne CLI: zombie activity measure aligned with the server ([#746](https://github.com/pgarciaq/ros-ocp-backend/issues/746)):**
  the zombie idle leg now sums BOTH digest streams when the
  business-hours stream is present (robne's `business_hours` config
  matching the org schedule) — a daytime-active workload reads active
  and the zombie stays silent, matching the server's both-streams
  contract discovered by the first recorded parity run. Without a BH
  config, the all-hours p50 alone reads partial-day activity as idle —
  the p50 measure's shared limitation, now tracked as #747 (the
  all-hours p95 fix).

- **robne CLI: W5 api-tax advisory ([#724](https://github.com/pgarciaq/ros-ocp-backend/issues/724)):**
  the `tune_noisy_webhook` advisory joins the `hcp_advisories` sibling
  with full parity to the server's thin W5 rule — the hottest webhook on
  the primary payload's api-tax CSVs fires when its p99 >= 2.0 s or its
  rejected rate >= 5% (consts, not knobs). Cluster-scoped by design: the
  advisory carries an empty `hosted_cluster_id` (shared-plane evidence
  names no single HC). Per-source histogram coherence and counter-reset
  resolution mirror the server; the fire window shares the headroom
  rule's hours.

- **robne CLI: W2 headroom advisory ([#723](https://github.com/pgarciaq/ros-ocp-backend/issues/723)):**
  the `do_not_add_workers_first` advisory joins the `hcp_advisories`
  sibling with full parity to the server's precision-first correlator —
  H (hosted API p99 from the SLO bucket rollups, baseline-relative
  threshold via the shared quantile math ported verbatim), C (CP
  usage/requests ratio over the association namespaces), !N (no
  overcommitted/scheduling-limited codes on the computed node
  recommendations), and the window proof (a complete association
  snapshot observed for the window with one incarnation). Unknown legs
  and pressured workers produce nothing — the silence cases are pinned
  by the ported verdict-matrix tests. `headroom_advisory` YAML
  configures the policy fields.

- **robne CLI: W3 unused-hosted-cluster (zombie) advisory ([#722](https://github.com/pgarciaq/ros-ocp-backend/issues/722), [ADR-0333](https://github.com/pgarciaq/ros-ocp-backend/blob/pgarciaq-rosocp-superpowers-phase17/docs/adr/0333-unused-hostedcluster-lifecycle-w3.md)):**
  the `review_unused_hosted_cluster` advisory joins the `hcp_advisories`
  sibling with full parity to the server's correlator rule — the standard
  14-day idle window (full-coverage guest digests, platform exclusions
  shared with sleep, one busy user day vetoes) plus the pool-zero short
  lane (#674) over the NodePool rows. The still-on leg reads the
  management payload's digests over the association namespaces (the first
  context-digest consumer of the multi-payload input); missing CP proof
  fires medium, present-but-zero CP is silence, days without digests read
  unknown. `zombie_advisory` YAML configures the policy fields and the
  synced platform-namespace exclusions. Restored the evidence-grounded
  `open-cluster-management-hc01` entry to the shared compiled platform
  set (the #721 copy had dropped it — a sleep/zombie parity fix).

- **robne CLI: multi-payload input and the W8 sleep advisory ([#721](https://github.com/pgarciaq/ros-ocp-backend/issues/721), [ADR-0350](https://github.com/pgarciaq/ros-ocp-backend/blob/pgarciaq-rosocp-superpowers-phase17/docs/adr/0350-robne-multi-payload-input.md)):**
  `--input` is now repeatable — the first payload is the primary
  (recommendation cluster), additional payloads are advisory context
  (typically the HCP management cluster's topology emission). The W8
  non-prod sleep-candidate advisory appears in the JSON envelope as the
  `hcp_advisories` sibling (envelope version 13 when present), matching
  the server's serving contract (#717). The `sleep_advisory` YAML section
  configures the policy fields and the optional synced platform-namespace
  exclusions. Per-payload manifest/CSV consistency is enforced
  independently (a mismatched context payload fails fast). The advisory is
  independent of the HCP capacity plugin — gated on the business-hours
  schedule, the context facts, and the dual digests.

- **W8 non-prod HC sleep advisory ([#716](https://github.com/pgarciaq/ros-ocp-backend/issues/716), [ADR-0348](https://github.com/pgarciaq/ros-ocp-backend/blob/pgarciaq-rosocp-superpowers-phase17/docs/adr/0348-w8-nonprod-sleep-advisory.md)):**
  the correlator now emits `schedule_nonprod_sleep` advisories for hosted
  clusters that are **declared** non-prod (label
  `insights.cost-management/hc-tier=non-prod`, carried by the operator's
  topology emission) **and** show the business-hours usage signature (user
  workloads active during the org's org/cluster-level business hours, idle
  outside them — a labeled cluster with overnight workloads is never
  advised). The advisory recommends the two-step sleep from the validated
  experiment (NodePool→0 + pause with a finite drain timeout), states that
  only worker capacity is reclaimed (the control plane keeps running) and
  that waking takes ~20 minutes of reprovision, and estimates the reclaim
  in node-hours/week. Three per-org policy fields join the correlator
  settings (`sleep_window_days`, `sleep_bh_activity_floor_mc`,
  `sleep_outside_bh_idle_floor_mc`). The tier is read latest-wins
  (mid-window relabels and label removal take effect immediately), and the
  advisory is partitioned from the zombie rule by predicate.

- **HCP advisories serving API ([#717](https://github.com/pgarciaq/ros-ocp-backend/issues/717), [ADR-0349](https://github.com/pgarciaq/ros-ocp-backend/blob/pgarciaq-rosocp-superpowers-phase17/docs/adr/0349-hcp-advisories-serving-api-contract.md)):**
  `GET /api/cost-management/v1/recommendations/openshift/hcp/advisories`
  returns the org's live correlator advisories — the first serving surface
  for any HCP advisory. All verdicts are served with typed per-verdict
  `details` (plus the raw correlator `evidence` for provenance):
  `do_not_add_workers_first` (W2 headroom), `tune_noisy_webhook` (W5
  api-tax; `hosted_cluster_id` is null on these management-cluster-scoped
  rows), and `review_unused_hosted_cluster` (W3 zombie; the W8
  `schedule_nonprod_sleep` verdict joins when that feature ships). One
  advisory exists per hosted cluster per window (predicate partition);
  the response is unpaginated with a 500-row cap, and the field vocabulary
  evolves additively only. Requires the `hcp` plugin.

- **Per-plugin term windows ([#705](https://github.com/pgarciaq/ros-ocp-backend/issues/705), [ADR-0346](architecture/adrs.md)):**
  robne resolves term windows per plugin — `plugin_terms:` in robne.yaml when
  configured, else the plugin's documented table (container family 1/7/15,
  VM 7/15/30, PVC 7/30/90 days). The top-level `terms:` list becomes
  container-family-scoped (it never reached VM/PVC correctly before — that
  fall-through was the #705 parity root cause); unknown plugin keys and the
  term-less plugins are errors; `terms:` + `plugin_terms.container` is an
  ambiguity error; validation mirrors the server's Settings-API bounds.
  **Pre-release output change:** VM and PVC recommendations now follow their
  documented tables (VM short 1→7 days, long-term withheld below 15 days of
  data; PVC medium 7→30 days clamped to available).

- **robne CLI HCP fleet-capacity ([#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700)):**
  `robne recommend --plugins hcp` renders the same advisory as the service
  from management-cluster payloads (disconnected-mode tarball/dir or reports
  directory): JSON envelope v12 `hcp_recommendations` sibling carrying the
  full observation series newest-first, table/CSV rendering of the latest
  observation, capacity clock (`--now` > YAML > wall), manifest identity
  (UUID-validated, `"unknown"` fallback), and `validate`/`diff`/`explain`
  selectors (`--scenario`, `--observed-at`; latest-per-side diff; BH schedule
  rejection). Shared 25-column parser in `librobne/csv` (single source with
  backend ingestion). Two pre-release renames: plugin spelling
  `cluster_quota` → `cluster-quota` (flag/YAML/registry; JSON sibling key
  `cluster_quota_recommendations` unchanged) and JSON envelope root
  `recommendations` → `container_recommendations`.

- **nise HCP capacity generator ([#702](https://github.com/pgarciaq/ros-ocp-backend/issues/702), [pgarciaq/nise](https://github.com/pgarciaq/nise) `185d1e0`):**
  `nise report ocp` emits the KMO-contract file
  `ros-openshift-hcp-capacity-YYYYMM.csv` (one monthly accumulator, no
  cluster id, part-number split rejected) from an `hcp_capacity`
  static-YAML block; deterministic QPS variation against frozen MCE
  references; defaults pinned to the hand-verified healthy-fleet fixture
  (scenarios 7/7/7/5/3).

- **Term-table single source ([ADR-0346](architecture/adrs.md)):** the six
  documented per-plugin term tables live in librobne (PVC's added;
  container-family and VM's already there); the server plugins'
  `DefaultTerms()` delegate to the same constants — behavior identical,
  pinned by the existing term-config tests. robne's Path-A digest SELECT
  window sizes from the maximum effective lookback (90d default) instead of
  the container maximum (15d), so VM/PVC long-term data is no longer
  truncated.

### Fixed

- **VM list `filter[node]` works and the response serves `node_name` ([#926](https://github.com/pgarciaq/ros-ocp-backend/issues/926)):**
  the filter 503'd on every use — the SQL targets `node_name`, which was
  never carried into `vm_recommendations` (the digests always had it; the
  recommendation struct dropped it). The column is added (migration 000224,
  `TEXT NOT NULL DEFAULT ''`) and **backfilled from the latest digest per
  VM** — the same "current node" semantics the recommender's NUMA
  resolution uses — so existing rows filter immediately. The writer
  populates it from the digests on every rec run; the response serves
  `node_name` on every row. The filter semantics stay exact-match as
  wired.
- **The storage tabs' `filter[classification]` filters and rejects invalid values ([#915](https://github.com/pgarciaq/ros-ocp-backend/issues/915)):**
  the PVC and snapshot list endpoints silently ignored `filter[classification]`
  — the param the koku-ui classification dropdowns send (#841's mechanism;
  #109's close had claimed the filters complete). Both now filter
  `recommendation_type` (comma-separated multi-value) with the entity's
  engine vocabulary — PVC: `oversized`, `near_full`, `orphaned`, `healthy`;
  snapshot: `orphaned`, `stale`, `never_restored`, `redundant`, `managed`,
  `active` — and reject out-of-vocabulary values with 400 naming the valid
  set (the #914 convention). The VM list's `filter[node]` 503
  (a `node_name` column that was never carried into `vm_recommendations`)
  is filed separately as #926.
- **Out-of-vocabulary `group_by` values are rejected with 400 ([#922](https://github.com/pgarciaq/ros-ocp-backend/issues/922)):**
  every group-capable list endpoint (VM, GPU MIG, GPU time-slicing, nodes,
  PVC/snapshot, quota) silently ignored unknown `group_by` values — the
  request returned 200 with the ungrouped list, indistinguishable from no
  parameter (#841's mechanism on the group_by dimension; live-verified on
  four endpoints). All six parsers/handlers now validate the request's
  group_by fields (bracket and flat forms) against the entity's vocabulary
  and reject unknowns with 400 naming the valid set, following the
  `filter[category]` convention (#914). All working dimensions are
  unchanged; the VM `node` dimension planned in #112 is rejected, not
  implemented (the UI never offered it).
- **Namespace list sorts now match the served column ([#923](https://github.com/pgarciaq/ros-ocp-backend/issues/923)):**
  the sort key for term-dependent columns (`estimated_monthly_savings`,
  `estimated_monthly_waste`) was the extreme value across ALL term/engine
  rows, while the response displays the projected row's value — so the served
  order didn't match the served column (e.g. a namespace displaying $252.27
  sorted above one displaying $416.00 because a hidden medium-term row held
  $600). The sort key now comes from the same row the display shows: the
  term/engine-first row among the projection-filtered rows (`long`/`cost`
  when unfiltered; the `filter[term]`/`filter[engine]` row when projected —
  the UI always projects, default `short_term`+`cost`). Cursor anchors and
  page keys are now consistent with the display on both list paths. Variation
  sorts (already term-pinned per #844/#852) and keys-only sorts are
  unaffected.
- **Namespace list and detail responses serve the unified classification ([#914](https://github.com/pgarciaq/ros-ocp-backend/issues/914)):**
  the default namespace list path (no projection params) and the namespace
  detail endpoint map rows through `NamespaceDetailResponse`, which lacked the
  `category`, `category_cpu` and `category_memory` fields the slim projection
  path (`NamespaceListResponse`) already served. The DB populated the
  classification on every namespace row (#361) but the default serving path
  dropped it. The three fields are now served on both paths, `omitempty` like
  the container list.
- **`filter[category]` rejects invalid values with 400 instead of silently returning the unfiltered set ([#914](https://github.com/pgarciaq/ros-ocp-backend/issues/914)):**
  the container and namespace list mappers silently dropped unknown
  `filter[category]` values (the #841 mechanism on the category dimension):
  `filter[category]=not-a-category` returned the full unfiltered list with
  200. Both mappers now validate against the served vocabulary
  (zombie, idle, undersized, oversized, optimized) and reject invalid values
  with 400, matching the `filter[term]` and node-utilization `category`
  conventions.
- **A full kernel keyring budget fails the test suite as one actionable line, not a mass regression ([#902](https://github.com/pgarciaq/ros-ocp-backend/issues/902)):**
  on a rootless-podman host the testcontainers Ryuk reaper cannot run
  (its container dies within a minute), so `TESTCONTAINERS_RYUK_DISABLED`
  must stay set and every test process leaks its shared postgres
  container — each holding a kernel keyring slot. Once the per-user
  budget (`/proc/sys/kernel/keys/maxkeys`, 200 by default) fills, every
  container start fails with "Disk quota exceeded" and the suite dies as
  sixty identical setup failures that read as a code regression. The
  shared-DB init now guards the budget first and fails with one message
  naming the root cause and the reclaim command
  (`podman rm -f $(podman ps -aq --filter label=org.testcontainers=true)`).
  The check skips on hosts without `/proc/key-users` (macOS, CI) and
  never fails on unparseable input.
- **PVC lists respect `openshift.project` grants ([#873](https://github.com/pgarciaq/ros-ocp-backend/issues/873)):**
  PVCs are namespace-scoped resources — the same grain as containers, whose
  list already narrowed by project grants — but the PVC list, group-by, and
  CSV paths applied only cluster (and node) scoping: a user granted
  `openshift.cluster: [A]` + `openshift.project: [ns-rs]` saw every
  namespace's PVCs on cluster A. The server-owned project scope now narrows
  all three PVC serving paths, composing with (never replacing) client
  filters and the cluster scope — the #752 composition rule. Verified
  against Koku's permission semantics first: Koku's OCP reports carry no
  project access filtering (the container/namespace lists' project scoping
  is a ROS-native refinement), and the owner decision split the issue —
  PVCs align to that refinement; **node-utilization and GPU MIG stay
  node-grain by design** (nodes do not belong to projects; they already
  scope by node grants — the #789 grain split, now documented on their
  feature pages).
- **HCP list rows carry the top-level `notification_codes` array ([#880](https://github.com/pgarciaq/ros-ocp-backend/issues/880)):**
  the HCP container list was the one surface not conforming to ADR-0293's
  slim-list contract — its rows carried notification codes only nested
  inside the synthesized Kruize-shaped per-engine `notifications` maps,
  forcing consumers to read two shapes and shipping full message text on
  list rows. Every synthesized recommendation blob now carries
  `notification_codes` (deduplicated across terms and engines, sorted) at
  the top of the `recommendations` object — the same shape as the native
  lists; the classic compat list gains it additively on its
  engine-synthesized rows. The HCP list additionally slims the per-engine
  `notifications` maps off its rows (maps are detail-only per ADR-0293;
  the HCP detail keeps them, serving the native detail shape). The UI's
  warning icon is unaffected — `hasNotificationsWarning` reads the
  top-level array first.
- **VM term name spaces agree on the generic terms route ([#866](https://github.com/pgarciaq/ros-ocp-backend/issues/866)):**
  two name spaces for VM terms never agreed — the resolver's env-var
  vocabulary (`short`/`medium`/`long`, `ROS_TERMS_VM_SHORT_*`) and the
  plugin's display vocabulary (`short_term`/`medium_term`/`long_term`,
  ADR-0346). On the generic `/settings/terms?recommendation_type=vm`
  route this made the lock probe read a spelling nothing resolves (the
  dead `…VM_SHORT_TERM_*` spelling reported `locked: true` with the
  default window — locked-but-unapplied), flipped the served term name
  to the ord spelling whenever an env or DB override existed, and the
  PUT rejected the very names the GET serves. The fix maps at the API
  boundary, the pattern the dedicated VM route and the engine's
  `VMTermWindowsFromConfig` already use: the resolver now stamps the
  plugin's display names on resolved terms (stable regardless of
  override source), lock probes use the ord vocabulary by position, and
  the PUT accepts both spellings. The vm-specific route, koku-ui (which
  reads the dedicated route), and the engine's own windows are
  unchanged; the dead spelling is now reported unlocked and the
  startup validator (from #792) still refuses it.
- **NotifNoCostData (25) clears when cost data arrives ([#881](https://github.com/pgarciaq/ros-ocp-backend/issues/881)):**
  the code was append-only — a recommendation row that once missed cost
  data (Koku 404, transient outage, namespace not yet priced) kept the
  "no cost data" warning forever, surviving even a successful
  `recalculate-savings` that computed dollar savings for the same row,
  because nothing anywhere subtracted it. The savings application paths
  (container Tier A and Tier B, node, PVC, namespace) now clear the code
  on the run that prices the row's namespace or cluster; genuinely
  unpriced namespaces keep it. The fix lives in the shared Apply
  functions, so the ingest path and `recalculate-savings` are both
  covered; the robne CLI inherits the same semantics through librobne.
  Regression tests cover every family plus a recalc-level end-to-end
  that seeds the stale code and asserts it clears while savings compute.
- **robne CLI logs moved to stderr — `--format json` output is pipable
  ([#904](https://github.com/pgarciaq/ros-ocp-backend/issues/904)):**
  the CLI shared the server's logrus stdout destination, so every
  `robne recommend --format json > recs.json` (the documented workflow)
  produced a file starting with log lines that no JSON consumer could parse —
  and `--format table` arrived with prose before the header. The logging
  package gained `SetOutput` (the server keeps its stdout default for
  container log collection; the divergence is stated in code), and robne's
  startup redirects to stderr, making every output format a clean payload
  stream. The release smoke gate was upgraded from a substring grep to a
  real JSON parse — the gate had been green on an artifact no consumer could
  read, which is how this shipped. A regression test captures stdout around
  a full recommend run and requires the whole stream to parse as one JSON
  document.
- **HCP correlator reads one coherent digest stream under BH-enabled orgs
  ([#907](https://github.com/pgarciaq/ros-ocp-backend/issues/907)):**
  the zombie advisory's still-on leg (`evalZombieStillOn`) and the headroom
  CP-stress ratio (`evalC`) summed `daily_container_digests` without a
  `schedule_type` filter. Under an org with a business-hours schedule the
  processor stores the same containers in both the `all_hours` and
  `business_hours` streams, so the zombie's `control_plane_cpu_request_mc`
  reported double the provisioned request — and a sub-floor control plane
  (60mC against the 100mC floor) flipped the still-on leg from
  known-not-on to "on", a verdict-level distortion. `evalC`'s ratio blended
  the windows (the BH stream carries different percentiles). Both reads now
  pin `schedule_type = 'all_hours'`; the zombie activity measure stays
  dual-stream by design (#746/#747). Found by the #876 parity run's advisory
  legs; regression coverage pins the single-stream value, the sub-floor
  silence, and the ratio invariance.
- **Benchmark generator no longer emits a fixture its own nodes cannot hold
  ([#891](https://github.com/pgarciaq/ros-ocp-backend/issues/891),
  [#897](https://github.com/pgarciaq/ros-ocp-backend/issues/897)):**
  `scripts/gen_benchmark_config.py` wrote idle and GPU pod requests in **cores**
  where millicores were meant (4–16 and 4–8 cores per pod, on top of the
  regular-band slip fixed in `8be9961d`) and defaulted to one node per 1,000
  containers, so the generated fixture requested ~2.3× the CPU its nodes had —
  402 pods on a 250-pod node. nise clamps a request to the node's cores, so the
  CSVs looked plausible while every node read 100% requested and every node
  recommendation came out as a scale-up. Idle pods now draw 100–400 mC and GPU
  pods 250–1000 mC (the high-request / near-zero-usage shape that makes them
  idle and GPU stories is unchanged), the default layout is 125 containers per
  node (`BenchmarkConfig.nodes_per_1000` 1 → 8) on 512 GiB nodes, and the
  generator validates each node's pod, CPU and memory budget before writing
  YAML — an over-committed config exits 1 naming the offending node and axis.
  On the 1,200-container demo fixture, node savings moved from −$11,994,048 to
  +$756,408 across the stored term/engine set. A regression test
  (`scripts/gen_benchmark_config_test.go`) drives the guard through the CLI
  against mutated copies of the script, so a change that breaks a node budget
  fails in CI instead of producing a benchmark run nobody can trust.

- **The Kafka retry/DLQ ladder is reachable on the processor, and a dead-lettered file leaves a terminal status row ([#893](https://github.com/pgarciaq/ros-ocp-backend/issues/893)):**
  The product default was already `KAFKA_AUTO_COMMIT=false`, but both deployment
  surfaces overrode the processor to `true`. In that mode nothing sets
  `enable.auto.offset.store`, so librdkafka stored an offset when the message was
  polled and committed it ~5 s later — before the pipeline finished, since the
  dispatcher reads up to 16 messages per partition ahead of the handler. A DB
  hiccup therefore discarded accepted uploads with no retry, no DLQ entry and no
  `report_file_status` row: 15 of 36 files vanished that way in a lab re-ingest,
  and the loss was found only by diffing fixtures against the status table. Two
  independent gaps are closed on the code side. First, the route that
  *succeeds* — the message reaching `hccm.ros.events.dlq` — never marked its
  files; only the drop paths did, so a dead-lettered file kept its `pending` row
  while nothing consumed the topic. It now records `failed` with
  `error_message = "dlq: <error>"` (drop paths: `"dlq-drop: <error>"`), and
  registers the manifest's file expectations first because `MarkReportFileFailed`
  is an UPDATE and a message that dies before the file loop (the `CreateRHAccount`
  failure in a DB outage) had no row at all. Second, the offset-settlement gate
  had no test in either mode; it is now a named seam pinned by tests for manual
  commit (commit on success, requeue-then-commit on a transient error), the
  auto-commit loss window, and the nil-committer path, plus an end-to-end
  handler test that drives a transient fetch failure through the ladder. The
  retry/DLQ producer is also created lazily, so a successful message no longer
  spawns one. Flipping the deployment value requires a recreate: during a rolling
  update, old auto-commit pods ack offsets the new pods are still processing.
  Delayed redrive (the ladder spans seconds, not an outage) stays with
  [#806](https://github.com/pgarciaq/ros-ocp-backend/issues/806).
- **Node usage and requests are no longer four times their true value ([#889](https://github.com/pgarciaq/ros-ocp-backend/issues/889)):**
  The hourly node digest added every container row that fell inside the hour
  (`intervalCPUUse[h] += r.CPUUsageMC`), but a 15-minute producer contributes
  four rows per container per hour, so the hour held the sum of four interval
  totals. Node usage, node requests and both memory fields were 4x too large:
  on a 64-core node that read as 273-591% utilisation and sized node
  recommendations up to 2,779 cores. Rows are now grouped by
  `(hour, interval_start)` in one shared accumulator
  (`librobne/csv.NodeIntervalSums`) used by both the ingestion and CLI paths —
  an hour's usage is the mean of its interval totals, its requests are the peak
  interval. Stored digest values fall by the producer's resolution (4x for the
  operator's 15-minute CSV) and node recommendations recompute on the next
  correlator run.
- **Abandoned clusters are marked stale and reclaimed ([#874](https://github.com/pgarciaq/ros-ocp-backend/issues/874)):**
  `stale` was written only from inside a cluster's own processing cycle, so a
  cluster that stopped reporting was never marked: it kept appearing in default
  lists, in the active/idle container counts and in savings totals
  indefinitely, and the 30-day stale purge had nothing to delete. A
  retention-sweep pass now marks rows in both `recommendation_sets` and
  `namespace_recommendation_sets` when every `clusters` row for that cluster
  reports older than `ROS_CLUSTER_LIVENESS_HOURS` (new, default 336 = 14 days;
  independent of `ROS_MAX_LOOKBACK_DAYS`). The purge is keyed on the new
  `staled_at` column ("when was this marked") and re-verifies liveness at
  delete time, so marking is reversible: the next report clears it, and a
  hidden cluster stays visible to `filter[stale]=only` for
  `ROS_STALE_CLEANUP_DAYS` (30) before deletion. Every list surface honors the
  flag, including the legacy queries the native lists fall back to (the
  namespace fallback, the Kruize-mode container list, the `/container`
  compatibility list, and the HCP list and grouped views): those mappers omitted
  the predicate, so an org whose rows were all stale got them back on the
  default list and `filter[stale]=only` returned exactly the default view.
  Marking no longer touches `updated_at`, so a container that merely missed a
  cycle stops claiming `last_reported: today`. The fleet summary card excludes stale rows from every
  counter, `total_containers` and `cluster_count` included: the card divides
  idle and abandoned counts by `total_containers`, so a filtered numerator over
  an unfiltered denominator would understate idleness by exactly the dead
  cluster's weight. `openapi.json` now documents the tri-state
  (`false` / `only` / `true`) as `filter[stale]` on every list that applies it —
  the container list, `/container`, `/hcp`, `/namespaces` and `/namespace` — where
  three operations named the flat alias instead and the fourth described `true`
  as "returns only stale", the opposite of what the code does.

- **api-mode wildcard tag filtering works again ([#872](https://github.com/pgarciaq/ros-ocp-backend/issues/872)):**
  `filter[tag:key]=*` on the container list and the namespace list answered
  `503 {"message":"unable to fetch records from database"}` for every tenant
  when `ROS_TAGS_SOURCE=api` (the chart default; the binary default is `db`).
  Both gorm predicates were spelled `"<col>.resolved_tags ? ?"`; gorm consumes
  every `?` in a predicate string as a bind placeholder, so it bound the jsonb
  key-existence operator's left operand and left the second `?` literal
  (`WHERE ... ock.resolved_tags $2 ?`), and Postgres rejected the statement
  with `syntax error at or near "$<n>"`. The predicate is now built by a
  `tagKeyExistsGorm(column)` helper emitting the function form
  `jsonb_exists(col, ?)` — same meaning, one bind, no character gorm can
  mistake for a placeholder. The three pgx paths (node recommendations,
  savings-summary `group_by[tag:key]=*`) were already correct and are
  untouched; `db` mode was unaffected (it joins Koku's label summaries).
  Two regression pins: a `DryRun` SQL-shape test on the postgres dialector
  (a sqlite dialector renders `?` placeholders and would hide the collision),
  and HTTP-level wildcard tests asserting 200 plus exact row counts for
  key-on-every-row, key-on-one-row and key-on-no-row over both scalar
  (pre-#814) and array (post-#814) tag storage. `docs/audits/tag-sync-honesty-exercise.md`
  carried a stale ✅ for this row — the audit had one db-mode test and no
  api-mode coverage — and now carries a dated post-audit correction.

- **The PDF books no longer truncate silently — and a guard makes the class loud ([#801](https://github.com/pgarciaq/ros-ocp-backend/issues/801)):**
  the Operations PDF book ended inside section 10.20 (98–99 pages),
  silently dropping sections 10.21–12 — including Known Limitations
  and Dual-Write Mode — while its table of contents advertised them
  with page number 0. Root cause (upstream-confirmed): the Material
  theme's `html, body { height: 100% }` (a screen-only style, carried
  into paged media) plus WeasyPrint 62.3's open bug
  [Kozea/WeasyPrint#2798](https://github.com/Kozea/WeasyPrint/issues/2798) —
  when a height-styled box's bottom decoration (an `<hr/>` after
  section 10.20's paragraph) overflows the page bottom, the renderer
  silently stops. The print stylesheet now neutralizes the
  paged-media-meaningless height styles; the Operations book renders
  all 108 pages with real TOC page numbers, and every book build runs
  a truncation guard — the last section's title must appear in the
  second half of the extracted text (never the TOC, which lists every
  title with page 0 when truncation strikes) or the build fails. All
  eleven books rebuilt and guarded. The workaround is load-bearing
  until the upstream fix ships and the pinned WeasyPrint version is
  bumped past it.

- **The link gate's slugger matches github-slugger's exact character class ([#869](https://github.com/pgarciaq/ros-ocp-backend/issues/869)):**
  the gate's heading-anchor algorithm filtered with Python's `\w`
  keep-list, which disagrees with GitHub's generated removal class in
  both directions — superscripts (`²`), `×`, and `÷` were kept here
  and stripped by GitHub (the live case: the performance audit page's
  MERGE-ALLOC heading produced an anchor no GitHub link could ever
  target). The filter is now a faithful port of the reference
  implementation's generated class (Flet/github-slugger master): the
  BMP portion verbatim, the UTF-16 surrogate-pair alternatives
  translated to code-point ranges and merged. Fixtures pin the
  superscript strip, the accented/CJK keep, and the emoji strip (the
  reference strips emoji; so does `\w` — the fixture guards the port
  against naively keeping them).

- **The published changelog carries every entry again, with a freshness gate ([#800](https://github.com/pgarciaq/ros-ocp-backend/issues/800)):**
  `docs-site/changelog.md` was both committed and regenerated from
  `CHANGELOG.md`, and the pair had diverged both ways: 18 issue
  entries (plus one ref-less ADR entry) lived only in the site copy
  and were silently dropped at every deploy, while every entry added
  since the divergence never reached the published page — including
  this campaign's. The pair is reconciled (entry text moved verbatim;
  the uniquely-carried facts of the both-sides-diverged entries
  merged), the generator's link rewrite now maps `docs-site/` paths
  site-relatively (healing three dead links on the deployed page),
  and regeneration is a no-op from the committed pair — enforced by
  the #777 freshness gate, which now covers the changelog. From this
  change on, every `CHANGELOG.md` edit must run
  `./scripts/generate-docs.sh` and commit the site copy; the gate
  fails the build otherwise.

- **Kafka commit fallbacks no longer silently lose reports when every redelivery produce fails ([#803](https://github.com/pgarciaq/ros-ocp-backend/issues/803)):**
  when a report exhausted its retries and every produce path failed
  (retry topic, DLQ, DLQ-redelivery), the handler returned without
  committing, relying on a "will redeliver naturally" that Kafka's
  cumulative commits defeat — the next message's commit silently
  acknowledged the skipped offset and the report was lost with no
  signal. Both fallbacks now take the DLQ-exhaustion disposition:
  the `rosocp_kafka_dlq_failed_total` alert fires, the files are
  marked failed, and the offset is committed — loud loss instead of
  silent loss. Zero-loss handling is deliberately
  not implemented: the contiguous-commit-watermark alternative is
  tracked for the case where it is ever required. The rebalance replay
  window — the sibling finding — is now proven benign by write-level
  replay tests (both interleavings converge to the sequential state),
  turning ADR-0154's convergence assertion into evidence.

- **The internal docs link gate slugs rendered heading text, not the raw Markdown line ([#805](https://github.com/pgarciaq/ros-ocp-backend/issues/805)):**
  the gate's GitHub-slug reimplementation kept link destinations in
  heading anchors — a heading embedding `[#514](https://…)` produced an
  anchor containing `httpsgithubcom…` where GitHub publishes the
  label-only slug. Latent (nothing linked to those anchors), but the
  guard failed the wrong way when a link appeared: the correct link
  rejected, with a message steering the author to a slug that 404s on
  GitHub. Link syntax is now stripped before slugging (inline,
  reference-style, and images keep their label/alt text), and the
  duplicate-anchor rule now dedupes against every anchor already emitted
  (github-slugger's used-slug semantics) — a literal heading whose text
  equals another heading's generated `-N` anchor gets its own suffix
  instead of colliding. The gate gains its first self-test: six fixture
  cases (heading-with-link, duplicates, cross-group collision,
  reference-style, image, broken-anchor control) run the script against
  a temporary tree. The repository scan stays green with its
  1148-link baseline unchanged.

- **db-mode tag filtering no longer drops clusters that share a tag value ([#815](https://github.com/pgarciaq/ros-ocp-backend/issues/815)):**
  `ROS_TAGS_SOURCE=db` resolved tags from Koku's
  `reporting_ocptags_values`, whose cluster/namespace arrays are
  rebuilt by every summarization run from that run's report periods
  only — so for a key/value shared by two clusters, the
  last-summarized cluster owned them and a tag filter silently hid
  every other cluster. db mode now reads the same sources as the
  push sync and the Koku Tags API (the pod and storage-volume label
  summaries, joined through the report period) with the same
  month-snapped window — db and api mode select the same clusters for
  the same org data. A tag key disabled in Settings now stops
  matching **immediately** in db mode (query-time check against
  `reporting_enabledtagkeys`), instead of waiting for the next
  summarization purge. **Performance note (measured, pessimistic
  300-namespace org with the filtered key everywhere):** the
  label-summary predicate costs ~3.2 ms per filtered list query vs
  ~0.4 ms for the old table — bounded, once per query, not per row.
  **Koku-side:** the misleading arrays remain in Koku's tables and
  are misleading to any future consumer — filed Koku-side for the
  durable fix.

- **Invalid admin term configuration now fails at startup instead of locking silently ([#792](https://github.com/pgarciaq/ros-ocp-backend/issues/792)):**
  an out-of-range or unparseable `ROS_TERMS_*` value was silently ignored
  while its presence still locked the term — the admin's intent was
  dropped AND the tenant was forbidden from correcting it (a typo'd
  `ROS_TERMS_CONTAINER_LONG_WINDOW_DAYS=120` yielded the default window
  and `locked: true`). The service now refuses to start on such a value,
  with an error naming the variable, its value, and the valid range.
  `ROS_TERMS_*` variables targeting a plugin, term, or field that does
  not exist (term-less plugins like hcp — terms removed by #793 — and
  typo'd names) are likewise rejected. The lock flag now comes from the
  same validation as the applied value, so `locked: true` always
  describes a value that was applied. **Deploy note:** deployments
  carrying invalid or dead `ROS_TERMS_*` variables that previously
  started (with the values ignored) will now fail at startup — remove
  or correct the variables.

- **List pagination no longer reorders or loses rows across DST boundaries when sorting by `last_reported` ([#851](https://github.com/pgarciaq/ros-ocp-backend/issues/851)):**
  the page-sort value was cast to text, and PostgreSQL renders
  `timestamptz` text in the session timezone with a variable UTC
  offset — across a DST fall-back boundary the text order disagrees
  with chronological order, so page 1 served rows out of order and the
  cursor-continued page 2 could come back empty (the keyset seek could
  not match the mis-ordered anchor). Timestamp sort values now render
  as fixed-width UTC text and the typed seeks compare naive UTC, so
  ordering and cursor continuation are chronological in every session
  timezone. **Deploy note:** a cursor issued before this change and
  consumed after it can skip or duplicate rows for one in-flight page
  chain; it self-corrects on the next cursor.

- **Savings recalculation no longer drops overlapping per-cluster callbacks ([#812](https://github.com/pgarciaq/ros-ocp-backend/issues/812)):**
  the per-org coalescing guard stored a single latest-request slot, so
  while a recalculation ran for one cluster, a callback for cluster B
  followed by one for cluster C left only C — B's effective-rates cache
  entry and estimated savings stayed stale until some later trigger.
  Koku fires one callback per provider at the end of every
  cost-model-update task, and providers sharing a price list fan out
  parallel tasks, so callbacks for different clusters genuinely arrive
  within one recalculation window. The guard's trailing state is now a
  SET of pending clusters: every arriving cluster is drained when the
  in-flight recalculation completes, same-cluster arrivals merge their
  recommendation types into one run, and an org-wide request coexists
  with (does not replace) specific-cluster requests. Bursts still
  coalesce and at most one recalculation is in flight per org.

- **The terms settings endpoint no longer offers an inert HCP knob ([#793](https://github.com/pgarciaq/ros-ocp-backend/issues/793)):**
  the HCP plugin scaffold (#630) registered a full TermProvider despite
  its own design line ("supports_terms:false v1 reusing container
  windows") and ADR-0346's classification of the fleet-capacity
  advisory as term-less (snapshot-series model). The terms handler's
  trait walk therefore accepted `recommendation_type=hcp` on
  `GET/PUT/DELETE /settings/terms` — storing values whose only reader was an unfiltered plot-window
  query (percentile_bands read the org's term rows without a
  recommendation_type filter — a leftover hcp row could shift plot
  points; now scoped to the container family's rows). The trait is
  removed:
  `recommendation_type=hcp` now returns 400 like the other term-less
  plugins (quota, cluster-quota, snapshot). HCP recommendation
  endpoints and their term projection are unchanged. robne was already
  correct (its exclusion follows ADR-0346) — the parity break's
  polarity was the server's stray scaffold artifact.
- **Business-hours manifests no longer fail staging on the Kafka path ([#858](https://github.com/pgarciaq/ros-ocp-backend/issues/858)):**
  the staged batch's sample-count accounting counted INPUT rows, but
  rows inside an enabled business-hours schedule stage TWICE (an
  all-hours sample and a business-hours sample) — the finalize
  integrity check read back more than was accounted and hard-failed
  a perfectly intact staging table, after digest chunks had already
  committed, deterministically on every retry: BH-enabled manifests
  crossing the staging threshold could never complete. The accounting
  now counts the actual staged rows, cumulatively across the staging
  chunk flushes. The integrity check also gained a pre-count pass
  that fails before any digest chunk commits for loss detectable at
  finalize entry — loss occurring during the finalize itself is still
  caught by the streaming check, after chunks may have committed
  (the manifest retry re-processes from scratch).
- **The streaming ingest paths no longer fragment container-day digests when the flush knob is set ([#822](https://github.com/pgarciaq/ros-ocp-backend/issues/822)):**
  with `ROS_INGEST_FLUSH_BATCH_SIZE` set to a finite value, the
  per-file streaming paths flushed digests mid-CSV at the group-count
  threshold — and because the threshold crossed on the row creating
  the Nth group, any container-day (or namespace-day) spanning that
  boundary had its first fragment REPLACED by its last: the digest
  ended up with percentiles from the last fragment only, silently
  losing the earlier samples. The same shape applied to
  `hcp_sleep_evidence` (an understated off leg could weaken the sleep
  advisory's safety gate). The stream paths now ignore the knob
  entirely — one complete batch write per CSV (the default behavior;
  the knob remains meaningful for the staged path, where its flush is
  safe). No default-configuration exposure: the knob defaults to
  disabled.
- **The Kafka message-sampling log no longer races across partition goroutines ([#804](https://github.com/pgarciaq/ros-ocp-backend/issues/804)):**
  the "Processed N kafka messages in X" sampling (every 100th
  message) shared its batch-start timestamp across the per-partition
  consumer goroutines with unsynchronized read/write — consecutive
  sampling events could overlap, producing a torn timestamp and a
  nonsense elapsed duration in the log line (and a `-race` failure).
  The batch start is now an atomic pointer. A race-detector regression
  test (GOMAXPROCS-pinned for deterministic detection) runs in a new
  dedicated CI step — `make test` does not enable the race detector.
- **The weekly sleep reclaim estimate now counts non-scheduled days ([#848](https://github.com/pgarciaq/ros-ocp-backend/issues/848)):**
  both the server and robne computed the reclaim as scheduled days ×
  outside-hours-within-each-day — omitting weekends entirely, although
  those hours are part of the proposed sleep window (weekend activity
  is evaluated as a veto). A Mon–Fri 09:00–17:00 schedule reported 80
  sleep hours/week instead of 128; two workers reported 160 instead of
  256 node-hours/week — a 37.5% underestimate. The estimate is now the
  weekly complement (168 minus the week's business hours), matching
  the documented contract and ADR-0348 §7. Found by the phase17 branch
  review.
- **A stale platform row no longer silences the offline sleep advisory ([#847](https://github.com/pgarciaq/ros-ocp-backend/issues/847)):**
  the robne CLI's schedule attestation (#831) was one window-wide
  boolean over every evidence row — so a single platform-namespace row
  with an old or NULL schedule fingerprint kept the offline advisory
  silent even after the user workloads' evidence had fully rebuilt,
  while the server (which excludes platform workloads before the
  attestation gate) kept advising — a server/offline parity break.
  Attestation is now workload-grain, riding the coverage input: the DB
  reader reports it per row, the CLI AND-collapses it per
  workload-day (the server's semantics), and the advisory gates USER
  workloads only. The CSV path is inherently attested. Found by the
  phase17 branch review.
- **Populated downgrades fail loud with remediation instead of raw constraint errors ([#846](https://github.com/pgarciaq/ros-ocp-backend/issues/846)):**
  down-migrations that re-create narrower unique constraints failed
  mid-rollback with a raw PostgreSQL error on any populated database
  (the empty-schema roundtrip never caught it), and one restored the
  wrong contract entirely — 113-down destroyed the five-column
  term-inclusive PVC key its up-migration's predecessor established
  and added a four-column constraint that cannot hold legal multi-term
  rows. 113-down now restores the actual predecessor contract; every
  narrowing down-migration (000012 accounts, 000028 workload/container,
  000064 PVC terms, 000125 quota names, 000185 VM business-hours
  digests, 000189 cross-org GPU rows) begins with a guard that counts
  the collision groups and refuses with the count and deliberate-dedup
  remediation — never deleting data silently. 185-down's silent
  deletion of business-hours digest rows is replaced by the guard
  carrying the exact deterministic cleanup statement (the
  business-hours schedule configuration is not affected). Policy
  documented in `migrations/README.md`; populated downgrade coverage in
  `migration_down_populated_test.go`. Found by the phase17 branch
  review.
- **Timezone-shifted sleep schedules no longer suppressed by UTC weekday checks ([#845](https://github.com/pgarciaq/ros-ocp-backend/issues/845)):**
  the non-prod sleep evaluator decided whether a UTC day requires
  business-hours evidence using that UTC day's weekday, but evidence is
  classified in the schedule's local timezone — a Mon–Fri
  `00:00–08:00` schedule in `Pacific/Kiritimati` puts its business
  hours on Sunday–Thursday UTC, so a fully observed Friday was rejected
  as unknown forever and the advice never fired; the reverse mismatch
  skipped the activity gates on UTC days carrying real business hours
  (including the post-midnight portion of overnight windows). A day now
  requires business-hours evidence exactly when it carries business
  hours under the schedule, classified at minute granularity in both
  the server and robne evaluators. Found by the phase17 branch review;
  the fresh-review pass also fixed a sub-hour-window case that would
  otherwise have produced false sleep advice.
- **Ascending namespace cursors no longer strand on NULL sort values ([#850](https://github.com/pgarciaq/ros-ocp-backend/issues/850)):**
  the namespace list sorts ascending with NULLS FIRST, but the ASC cursor
  seek compared `sortCol > anchor` — with a NULL anchor (a page boundary
  inside the NULL block) that predicate is never true, so pagination
  stopped after the NULL rows and never reached the non-NULL rows that
  follow. All three namespace seek sites (the keys-page seek, the
  page-subquery seek, and the stale-inclusive DISTINCT fallback) now
  special-case a NULL anchor: continue within the NULL block by
  tiebreaker, then jump to the non-NULL rows. The container path is
  unaffected (it orders NULLS LAST in ASC, making NULL anchors terminal).
  Found while fixing #843's numeric cursor walk.
- **Container variation sorts use the engine's term values ([#852](https://github.com/pgarciaq/ros-ocp-backend/issues/852)):**
  the container list's 12 variation sort aliases filtered the joined
  recommendation row on the kruizeplugin API constants
  (`short_term`/`medium_term`/`long_term`), but the engine writes
  `short`/`medium`/`long` (librobne/engine/defaults.go) — every variation
  sort matched zero rows and returned an empty list. The filter now uses
  the DB term values (the identical namespace-side bug was fixed in
  #844). The same cycle also stopped variation sorts from dropping
  containers that lack the selected term row (LEFT JOIN, matching #844)
  and aligned the seek tie columns with the ORDER BY tie columns
  (cluster-first, previously the mismatch could skip tied rows across
  clusters).
- **Namespace sort aliases now target populated native columns ([#844](https://github.com/pgarciaq/ros-ocp-backend/issues/844)):**
  the namespace list's request and variation sort aliases
  (`cpu_request_current`, `cpu_variation_short_cost`, etc.) targeted
  legacy columns the native writer never populates — sorting by them
  returned NULL-ordered garbage. The aliases now translate to native
  columns (`current_cpu_request_millicores`,
  `variation_*_pct` on the term/engine row the alias encodes), with
  a LEFT JOIN so namespaces lacking the selected term sort as NULL
  rather than disappearing. The stale-inclusive DISTINCT path applies
  the same translation. Found by the phase17 branch review; the
  identical term-constant bug on the container path is filed
  separately (#852).
- **Namespace numeric sorts no longer order lexicographically ([#843](https://github.com/pgarciaq/ros-ocp-backend/issues/843)):**
  the namespace list's page-sort key was cast to text before ordering,
  so numeric sorts with different digit lengths compared as strings —
  descending savings returned 2, 100, 10 instead of 100, 10, 2. A
  numeric cast now applies to the page-subquery ordering, the detail
  ordering, and the cursor seek when the sort expression targets a
  numeric column (suffix detection including the legacy request
  columns). Cursor continuations follow the numeric order across all
  pages. Found by the phase17 branch review; the pre-existing
  ascending-cursor NULL-anchor defect is filed separately (#850).
- **Accepted category and engine filters no longer silently disappear ([#841](https://github.com/pgarciaq/ros-ocp-backend/issues/841)):**
  `filter[category]` and the container-side `filter[engine]` were
  accepted by the API layer but classified into neither query leg —
  the keys remapper logged "skipping unknown query key" and the filter
  was silently dropped. All three keys (`rs.engine`, `rs.category`,
  `ns.category`) are now classified as detail-only predicates, gating
  counts, page selection, and rows consistently through the
  eligibility machinery. The same cycle fixed a pre-existing
  multi-value binding bug: composite filters (GPU model, project,
  cluster, workload, container) with multiple SQL placeholders over
  one flat value slice errored with a database function-not-exist
  message — values now distribute positionally across placeholders on
  every binding site, with `IN` filters preserving GORM's list
  expansion. Found by the phase17 branch review; the eligibility
  conjunction was additionally hardened to require all predicates on
  ONE row (per-predicate existence could match different rows of the
  same identity).
- **Detail-only list filters no longer lie about counts and pagination ([#842](https://github.com/pgarciaq/ros-ocp-backend/issues/842)):**
  the native container and namespace lists applied detail-only
  predicates — term, engine, idle state, date ranges — AFTER page
  selection: counts omitted them, and a page of nonmatching keys
  swallowed the limit so `HasNext` reported no continuation while
  matching records remained beyond the selected keys. Both the count
  and the page-key queries now gate on a per-predicate eligibility
  EXISTS against the recommendation table (identity-index-backed;
  a strict no-op when no detail filters are present). Regressions
  cover the truncation shape end-to-end on both lists, including
  cursor continuation past the nonmatching page. Found by the phase17
  branch review. (A pre-existing multi-value gpu_model filter binding
  error, surfaced by this cycle's review, is tracked with #841.)
- **Container-list detail expansion can no longer read another tenant's recommendations ([#840](https://github.com/pgarciaq/ros-ocp-backend/issues/840)):**
  the native container list's detail expansion joined recommendation
  rows through the CLUSTERS table's organization — never the
  recommendation row's own — and cluster UUIDs are not globally unique,
  so another organization's rows for a co-registered cluster could join
  the expansion by container identity alone, leaking cross-tenant
  recommendation variants into the caller's serialized result. Both
  detail expansions (the live keys path and the dormant DISTINCT
  fallback) now filter by the recommendation row's org_id — the rule
  the file's own documentation states and every other query site
  already followed. Regression: two organizations sharing a cluster
  UUID with identical container identities; the org-scope test suite
  additionally now asserts the qualified predicate. Found by the
  phase17 branch review (tenant isolation, the hand-off blocker).
- **A schedule change can no longer produce sleep advice from evidence split under the old window ([#831](https://github.com/pgarciaq/ros-ocp-backend/issues/831)):**
  sleep-evidence legs are split at ingest under the schedule resolved
  at that moment, and nothing recorded which window produced the
  split. Changing the schedule without re-ingesting left old-split
  evidence admissible: activity inside the newly proposed sleep hours
  sat in the old business-hours leg, invisible to every gate, and the
  evaluator wrote NEW high-confidence advice over hours the workload
  was actually active in. Every evidence row now carries the
  fingerprint of the schedule that split it (migration 000222); the
  evaluator requires every row in the window to match the currently
  resolved schedule and reads unknown on any mismatch — never
  wrong-window advice. The gate is self-healing: re-ingestion under
  the new schedule re-attests the evidence and evaluation proceeds on
  the truth (an active-evening workload is then correctly vetoed by
  the off-hours p95). Accepted trade: the sleep advisory goes silent
  after every schedule change until evidence rebuilds, bounded by the
  reship/ingest cadence. Existing rows read unattested (unknown)
  until re-ingestion — the reship-bounded cold start, as before. The
  robne CSV mode is inherently attested; its DB mode applies the same
  gate from the rows' fingerprints. ADR-0348 §5 amended.
- **Sparse observation can no longer pass as complete sleep evidence ([#827](https://github.com/pgarciaq/ros-ocp-backend/issues/827)):**
  a sleep-evidence leg counted as "measured" as soon as any sample
  existed — 28 observations (two hours per day) across a 14-day window
  produced high-confidence `schedule_nonprod_sleep` over 22 unobserved
  hours per day. Each leg now requires its **distinct observed hours**
  to meet half the leg's possible hours for that day, rounded up
  (migration 000221 adds per-leg observed-hour counts; the floor follows
  the H-leg minimum-observation precedent and is a methodological
  constant, not a tenant knob). Possible hours derive by classifying
  each day's hour buckets against the schedule — the same rule the
  ingestion writer applies — so overnight windows (split across UTC day
  boundaries) and fractional windows are exact. Hours are counted as
  distinct hour buckets, never samples; the workload-day's coverage is
  the minimum over its containers, with a container missing a leg's
  window entirely reading zero hours — a fully-observed sibling cannot
  mask an under-observed one. A below-floor day suppresses the advisory
  (unknown, never certified idle); coverage is evaluated per day, so
  one sparse day among fourteen full ones still reads unknown. Existing
  rows read coverage-unmeasured (and therefore unknown via the #826 p95
  rule) until re-ingested — the reship-bounded cold start, as before.
  The robne CLI computes the same coverage in CSV mode, writes the
  hours in DB mode, and reads the columns back — both modes gate.
  ADR-0348 §5 amended.
- **Sustained overnight work can no longer hide behind the off-hours median ([#826](https://github.com/pgarciaq/ros-ocp-backend/issues/826)):**
  the sleep advisory's off-window evidence leg stored a p50 per
  container-day — but a median reads zero when activity occupies a
  minority of the window. A workload running 2000m from 00:00–06:00 (6 of
  16 off-hours) and two containers alternating across the night (workload
  active 14 of 16 hours, each container's median zero) both produced
  high-confidence `schedule_nonprod_sleep` with outside=0. The off leg now
  stores and gates on the **p95** (migration 000220) — the house
  convention for CPU-usage activity evidence, the same p50→p95 migration
  the zombie rule made in #747 for the same reason. The BH-activity leg
  keeps its p50 (its failure direction suppresses advice, which is safe);
  no threshold changed — the veto is strictly more sensitive against the
  same floor. The p95 catches sustained per-container activity (≥2 of 16
  hourly samples); a one-hour-per-container rotation fleet evades it — a
  known residual tracked separately (#835). Partially-migrated rows (some
  containers with p95, some without) read unmeasured, so a migrated quiet
  sibling cannot mask a legacy row's activity. Existing rows read
  off-unmeasured until re-ingested (the reship-bounded cold start, as
  before), in both the server and the robne DB mode. ADR-0348 §5 amended.
- **Tag warnings no longer reveal inaccessible clusters' tag-key existence ([#828](https://github.com/pgarciaq/ros-ocp-backend/issues/828)):**
  the "known tag key" catalog behind empty-result warnings had two sources,
  and only one was scoped. The enabled-key catalog (org configuration)
  correctly stays org-wide — the same distinction Koku's own tag-key
  validation draws — but the data-derived catalog (keys observed in
  `resolved_tags`) ran org-wide on five route groups (node utilization, GPU
  MIG, history, container lists, namespace lists), and a nil-vs-empty
  conflation let denied identities (settings-only roles, empty grants) read
  as unrestricted even on the already-scoped PVC path. A cluster-restricted
  caller could therefore distinguish a key observed only on an inaccessible
  cluster from a nonexistent one through warning differentials. The
  data-derived catalog now scopes to the caller's server-owned cluster set
  on every warning route — resolved lazily, so the happy path pays no extra
  query — with unresolvable scopes suppressing warnings entirely and client
  cluster filters never widening the scope.
- **Sleep advice no longer subtracts percentiles to guess overnight activity ([#760](https://github.com/pgarciaq/ros-ocp-backend/issues/760)):**
  the non-prod sleep predicate computed outside-BH CPU as all-hours p50
  minus business-hours p50 — but percentiles are not additive, and the
  complement of a percentile is not the difference of percentiles. A
  workload using 300m constantly read outside=0 and received
  high-confidence `schedule_nonprod_sleep` while running all night. The
  off-hours signal is now measured and stored directly: a thin
  `hcp_sleep_evidence` table carries each container-day's in-window and
  off-window p50s (exact complements, through the canonical digest
  machinery), and the predicate reads the off-window sum with no
  subtraction — which also eliminates the container-grain masking
  instance of the same defect. Days the schedule does not apply to (a
  weekday schedule's weekends) gate on the off-window leg alone — the
  BH-activity requirement is vacuous there, and weekend activity still
  vetoes; without this, weekend days read unknown and the rule never
  fired for weekday schedules at all. The evidence is split at the
  cluster schedule (a wider namespace override cannot swallow off-window
  activity), swept by date retention, and cleaned with its source. Sleep
  advisories are silent until post-deploy evidence accumulates (up to
  the 14-day window; a `reship_ros` rebuild closes it per scope).
  ADR-0348 §5 amended.
- **A night-only workload can no longer hide from the sleep-safety test ([#761](https://github.com/pgarciaq/ros-ocp-backend/issues/761)):**
  the non-prod sleep predicate skipped any workload missing one of its two
  digest streams, and a workload that runs only outside business hours
  legitimately has no business-hours digest row (the producer drops
  all-zero-BH groups by design). Its off-hours CPU was therefore invisible:
  a business-hours web workload established the day's coverage and
  high-confidence `schedule_nonprod_sleep` fired for a cluster whose
  night-only CronJob runs exactly in the hours the advisory would sleep
  away. A user workload with exactly one stream now makes the day unknown
  — silence, never a wrong advisory (ADR-0348 §5 amendment, workload
  grain). The gate is deliberately conservative: a single-stream workload
  whose all-hours total is below the outside-idle floor is provably inert
  yet still silences the day, keeping the coverage rule threshold-free.
  System-namespace exclusions are unchanged.
- **Two management clusters no longer share one api-tax advisory row ([#763](https://github.com/pgarciaq/ros-ocp-backend/issues/763)):**
  the `hcp_correlation_advisories` key was `(org_id, hc_cluster_id,
  window_start)`, and api-tax advisories write `hc_cluster_id=''`
  (shared-plane evidence) — so two management clusters (farms) in one
  org/window hit the same row and the upsert replaced the evidence while
  keeping the first farm's identity: one farm's UUID served with another
  farm's webhook facts, and visible to the wrong farm's cluster-scope
  grant. The key now includes `management_cluster_uuid` (migration 000218;
  all four writer conflict targets follow). Per-HC advisories are unchanged
  — the management cluster is functionally determined by the HC, so
  at-most-one-advisory-per-HC holds as before (ADR-0349 §3 amendment).
- **Tag filters no longer lose a cluster that summarized on an older day ([#770](https://github.com/pgarciaq/ros-ocp-backend/issues/770)):**
  Koku built the push payload from `OCPUsageLineItemDailySummary.all_labels` at
  one tenant-wide latest `usage_start`. A cluster whose most recent report was
  even one day older was absent from the payload, and ROS's org-scoped full
  replace then reset its `resolved_tags` — an entire cluster silently stopped
  matching tag filters while every other cluster looked fine. The payload is now
  built from Koku's per-report-period label summaries
  (`reporting_ocpusagepodlabel_summary` + `reporting_ocpstoragevolumelabel_summary`)
  for report periods from last month start through this month end — the same
  sources and month-snapped window the Koku Tags API uses. Values are unioned
  per `(cluster, namespace, key)` and collapsed to the alphabetically first
  value, because `resolved_tags` stores one per key. Payload envelope, storage,
  and full-replace semantics are unchanged (ADR-0353); tag-key batching on
  Settings toggles is unchanged and intentional. Multi-value storage (#814) and
  the `db`-mode divergence (#815) remain open.

- **A manifest's container files build one daily distribution per container ([#758](https://github.com/pgarciaq/ros-ocp-backend/issues/758)):**
  each container CSV was digested through its own stream with a
  full-replacement upsert per container/day, so count-based producer splits
  lost every file's samples but the last (two files with 08:00=2000m and
  09:00=100m produced `sample_count=1, max=100`). The manifest's container
  files now stream into one shared batch whose digests compute once from the
  union of samples — complete percentiles, order-independent, replay
  idempotent, with cross-payload replacement preserved. Memory stays bounded
  by a staging threshold: past it, raw samples stage to a per-manifest
  scratch table and the finalize computes per key, streaming — the opt-in
  flush-batch mode's mid-file boundary loss is fixed for batched files too.
- **VM companions persist before their files are marked done ([#757](https://github.com/pgarciaq/ros-ocp-backend/issues/757)):**
  PVC and GPU-device companion CSVs were ingested per-file during batch
  collection while their usage parents only existed after the flush — so for
  every genuinely new VM/day the companion skip was guaranteed, the file was
  still marked done, and same-manifest replay never repaired the loss.
  Companions are now buffered per file and applied after the flush writes
  the parents (order-independent, per-file replacement semantics unchanged);
  a companion whose usage never arrives is no longer treated as successful
  persistence — the file stays undone and re-enters the manifest retry
  ladder, escalating visibly to the DLQ instead of silently losing the
  attachment (#806 tracks the delayed-redrive follow-up).
- **Weighted digest Max no longer read from pooled storage after returning it ([#759](https://github.com/pgarciaq/ros-ocp-backend/issues/759)):**
  `ComputeWeightedDigest` built its return value after handing the scratch
  buffer back to the `sync.Pool`, so a concurrent caller could refill that
  storage between the handoff and the Max read — a data race (verified by
  the race detector) that could persist a wrong maximum in digest rows. The
  complete result is now constructed before the pool return, making a
  read-after-put structurally impossible; fixed in canonical `librobne` and
  the vendored copy kept in sync.
- **Kafka parallel consumption preserves per-partition offset order ([#756](https://github.com/pgarciaq/ros-ocp-backend/issues/756)):**
  the parallel consumer's shared job channel let a worker dequeue a higher
  offset and win the per-partition lock before a lower offset — reordering
  handler execution and letting a commit acknowledge messages that had not
  processed. Each partition now has an ordered queue served by a dedicated
  goroutine (execution and commits serial per partition by construction),
  with cross-partition parallelism bounded by `ROS_KAFKA_WORKERS` (now a cap
  on concurrent partition handlers, honoring the DB-connection budget). The
  global commit mutex is removed: per-partition commits are serial by
  construction and librdkafka commits are thread-safe.
- **Maintained internal docs links and anchors resolve again, with a gate ([#778](https://github.com/pgarciaq/ros-ocp-backend/issues/778)):**
  the docs de-duplication pass (#748) left 130 broken links in 32 maintained
  documentation files: 21 cross-tree pointers into `docs-site/` with the wrong
  `../` depth, 28 code links to files that moved to `librobne/` or a
  sub-package, 16 anchors whose heading slug no longer existed, and 9 links to
  pages that were removed or moved (129 in `docs/`, 1 in `README.md`). All 130
  now resolve, path and anchor. Every label that spelled out an old path was
  rewritten with its href so a link never contradicts its own text.
  `make docs-links` runs the new `scripts/check-internal-links.sh`, which
  resolves each relative link from its source directory, rejects links that
  leave the repository, and checks `#fragment` anchors against **GitHub's**
  heading slugger — the renderer that actually applies to `docs/`, which
  `mkdocs.yml` never publishes. Point-in-time record trees (`docs/adr/`,
  `docs/audits/`, `docs/archive/`, `docs/historical/`, `docs/issues/`,
  `docs/plans/`, `docs/superpowers/`) stay out of scope by design.
  `docs-lint.yml` runs the gate. No API or recommendation behavior changes.

- **Native-mode container compatibility list date window ([#782](https://github.com/pgarciaq/ros-ocp-backend/issues/782)):**
  the legacy `/recommendations/openshift/container` list alias now uses the
  documented current-month `updated_at` window in native mode, matching the
  canonical list while preserving the compatibility response and UUID alias
  fallback. Kruize-only mode retains its legacy `monitoring_end_time` filter;
  the detail alias remains unchanged.

- **Generated docs no longer overwrite the canonical Known Limitations page ([#777](https://github.com/pgarciaq/ros-ocp-backend/issues/777)):**
  `scripts/generate-docs.sh` copied the internal stub `docs/known-issues.md` over
  `docs-site/known-issues.md` on every build, so the published page carried no
  limitations table, pointed its "full guide" link at itself, and linked an
  internal-only `../agents/` path that 404s on the site. The copy stage (and its
  now-dead link rewrites) is removed; the canonical page is hand-maintained and
  committed. `make docs-check-generated` fails when generation changes a
  committed page or when the page loses its caveats table, and
  `make docs-check-rendered` asserts the same on the built HTML. Also corrects
  `CONTRIBUTING.md`'s Go floor (1.25+ → 1.26+, matching `go.mod`). No API or
  recommendation behavior changes.

- **Settings authorization stops denied writes ([#751](https://github.com/pgarciaq/ros-ocp-backend/issues/751)):**
  a caller without wildcard `cost-management:settings:write` permission could
  receive HTTP 403 while the settings handler continued into a PUT or DELETE.
  Permission denial now terminates processing before persistence,
  recalculation, business-hours digest pruning, reship/pending-state updates
  or cache invalidation. The existing denial status and JSON body are unchanged;
  legitimate writers, environment locks and RBAC-disabled behavior are preserved.

- **HCP `incomplete` no longer fires on management-overhead rows
  ([#695](https://github.com/pgarciaq/ros-ocp-backend/issues/695)):**
  previously every `filter[scope]=management` row was flagged
  `incomplete: true` because the derivation only checked an empty
  `hosted_cluster_id`. It now requires the row's namespace to be
  HCP-evidenced (clusters-row `hcp_namespaces` membership or a complete
  fresh snapshot — the same either-source definition the surface itself
  uses), restoring the documented meaning: evidenced-but-unassociated.
  Management-platform namespaces (`multicluster-engine`, hive, …) are no
  longer mislabeled in the UI.

- **Management-overhead scope ([#694](https://github.com/pgarciaq/ros-ocp-backend/issues/694), [ADR-0343](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/architecture/adr/README.md)):**
  `filter[scope]=management` on `GET /recommendations/openshift/hcp` (list,
  both grouped variants, detail) selects management-overhead rows: container
  rows on `cluster_topology = 'management'` clusters whose namespace is not a
  hosted control plane (absent from `hcp_namespaces`; a NULL list reads as
  empty). Strictly additive — omitted scope serves the unchanged default
  shape; unknown values and non-scope syntax (comma lists, repeated params,
  `exact:`/`exclude:`) are rejected with 400. Detail IDs are validated under
  the active scope (off-scope IDs 404 in both directions). The UI overhead
  sub-tab drives the scope automatically.
  ([ADR-0343](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0343-management-overhead-scope.md)).

- **`savings-summary` per-plugin savings/additional-cost breakdown ([#686](https://github.com/pgarciaq/ros-ocp-backend/issues/686)):**
  `GET /recommendations/openshift/savings-summary` now also returns
  `by_plugin_breakdown`: per plugin, positive rows summed as `savings` and
  negative rows (e.g. `Undersized` upsizes) summed as positive-magnitude
  `additional_cost`, each with its row count. Existing signed `by_plugin`
  totals are unchanged.

- **Node-pressure signal (code 87 `NODE_PRESSURE`):** operator collects
  Memory/Disk/PIDPressure conditions per container row; backend digests the
  worst ordinal per node/day (`daily_node_digests.pressure_state`, migration
  000213). Pressured nodes keep current sizing, gain the WARNING code, and
  are excluded from consolidation removal (migration 000214).
- **Internal TokenReview echoes token audiences:** projected service-account
  tokens are audience-bound (Koku mounts its ROS sync token with audience
  `ros-api`); reviewing them without audiences made the API server reject
  with `token audiences ... invalid`, 401ing every internal push sync (tags
  and cost-groups) on clusters using projected tokens. The review request now
  carries the presented JWT's `aud` claim (unverified client-side; the review
  itself verifies); audience-less tokens keep the legacy path.
- **Container crash-loop quality gate ([#78](https://github.com/pgarciaq/ros-ocp-backend/issues/78),
  motivated by [#677](https://github.com/pgarciaq/ros-ocp-backend/issues/677)):**
  operator collects `restart_count_container_sum` (total restarts, same namespace
  scope as OOM) into a new `restart_count` CSV column; backend persists
  `RestartCountSum` digests (migration `000211`) and, at ≥ 3 restarts in a term
  window, withholds the cost-engine downsize (keep current, zero savings) while
  attaching notification code **86** (`UNSTABLE_CONTAINER`, WARNING; migration
  `000212`). Cost upsizes and all performance recs flow unchanged; resume is
  implicit as restarts age out of the window. See
  [ADR-0340](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0340-container-crashloop-gate-downsize-withhold.md).
- **Cost-groups platform-namespace sync ([#675](https://github.com/pgarciaq/ros-ocp-backend/issues/675),
  build child of [#665](https://github.com/pgarciaq/ros-ocp-backend/issues/665)):**
  `POST /internal/cost-groups/sync` receives admin-curated Platform
  namespaces pushed from koku (SA bearer → TokenReview, mirroring
  `/internal/tags/sync`) into `hcp_platform_namespaces` (migration
  `000210`, per-org replace semantics so removals stop excluding). The
  zombie idle leg (both lanes) reads the synced set as an augment to the
  compiled exclusion — either source excluding is enough, unknown stays
  user activity, sync failures fall back to compiled defaults. No UI.

- **W3 short lane (Child B, [#674](https://github.com/pgarciaq/ros-ocp-backend/issues/674)):**
  Pool-zero fast lane over the standard rule: every pool at spec==0 AND
  status==0 sustained (absolute zero is exact — no epsilon; transitions,
  flapping, and gaps read unknown), then dual legs over a short window.
  Same verdict with lane signals; lanes evaluate independently. Three
  settings (`z_short_window_days` 3, `z_short_required_days` 3,
  `z_idle_window_days` 14 — the last superseding the const lock, with the
  Christmas-docs copy in the guide). No migration, no UI.

- **NodePool inventory store ([#673](https://github.com/pgarciaq/ros-ocp-backend/issues/673),
  Child A of [#660](https://github.com/pgarciaq/ros-ocp-backend/issues/660)):**
  Operator reads NodePool CRs (one-line RBAC addition beside the HCP rule)
  and emits `ros-openshift-nodepool-*` snapshots (hourly windows, zero-zero
  pools land verbatim — never pre-filtered, never fabricated); backend
  claims, strictly parses (skip-with-counters), and idempotently stores them
  (`hosted_nodepool_rollups`, 90d sweep) under the never-fails contract.
  No rule yet (Child B interprets scaled-to-0); no UI.

- **Master-role node flag ([#671](https://github.com/pgarciaq/ros-ocp-backend/issues/671),
  Track-M child of [#668](https://github.com/pgarciaq/ros-ocp-backend/issues/668)):**
  `node_role` flows collector→digest→recs→API (new CSV column, digest + recs
  columns, list/detail/CSV responses). Master-role rows (`master` or
  `control-plane` labels) on 3+ master clusters carry notification **85**
  (`NODE_CP_SCOPE`, INFO): CPMS rolling update only, never below install
  minimums, quorum protected. Quorum-count gate excludes single-master (SNO)
  structurally; old CSVs without roles read unknown. No catalog, no UI.

- **Infra-scope node flag ([#670](https://github.com/pgarciaq/ros-ocp-backend/issues/670),
  Track-I child of [#668](https://github.com/pgarciaq/ros-ocp-backend/issues/668)):**
  Node rows on infra machinesets (`-infra-` infix / `-infra` suffix) carry
  notification **84** (`NODE_INFRA_SCOPE`, INFO): same sizing math, plus
  guardrail framing (MachineSet-template change, N+1, drain order;
  smaller instances, never fewer subscriptions). Narrow-side matching;
  worker/master rows byte-identical. No catalog, no endpoint, no migration
  of existing data (one additive migration row).

- **W3 idle-leg redefinition ([#664](https://github.com/pgarciaq/ros-ocp-backend/issues/664),
  amends [#391](https://github.com/pgarciaq/ros-ocp-backend/issues/391), ADR-0339):**
  The #658 API-count idle leg never fires on real clusters (measured
  0.9–3.6M background requests/day vs T=100 — see #662): idle is now
  zero active non-system workloads every day for 14d, active meaning
  daily CPU at or above `z_idle_cpu_floor_mc` (new three-tier setting,
  default 10m, discouraged to tune — raising it manufactures zombies).
  Platform exclusion is compiled narrow-side (`kube-`/`openshift-` +
  evidence-grounded addons; koku cost-groups sync deferred to #665).
  API evidence rides signals as labeled no-gate context; `z_idle_req_per_day`
  deprecated (accepted, unread). Supersedes the #658 leg; no migration, no UI.

- **W3 zombie advisories ([#658](https://github.com/pgarciaq/ros-ocp-backend/issues/658),
  child of [#391](https://github.com/pgarciaq/ros-ocp-backend/issues/391)):**
  Unused-HostedCluster detection over a trailing 14-day window (const):
  MAX daily hosted requests below `z_idle_req_per_day` (new three-tier
  setting on `/settings/hcp-correlation`, default 100/day conservative and
  uncalibrated — recalibration tracked in #662) plus still-on proof (fresh
  association snapshot + CP-namespace CPU above floor) fires
  `review_unused_hosted_cluster` advisories (high confidence dual-evidence,
  medium without digest proof; unknown anywhere is silence). Missing window
  days read as unknown, subsuming the brand-new-cluster grace period. No
  migration, no UI, no operator changes; never recommends `pausedUntil`.

- **API tax webhook rollup store + tune_noisy_webhook advisories ([#393](https://github.com/pgarciaq/ros-ocp-backend/issues/393),
  thin W5):** New `apitax` payload type (`ros-openshift-apitax-*.csv`) persists
  bounded per-cluster admission-webhook rollups (`hosted_api_tax_rollups`:
  webhook × `le`, cumulative bucket counts, total/rejected counts, hourly
  idempotent upserts). The correlator derives per-webhook p99 from bucket
  deltas and rejected rate from totals deltas (reset-aware), firing
  `tune_noisy_webhook` advisories (verdict-distinguished, empty HC attribution
  for shared-plane evidence) when p99 ≥ 2.0s or rejected rate ≥ 5%. API tax
  ingest never permanently fails (skip-with-counters, always Done) so a
  poisoned file cannot gate container recommendations. Table swept with
  history (90d). No routes, no UI, no migration of existing data.

- **HCP grouped savings ([#639](https://github.com/pgarciaq/ros-ocp-backend/issues/639)):**
  `group_by[hosted_cluster_id]` rows now carry `estimated_savings`
  (MoneyAmount in display currency): per-HC `SUM(estimated_savings_cents)`
  over pinned short/cost rows through the fleet currency pipeline
  (stored-currency fallback, never silently mixed). Meta carries the display
  currency.

- **SLO rollup store ([#644](https://github.com/pgarciaq/ros-ocp-backend/issues/644),
  implements [#624](https://github.com/pgarciaq/ros-ocp-backend/issues/624)):**
  New default-on `slo` plugin persists bounded per-hosted-cluster histogram
  bucket rollups (`hosted_api_bucket_rollups`: `mutating`/`read`/`other` × `le`,
  cumulative counts, hourly idempotent upserts) plus backend-derived worker
  pressure (`hosted_worker_pressure`: node codes 12/74 + freshness gate, no
  operator CSV). New `slo` payload type (`ros-openshift-slo-*.csv`); SLO ingest
  never permanently fails (skip-with-counters, always Done) so a poisoned file
  cannot gate container recommendations. Both tables swept with history
  (`ROS_HISTORY_RETENTION_DAYS`, 90d). No routes, no terms, no API change.

- **HCP ingest plugin scaffold ([#630](https://github.com/pgarciaq/ros-ocp-backend/issues/630)):**
  New default-on `hcp` plugin observes container CSV ingestion for HyperShift
  control-plane namespaces (counts + workload-inventory tripwire only; writes
  nothing, registers no routes). Adds `rosocp_hcp_namespace_rows_total` and
  `rosocp_hcp_pin_miss_total` counters, a `hcp` capabilities entry with
  configurable short/medium/long terms (same 1/7/15 defaults as other
  fast-moving plugins), and honors `ROS_DISABLED_PLUGINS=hcp` plus Kruize
  mutual exclusivity. No recommendation math, API surface, or schema change.

- **W1.2 association persistence ([#632](https://github.com/pgarciaq/ros-ocp-backend/issues/632),
  implements [#621](https://github.com/pgarciaq/ros-ocp-backend/issues/621)):**
  New `manifest_hcp_snapshots` table stores the report-scoped
  namespace-to-HostedCluster mapping by manifest identity, plus a nullable
  `hosted_cluster_id` on `recommendation_sets` (container-first) with a
  partial index. A post-write marking pass attaches resolved IDs and clears
  lapsed ones (refresh-clear, never retroactive relabel); new
  `rosocp_hcp_association_total{associated|cleared}` counter. Absent,
  incomplete, conflicting, or pre-migration state degrades to unassociated
  rows with guardrails on. No API surface change (filtering lands in #626).

- **History hosted distinction ([#634](https://github.com/pgarciaq/ros-ocp-backend/issues/634),
  implements [#623](https://github.com/pgarciaq/ros-ocp-backend/issues/623)):**
  `hosted_cluster_id TEXT NOT NULL DEFAULT ''` on recommendation_history with
  extended PK + ON CONFLICT (sentinel: '' means unassociated, mapped back to
  null and never leaked). The history writer freezes the window association
  per row (per-cluster grouping); history reads expose the frozen ID.
  Recreated HCs coexist instead of overwriting; no backfill without proof.

- **HCP recommendations surface ([#638](https://github.com/pgarciaq/ros-ocp-backend/issues/638),
  implements [#626](https://github.com/pgarciaq/ros-ocp-backend/issues/626)):**
  New `GET /recommendations/openshift/hcp` (+ detail) serving HCP-namespaced
  container rows with frozen `hosted_cluster_id` / `incomplete` fields,
  `filter[hosted_cluster_id]`, count-only `group_by[hosted_cluster_id]`
  (per-HC savings in #639), history WHERE, and CSV columns. RBAC scoping runs
  before hosted filtering; off-scope detail IDs 404.

- **Thin correlator ([#646](https://github.com/pgarciaq/ros-ocp-backend/issues/646),
  implements [#625](https://github.com/pgarciaq/ros-ocp-backend/issues/625)):**
  Hourly housekeeper job (`housekeeper --correlate`) evaluating hosted p99 vs
  max(0.30s, 3x 7-day median), HCP-namespace CPU vs 80% (daily grain; intraday
  deferred to #648), and hosted node pressure codes 12/74. High-confidence
  H && C && !N writes an advisory row (`hcp_correlation_advisories`, 24h
  expiry, self-sweeping); everything else is silence. Advisory-only: no
  existing recommendations are modified.

- **HCP correlation settings ([#645](https://github.com/pgarciaq/ros-ocp-backend/issues/645),
  implements [#628](https://github.com/pgarciaq/ros-ocp-backend/issues/628)):**
  `GET/PUT/DELETE /settings/hcp-correlation` with three-tier precedence
  (`ROS_HCP_*` admin locks, tenant overrides, compiled defaults) and
  `ROS_SETTINGS_LOCKED_HCP` global opt-out. PUT replaces the whole domain
  with range + cross-field validation; values take effect on the next hourly
  run (documented delay, no async recalc).

- **Server guardrail routing source upgrade ([#631](https://github.com/pgarciaq/ros-ocp-backend/issues/631),
  reopens [#590](https://github.com/pgarciaq/ros-ocp-backend/issues/590) with trigger met):**
  HCP namespace routing now unions snapshot evidence with the clusters-row
  list (either source protects; pre-migration keeps row-list behavior).
  Association still demands strict proof; only routing is unioned.

- **Security: settings-only roles no longer inherit unrestricted OpenShift data access ([#753](https://github.com/pgarciaq/ros-ocp-backend/issues/753)):**
  data-side RBAC helpers treated an absent OpenShift grant as
  unrestricted, so a role holding only `cost-management:settings:read`
  or `:write` could read all infrastructure telemetry and
  recommendations. Authorization now mirrors Koku's permission lattice
  (resources start empty; inheritance only from an affirmative parent):
  eligibility requires an affirmative non-empty `openshift.*` grant or a
  wildcard — absent AND explicitly-empty grants deny with 200+empty.
  Applied across all data helpers plus three routes that had bypassed
  them entirely (snapshot cost-by-type, snapshot age-distribution,
  cluster instance-types). Settings routes remain fully usable by
  settings-only roles; no-access responses are unchanged (200 + empty).

- **Cluster filter by alias on nodes, storage, snapshots, quota and cluster-quota ([#790](https://github.com/pgarciaq/ros-ocp-backend/issues/790)):**
  `filter[cluster]=<alias>` (the form the UI cluster filter sends)
  returned 503 on those five endpoints — they bound the raw value against
  a uuid column. Alias values now resolve through an org-scoped
  case-insensitive substring lookup on the cluster alias, matching the
  container endpoints and Koku; UUID filters are unchanged, and an
  unknown alias returns an empty result (200) rather than an error.
  Savings currency also resolves correctly for alias filters now —
  previously the raw alias silently fell back to USD for non-USD
  organizations.

- **Security: fleet heatmap cache no longer serves nodes outside the caller RBAC scope ([#754](https://github.com/pgarciaq/ros-ocp-backend/issues/754)):**  the cache key carried only the cluster dimension, so a
  wildcard-cluster role with a narrow `openshift.node` grant shared the
  `org:all` entry with an unrestricted role — cache hits bypassed the
  node filter (secret nodes served to restricted users; restricted
  users could poison the entry with a partial view). The cache now
  holds the org-level node pool; node RBAC scope, maxNodes truncation
  and counts are applied per request, cold and warm. The pool ordering
  also gained a `cluster_uuid` tie-breaker so cap truncation is
  deterministic across clusters sharing machineset and node names.

- **Security: resource readers ignore explicit cluster RBAC restrictions ([#752](https://github.com/pgarciaq/ros-ocp-backend/issues/752)):**
  the PVC, quota, cluster-quota, HCP advisories and workload-types readers
  used org scoping only, so a cluster-A-only role could enumerate cluster
  B's storage and quota groups, advisories and workload types, read a
  known B container's OOM timeline, and a client cluster filter
  substituted for authorization. Every reader now resolves its
  server-owned allowed clusters and appends an `ANY()` scope clause to
  count/list/group/CSV queries (an empty set — settings-only or
  explicitly-empty grants — denies). Resolved-ID detail and trend paths
  (OOM timeline, PVC/quota/CRQ detail, quota trend) return 404
  indistinguishable from unknown IDs (Koku's RBAC-filtered-queryset
  convention), and quota-ID resolution itself is cluster-scoped, closing
  a timing oracle. The data-derived tag-key catalog is cluster-scoped
  too: a scoped empty response can no longer reveal tag keys that exist
  elsewhere in the org.

- **HCP advisory visibility: HC grant OR management grant ([#791](https://github.com/pgarciaq/ros-ocp-backend/issues/791)):**
  a user granted a hosted cluster now sees that HC's advisories; a user
  granted the management cluster sees the management cluster's advisories
  and all its HCs'. Shared-plane advisories (no HC association) remain
  management-gated.

- **VM multi-file payload digest merging ([#707](https://github.com/pgarciaq/ros-ocp-backend/issues/707)):**
  VM CSV files within one payload are now digested in a single pass — a day
  split across files (row-limit splits, multi-part payloads) merges instead
  of keeping only the last file's rows. Previously each file was digested
  independently with a full-replacement upsert: same-day rows from earlier
  files were lost, and a partial last file could fall below the 20-sample
  guest-agent percentile minimum, silently degrading VM recommendations to
  the usage branch. Cross-payload semantics are unchanged (a re-sent
  monthly accumulator still replaces). The ≥20 agent-sample percentile
  minimum is now a shared constant between the processor and the robne
  in-memory digest builder.

### Performance

- **Decay evaluation prepared once per row walk ([#618](https://github.com/pgarciaq/ros-ocp-backend/issues/618)):**
  The closure and descriptor percentile walks, node classification, and PVC
  weighted least-squares slope now prepare decay state once per invocation that
  reaches weighting; table-backed weights resolve the immutable half-life table
  once instead of once per digest row. On Go 1.26.8 / Intel Core Ultra
  7 165H, 10-sample 30-row/day benchmarks improved by 62% for fused container
  recommendations (3.779 µs → 1.437 µs), 60% for node classification
  (3.860 µs → 1.534 µs), and 74% for PVC slope (1.392 µs → 0.357 µs;
  `benchstat p=0.000` for each). Allocations are unchanged across all three
  paths. Exact-bit tests preserve decay weights and edge behavior; no API,
  schema, or recommendation-math change.

- **Container percentile walk selects columns by descriptor, not closure
  ([#602](https://github.com/pgarciaq/ros-ocp-backend/issues/602)):**
  The fused container recommendation path is **~2.2× faster** (4.50 µs → 2.08 µs
  on a 30-row window; 12 interleaved runs, p=0.000) with the **same allocation
  count and bytes as before** (2 allocs, 160 B). Recommendation output and every
  `expl_*` field are byte-for-byte unchanged across 1296 configurations.
  - The extractor signature `func(DigestRow) int64` passed a 312-byte
    `DigestRow` **by value**, so every column of every row copied the whole
    struct (~94 KB per 30-row, 10-column call) and ~34% of the hot path was spent
    in selector closures. A `types.Column` descriptor reads fields in place.
  - Also single-sources the post-percentile math (adaptive margin → OOM bump →
    floor → limit) across `RecommendCPU`, `RecommendMemory` and the fused
    `RecommendCPUAndMemory`, and fixes the fused memory path silently weighting
    memory columns by the CPU config's clock and half-life.
  - The container allocation budget is now pinned by tests
    (`testing.AllocsPerRun`), so a reintroduced extractor closure fails CI rather
    than waiting to be noticed in a profile diff.
  - No API, schema, migration, `expl_*` or compat-bridge signature change. See
    [ADR-0338](https://github.com/pgarciaq/ros-ocp-backend/blob/main/docs/adr/0338-column-descriptors-over-extractor-closures.md).

### Fixed

- **HCP list rows carry all term/engine variants ([#651](https://github.com/pgarciaq/ros-ocp-backend/issues/651)):**
  the dedicated surface now does the classic batched sibling fan-out, so
  term/engine projection is display-side (accepted and tolerated, effect in
  rendering) and CSV exports all variants — previously list rows carried
  short/cost only and CSV exports were silently empty. Grouped rollups stay
  pinned to short/cost; detail already synthesized. No API, schema, or
  recommendation-math change.

- **Unhandled manifest file types no longer stall manifests ([#650](https://github.com/pgarciaq/ros-ocp-backend/issues/650)):**
  `ros-openshift-vm-pvc-*` files route through the VM ingest case (the plugin
  claim and header sniff were already wired; only the switch routing missed
  them), files of a disabled plugin's types are skipped to Done with a warning,
  and a `default` warn+Done guard means no recognized-but-unhandled type can
  silently stall a manifest again. Previously either shape left the file
  `pending` forever (neither Done nor Failed, invisible to retry/DLQ triage)
  and gated the whole manifest's recommendations. No API, schema, or
  recommendation-math change.

### Added

- **Startup plugin dependency validation ([#588](https://github.com/pgarciaq/ros-ocp-backend/issues/588)):**
  `ROS_ENABLED_PLUGINS` allowlists with `gpu`, `quota`, or `node` but
  without `container` now refuse to start, naming the missing plugin
  (previously such deployments ran degraded silently). Declare further
  requirements via the `DependencyDeclarer` trait; nothing is ever
  auto-enabled.

- **Processor persists manifest topology facts ([#580](https://github.com/pgarciaq/ros-ocp-backend/issues/580)):**
  `KafkaMsg.metadata.topology` (populated when masu enriches the message
  per the companion koku-side request) is classified and persisted to
  `clusters.cluster_topology`, best-effort — absent facts degrade to
  unknown and never fail the run. Unenriched messages behave exactly as
  before. No API change.

- **Generation respects plugin enablement for pvc, node, snapshot ([#591](https://github.com/pgarciaq/ros-ocp-backend/issues/591)):**
  Processor generation (`runStorageRecommendations`, `runNodeRecommendations`,
  `runSnapshotRecommendations`) and threshold recalculation
  (`defaultRecalculateCluster`) skip disabled plugins, mirroring the
  existing gpu/quota/vm gates. Previously recs were computed and persisted
  for disabled plugins (serving already 404'd). No API change.

- **Management control-plane guardrail floors ([#584](https://github.com/pgarciaq/ros-ocp-backend/issues/584) W1.1):**
  Container groups in known HCP namespaces take the controlplane floor
  profile — `max(100m CPU / 128MiB absolute, 70% of window-median current
  request)` on cost and perf engines alike — and receive no replica
  recommendations (operators own CP topology). All other groups keep the
  generic profile and no rows leave the pipeline. CLI wired from payload
  manifest (Path 1); server path tracked in #590. Internal routing only:
  no API change, no `recommendation_type` value yet.

- **Processor persists the HCP namespace list for guardrail routing ([#590](https://github.com/pgarciaq/ros-ocp-backend/issues/590) W1.1 server path):**
  `KafkaMsg.metadata.topology.hostedControlPlaneNamespaces` (populated when
  masu enriches the message) is persisted to `clusters.hcp_namespaces`
  alongside the #580 classification, and deferred recommendation runs
  (processor + threshold recalc) read the list back from the database rather
  than the message, so the #584 controlplane floors apply to management-plane
  namespaces without re-reading the ingest message. Best-effort with
  warn-and-continue: absent, empty, or unreadable lists leave guardrail
  routing off and never fail the run. Migration `000198` backfills existing
  rows to an empty list. Internal routing only: no API change.

### Changed

- **Public Business Hours persist/history/read-time contract ([#527](https://github.com/pgarciaq/ros-ocp-backend/issues/527)):**
  Feature and plugin pages document dual **usage digest** streams, all-hours
  persisted recommendations, GET-time detail nests, History as all-hours
  snapshots, and Peak hours UI as current BH usage plus today's nest. Storage
  ~2× is digest rows. Plugin Scope no longer says container+namespace list+detail.
  Out of scope includes PVC, ResourceQuota, ClusterResourceQuota, and
  VolumeSnapshot. No API change.

- **Namespace rec persist is all-hours only ([#516](https://github.com/pgarciaq/ros-ocp-backend/issues/516) Path A):**
  Ingest and threshold recalc no longer persist business-hours namespace
  recommendation or history rows. Migration `000193` deletes leftover BH rec
  rows, drops `schedule_type` from `namespace_recommendation_sets` and
  `historical_namespace_recommendation_sets`, and rebuilds uniques without it.
  Digest `schedule_type` is unchanged. Detail still nests BH from
  `daily_namespace_digests`. List, fleet savings, and History stay all-hours.
  Namespace history JSON no longer includes `schedule_type`. Writes of BH recs
  are rejected so they cannot overwrite all-hours rows.

- **`clusters.org_id` NOT NULL + directory lookups ([#445](https://github.com/pgarciaq/ros-ocp-backend/issues/445) slice B):**
  Migration `000192` re-backfills then `SET NOT NULL` on `clusters.org_id`
  (leftover NULLs fail; no DELETE). Org→cluster directory queries
  (`clustercache`, `ListClustersForOrg`, BH settings, last-reported,
  ingest-hook UPDATEs) filter `c.org_id` with no `rh_accounts` join.
  Fleet savings/heatmap alias joins add `c.org_id = $1`. Unique and
  `tenant_id` are unchanged. No API shape change.

- **`clusters.org_id` ([#445](https://github.com/pgarciaq/ros-ocp-backend/issues/445) slice A):**
  Migration `000191` adds nullable `org_id` on `clusters`, backfills from
  `rh_accounts`, and adds `idx_clusters_org_id_uuid (org_id, cluster_uuid)`.
  Kafka `CreateCluster` and CLI `EnsureAccountCluster` dual-write `org_id`
  (empty org_id fails; `OnConflict` assigns `org_id`). A fill-from-tenant
  trigger keeps omitted `org_id` consistent with `tenant_id`. Directory
  lookups still join `rh_accounts` until slice B. Unique and `tenant_id` are
  unchanged. No API shape change.

- **Drop cluster-only GPU digest index ([#512](https://github.com/pgarciaq/ros-ocp-backend/issues/512) PR-5):**
  Migration `000190` drops `idx_gpu_container_digests_cluster_sched_start`
  (`cluster_uuid, schedule_type, interval_start`). GPU reads filter `org_id`
  (PR-4) and use `idx_gpu_container_digests_org_cluster_sched_start`. Keeps
  `migrations/000186_*.sql` and the 000061 / 000080 GPU indexes. Large DBs:
  `DROP INDEX CONCURRENTLY` first (`migrations/README.md`). No API change.

- **Drop unused pre-000187 GPU digest interval indexes ([#526](https://github.com/pgarciaq/ros-ocp-backend/issues/526)):**
  Migration `000195` drops `idx_ros_gpu_digest_cluster_interval` (000061) and
  `idx_gpu_digest_cluster_interval_node` (000080). EXPLAIN gate recorded on the
  issue: zero scans on both across a full ingest/API/rec workload; tenant-scoped
  reads use `idx_gpu_container_digests_org_cluster_sched_start` (000187) and the
  natural key. Keeps `migrations/000061_*.sql` and `migrations/000080_*.sql`.
  Large DBs: `DROP INDEX CONCURRENTLY` first (`migrations/README.md`). No API change.

- **GPU digest reads filter `org_id` ([#512](https://github.com/pgarciaq/ros-ocp-backend/issues/512) PR-4):**
  GPU SELECTs (`QueryGPURecommendations`, MIG/timeslicing helpers, librobne
  `ReadGPUContainerDigests` / `MaxAnyDigestDate`) and housekeeper source-destroy
  delete `gpu_container_digests` by `org_id` and `cluster_uuid`. librobne GPU
  digest reads now require `org_id`. BH prune already filtered `org_id` (PR-1).
  Keeps `idx_gpu_container_digests_cluster_sched_start` (000186) until PR-5.
  No REST API shape change.

- **GPU digest unique includes `org_id` ([#512](https://github.com/pgarciaq/ros-ocp-backend/issues/512) PR-3):**
  Migration `000189` rebuilds `gpu_container_digests_natural_key` to
  `(org_id, cluster_uuid, namespace, workload, container_name, gpu_model_name,
  interval_start, schedule_type)`. Processor, CLI `pgdigest`, and
  `SeedGPUDigest` `ON CONFLICT` match. Two tenants can store GPU days for the
  same `cluster_uuid`. GPU SELECTs and housekeeper stay cluster-scoped until
  PR-4 — ship in the same release. Keeps the 000186 GPU index. Large DBs:
  `DROP`/`CREATE UNIQUE INDEX CONCURRENTLY` first (`migrations/README.md`).
  No API change.

- **GPU digest `org_id` NOT NULL ([#512](https://github.com/pgarciaq/ros-ocp-backend/issues/512) PR-2):**
  Migration `000188` re-runs the 000187 backfill, then `SET NOT NULL` on
  `gpu_container_digests.org_id` (CHECK NOT VALID → VALIDATE → SET NOT NULL).
  Leftover NULLs (orphans with no `clusters` match) fail the migration; no
  DELETE. `SeedGPUDigest` requires `OrgID`. Unique key and GPU read predicates
  remain later PRs. No API change.

- **GPU digest `org_id` ([#512](https://github.com/pgarciaq/ros-ocp-backend/issues/512) PR-1):**
  Migration `000187` adds nullable `org_id` on `gpu_container_digests`, backfills
  from `clusters`/`rh_accounts`, and adds
  `idx_gpu_container_digests_org_cluster_sched_start`
  `(org_id, cluster_uuid, schedule_type, interval_start)`. Processor and CLI
  `pgdigest` GPU writers stamp `org_id` (empty org_id fails). Org/cluster/namespace
  BH prune filters `org_id` directly (no `rh_accounts` join). Unique key and
  `NOT NULL` are later PRs on this issue. Keeps the 000186 GPU index. Large DBs:
  `CREATE INDEX CONCURRENTLY` first (`migrations/README.md`). No API change.

- **Fleet heatmap unused `rh_accounts` join ([#445](https://github.com/pgarciaq/ros-ocp-backend/issues/445) heatmap slice):**
  `GetFleetHeatmap` keeps `LEFT JOIN clusters` for `cluster_alias` and no
  longer nests `rh_accounts`. Org scoping stays on `node_recommendations.org_id`.
  Directory `clusters`→`rh_accounts` lookups and `clusters.org_id` denormalize
  remain on this issue. No API shape change.

- **Fleet savings unused `rh_accounts` join ([#445](https://github.com/pgarciaq/ros-ocp-backend/issues/445) SAVINGS-JOIN slice):**
  `queryFleetSavingsByCluster` keeps `LEFT JOIN clusters` for `cluster_alias`
  and no longer joins `rh_accounts`. Org scoping stays on recommendation
  `org_id`. Directory `clusters`→`rh_accounts` lookups and `clusters.org_id`
  denormalize remain on this issue. No API shape change.

- **Node digest slice capacity hints ([#520](https://github.com/pgarciaq/ros-ocp-backend/issues/520)):**
  `classifyNode` pre-sizes `cpuMeans` / `imbalances` to `len(days)`.
  `ReadNodeDigestsWithSchedule` and processor `QueryNodeDigests` share
  `node.DefaultDigestCapacity` (512). No API shape change.

- **Node/VM detail BH digest reuse ([#517](https://github.com/pgarciaq/ros-ocp-backend/issues/517)):**
  Node detail collapses `MAX(bucket_date)` + range into one SQL and, with
  Visual Insights, shares that BH fetch for `daily_digests_business_hours`
  (sliced to the chart window). VM detail fetches BH digests once at the
  wider enrich lookback and slices to the term chart window. Chart date
  semantics are unchanged. No API shape change.

- **BH cluster digest indexes ([#514](https://github.com/pgarciaq/ros-ocp-backend/issues/514), [#515](https://github.com/pgarciaq/ros-ocp-backend/issues/515)):**
  Migration `000186` adds `idx_daily_node_digests_cluster_sched_date`
  `(org_id, cluster_uuid, schedule_type, bucket_date, node)` and
  `idx_gpu_container_digests_cluster_sched_start`
  `(cluster_uuid, schedule_type, interval_start)` for cluster-wide
  all_hours / business_hours digest reads. No query rewrites. Does not
  drop existing GPU indexes. Large DBs: `CREATE INDEX CONCURRENTLY` first
  (`migrations/README.md`). No API change.

- **Overnight business-hours wall clock / DST ([#507](https://github.com/pgarciaq/ros-ocp-backend/issues/507)):**
  Settings PUT overnight warning, OpenAPI `start_time`/`end_time`, and BH docs
  state the window is local wall clock (not elapsed duration); DST may skip or
  repeat an hour. Classification is unchanged. `librobne/bhschedule` tests pin
  America/New_York and Europe/Madrid overnight DST. No API shape change.

- **Operator ROS container CSV fixture ([#465](https://github.com/pgarciaq/ros-ocp-backend/issues/465)):**
  `librobne/csv` `OperatorRosContainerCSVHeader` now includes
  `node_allocatable_gpu_count` and `gpu_uuid`, matching
  `rosContainerRow.csvHeader()`. Parser already accepted both as optional.
  NISE header parity is in `project-koku/nise`. No API change.

- **Container ingest parse onto `librobne/csv` ([#475](https://github.com/pgarciaq/ros-ocp-backend/issues/475)):**
  Processor container ROS streaming uses `librobne/csv.ForEachRow` (one parse
  loop with CLI `ParseRows`). Ingest still groups, BH-weights, GPU/node
  accumulates, and incremental-flushes — it does not load the full CSV into a
  `[]Row`. `MetricRow` is an alias of `csv.Row`. Snapshot /
  cluster-quota parsers stay in `internal/ingestion`. No API change.

- **Namespace ingest parse onto `librobne/csv` ([#501](https://github.com/pgarciaq/ros-ocp-backend/issues/501), namespace cut):**
  Processor namespace ROS streaming uses `librobne/csv.ForEachNamespace` (one
  parse loop with CLI `ParseNamespaceRows`). `NamespaceMetricRow` is an alias
  of `csv.NamespaceRow`. Ingest still validates, groups, BH-weights, quota
  accumulates, and incremental-flushes. `csv.NamespaceRow` now includes
  throttle / min / RSS-max and hard-quota copied from `*_sum`. No API change.

- **PVC ingest parse onto `librobne/csv` ([#501](https://github.com/pgarciaq/ros-ocp-backend/issues/501), PVC cut):**
  Processor storage CSV streaming uses `librobne/csv.ForEachPVC` (one parse
  loop with CLI `ParsePVCRows`). `PVCRow` is an alias of `csv.PVCRow`.
  `ProcessStorageCSV` accumulates daily digests without a `[]PVCRow` of every
  hourly line. Empty-file and empty `interval_end` follow librobne (empty file
  is zero rows, not header EOF; empty end defaults to 3600s). No API change.

- **VM usage ingest parse onto `librobne/csv` ([#501](https://github.com/pgarciaq/ros-ocp-backend/issues/501), VM usage cut):**
  Processor VM usage streaming uses `librobne/csv.ForEachVM` (one parse loop
  with CLI `ParseVMRows`). `VMRow` is an alias of `csv.VMRow`. `ProcessVMCSV`
  accumulates daily, business-hours, and hourly digests in one pass without a
  `[]VMRow` of every 15-minute sample. No API change.

- **VM sidecar ingest parse onto `librobne/csv` ([#501](https://github.com/pgarciaq/ros-ocp-backend/issues/501), VM-PVC / VM-GPU cut):**
  Processor VM-PVC and VM-GPU device streaming uses `librobne/csv.ForEachVMPVC`
  / `ForEachVMGPU` (one parse loop with CLI `ParseVMPVCRows` / `ParseVMGPURows`).
  `VMPVCRow` is an alias of `csv.VMPVCRow`; `VMGPUDeviceRow` is an alias of
  `csv.VMGPURow`. Ingest streams into merge accumulators (GPU all-hours +
  business-hours in one pass) without a full-slice copy. Snapshot and
  cluster-quota ingest parsers stay duplicated. No API change.

- **Snapshot ingest parse onto `librobne/csv` ([#501](https://github.com/pgarciaq/ros-ocp-backend/issues/501), snapshot cut):**
  Processor snapshot inventory streaming uses `librobne/csv.ForEachSnapshot`
  (one parse loop with CLI `ParseSnapshotRows`). `SnapshotRow` is an alias of
  `csv.SnapshotRow`. `ProcessSnapshotCSV` inserts one row per callback
  (ADR-0230 append-only) without a `[]SnapshotRow` of the whole file and
  without CLI `LatestSnapshotInventory` collapse. Cluster-quota ingest parse
  stays duplicated. No API change.

- **Cluster-quota ingest parse onto `librobne/csv` ([#501](https://github.com/pgarciaq/ros-ocp-backend/issues/501), cluster-quota cut):**
  Processor ClusterResourceQuota streaming uses `librobne/csv.ForEachClusterQuota`
  (one parse loop with CLI `ParseClusterQuotaRows`). `ClusterQuotaMetricRow` is
  an alias of `csv.ClusterQuotaRow`. `ProcessClusterQuotaCSV` groups max
  hard/used per day in the callback and upserts with GREATEST — not CLI
  `DailyClusterQuotaDigests` / `LatestClusterQuotaSnapshots`. Completes #501
  ingest parser dedup. No API change.

- **Container digest BH SELECT onto `pgdigest` ([#476](https://github.com/pgarciaq/ros-ocp-backend/issues/476)):**
  Processor `QueryContainerDigests*` streams `pgdigest.ForEachSchedule*` (same
  `unnest` / `ANY` predicates, including `cpu_usage_cv_bp`) and only groups
  maps. Timeout, row cap, and Prometheus stay on `loadDigestRows`, not the
  page path. Namespace digest queries are unchanged. No API change.

- **Tenant-scoped `clusters` alias joins on machinesets + GPU MIG list ([#525](https://github.com/pgarciaq/ros-ocp-backend/issues/525)):**
  The alias-only `LEFT JOIN clusters` in the machineset list and the GPU MIG
  list now predicates `c.org_id`, matching fleet savings and heatmap (#445
  slice B). A cluster UUID registered under two tenants (e.g. a cloned
  cluster) can no longer attach another tenant's `cluster_alias` — previously
  the join also fanned out (duplicating MIG rows, doubling machineset SUM
  aggregates). Org scoping stays on the recommendation tables. No API change.

- **Tenant-scoped `clusters` alias joins on container/namespace/history lists ([#552](https://github.com/pgarciaq/ros-ocp-backend/issues/552)):**
  The remaining alias-only `JOIN clusters` in container list/detail/count,
  namespace list/detail/fallback, namespace keys, and history queries now
  predicate `c.org_id`, completing #525 for GORM paths. Same colliding-UUID
  protection (own alias, no fan-out duplication). Inner joins preserved. No
  API change.

- **Reship batch failure metric ([#534](https://github.com/pgarciaq/ros-ocp-backend/issues/534)):**
  Per-cluster masu reship trigger failures now increment
  `rosocp_reship_errors_total` and log org/cluster with the error (previously
  invisible). Log-only by design: retry policy stays in
  `Service.TriggerReship` (trailing reship + MaxRetries). No API change.

- **Malformed-JSON observability on keep-going paths ([#538](https://github.com/pgarciaq/ros-ocp-backend/issues/538)):**
  Snapshot CSV labels and VM notification merges now report malformed JSON via
  `rosocp_malformed_json_total{site}` (sites: `snapshot_labels`,
  `vm_gpu_notifications`, `vm_placement_notifications`; no tenant labels per
  ADR-0243) instead of silently coercing. Keep-going behavior preserved, with
  one tightening: type-mismatch inputs (e.g. `{"a":"1","b":2}`) now decode to
  deterministic empty instead of keeping partial entries. No API change.

- **Quality endpoints off GORM reflection ([#523](https://github.com/pgarciaq/ros-ocp-backend/issues/523)):**
  Container, PVC, VM, GPU MIG, and snapshot quality lists now scan rows
  positionally instead of GORM reflection; query building (filters, RBAC,
  order) is unchanged and OFFSET pagination is kept. The `clusters` alias
  joins are now tenant-scoped (`c.org_id`) in all five. No API change.

### Deprecated

- **Legacy container/namespace alias routes in OpenAPI ([#572](https://github.com/pgarciaq/ros-ocp-backend/issues/572)):**
  `openapi.json` now documents the legacy aliases (`GET
  .../openshift/container[/:recommendation-id]`, `GET
  .../openshift/namespace/recommendations`) as deprecated; prefer the canonical
  paths. New reverse contract test `TestOpenAPI_AllRoutesHaveSpecPaths` locks
  spec↔route parity in both directions. No API change.

### Fixed

- **Stale HCP namespace lists defer to fresher rows ([#613](https://github.com/pgarciaq/ros-ocp-backend/issues/613)):**
  When several `clusters` rows share org+uuid, a non-empty
  `hcp_namespaces` older than the digest lookback window no longer shadows
  a fresher row — fresh non-empty rows still win outright, so facts-less
  messages can't flap known state off. Internal routing only: no API change.

- **First-cycle HCP guardrail floors for new clusters ([#612](https://github.com/pgarciaq/ros-ocp-backend/issues/612)):**
  The processor bootstraps the `clusters` row (idempotent, same keys
  source-sync uses) when an enriched manifest arrives before source-sync
  has run, so topology classification and the HCP namespace list persist
  from the first cycle instead of silently no-op'ing — deferred
  recommendations take the #584 controlplane floors immediately.
  Facts-less messages create nothing. Internal routing only: no API change.

- **Compat list collapses to one row per container with content ([#607](https://github.com/pgarciaq/ros-ocp-backend/issues/607)):**
  The compat `/container` list pages over short/cost representative rows
  and synthesizes the full 3-term × 2-engine blob per container (was 6
  hollow rows per container). Counts are distinct containers; pagination
  is stable across pages; CSV expands per term × engine as before.
  Containers lacking a representative row are skipped and counted on
  `rosocp_compat_collapse_skipped_containers_total` (not expected in
  practice — the pipeline emits all six rows). No API shape change.

- **Compat detail synthesizes content on native rows ([#599](https://github.com/pgarciaq/ros-ocp-backend/issues/599) Phase 3a):**
  Compat container detail (`/container/:id` and the native-fallback path)
  builds the legacy-shaped blob from sibling typed rows when no stored
  blob exists — short/cost row identity, all terms × engines, engine
  notifications, reader-exact variation. Stored blobs still win. No API
  shape change.

- **Compat namespace list/detail synthesize content on native rows ([#599](https://github.com/pgarciaq/ros-ocp-backend/issues/599) Phase 5):**
  The compat `/namespace` list pages over short/cost representative rows
  (distinct namespace counts, stable across pages) and detail serves the
  legacy-shaped blob synthesized from sibling typed rows when no stored
  blob exists. Public id is the native `namespace_id` (legacy rows keep
  their primary key); all terms × engines, engine notifications, and
  reader-exact variation are present. Stored blobs still win; only a fetch
  error 404s — an empty blob is content, not "not found". The stale
  `JOIN workloads` linkage surfaced zero native rows (the Kruize-mode
  compat list was serving 0 namespaces); the clusters join resolves
  display, filters, sorts, and RBAC scoping identically. Namespaces
  lacking a representative short/cost row are skipped and counted on
  `rosocp_compat_collapse_skipped_containers_total` (entity label now also
  covers namespaces), as containers already were. Namespace CSV stays 406;
  native (WithFallback) paths are untouched. No API shape change vs the
  legacy contract.

- **Compat namespace list tiebreak matches native ordering ([#608](https://github.com/pgarciaq/ros-ocp-backend/issues/608)):**
  Under tied sort keys the compat `/namespace` list now orders by the same
  tiebreak as the native keyset list — `(cluster_uuid, namespace_name)` after
  the sort key — instead of the arbitrary per-row `id ASC`. This was
  pre-existing at HEAD (not introduced by #599 Phase 5): the default
  `last_reported_at` sort is one value per cluster, so page composition was
  left to `id ASC` and compat/native pages served different elements under
  equal sort keys (66/66/134 split on limit=200 of 302 namespaces). Collapse,
  counts, and detail are unchanged; `id ASC` remains only as a final
  determinism tiebreak for the degenerate duplicate short/short_term pair.
  No API shape change.

- **Alias-form compat cluster filter resolves via clusters table ([#601](https://github.com/pgarciaq/ros-ocp-backend/issues/601)):**
  Alias `filter[cluster]` values on the compat `/container` list resolve
  through a `clusters` subquery (UUID-form already matched directly since
  #596). Exclude negates membership (`NOT IN`) so multi-alias clusters
  exclude correctly. Namespace compat untouched (its query still needs the
  linkage). Behavior now matches the documented "partial match on cluster
  alias" contract. No API shape change.

- **Compat container query drops dead workloads/clusters JOINs ([#600](https://github.com/pgarciaq/ros-ocp-backend/issues/600)):**
  Display, filters, sorts, and RBAC scoping on the compat `/container`
  list/detail read denormalized `recommendation_sets` columns directly.
  Output is byte-identical where the linkage was dead; RBAC cluster/project
  scoping (previously silent-empty for non-admin identities) now matches
  rows. Namespace compat and native paths untouched. No API shape change.

- **Compat container filters and detail serve content rows ([#596](https://github.com/pgarciaq/ros-ocp-backend/issues/596)):**
  `filter[project]`, `filter[workload]`, `filter[workload_type]`, and UUID-form
  `filter[cluster]` on the compat `/container` list now match the denormalized
  `recommendation_sets` columns — previously they JOINed the never-populated
  `workloads` table and returned 200-empty on every filtered call. Compat
  detail serves the short-term cost row deterministically (was `First()` on a
  nonexistent `id` column, so every call failed) and no longer 404s on
  native-written rows with empty stored JSON. Alias-form cluster filters stay
  JOIN-bound (known limitation). No API shape change.

- **Rate limiter runs before RBAC ([#547](https://github.com/pgarciaq/ros-ocp-backend/issues/547)):**
  The per-org rate limiter now precedes the RBAC middleware, so throttled
  identities get 429 without paying a full RBAC round-trip first. No change
  where rate limiting is disabled (the default), and no authorization
  boundary moves.

- **Pagination zero-spellings and overflowing offsets ([#555](https://github.com/pgarciaq/ros-ocp-backend/issues/555)):**
  `ParsePagination` honors zero in every numeric spelling (`0`, `00`,
  `+0`, `-0`) as the caller default — `?limit=00` previously fell through
  to the package default (100 rows instead of 20) on the history endpoints.
  Offsets too large to represent now error instead of silently serving page
  1; garbage/negative offsets still fall back. No API change for valid
  requests.

- **RBAC non-authoritative 4xx surfaces as 503, not 403 ([#546](https://github.com/pgarciaq/ros-ocp-backend/issues/546)):**
  Only RBAC 401/403 deny with 403. Rate-limit (429), timeout (408), route
  drift (404), and other 4xx return the generic 503 so retry handling fires
  and operators stop chasing "bad identity" during upstream incidents. 429
  counts `rosocp_rbac_errors_total{reason="rate_limited"}` (excludable by the
  #542 alert, like `truncated`); other unexpected codes keep `bad_status`.
  No API shape change.

- **Truncated RBAC partials are served but never cached ([#543](https://github.com/pgarciaq/ros-ocp-backend/issues/543)):**
  `request_user_access` now reports pagination truncation, and the caller
  skips the permission-cache store for partial sets. The next request
  re-pages upstream instead of serving the stale set for the full TTL with
  no retry and no new signal. Serve behavior, the `truncated` metric, and
  the warn log are unchanged. No API change.

- **`clusters.org_id` validated against `rh_accounts` on conflict ([#551](https://github.com/pgarciaq/ros-ocp-backend/issues/551)):**
  Kafka `CreateCluster` now looks up the tenant's `rh_accounts.org_id`
  before upserting: a matching caller org proceeds (and the conflict update
  converges a diverged stored value back to truth — the only heal, since the
  000191 trigger fills only NULL/empty and 000192 made the column NOT NULL),
  while a mismatched caller org is rejected with no write instead of
  repointing the row (the #508 pattern). CLI `EnsureAccountCluster` is
  unchanged (safe by construction: `tenant_id` is SELECTed from
  `rh_accounts` in-statement). Same UUID under two tenants stays two rows.
  No API change.

- **RBAC pagination fails closed instead of serving partial ACLs ([#532](https://github.com/pgarciaq/ros-ocp-backend/issues/532)):**
  Transport, 5xx, read, unmarshal, or link failures mid-pagination now deny
  with a generic 503 instead of authorizing a partial permission set. RBAC 4xx
  still denies with 403, and hitting the 50-page cap serves the collected ACLs
  with a warning plus `rosocp_rbac_errors_total{reason}`. No API change for
  successful authorizations.

- **History pagination validation on GPU timeslicing + VM history ([#531](https://github.com/pgarciaq/ros-ocp-backend/issues/531)):**
  Both endpoints now parse limit/offset through the shared
  `listoptions.ParsePagination` helper (default 20 preserved): non-numeric or
  negative limit is a 400 (previously a silent default), limit is capped at
  1000 (previously unbounded), and offset beyond `ROS_API_MAX_OFFSET` is a
  400 (previously reached SQL, negative included). No API change for valid
  requests.

- **Savings-summary group_by 503s ([#540](https://github.com/pgarciaq/ros-ocp-backend/issues/540)):**
  `group_by[idle_state]` and `group_by[tag:key]` no longer 503. Both queries
  passed the shared helper's trailing vmTerm arg without referencing it:
  pgx rejected the surplus arg on the idle path, and the resulting $N gap
  left an untypable phantom parameter on the tag path. Each call site now
  drops the unused arg (before numbering further placeholders on the tag
  path). No API change.

- **Processor image CGO for Kafka ([#522](https://github.com/pgarciaq/ros-ocp-backend/issues/522)):**
  Dockerfile and `make build` set `CGO_ENABLED=1` (`confluent-kafka-go` /
  librdkafka). July `CGO_ENABLED=0` could not compile `rosocp`. robne stays
  `CGO_ENABLED=0`. No API change.

- **`MergeNotificationCodes` keeps codes ≥ 1 ([#509](https://github.com/pgarciaq/ros-ocp-backend/issues/509)):**
  Merge is slice-based (`AppendUnique` + sort). Codes 64 (VM), 70 (quota),
  and 79 (Peak hours) no longer vanish. `NotificationCodeBitmap` and
  `NotificationCodesFromSlice` are removed. Codes `< 1` still skipped.
  Emit paths were already `append` / `AppendUnique`. No API shape change.

- **CLI PVC digest `org_id` on conflict ([#508](https://github.com/pgarciaq/ros-ocp-backend/issues/508)):**
  Docs state YAML `org_id` must match existing PVC rows for that
  `cluster_uuid`. Conflict SQL already shipped with
  [#505](https://github.com/pgarciaq/ros-ocp-backend/issues/505) (does not
  rewrite `org_id`). Unique key still omits `org_id`; a mismatched tenant
  still merges into the existing row. GPU schema unchanged. No API change.

- **CLI `pgdigest` PVC/quota merge matches ingest ([#505](https://github.com/pgarciaq/ros-ocp-backend/issues/505)):**
  `WritePVCDigests`, `WriteNamespaceQuotaDigests`, and `WriteClusterQuotaDigests`
  use the same `ON CONFLICT` as processor ingest (`GREATEST`/`LEAST`, weighted
  PVC average, `sample_count+=`, empty pod/VM/namespaces keep the existing
  value). PVC conflict does not rewrite `org_id`. Container, namespace usage,
  node, GPU, and VM writers stay last-write-wins. A second `--output` of the
  same full PVC day doubles `sample_count`; a thinner day cannot shrink that
  day’s extrema. No API change.

- **CLI `Load` directory vs tar missing-column policy ([#506](https://github.com/pgarciaq/ros-ocp-backend/issues/506)):**
  Directory `Load` now fails when a classified primary ROS CSV (container,
  namespace, storage, VM usage, cluster-quota, snapshot) is missing required
  columns, matching tarball `Load`. Cost-only / unknown files still skip in a
  mixed input. Malformed VM-PVC / VM-GPU companions still skip. No API change.

- **Ingest CSV skip counts for container, namespace, and PVC ([#504](https://github.com/pgarciaq/ros-ocp-backend/issues/504)):**
  Processor wrappers now increment `rosocp_csv_rows_skipped_total{report_type}`
  and warn when `ForEach*` drops unparseable rows, matching VM/snapshot/quota.
  Container and namespace also count belt-and-suspenders validator drops.
  Empty PVC names stay dropped and uncounted. Payload still succeeds if some
  rows skip. No API change.

- **Deterministic namespace digest order + deadlock retries ([#578](https://github.com/pgarciaq/ros-ocp-backend/issues/578)):**
  Namespace digest batches queued rows in Go map order, deadlocking concurrent
  same-cluster manifests. Keys are now sorted (mirroring container digests) and
  both flush paths retry on deadlock, matching the gpu/node/container pattern.
  No API change.

- **Deterministic GPU classification order + deadlock retries ([#579](https://github.com/pgarciaq/ros-ocp-backend/issues/579)):**
  GPU classification stores queued rows in Go map order (same defect class as
  #578, observed warn-only under a parallel ingest race). Writes are now sorted
  by namespace/workload/container/term with the shared deadlock retry, and the
  helper is exported for engine packages. No API change.

- **Bounded DLQ delivery with honest metrics ([#577](https://github.com/pgarciaq/ros-ocp-backend/issues/577)):**
  A failed DLQ produce previously returned without committing (hot redelivery
  loop, head-of-line blocking the partition) while still counting the message
  as routed. DLQ attempts are now header-counted with backoff (max 3); on
  exhaustion the message commits, `rosocp_kafka_dlq_failed_total` fires, and
  its files leave non-terminal `report_file_status` states. The routed counter
  now increments only after successful delivery. No API change.

- **Namespace list omits `business_hours` ([#497](https://github.com/pgarciaq/ros-ocp-backend/issues/497)):**
  Unfiltered `GET .../namespaces` no longer nests `business_hours` on list
  rows. Slim projection already omitted it. Detail (`GET .../namespaces/{id}`)
  is unchanged. Fat list DTO is not collapsed (ADR-0294).

- **Hourly digest metric columns widened to BIGINT ([#573](https://github.com/pgarciaq/ros-ocp-backend/issues/573)):**
  `hourly_node_digests` and `hourly_vm_digests` used `INTEGER`, aborting the
  pgx batch when an hourly usage total exceeded 2^31 (observed: 5129184234).
  The failed batch retried the Kafka message into the DLQ and deferred the
  whole manifest, so no recommendations were produced for it. Metric columns
  are now `BIGINT` like all sibling digest tables; regression test upserts a
  beyond-int32 hourly digest for both tables. No API change.

### Added

- **librobne vendor drift CI ([#510](https://github.com/pgarciaq/ros-ocp-backend/issues/510)):**
  `make vendor-librobne-check` runs `go mod vendor` and diffs
  `vendor/github.com/redhatinsights/ros-ocp-backend/librobne`. Workflow on
  `main` and `pgarciaq-rosocp-superpowers-*`. Product image `.dockerignore`
  still excludes `vendor/` (replace path). Custom images that mix vendor and
  `librobne/` from different commits stay unprotected. No API change.

- **Integrating librobne docs ([#499](https://github.com/pgarciaq/ros-ocp-backend/issues/499)):**
  Public MkDocs page for the embeddable engine (import path, zero converters,
  `Recommend*` / `Apply*`, import allow/deny). Site:
  https://pgarciaq.github.io/ros-ocp-backend/architecture/librobne/ .
  HTML API browse (doc2go, scoped to `librobne/`, not pkgsite):
  https://pgarciaq.github.io/ros-ocp-backend/pkg/ .
  Go module stays `github.com/redhatinsights/ros-ocp-backend/librobne`.
  Package `doc.go` on core librobne packages. Local Mode scale estimates are a
  nav child of Local Mode (not a sibling planned feature). No engine or API change.

- **Peak hours container/namespace utilization ([#496](https://github.com/pgarciaq/ros-ocp-backend/issues/496)):**
  UI-only. Second Peak hours chart on shared utilization (`business_hours_plots`
  + BH request/limit). All-hours charts stay 24×7. No new API fields.

- **Peak hours Visual Insights ([#494](https://github.com/pgarciaq/ros-ocp-backend/issues/494)):**
  Node and VM detail return sibling `daily_digests_business_hours` (same row
  shape as `daily_digests`; omitted when empty; never merged). Timeslicing
  detail nest copies BH SM/DRAM/tensor/FB averages and catalog `total_fb_mib`
  when replica sizing is present. Lists stay all-hours.

- **GPU MIG list container `id` ([#495](https://github.com/pgarciaq/ros-ocp-backend/issues/495)):**
  `GET .../gpu/mig` rows include `id` (same container recommendation id as
  `GET .../recommendations/openshift/{id}`) and `workload_type`. Duplicate
  `id` values across term (and GPU-model) rows for the same container are expected.
  Group-by rows omit `id`. CSV adds `id` and `workload_type`. No nested
  `business_hours` on this list. No `GET .../gpu/mig/{id}` route.

- **robne CLI BH notification codes 79–82 ([#492](https://github.com/pgarciaq/ros-ocp-backend/issues/492)):**
  `robne recommend` JSON BH siblings with sizing set `notification_codes` to
  **79** (node), **80** (GPU container), **81** (GPU timeslicing), or **82** (VM)
  only. All-hours siblings omit the key. Do not copy the engine catalog.
  Envelope stays **11**. Empty BH arrays stay `[]` with no codes. Stdout
  mapping only — rec structs and PG upsert are unchanged.

- **robne CLI business-hours JSON siblings ([#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)):**
  YAML `business_hours` with explicit `--plugins node|gpu|vm` is allowed.
  JSON envelope **11** when any of those plugins is on with BH. Sibling keys
  `business_hours_node_recommendations`, `business_hours_gpu_recommendations`,
  `business_hours_gpu_timeslicing_recommendations`, and
  `business_hours_vm_recommendations` are arrays (never `null`); omit the key
  when that plugin is off. Container/namespace BH only still uses envelope
  **10**. CLI siblings are full DTOs (idle/abandoned/SKU/GPU/disk) — **not**
  the product thin nest. Dual-write node/GPU/VM BH **digests**; do not upsert
  BH recs (namespace BH rec overwrite removed). GPU/VM weighting is
  drop-or-full; node scales usage when `0 < w < 1`. Path A + explicit plugin +
  empty BH digests is a hard error; implicit default emits `[]`. Files-path
  weekend + explicit plugin succeeds with empty arrays. `explain --schedule
  business_hours` is unlocked for node/gpu/timeslicing/vm (PVC/quota/snapshot
  still error). `csv`/`table` stay JSON-only when BH is on.

- **VM business-hours detail ([#486](https://github.com/pgarciaq/ros-ocp-backend/issues/486)):**
  Ingest dual-writes `daily_vm_digests` (`all_hours` and `business_hours`) using
  the **namespace** schedule (`ProducesBusinessHoursDigests`). Namespace-only
  enablement **does** produce VM BH (like GPU container, unlike node/timeslicing).
  Weight `<= 0` drops the 15-minute sample; otherwise the **full** sample is
  included (drop-or-full — not container `ComputeWeightedDigest`). Produce/list
  VM queries default to `all_hours`. Persist rec tables stay all-hours (no
  `schedule_type`). Nested `business_hours` is on **GET .../vm/detail** only
  (thin nest: vCPU/GiB + reason + code **82** `VM_BH_OFFICE_WINDOW` when sizing
  is present). List, history, CSV, and group-by stay all-hours. Nested
  `notifications` is the Kruize map; parent VM `notifications` stay a JSON
  array. Reason-only insufficient-data blocks omit 82. Disabled schedule omits
  the object. PVC attaches to the all-hours parent only. Guest GPU devices
  dual-write onto the BH parent; nested detail still omits GPU. The VM plugin
  does **not** implement `APIEnricher`. CLI JSON VM BH siblings are [#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)
  (full `vmOut`, not this product thin nest).

- **GPU timeslicing business-hours detail ([#491](https://github.com/pgarciaq/ros-ocp-backend/issues/491)):**
  `GET .../gpu/timeslicing/{node}` returns all GPU-model × term rows for one node
  (same row shape as the list). Nested `business_hours` is attached there only
  when org ⊕ cluster is enabled (`ProducesNodeBusinessHoursDigests`) and every
  container in the node × GPU model group uses the cluster window. Mixed
  namespace windows omit the nested object. Namespace-only enablement does not
  produce timeslicing BH. List, history, GPU summary `timeslicing.count`,
  backfill, and container `time_slicing_*` stay all-hours. Persist tables stay
  all-hours (no `schedule_type`); BH is recomputed at read time. Replica sizing
  on the nested object emits notification **81** (`GPU_TS_BH_CLUSTER_WINDOW`).
  Reason-only insufficient-data blocks omit 81. Nested BH never includes dollar
  savings. GPU `APIEnricher` stays rates-only. CLI JSON GPU BH siblings are
  [#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487).

- **GPU business-hours container detail ([#485](https://github.com/pgarciaq/ros-ocp-backend/issues/485)):**
  Ingest dual-writes `gpu_container_digests` (`all_hours` and `business_hours`)
  using the **namespace** schedule (`ProducesBusinessHoursDigests`). Weight `<= 0`
  drops the sample; otherwise the full sample is included (no fractional
  min/max/mean). Produce/list GPU queries default to `all_hours`. Nested
  `business_hours` is on **container detail** `gpu.{term}` only (code **80**
  `GPU_BH_OFFICE_WINDOW` when sizing is present). Container list, MIG list, and
  timeslicing **list** stay all-hours. Timeslicing BH detail is [#491](https://github.com/pgarciaq/ros-ocp-backend/issues/491).
  No workload-type Settings API. GPU `APIEnricher` stays rates-only. CLI JSON GPU BH siblings are [#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487).

- **Node business-hours detail ([#484](https://github.com/pgarciaq/ros-ocp-backend/issues/484)):**
  When an org or cluster business-hours schedule is enabled, ingest dual-writes
  `daily_node_digests` (`all_hours` and `business_hours`). Node list stays
  all-hours. Node **detail** nests `business_hours` on each engine with
  cores/GiB sizing and notification **79** (`NODE_BH_NOT_PEAK_SAFE`) when
  sizing is present. Namespace-only schedules do not dual-write node BH.
  `hourly_node_digests` stays all-hours. No `peak_safe` boolean; code 78 is
  not added to the catalog. CLI JSON node BH siblings are [#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487).

- **robne CLI binary identity / envelope capability ([#489](https://github.com/pgarciaq/ros-ocp-backend/issues/489)):**
  `robne version` prints binary identity and the plugin → envelope bump table
  this binary can emit (`json_envelope_max`, then container=1 … snapshot=9,
  `business_hours`=10, `business_hours_plugins`=11). JSON recommend `"version"` stays per-run (ADR-0336);
  container-only is still `1`. `business_hours` in the table is the YAML bump,
  not a `--plugins` name. No `--version` flag. `make robne` injects
  `git describe --always --dirty`; `go test` / `go build` stay `devel`.

- **robne CLI other-entity explain ([#490](https://github.com/pgarciaq/ros-ocp-backend/issues/490)):**
  `robne explain` covers namespace, node, GPU MIG, GPU timeslicing, PVC, VM,
  quota, cluster_quota, and snapshot on the same subcommand as container.
  One entity type per run: `--plugins` is exactly one name (omit for container);
  two or more is a hard error. YAML `plugins:` does not select the type.
  Inapplicable identity flags are hard errors. GPU infers MIG vs timeslicing
  from `--container` vs `--node` (no `--kind`; both set is an error).
  `--schedule business_hours` is container, namespace, node, gpu, and vm
  ([#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)); PVC/quota/snapshot still error. CLI-owned
  snake_case DTOs (`*_bp` / `*_mc` / `*_kib`); no `float32` confidence; PVC
  includes `usage_ratio` and `growth_bytes_per_day` from the rec. Do not json-tag
  engine `Expl`. Do not golden full explain JSON.

- **robne CLI Phase 3 diff / container explain ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480)):**
  `robne diff LEFT.json RIGHT.json` compares two [#470](https://github.com/pgarciaq/ros-ocp-backend/issues/470)
  recommend envelopes (files on disk; no Postgres, no re-run). Exit 0 identical,
  1 recs or metadata (`cluster_id` / `now` / `skipped_rows`) differ, 2 unreadable
  JSON / version mismatch / duplicate row keys. Empty sibling vs missing key is
  a delta. Rows match by persist identity, not array index. Keep the numeric
  golden `cmd/robne/testdata/golden_short_cost.json`; CI also diffs
  `golden_envelope_v1.json`. `robne explain` re-runs the engine from the same
  `--input` as `recommend` (CSV / dir / tarball / `postgres://`) and prints one
  container’s snake_case explanation DTO. Recommend JSON stays the list (no
  `Expl`, trend slopes, or `float32` confidence). Envelope `--input` is a hard
  error. Other entity types are [#490](https://github.com/pgarciaq/ros-ocp-backend/issues/490).
  `--schedule` defaults to `all_hours`; `business_hours` requires YAML
  `business_hours.enabled`. No new GitHub Actions workflow (`make test` already
  covers `cmd/robne`).

- **robne CLI business-hours digest filtering ([#479](https://github.com/pgarciaq/ros-ocp-backend/issues/479)):**
  YAML `business_hours:` (flat cluster-wide schedule, not Settings JSON nesting)
  unlocks dual digest streams for **container and namespace**. Omit the key for
  compiled default off; overlay replaces the whole key. When `enabled: true`,
  robne always keeps unweighted `all_hours` and adds `schedule_type=business_hours`
  via `librobne/bhschedule` + weighted `DailyDigests` (`librobne/csv` takes a
  callback and does not import `bhschedule`). JSON `version` 10 siblings
  `business_hours_recommendations` and `business_hours_namespace_recommendations`
  (always arrays, never `null`; empty after weighting is still an array).
  `csv`/`table` is a hard error. Overnight (`end_time < start_time`) is allowed;
  equal start/end is not. Invalid IANA timezone is an error. `--now` is
  decay/staleness only. Files → `--output postgres://` dual-writes both digest
  streams and namespace recs for both `schedule_type`s; container recs stay
  all_hours (`recommendation_sets` has no `schedule_type`). Path A SELECTs the
  matching stream (never re-filters stored `all_hours`); empty BH after prune is
  a hard error. Node/GPU/VM BH is [#483](https://github.com/pgarciaq/ros-ocp-backend/issues/483).
  Not Phase 3 ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480)).

- **robne CLI snapshot inventory CSV + default-all plugins ([#478](https://github.com/pgarciaq/ros-ocp-backend/issues/478)):**
  `--plugins snapshot` (or implicit default when a snapshot file is classified)
  parses NISE `ocp_snapshot_inventory` / operator `ros-openshift-snapshot-*` /
  `cm-openshift-snapshot-inventory` (classified **before** blanket
  `cm-openshift-*`) in `librobne/csv`. Hourly rows collapse to latest per
  `(namespace, snapshot_name)` then `ClassifySnapshotInventory` with compiled
  `DefaultSnapshotSettings` and CLI `now` (never wall clock). JSON `version` 9
  sibling `snapshot_recommendations` (always an array, never `null`; empty
  `notification_codes` is `[]`). Files-only: `--output postgres://` does not
  write snapshot tables; Path A plus **explicit** snapshot is a hard error
  (implicit default drops snapshot). YAML `snapshot:` stays reserved. Do not
  wrap `internal/ingestion.ParseSnapshotRows`. **Default `--plugins` is all
  shipped plugins** unless `--plugins` or YAML `plugins:` is set. Implicit
  default **skips** missing dedicated CSVs / empty Path A tables; an explicit
  list **errors**. GPU still needs `accelerator_model_name`. csv/table stay one
  entity per stream — pin `--plugins container` when a container ROS file also
  enables node. Not business hours ([#479](https://github.com/pgarciaq/ros-ocp-backend/issues/479)).
  Not Phase 3 ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480)).

- **robne CLI other-entity Path A SELECT ([#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482)):**
  `--input postgres://` SELECTs stored other-entity daily digests
  (`librobne/pgdigest.Read*`) and recomputes recs for listed plugins
  (namespace, node, GPU, PVC, VM, quota, cluster_quota). Nested chain
  matches files: quota/CRQ reconstruct supporting container and quota
  days from the CLI-owned DB even when those plugins are off, then emit
  siblings only for listed plugins. Empty own-table SELECT is an error;
  empty nested inputs yield zero aggregates. `end` is `--now` or
  `MaxAnyDigestDate` (never wall clock). `--apply-schema` stays a hard
  error. Same DB `--output` upserts recs only. YAML entity blocks stay
  reserved (comments-only sample/README fix). Not INSERT ([#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481)).
  Not rec SQL ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)).
  Not snapshot. Not business hours.

- **robne CLI other-entity digest INSERT ([#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481)):**
  `--output postgres://` INSERTs other-entity daily digests into the same
  CLI-owned database as [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463)
  (`daily_namespace_digests`, `daily_node_digests`, `gpu_container_digests`,
  `daily_pvc_digests`, `daily_vm_digests` + `vm_gpu_device_digests`,
  `daily_namespace_quota_digests`, `daily_cluster_quota_digests`). Slim LWW
  writers live in `librobne/pgdigest` (`ON CONFLICT` replaces the day; not
  ingest `GREATEST`/`LEAST`). Persist whenever the file load already built
  those days (not plugin-gated); rec upsert stays plugin-gated ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)).
  Quota/CRQ persist every `report_date`, not `Latest*Snapshots`. Monthly
  `PARTITION OF` only for RANGE parents (namespace, node, GPU, PVC);
  quota/CRQ/VM stay heap. Processor ingest merge is unchanged. Path B still
  computes other-entity recs from files. Not SELECT / Path A
  ([#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482)). Not recs.
  Not snapshot. Not business hours.

- **robne CLI other-entity rec upsert ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)):**
  `--output postgres://` upserts native rec rows for shipped 2b plugins
  (namespace, node, GPU MIG + time-slicing, PVC, VM, quota, cluster_quota)
  using the same `migrate.Up()` / `source_id=robne` / `EnsureAccountCluster`
  path as 2a. SQL lives in `librobne/pgrec`; processor wrappers call the same
  writers. GPU persist maps in-memory CLI recs (`WriteGPURecs` /
  `WriteNodeGPUTimeslicingRecs`) and does not re-query Postgres or
  `Apply*Savings` (savings stay null, same as stdout). Stale-term `DELETE`
  matches product (node/PVC/VM/time-slicing). Path B persists whenever
  `--output` is set (empty slices are no-ops). Path A still skips file-only
  plugins until [#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482).
  Not digests ([#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481)).
  Not snapshot. Not business hours.

- **robne CLI ClusterResourceQuota CSVs ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)):**
  `--plugins cluster_quota` (or YAML `plugins`) parses NISE
  `*ocp_ros_cluster_quota.csv` and operator `ros-openshift-cluster-quota-*.csv`
  (classified **before** namespace). Missing CRQ CSV is an error; days with no
  hard limits emit an empty `cluster_quota_recommendations` array (never
  `null`). JSON `version` is 8. Empty `namespaces` sums **all** in-memory
  namespace quota recs (product `QueryNamespaceQuotaAggregateForNamespaces`); a
  non-empty comma list filters by membership (two ResourceQuotas in one
  namespace both count). Missing NS/container ROS still emits CRQ recs from
  used vs hard. DTO matches `quotaOut` grain: hard + recommended CPU
  millicores, memory/storage **bytes**, pods; omit used/utilization. Do not
  convert CRQ memory to KiB (#477). Nested chain computes container then quota
  recs in memory when those CSVs are present (even if those plugins are off);
  do not emit their siblings unless listed. YAML `cluster_quota:` stays
  reserved. Do not call `ApplyClusterQuotaSavings` (unset savings stay JSON
  `null`). `--output postgres://` still persists containers only (stderr
  warning). `--input postgres://` skips cluster_quota (stderr warning) or
  errors if it is the only plugin. Remaining 2b under #472 is none — do not
  close. Not #473. Snapshot is not stubbed.

- **robne CLI namespace quota CSVs ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)):**
  `--plugins quota` (or YAML `plugins`) reads the **same** namespace ROS CSV
  as `--plugins namespace` (`ros-openshift-namespace-*`, `ocp_ros_namespace_usage`).
  Rows without `quota_name` (alias `resource_quota_name`) are not quota snapshots
  (NISE usage-only). Named-quota `*_namespace_sum` columns are ResourceQuota hard
  limits. Missing namespace CSV is an error; no named-quota rows emit an empty
  `quota_recommendations` array (never `null`). JSON `version` is 7. One rec per
  namespace×quota_name (no term/engine). If container ROS is in the load, in-memory
  container recs (term `medium`, engine `cost`) feed aggregates even when
  `--plugins container` is off. YAML `quota:` stays reserved. Do not call
  `ApplyQuotaSavings` (unset savings stay JSON `null`). `--output postgres://`
  still persists containers only (stderr warning). `--input postgres://` skips
  quota (stderr warning) or errors if it is the only plugin. Issue #472 stays
  open for cluster_quota. Not #473.

- **robne CLI VM CSVs ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)):**
  `--plugins vm` (or YAML `plugins`) parses ROS VM usage
  (`ros-openshift-vm-usage-*`, `ocp_ros_vm_usage` — classified **before**
  `ocp_ros_usage`). Optional companions (`ros-openshift-vm-pvc-*` /
  `ocp_ros_vm_pvc`, `ros-openshift-vm-gpu-device-*` / `ocp_ros_vm_gpu_device`)
  degrade if missing or malformed. JSON `version` is 6 with `vm_recommendations`
  (empty arrays, never `null`). Timeslicing is a column on each VM row, not a
  second sibling. Overlay container `terms` (1/7/15) apply until YAML `vm:`
  unlocks. YAML `vm:` stays reserved. `--output postgres://` still persists
  containers only (stderr warning). `--input postgres://` skips vm (stderr
  warning) or errors if it is the only plugin. Do not call product VM savings.
  Issue #472 stays open for cluster_quota. Not #473.

- **robne CLI PVC CSVs ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)):**
  `--plugins pvc` (or YAML `plugins`) parses NISE `*ocp_storage_usage.csv`,
  operator `ros-openshift-storage-*.csv`, and `cm-openshift-storage-usage`
  (classified before blanket `cm-openshift-*` cost-only). Daily digests match
  ingest byte-seconds → bytes. JSON `version` is 5 with `pvc_recommendations`
  (empty arrays, never `null`). One rec per PVC×term (no `engine`). YAML `pvc:`
  stays reserved (compiled defaults). `--output postgres://` still persists
  containers only (stderr warning). `--input postgres://` skips pvc (stderr
  warning) or errors if it is the only plugin. Do not call `ApplyPVCSavings`.
  Issue #472 stays open for cluster_quota. Not #473.

- **robne CLI node and GPU CSVs ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)):**
  `--plugins node` / `gpu` (or YAML `plugins`) aggregate node and GPU daily
  digests from **container ROS rows** (optional allocatable and DCGM columns;
  no new file family). JSON `version` is 3 with `node_recommendations` or 4
  with `gpu_recommendations` plus `gpu_timeslicing_recommendations` (empty
  arrays, never `null`). CSV/table stay one entity per stream; GPU CSV is MIG
  rows (timeslicing is JSON-only). YAML `node:` / `gpu:` stay reserved
  (compiled defaults). `--output postgres://` still persists containers only
  (stderr warning). `--input postgres://` skips node/gpu (stderr warning) or
  errors if they are the only plugins. Later #472 slices added PVC, VM, and quota
  stdout; cluster_quota still open. Not #473.

- **robne CLI namespace CSVs ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)):**
  `--plugins namespace` (or YAML `plugins: [container, namespace]`) parses NISE
  `*ocp_ros_namespace_usage.csv` and operator `ros-openshift-namespace-*.csv`,
  computes namespace recs, and writes sibling `namespace_recommendations` on
  JSON `version` 2. Default `--plugins` is still `container` (v1 envelope).
  CSV/table stay one entity per stream. `--output postgres://` still persists
  containers only (stderr warning). `--input postgres://` skips namespace
  (stderr warning) or errors if namespace is the only plugin. Later #472 slices
  added node/GPU, PVC, VM, and quota stdout; cluster_quota still open. Not #473.

- **robne CLI digest SELECT ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474)):**
  Files plus `--output postgres://…` INSERT today’s `all_hours` digests, then
  SELECT `[end − MaxWindowDays, end]` (`end` is `--now` or `max(bucket_date)`),
  then recommend and upsert recs. `--input postgres://…` recomputes from stored
  digests (stdout; optional rec upsert; `--apply-schema` is an error). `validate`
  stays files-only. Same DSN if both `--input` and `--output` are Postgres.
  `librobne/pgdigest` holds the SELECT; the processor `loadDigestRows` wrapper
  keeps the ingest timeout and row cap.

- **robne CLI digest INSERT ([#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463)):**
  `robne recommend --output postgres://…` upserts container `all_hours` rows into
  `daily_container_digests` (monthly partitions, last-write-wins) before the
  existing rec upsert. `librobne/pgdigest` holds the SQL; the processor imports
  it.

- **robne CLI Phase 2a ([#471](https://github.com/pgarciaq/ros-ocp-backend/issues/471)):**
  `robne recommend --output postgres://…` upserts full container recs into a
  dedicated database this CLI owns. The binary embeds `migrations/`.
  `--apply-schema` is required to bootstrap or upgrade; daily cron at head
  omits it. `source_id` is always `robne`; any other `clusters.source_id`
  refuses the write. Stdout still prints.

- **robne CLI Phase 1 ([#469](https://github.com/pgarciaq/ros-ocp-backend/issues/469),
  parent [#99](https://github.com/pgarciaq/ros-ocp-backend/issues/99)):**
  `make robne` builds `bin/robne`. `robne recommend` / `robne validate` read
  NISE or operator ROS container CSVs (directory, file, or `.tar.gz` with `./`
  stripped), overlay YAML (replace whole top-level keys) and `rate-card.json`
  (merge by cluster id), and write JSON/CSV/table on stdout. No PostgreSQL,
  Kafka, or Masu. Parser lives in `librobne/csv` (operator must not import it).

### Fixed

- **Empty-database migrate no longer dies at 000179
  ([#464](https://github.com/pgarciaq/ros-ocp-backend/issues/464)):**
  `000179` no longer `ALTER`s `node_recommendation_history` (that table was
  never created). `000181` drops the ghost table if a testdb/bench stub left
  it behind. Leftover tests and `scripts/explain-audit/seed.sql` write
  `category` instead of the dropped `is_underutilized` / `is_overcommitted`
  columns. Node persist INSERT now binds `expl_sizing_formula` (`$37`) so
  column count matches VALUES.

### Changed

- **Settings API overnight business-hours windows ([#488](https://github.com/pgarciaq/ros-ocp-backend/issues/488)):**
  PUT allows `end_time` before `start_time` (for example Mon–Fri `22:00`–`06:00`).
  Equal start and end still return `400` (zero-width). Classification stays in
  `InBusinessHours` (half-open `[start, end)` in the IANA zone; post-midnight
  samples belong to the previous calendar day's shift). PUT may include a
  non-fatal wrap warning. No migration and no new Unleash flag.

- **robne JSON stdout envelope ([#470](https://github.com/pgarciaq/ros-ocp-backend/issues/470)):**
  `robne recommend --format json` writes a versioned object (`version`,
  `cluster_id`, `now`, `skipped_rows`, `recommendations`) with snake_case row
  keys matching CSV. Unset `estimated_savings_cents` is JSON `null`. Pin
  `--now` in CI. Do not add `json` tags on `librobne/types.ContainerRec`.
  Phase 3 `robne diff` consumes this envelope.

- **P4+ entity compute in librobne ([#94](https://github.com/pgarciaq/ros-ocp-backend/issues/94)):**
  Namespace, snapshot, node, GPU MIG + timeslicing, VM, PVC, namespace quota,
  and cluster quota recommendation compute live in nested `librobne/` packages.
  Product wrappers still query PostgreSQL, apply savings, and persist.
  GPU catalogs embed from `librobne/gpu/`. No user-facing API change.

- **P4b namespace/snapshot load-then-compute ([#94](https://github.com/pgarciaq/ros-ocp-backend/issues/94)):**
  `RecommendNamespaces` and `ClassifySnapshotInventory` take in-memory rows —
  no `*pgxpool.Pool`. Product wrappers still query PostgreSQL and persist.
  Formerly numbered P2. No user-facing API change.

### Documentation

- **robne CLI spec Phase 2 split ([#99](https://github.com/pgarciaq/ros-ocp-backend/issues/99)):**
  PostgreSQL is **2a** ([#471](https://github.com/pgarciaq/ros-ocp-backend/issues/471))
  use case (c): embed `migrations/`, `migrate.Up()` (bootstrap + upgrade, never Down),
  ensure cluster from YAML, native container upsert. Not a live Helm DB. Other
  entity CSVs **2b** ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472))
  (namespace + node/GPU + PVC + VM + quota + cluster_quota stdout shipped;
  remaining 2b under #472 is none — do not close),
  entity PG **2c** ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)),
  digest **SELECT** **2d** ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474)) (shipped).
  Digest **INSERT** (`pgdigest`) is [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463) (shipped).

- **robne CLI spec for greenlight ([#99](https://github.com/pgarciaq/ros-ocp-backend/issues/99)):**
  [`docs/plans/robne-cli-spec.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/robne-cli-spec.md) is the review
  contract (YAML + user overlay with **replace whole top-level keys**, `--now`
  as decay/staleness clock (term windows stay on latest digest day), NISE vs operator columns, rate-card JSON **merge by cluster
  id** and **replace-not-add** `by_architecture` / `by_model`, Phase 1 stdout
  only, PostgreSQL in **2a** ([#471](https://github.com/pgarciaq/ros-ocp-backend/issues/471)), tarball `./` prefix). Samples:
  `cmd/robne/robne.yaml.sample`, `cmd/robne/rate-card.json.sample`. Public
  overlay manual:
  [`docs-site/features/robne-cli.md`](features/robne-cli.md)
  (GitHub Pages Features; planned-features URL is a bookmark stub).
  Trackers:
  [#465](https://github.com/pgarciaq/ros-ocp-backend/issues/465) (NISE headers),
  [#466](https://github.com/pgarciaq/ros-ocp-backend/issues/466) (koku tar `./`).

- **robne CLI public page graduated to Features ([#469](https://github.com/pgarciaq/ros-ocp-backend/issues/469)):**
  [`docs-site/features/robne-cli.md`](features/robne-cli.md) is the
  user manual. Spec §3 documents `--now` as the decay/staleness clock (term
  windows stay on latest digest day, same as the processor). Old
  [`docs-site/planned-features/robne-cli.md`](planned-features/robne-cli.md)
  is a bookmark stub. Incomplete YAML `sizing:` is an error (copy the sample
  block or omit the key). Unparseable CSV data rows are counted on stderr;
  all-unparseable ROS files error.

- **P3/P4 librobne extract ([#94](https://github.com/pgarciaq/ros-ocp-backend/issues/94)):**
  Container recommendation compute lives in nested module
  `github.com/redhatinsights/ros-ocp-backend/librobne` (`replace => ./librobne`).
  `RecommendWorkloads` takes digest rows and an emit callback — no `*pgxpool.Pool`.
  Product wrappers still load PostgreSQL and call `ApplySavingsEstimates` after emit.
  Identical type aliases (no convert loops). No user-facing API change.
  Other entities moved in P4+ (above).

- **P1b container RateCard ([#94](https://github.com/pgarciaq/ros-ocp-backend/issues/94)):**
  Container `ApplySavingsEstimates` takes an integer `RateCard` plus calendar
  projection hours. Koku `effective_rates` map once per cluster in
  `costdata.ClusterCostDataToRateCard` (Tier B spend; no USD default; no markup
  copy). Savings golden ±1 cent; sizing unchanged. Node/GPU/VM/PVC still use
  `ClusterCostData`.

- **Docs IA — pagination, query performance, scale test plan, known issues:**
  Nav moves (URLs unchanged): API Pagination → API Specification; Query Performance
  → Architecture; Scale Test Plan → Testing. `known-issues` retitled **Known
  Limitations** (slim caveats + GitHub issue links). Full feature-status megadoc
  frozen under Historical → [Feature Status Archive](https://github.com/pgarciaq/ros-ocp-backend/blob/main/docs-site/historical/feature-status-archive.md).
  New tracking issues: [#445](https://github.com/pgarciaq/ros-ocp-backend/issues/445)
  (`rh_accounts` joins), [#446](https://github.com/pgarciaq/ros-ocp-backend/issues/446)
  (fleet savings materialization), [#447](https://github.com/pgarciaq/ros-ocp-backend/issues/447)
  (ROS GPU Optimizations UI).

### Added

- **Plugin traits catalog
  ([#420](https://github.com/pgarciaq/ros-ocp-backend/issues/420)):**
  New public page `architecture/plugin-traits.md` (nav: Architecture → Plugin Traits;
  after Plugin Architecture). Stub at old `plugin-reference/traits/` path redirects.
  listing every trait with role, when to use it, and who implements it, plus
  scaffolder defaults. Linked from Local Development, CONTRIBUTING, architecture
  §4, and `cmd/newplugin` checklist.

- **Plugin scaffolder (`make new-plugin` / `go run ./cmd/newplugin`)
  ([#410](https://github.com/pgarciaq/ros-ocp-backend/issues/410)):**
  Generates `internal/plugins/<name>/{plugin.go,plugin_test.go}` with live
  Plugin + APIProvider + RetentionProvider (other traits commented), appends a
  sorted blank import to `internal/plugins/plugins.go`, and prints a checklist.
  Supports `PHASE`, `PRIORITY`, `TRAITS`, and `DRY_RUN`. See Local Development
  and CONTRIBUTING.

- **All nav-section PDF books
  ([#382](https://github.com/pgarciaq/ros-ocp-backend/issues/382)):**
  `./scripts/docs-pdf.sh all` (or `make docs-pdf-all`) builds one PDF per
  top-level MkDocs nav section under gitignored `dist/pdf/`: getting-started,
  features, planned-features, architecture, testing, plugin-reference, api,
  operations, security, ui-integration. Home is skipped. See CONTRIBUTING.md.

- **PDF print CSS + Architecture/Operations books
  ([#381](https://github.com/pgarciaq/ros-ocp-backend/issues/381)):**
  Hardened `scripts/docs-pdf/styles.scss` so tall diagrams/tables/code can
  break across A4 pages (overrides `mkdocs-to-pdf` `page-break-inside: avoid`
  defaults that previously truncated books). `./scripts/docs-pdf.sh` now also
  builds `architecture` and `operations` (`make docs-pdf-architecture`,
  `make docs-pdf-operations`). Known limitations documented in CONTRIBUTING.md.

- **Local Features PDF book generation
  ([#380](https://github.com/pgarciaq/ros-ocp-backend/issues/380)):**
  `./scripts/docs-pdf.sh features` (or `make docs-pdf-features`) builds
  `dist/pdf/features.pdf` from the Features MkDocs nav section. Mermaid
  diagrams are pre-rendered with `mmdc` to PNG (WeasyPrint-safe; Mermaid SVGs
  often use `foreignObject`); PDF uses `mkdocs-to-pdf` (WeasyPrint) so macros
  still expand. Output and work trees are gitignored (`dist/pdf/`,
  `.docs-pdf-work/`). See CONTRIBUTING.md.
- **Multi-currency savings conversion
  ([#364](https://github.com/pgarciaq/ros-ocp-backend/issues/364)):**
  All savings `MoneyAmount` fields across recommendation list, detail, grouped,
  summary, history, and fleet endpoints are now converted from the stored cost
  model currency to the user's preferred display currency at API response time.
  Two new Koku Masu endpoints (`user_currency/`, `exchange_rate/`) provide the
  user's preference and exchange rate. LRU caches (configurable TTL and size)
  avoid repeated HTTP calls. Graceful fallback: when exchange rates are
  unavailable, amounts are returned in the stored currency with no error.
  Requires a coordinated Koku upgrade for the new Masu endpoints.

- **Per-PVC VM shared storage detection
  ([#359](https://github.com/pgarciaq/ros-ocp-backend/issues/359)):**
  New companion CSV (`ros-openshift-vm-pvc-YYYYMM.csv`) from the operator
  carries per-PVC disk allocation data. `DetectSharedPVCs` now uses actual
  PVC name overlap instead of the previous proxy heuristic (namespace +
  placement profile matching). Falls back to proxy detection for legacy
  operator payloads that lack the companion CSV. New `vm_pvc_digests`
  child table (migration 000180). See [ADR-0324](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0324-vm-pvc-companion-csv-for-shared-storage-detection.md).

- **Direct-to-MinIO benchmark mode (`scripts/direct_to_minio.py`)
  ([#268](https://github.com/pgarciaq/ros-ocp-backend/issues/268)):**
  New script that bypasses the Koku listener for ROS processor benchmarks by
  uploading nise-generated CSVs directly to MinIO and publishing Kafka messages.
  Reduces benchmark time from hours (listener-bound) to minutes at 10K+ container
  scale. The listener does not transform ROS CSVs — the script replicates its
  upload and notification behavior directly.

- **Comprehensive benchmark config generator (`scripts/gen_benchmark_config.py`):**
  Python script that generates nise YAML configs covering ALL recommendation
  engines: containers (regular, idle/zombie), GPU (time-slicing, MIG), VMs
  (Linux, Windows, idle, abandoned, GPU), PVCs (oversized, near-full, orphaned),
  snapshots (stale, orphaned), namespace quotas, and cluster quotas. Entity
  counts scale proportionally based on the `--containers` parameter.

### Fixed

- **MoneyAmount.Units now reflects resolved currency in all API responses
  ([#363](https://github.com/pgarciaq/ros-ocp-backend/issues/363)):**
  Previously, `MoneyAmount.Units` was hardcoded to "USD" in 14+ API response
  formatters even when `meta.currency` reported a different currency from the
  cost model. Currency is now threaded from the API handler through the model
  layer so `MoneyAmount.Units` matches the resolved cost-model currency at
  creation time. Enrichment functions also patch `Units` on detail endpoints
  where the cluster UUID is unknown until query time. Affects container,
  namespace, PVC, snapshot, node utilization, quota, and history endpoints.

### Changed

- **Calendar-accurate monthly hours for savings extrapolation
  ([#316](https://github.com/pgarciaq/ros-ocp-backend/issues/316)):**
  Replace the fixed `730` hours/month constant with `HoursInMonth(year, month)`
  which returns `daysInMonth × 24` for the current calendar month. Affects
  container, node, VM, namespace, and quota savings. PVC and snapshot savings
  (which use flat monthly rates) are unaffected. Supersedes
  [ADR-0182](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0182-monthly-savings-730-hours.md);
  see [ADR-0326](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0326-calendar-accurate-monthly-hours.md).

### Fixed

- Fix snapshot `notification_codes` NULL for active classification ([#317](https://github.com/pgarciaq/ros-ocp-backend/issues/317))

- **`-race` OOM in engine sub-package test binaries:** Moved integration tests
  that depend on `internal/testutil` (testcontainers, Docker SDK) out of
  `internal/engine/pvc/` and `internal/engine/quota/` into the engine root test
  package. This drops pvc test deps from 578→437 and quota from 729→599,
  preventing OOM when compiled with `-race`. The gpu, vm, and snapshot
  sub-packages still import testutil due to tests that require unexported
  function access.

### Changed

- **Unified category classification across containers, namespaces, and nodes
  ([#358](https://github.com/pgarciaq/ros-ocp-backend/issues/358)):**
  Replaced fragmented boolean flags with a single `category` column for all
  resource types. Container and namespace recommendations now include `idle`
  and `zombie` as category values (previously only available via `idle_state`).
  Node recommendations replace `is_underutilized` and `is_overcommitted`
  booleans with a unified `category` column using priority ordering:
  `idle > overcommitted > stranded_cpu > stranded_memory > underutilized > optimized`.
  API filters `filter[idle_state]` (containers/namespaces) and
  `filter[is_underutilized]`/`filter[is_overcommitted]`/`filter[stranded_resource]`
  (nodes) are replaced by `filter[category]`. See ADR-0323.

- **Engine God-package refactoring — Phase 4: Container extraction
  ([#313](https://github.com/pgarciaq/ros-ocp-backend/issues/313)):**
  Extract container-specific recommendation logic into `internal/engine/container/`
  sub-package. Moves savings estimation, quality tracking, recommendation history,
  notifications, replica optimization, and CPU/memory recommendation functions out
  of root engine. Root engine files become thin delegates via `var = container.Func`
  and `compat.go` type aliases, preserving full backward compatibility for external
  callers. The container sub-package imports only from `engine/core` (shared types)
  and `costdata`, avoiding circular dependencies.

- **Engine God-package refactoring — Phase 3
  ([#312](https://github.com/pgarciaq/ros-ocp-backend/issues/312)):**
  Extract five domain sub-packages from root `internal/engine/`: PVC, Namespace,
  Node, Quota, and GPU. Each domain's source and test files move into their own
  sub-package (`engine/pvc/`, `engine/namespace/`, `engine/node/`, `engine/quota/`,
  `engine/gpu/`). Root engine retains orchestrators and cross-domain coordination
  while `compat.go` provides backward-compatible type/function aliases. Fixes a
  `NotificationCodeBitmap` bug where codes > 63 (e.g. `NotifSparseData = 77`) were
  silently dropped by the bitmap-limited `AppendUnique`. GPU threshold settings use
  function-variable wiring pattern to break circular imports between `engine/gpu`
  and root engine.

- **Engine God-package refactoring — Phase 2
  ([#311](https://github.com/pgarciaq/ros-ocp-backend/issues/311)):**
  Extract shared core types and algorithms into `internal/engine/core/`. Moves 15
  files (types, decay, margins, percentiles, trend, idle classification, savings,
  cost rates, explanations, notifications bitmap, category) into a new leaf package
  with zero dependencies on root engine. Root engine provides backward-compatible
  type and function aliases via `compat.go`. Sub-packages (`engine/vm/`,
  `engine/snapshot/`) continue importing root engine (aliases resolve transparently).
  Dependency graph: `engine/core ← engine (root), engine/vm, engine/snapshot`.

- **Engine God-package refactoring — Phase 1
  ([#310](https://github.com/pgarciaq/ros-ocp-backend/issues/310),
  [#307](https://github.com/pgarciaq/ros-ocp-backend/issues/307)):**
  Extracted `internal/engine/vm/` (73 files) and `internal/engine/snapshot/`
  (2 files) into domain-specific sub-packages. The root `engine` package retains
  type aliases for full backward compatibility — no import changes required in
  callers. This is Phase 1 of the multi-phase plan to break up the 245-file
  engine God package identified in adversarial review v10.

- **`ROS_INGEST_FLUSH_BATCH_SIZE` default raised to `math.MaxInt32` (effectively
  disabled) ([#264](https://github.com/pgarciaq/ros-ocp-backend/issues/264)):**
  Intermediate digest flushes are now disabled by default. The flush-and-clear
  mechanism was found to degrade recommendation quality: each flush computed
  percentiles from ~1 sample per group (due to map clearing + blind-overwrite
  upserts), producing meaningless P50/P95/P99 values. Upstream file size caps
  (nise: 100K rows, CMMO: 100 MB) bound in-flight memory to ~22–115 MB, making
  the safety mechanism unnecessary. The change simultaneously improves ingestion
  performance (1 DB flush per file instead of 20 for 10K-container clusters) and
  recommendation accuracy. The env var override remains available for
  memory-constrained environments. See ADR-0091 (revised).

- **`maxPgxBatchQueue` increased from 500 to 2000
  ([#257](https://github.com/pgarciaq/ros-ocp-backend/issues/257)):**
  Both ingestion (`pipeline.go`) and recommendation (`recommend_all.go`) batch
  queue depths raised to reduce database round-trips per flush. Memory impact
  is negligible (~1.4 MiB per batch).

- **`ROS_INGEST_FLUSH_BATCH_SIZE` default increased from 1000 to 5000
  ([#256](https://github.com/pgarciaq/ros-ocp-backend/issues/256)):**
  Superseded by [#264](https://github.com/pgarciaq/ros-ocp-backend/issues/264)
  which raised the default to `math.MaxInt32`.

- **CSV parsers now reuse record buffers
  ([#256](https://github.com/pgarciaq/ros-ocp-backend/issues/256)):**
  All 7 `csv.NewReader` call sites set `ReuseRecord = true`, reducing per-row
  `[]string` allocations during CSV parsing. Safe because all parsers copy field
  values into structs before the next `Read()`.

- **Digest partitions pre-created before manifest processing
  ([#256](https://github.com/pgarciaq/ros-ocp-backend/issues/256)):**
  `EnsureIngestPartitionsForWindow` creates digest, GPU, and node partitions for
  a 3-month window (previous, current, next month) before the file loop, avoiding
  redundant `CREATE TABLE IF NOT EXISTS` during hot-path CSV parsing.

### Removed

- **Vestigial raw usage sample tables dropped
  ([#258](https://github.com/pgarciaq/ros-ocp-backend/issues/258)):**
  `container_usage_samples` and `namespace_usage_samples` tables removed via
  migration 000172. These tables had no remaining read path after ADR-0292
  replaced query-time boxplots with digest-based percentile-band plots.
  `ROS_SAMPLE_RETENTION_DAYS` environment variable removed. Retention sweep,
  source cleanup, and config validation no longer reference these tables.

### Fixed

- **Container recommendation digest query no longer hits `statement_timeout`
  ([#263](https://github.com/pgarciaq/ros-ocp-backend/issues/263)):**
  `RecommendWorkloadsStreaming` now buffers all digest rows in memory via
  `loadDigestRows()` inside a transaction that uses the ingest statement
  timeout (120s) instead of the API default (25s). The transaction is committed
  and the DB connection released before recommendation processing begins,
  eliminating TCP backpressure timeouts on large clusters. A new covering index
  `idx_daily_container_digests_recommend` on the digest ORDER BY columns removes
  the external merge sort that contributed to slow query plans.

- **Won't Fix / Deferred decisions recorded in docs/adr/ (ARV-15,
  [#251](https://github.com/pgarciaq/ros-ocp-backend/issues/251)):**
  Seven architectural decisions (PROF-1, PROF-4, PERF-02, PERF-07, PERF-08,
  PERF-09, PERF-10) marked "Won't Fix" or "Deferred" during performance audits
  now have corresponding ADR entries (0311–0317) with status "Rejected" or
  "Deferred", linking to the audit sections and explaining the rationale.

- **CSV helper function naming consolidated (ARV-16,
  [#252](https://github.com/pgarciaq/ros-ocp-backend/issues/252)):**
  Removed duplicate `optionalInt64Str`, `optionalInt32Str`, `optionalIntPtrStr`
  from `utils.go` — they were byte-for-byte identical to `optionalInt64CSV`,
  `optionalInt32CSV`, `optionalIntCSV` in `csv_helpers.go`. Rewired 27 call
  sites. Added doc comment explaining the `float32` vs `float64` variant
  distinction (precision semantics, not arbitrary duplication).

- **Compile-time column count guard for positional scan (ARV-13,
  [#249](https://github.com/pgarciaq/ros-ocp-backend/issues/249)):**
  `nativeDetailSelect` (~82 SQL columns) and `scanNativeContainerRowsNoSort`
  must stay in lockstep, but mismatches only fail at runtime with a live DB.
  Added `TestNativeDetailSelectColumnCount` that counts comma-separated column
  tokens in the SQL constant and asserts equality — runs without PostgreSQL.

- **computeVariation negative half-integer rounding now tested (ARV-14,
  [#250](https://github.com/pgarciaq/ros-ocp-backend/issues/250)):**
  The negative branch `(diff - current/2) / current` was only exercised by the
  `-50%` case (exact integer, no rounding). Added `{3,2,-33}` and `{6,5,-17}`
  test cases to cover the non-trivial rounding boundary.

- **CI lint for bare SET statement_timeout outside AfterConnect (ARV-17,
  [#253](https://github.com/pgarciaq/ros-ocp-backend/issues/253)):**
  The pool's `AfterConnect` hook uses session-level `SET statement_timeout` to
  establish the default timeout for every connection. If other code accidentally
  uses bare `SET` instead of `SET LOCAL`, it permanently changes the connection's
  timeout for all subsequent queries on that pooled connection (layered-trust
  hazard). Added `TestNoBareSETStatementTimeout` lint test that scans
  `internal/db/` for any bare `SET statement_timeout` outside the `setStatementTimeout`
  function, catching violations at test time before they reach production.

- **sync.Pool scratch buffers capped to prevent GC pressure (ARV-10,
  [#246](https://github.com/pgarciaq/ros-ocp-backend/issues/246)):**
  `cvScratch.spareInner` accumulated cleared maps without limit during burst
  reconciliations (24+ hours of data), and `weightedDigestScratch.pairs` grew
  permanently after processing large payloads. Both persisted in the pool until
  GC eviction, contributing to heap pressure spikes. Added caps: `spareInner` at
  32 entries, `pairs` at 512 capacity (reset to 128 when exceeded).

- **Autovacuum settings relaxed for INSERT-only quality tables (ARV-11,
  [#247](https://github.com/pgarciaq/ros-ocp-backend/issues/247)):**
  Migration 000168 applied `autovacuum_vacuum_scale_factor=0.05` to quality
  partitions that are INSERT-only — vacuum found no dead tuples, causing wasted
  I/O. `autovacuum_analyze_scale_factor=0.02` triggered ANALYZE after every
  reconcile cycle. New migration resets vacuum to default (freeze duty handled by
  `autovacuum_vacuum_insert_scale_factor`) and raises analyze to 0.05.
  Additionally, `ensureEntityQualityPartitions()` now sets reloptions on newly
  created partitions so they don't silently revert to defaults.

- **`sanitizeCSVRow` in-place mutation accepted as safe (ARV-12):**
  `sanitizeCSVRow` mutates the caller's `[]string` slice in-place rather than
  returning a copy. Reviewed and accepted — all call sites pass fresh
  `[]string{...}` literals constructed immediately before the call, so no
  aliasing risk exists. No code change required.

- **Fleet heatmap cache split from fleet summary cache (ARV-9,
  [#245](https://github.com/pgarciaq/ros-ocp-backend/issues/245)):**
  The fleet heatmap LRU cache shared `ROS_FLEET_SUMMARY_CACHE_CAPACITY` with the
  fleet summary cache. Heatmap entries are much larger (~200 bytes × max nodes vs
  ~1 KB for summary entries), so raising the shared config for more summary entries
  disproportionately increased heatmap memory. Added separate
  `ROS_FLEET_HEATMAP_CACHE_CAPACITY` (default 128, down from the shared 256).
  Documented memory implications per `ROS_FLEET_HEATMAP_MAX_NODES` setting.

- **GPU model_name label cardinality capped (ARV-8,
  [#244](https://github.com/pgarciaq/ros-ocp-backend/issues/244)):**
  `rosocp_gpu_model_unrecognized_total` was a `CounterVec` keyed by raw
  (truncated) GPU model strings. Every unique model name created a new
  Prometheus time series that was never garbage-collected, causing unbounded
  memory growth on long-running deployments with GPU diversity. Replaced with a
  plain `Counter` (no labels). Specific model strings are available in
  application logs (`gpu_metadata: unrecognized GPU model`, WARN, once per model
  per process lifetime). Updated Grafana dashboard, monitoring docs, runbooks,
  GPU catalog docs, CONTRIBUTING.md, and docs-site.

- **Namespace fallback: remove LIMIT 500, add TOCTOU retry (ARV-7,
  [#243](https://github.com/pgarciaq/ros-ocp-backend/issues/243)):**
  `getNativeNamespaceByIDFallback()` scanned `DISTINCT (cluster_uuid,
  namespace_name)` with `LIMIT 500`, causing silent 404s for orgs with >500
  cluster×namespace pairs. Removed the LIMIT and scoped the fallback to
  `WHERE namespace_id IS NULL` (only pre-migration rows need the scan). Added
  a TOCTOU retry of the primary indexed lookup after the fallback scan, matching
  the pattern established in `ResolveQuotaKeyByID`.

- **Quota trend and OOM timeline get heavy statement timeout (ARV-6,
  [#242](https://github.com/pgarciaq/ros-ocp-backend/issues/242)):**
  `QueryQuotaTrend` and `QueryOOMTimeline` were omitted from the DB-001
  `WithHeavyStatementTimeout` upgrade. Both query digest tables that grow
  proportionally with cluster uptime and used only the 25s session-level default.
  Wrapped both handlers in `WithHeavyStatementTimeout` and changed the model
  functions to accept `db.QueryRower` (interface satisfied by both `*pgxpool.Pool`
  and `pgx.Tx`).

- **Namespace detail fallback uses positional scan (ARV-5,
  [#241](https://github.com/pgarciaq/ros-ocp-backend/issues/241)):**
  `getNativeNamespaceByIDFallback()` still used GORM `.Find()` with reflection
  to scan `NativeNamespaceRow` (56+ fields), while the primary path used
  positional `.Rows()` + `scanNativeNamespaceRowsNoSort()`. Converted the
  fallback to match, eliminating the last GORM reflection scan in the namespace
  detail path and ensuring column alignment tests cover both code paths.

- **pprof security hardening (ARV-4,
  [#240](https://github.com/pgarciaq/ros-ocp-backend/issues/240)):**
  Removed `pprof.Cmdline` handler (leaks full process argument list). Extracted
  shared `internal/debug` package to eliminate the 5-vs-6 route asymmetry between
  the API server (Echo) and processor/poller (`net/http`). Documented
  `ROS_ENABLE_PPROF` in the operations configuration reference.

- **Category fields now returned in API responses (ARV-1,
  [#237](https://github.com/pgarciaq/ros-ocp-backend/issues/237)):**
  `category`, `category_cpu`, and `category_memory` columns were present in the
  database and Go structs but missing from the native SQL `SELECT` constants
  (`nativeDetailSelect` for containers, `nativeNSSelect` for namespaces). The
  positional scanner skipped them, so API responses always returned empty values.
  Added all three columns to both SELECT constants and updated the four positional
  `Scan` call sites to match. Column alignment tests updated with new sentinel
  values to prevent future regressions.

- **Remove `DEBUG_SAVINGS` log noise from hot API path (ARV-3,
  [#239](https://github.com/pgarciaq/ros-ocp-backend/issues/239)):**
  Two `logrus.Infof("DEBUG_SAVINGS: ...")` calls executed for every container
  recommendation in the list API, producing thousands of log lines per request
  on large tenants and leaking financial data (`savings_cents`) at Info level.
  Removed both lines.

- **Partition DROP lock convoy prevention (ARV-2,
  [#238](https://github.com/pgarciaq/ros-ocp-backend/issues/238)):**
  `SweepPartitionedTables` now wraps each `DROP TABLE` in a transaction with
  `SET LOCAL lock_timeout = '2s'`. Previously, if a concurrent API query held
  `AccessShareLock` on a partition, the DROP would block (up to 25s statement
  timeout) and its pending `AccessExclusiveLock` would queue all subsequent
  reads — a lock convoy. Now the DROP fails fast and retries on the next daily
  sweep. Also switched to `pgx.Identifier{}.Sanitize()` for secure identifier
  quoting.

- **`requireXRHID` defense-in-depth fix:** The identity extraction helper returned
  `nil` error after writing a 401 response (because `c.JSON()` returns nil on
  success). All ~50 handler callers would continue executing past the auth check
  and panic on nil `db.Pool`. Now returns `echo.ErrUnauthorized` so callers stop.
  Mitigated in production by middleware, but this makes each handler self-protecting.
- **`classifySnapshot` nil semantics:** Returned `[]int16{}` (empty non-nil slice)
  for active snapshots instead of `nil` (no notifications). Corrected to return nil.
- **Runtime partition reloptions inheritance:** New monthly partitions created by
  `EnsureHourlyNodeDigestPartitions` / `EnsureHourlyVMDigestPartitions` now receive
  `autovacuum_vacuum_scale_factor=0.05`, `autovacuum_analyze_scale_factor=0.02`,
  and `fillfactor=85` via `ALTER TABLE SET` immediately after creation.

### Added

- **pprof profiling support:** Set `ROS_ENABLE_PPROF=true` to expose Go pprof
  endpoints (`/debug/pprof/`) on the internal Prometheus/metrics port. Gated by
  env var (default off), blocked by security enforcement in production (CM-7).
  Use with `kubectl port-forward` for CPU/memory profiling of live pods.

### Performance

- **Database tuning migrations (audit v3, batch 1):**
  Autovacuum and storage parameter tuning for 9 high-write tables, plus a partial
  index for GPU timeslicing cross-ref lookups.
  - `autovacuum_vacuum_scale_factor=0.05` on all 9 tables (4× more frequent vacuum)
  - `fillfactor=85` on 4 UPSERT/UPDATE-heavy tables (enables HOT updates)
  - Partial index on `recommendation_sets` for `has_gpu=true AND time_slicing_node<>''`
    eliminates full-table scan in `LoadPersistedGPUTimeslicingCrossRefs`
  - ([#195](https://github.com/pgarciaq/ros-ocp-backend/issues/195),
    [#197](https://github.com/pgarciaq/ros-ocp-backend/issues/197),
    [#198](https://github.com/pgarciaq/ros-ocp-backend/issues/198))

- **13 performance quick wins from audit v3:**
  Implemented the highest-ROI optimizations from the native engine performance audit.
  - **Engine/ingestion:** PVC decay weight lookup table eliminates ~135k `math.Exp` calls
    ([#188](https://github.com/pgarciaq/ros-ocp-backend/issues/188));
    integer `hourKey` comparison avoids `time.Date` allocations
    ([#204](https://github.com/pgarciaq/ros-ocp-backend/issues/204));
    pre-allocated VM accumulator slices
    ([#189](https://github.com/pgarciaq/ros-ocp-backend/issues/189));
    `sync.Map` partition DDL cache
    ([#190](https://github.com/pgarciaq/ros-ocp-backend/issues/190));
    capacity hint on GPU writes slice
    ([#191](https://github.com/pgarciaq/ros-ocp-backend/issues/191))
  - **Database writes:** `pgx.Batch` for GPU timeslicing cross-ref UPDATEs
    ([#186](https://github.com/pgarciaq/ros-ocp-backend/issues/186))
    and history INSERTs
    ([#192](https://github.com/pgarciaq/ros-ocp-backend/issues/192));
    dynamic WHERE clause eliminates non-sargable OR pattern
    ([#193](https://github.com/pgarciaq/ros-ocp-backend/issues/193))
  - **API handlers:** Heavy statement timeouts on all expensive endpoints
    (fleet heatmap, snapshot cost-by-type, node/VM hourly, GPU timeslicing history)
    ([#185](https://github.com/pgarciaq/ros-ocp-backend/issues/185),
    [#199](https://github.com/pgarciaq/ros-ocp-backend/issues/199),
    [#209](https://github.com/pgarciaq/ros-ocp-backend/issues/209),
    [#221](https://github.com/pgarciaq/ros-ocp-backend/issues/221));
    hard 90-day date range cap on OOM timeline and quota trend
    (in addition to `MaxLookbackDays`)
    ([#200](https://github.com/pgarciaq/ros-ocp-backend/issues/200),
    [#228](https://github.com/pgarciaq/ros-ocp-backend/issues/228));
    max 20 bucket boundaries
    ([#213](https://github.com/pgarciaq/ros-ocp-backend/issues/213));
    CSV formula-injection sanitization on all 6 CSV export handlers
    ([#203](https://github.com/pgarciaq/ros-ocp-backend/issues/203),
    [#229](https://github.com/pgarciaq/ros-ocp-backend/issues/229))

- **Hourly digest retention via partition DROP (DB-002,
  [#231](https://github.com/pgarciaq/ros-ocp-backend/issues/231)):**
  Switched `hourly_node_digests` and `hourly_vm_digests` retention from
  row-level DELETE to `SweepPartitionedTables` (partition DROP). Eliminates
  per-row WAL entries and dead-tuple vacuum overhead. Monthly granularity keeps
  at most one extra partial month, consistent with all other partitioned tables.

- **Quota recommendation O(1) lookup (PERF-01):**
  Added deterministic `quota_id` (UUID v5) column and index to
  `quota_recommendation_sets`. The quota trend endpoint now resolves quota keys
  via indexed lookup instead of scanning all rows. Existing rows are backfilled
  automatically by the next reconciliation UPSERT (~5 min after migration).
  Includes a retry on the indexed path to handle the TOCTOU window during
  the backfill transition.

- **Integer ceiling for replica optimization (REPLICA-1):**
  Replaced `math.Ceil(float64/float64)` with pure integer arithmetic
  `(a + b - 1) / b` in `ComputeRecommendedReplicas`. Eliminates float64
  conversions, removes the `math` import, and avoids any floating-point
  rounding edge cases. Semantically equivalent for all positive inputs.

- **Integer rounding for variation calculation (DIGEST-2):**
  Replaced `math.Round(float64/float64 * 100)` with pure integer arithmetic
  in `computeVariation`. Uses banker-style `(diff*100 + current/2) / current`
  for positive values (and symmetric for negative). Removes the last `math`
  import from `recommend_all.go`. Semantically equivalent for all inputs.

### Security

- **Graduated production security enforcement ([#168](https://github.com/pgarciaq/ros-ocp-backend/issues/168)):**
  Startup now validates RBAC, DB TLS, Kafka TLS, dev token absence, CSV allowlist,
  and internal endpoint auth. Enforcement follows a three-tier model aligned with
  FedRAMP Shared Responsibility:
  - **None** (`DEVELOPMENT=true`): all checks skipped — zero developer friction
  - **Warn** (on-prem default): findings logged as `SECURITY WARNING`; process continues
  - **Fatal** (Clowder/SaaS or `ROS_SECURITY_ENFORCE=true`): process exits on any violation
  
  Additionally, `DEVELOPMENT=true` + `ACG_CONFIG` (Clowder) always fatals to prevent
  dev mode inside the FedRAMP authorization boundary. New env var: `ROS_SECURITY_ENFORCE`.
  Addresses FedRAMP controls AC-3, SC-8, CM-6, IA-3, SI-10.
  See [`docs/operations/security-enforcement.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/security-enforcement.md).

- **CSV formula injection sanitization ([#170](https://github.com/pgarciaq/ros-ocp-backend/issues/170)):**
  All CSV export endpoints now sanitize cell values against spreadsheet formula
  injection (CSV injection). Cells starting with `=`, `+`, `-`, `@`, `\t`, or
  `\r` are prefixed with a single quote to prevent formula execution when opened
  in Excel, LibreOffice, or Google Sheets. Applied as defense-in-depth across all
  9 CSV generators (container, namespace, PVC, quota, cluster quota, fleet savings,
  GPU MIG, node GPU, machineset, snapshot recommendations). Reference: OWASP CSV
  Injection, FedRAMP SI-10.

## [1.0.0-phase16] — 2026-07-02 — Phase 16: Multi-GPU Awareness and Node GPU Count

**Branch:** `pgarciaq-rosocp-superpowers-phase16`

### Added

- **Kafka commit-on-panic rationale documented ([#164](https://github.com/pgarciaq/ros-ocp-backend/issues/164)):**
  Both sequential and parallel consumer panic recovery sites now have inline
  documentation explaining why committed (skipped) messages are the correct
  strategy: panics indicate malformed data that would panic again on retry,
  while transient failures surface as errors handled by Kafka redelivery.

- **Rate limiter: configurable TTL, exported sentinel constant, health endpoint bypass test ([#160](https://github.com/pgarciaq/ros-ocp-backend/issues/160), [#163](https://github.com/pgarciaq/ros-ocp-backend/issues/163), [#165](https://github.com/pgarciaq/ros-ocp-backend/issues/165)):**
  Bucket expiry is now configurable via `ROS_API_RATE_LIMIT_EXPIRES_MINUTES`
  (default 5). The `__unknown_org__` sentinel value is exported as
  `middleware.UnknownOrgSentinel` for test consistency. Integration test
  confirms `/healthz`, `/readyz`, `/status` are excluded from rate limiting
  (registered before the v1 middleware group).

- **S3 readiness SSRF filter hardened: private ranges, DNS resolution, https-only ([#159](https://github.com/pgarciaq/ros-ocp-backend/issues/159), [#166](https://github.com/pgarciaq/ros-ocp-backend/issues/166)):**
  `validateS3Endpoint` now: (1) blocks all RFC 1918/4193 private ranges,
  IPv6 loopback/link-local, and link-local multicast addresses; (2) resolves
  hostnames via DNS and validates each resolved IP against the blocklist
  (defeating DNS rebinding); (3) requires `https://` in production — `http://`
  is only allowed when `DEVELOPMENT=true` for local MinIO/LocalStack usage.

- **InBusinessHours overnight schedule respects day boundaries ([#162](https://github.com/pgarciaq/ros-ocp-backend/issues/162)):**
  For overnight schedules (e.g., 22:00–06:00) configured for specific days,
  the post-midnight portion is now correctly attributed to the previous
  calendar day's shift. Previously, a "Monday 22:00–06:00" schedule would
  reject "Tuesday 03:00" because Tuesday wasn't in the allowed days list,
  even though that time is part of Monday's night shift.

- **process*CSVNative functions propagate context ([#161](https://github.com/pgarciaq/ros-ocp-backend/issues/161)):**
  All 6 `process*CSVNative` test-helper functions now accept `ctx context.Context`
  as their first parameter, eliminating hidden `context.Background()` calls.
  This ensures cancellation can propagate through these paths and makes the code
  consistent with the production dispatch path which already threads context.

- **DB singleton uses atomic.Pointer to eliminate data race ([#158](https://github.com/pgarciaq/ros-ocp-backend/issues/158)):**
  Replaced `sync.Once` reassignment in test helpers (`SetForceTestPool`,
  `SuspendForceTestPool`) with `atomic.Pointer[pgxpool.Pool]` and an
  `atomic.Bool` suppression flag. Production hot path (`GetPool`) retains ~1ns
  fast-path cost (single atomic load) while test state transitions are now
  race-free. Previously reassigning `sync.Once` structs was a data race under
  Go's memory model.

- **Fleet heatmap validates `term` parameter ([#154](https://github.com/pgarciaq/ros-ocp-backend/issues/154)):**
  The `filter[term]` parameter is now validated against the `short|medium|long`
  allowlist. Invalid values return HTTP 400 instead of silently producing empty
  results and polluting the LRU cache with bogus keys.

- **Rate limiter uses shared bucket for empty org_id ([#156](https://github.com/pgarciaq/ros-ocp-backend/issues/156)):**
  When identity has no `org_id`, the rate limiter now uses a fixed sentinel key
  (`__unknown_org__`) instead of the client IP. This prevents X-Forwarded-For
  spoofing from bypassing rate limits. Also sets `Echo.IPExtractor` to
  `ExtractIPFromXFFHeader()` for correct proxy-aware IP resolution.

- **HTTP server hardened with full timeout set ([#155](https://github.com/pgarciaq/ros-ocp-backend/issues/155)):**
  Added configurable `ReadTimeout` (default 60s), `WriteTimeout` (default 120s),
  and `IdleTimeout` (default 120s) to the API `http.Server`. Previously only
  `ReadHeaderTimeout` was set, leaving the server vulnerable to slow-loris attacks
  and idle connection accumulation.

- **Ingest path threads ctx for graceful shutdown ([#153](https://github.com/pgarciaq/ros-ocp-backend/issues/153)):**
  All `run*Recommendations` functions now accept a `context.Context` parameter
  propagated from the Kafka handler's shutdown-aware context. Previously, each
  function created `context.Background()`, causing in-flight DB transactions to
  ignore SIGTERM and block pod shutdown beyond `terminationGracePeriodSeconds`.

- **Fleet heatmap cache key includes cluster filter ([#148](https://github.com/pgarciaq/ros-ocp-backend/issues/148)):**
  The `clusterFilter` query parameter is now part of the LRU cache key. Previously,
  filtered and unfiltered requests shared the same cache entry, causing intra-org
  data inconsistency when different users applied different cluster filters.

- **Overnight business hours schedule support ([#149](https://github.com/pgarciaq/ros-ocp-backend/issues/149)):**
  `InBusinessHours` now handles wrap-around schedules (e.g., 22:00–06:00) where
  `startTime > endTime`. Previously, overnight schedules never matched, silently
  classifying all data as outside business hours and overstating savings estimates.

- **DB/Pool singletons use sync.Once ([#150](https://github.com/pgarciaq/ros-ocp-backend/issues/150)):**
  `GetPool()` and `GetDB()` initialization is now protected by `sync.Once`, preventing
  a data race when multiple goroutines (e.g., parallel Kafka workers) call them
  concurrently during startup.

- **KafkaMsg Files/Object_keys length bounded ([#151](https://github.com/pgarciaq/ros-ocp-backend/issues/151)):**
  Added `max=1000` validator tags to `Files` and `Object_keys` slices. Messages
  exceeding this limit are rejected as invalid, preventing resource exhaustion
  from malformed Kafka messages with thousands of file entries.

- **S3 readiness endpoint SSRF validation ([#152](https://github.com/pgarciaq/ros-ocp-backend/issues/152)):**
  The `/readyz` S3 health check now validates `ROS_READINESS_S3_ENDPOINT` against
  restricted addresses (localhost, link-local, metadata endpoint) before making
  requests, consistent with the CSV download SSRF protections.

- **Panic recovery in Kafka worker goroutines ([#147](https://github.com/pgarciaq/ros-ocp-backend/issues/147)):**
  Added `recover()` blocks in both `wrapHandlerWithInFlight` (sequential consumer)
  and the parallel worker goroutines. A panic in a message handler now logs the
  full stack trace, increments `rosocp_kafka_handler_panics_total` Prometheus counter,
  commits the message (poison-message semantics), and allows the goroutine to
  continue processing. This prevents consumer crashes and `WaitGroup` leaks that
  could deadlock graceful shutdown.

- **CloudWatch credentials no longer exposed in process environment ([#146](https://github.com/pgarciaq/ros-ocp-backend/issues/146)):**
  Replaced `os.Setenv("AWS_ACCESS_KEY_ID", ...)` / `os.Setenv("AWS_SECRET_ACCESS_KEY", ...)`
  with direct credential injection via `credentials.NewStaticCredentials` passed through
  the `*aws.Config` parameter to the CloudWatch hook. Credentials are now scoped to the
  AWS session and are not visible in `/proc/self/environ` or inherited by child processes.

- **Per-org API rate limiting ([#37](https://github.com/pgarciaq/ros-ocp-backend/issues/37)):**
  Added opt-in per-organization token bucket rate limiter using Echo's built-in middleware.
  Configured via environment variables: `ROS_API_RATE_LIMIT_ENABLED` (default `false`),
  `ROS_API_RATE_LIMIT_RPM` (default 60), `ROS_API_RATE_LIMIT_BURST` (default 30).
  Returns HTTP 429 with JSON body when exceeded. Prometheus counter
  `rosocp_rate_limited_requests_total` tracks denied requests.

- **Fleet heatmap safety limit ([#144](https://github.com/pgarciaq/ros-ocp-backend/issues/144)):**
  Added configurable max-node cap (`ROS_FLEET_HEATMAP_MAX_NODES`, default 1000) to the
  fleet heatmap endpoint. Queries now include a `LIMIT` clause to prevent unbounded memory
  allocation for large fleets. When the limit is reached, a `meta.warnings` array indicates
  truncation and suggests filtering by cluster.

- **Fleet heatmap scan error tracking ([#145](https://github.com/pgarciaq/ros-ocp-backend/issues/145)):**
  Row scan failures are now counted and reported in `meta.warnings` (e.g., "2 rows could
  not be read") instead of being silently skipped. A Prometheus counter
  (`rosocp_fleet_heatmap_scan_errors_total`) enables alerting on schema drift after migrations.

- **Node GPU count ([#32](https://github.com/pgarciaq/ros-ocp-backend/issues/32)):**
  Added `node_gpu_count` column to `daily_node_digests` table (migration 166).
  Ingestion now parses the `node_allocatable_gpu_count` column from the operator's
  ROS container CSV and stores the maximum value per node-day. The field is exposed
  in node recommendation list and detail API responses as `node_gpu_count`.

- **Multi-GPU container awareness ([#30](https://github.com/pgarciaq/ros-ocp-backend/issues/30)):**
  Added `gpu_count` column to `gpu_container_digests` table (migration 167).
  Ingestion now parses the `gpu_uuid` column from the operator CSV and counts
  distinct GPU UUIDs per container-day to derive `gpu_count`. The GPU MIG
  recommendation engine skips MIG downsizing for containers using multiple GPUs
  (`gpu_count > 1`) and emits notification code 78 (`NotifGPUMultiDevice`).
  `gpu_count` is exposed in GPU MIG recommendation API responses.

## [1.0.0-phase15] — 2026-07-02 — Phase 15: Pagination, Sorting, and Savings Display Fixes

**Branch:** `pgarciaq-rosocp-superpowers-phase15`

### Added

- **Fleet Recommendation History Explorer UI ([#130](https://github.com/pgarciaq/ros-ocp-backend/issues/130)):**
  New "History" top-level tab in the Optimizations page (koku-ui) that displays a
  paginated, sortable, filterable table of all recommendation snapshots across the fleet.
  Filters include cluster, project, workload, container, term, engine, and date range
  (defaults to last 30 days). Supports CSV export via `format=csv` query parameter.
  Advanced `expl_*` explanation columns are hidden by default with a toggle to reveal them.
  Implemented as a Module Federation remote component in koku-ui-ros loaded by koku-ui-hccm.

- **Container Recommendation History Chart ([#49](https://github.com/pgarciaq/ros-ocp-backend/issues/49)):**
  Exposed all 21 `expl_*` explanation columns in `GET /recommendations/openshift/history`
  response. These columns (data days, decay half-life, CPU/memory cost/perf percentiles,
  usage statistics, adaptive margins, trend slopes, OOM counts, floor flags, idle state)
  provide rich context for recommendation drift visualization. Also added these columns
  to CSV export. No migration needed — columns already existed in `recommendation_history`.

### Fixed

- **Term enum bug in history endpoints ([#49](https://github.com/pgarciaq/ros-ocp-backend/issues/49)):**
  `GET /history` and `GET /gpu/timeslicing/history` now normalize incoming `term`
  filter values via `NormalizeRecommendationTermFilter` and emit canonical forms
  (`short_term`, `medium_term`, `long_term`) in responses via `termToAPI()` converters.
  Previously these endpoints accepted/returned raw DB values (`short`, `medium`, `long`)
  which broke frontend filtering that uses ADR-0069 canonical terms.

- **Persist GPU MIG recommendations for full SQL pagination ([#102](https://github.com/pgarciaq/ros-ocp-backend/issues/102)):**
  Replaced the per-request GPU MIG enrichment loop (`gpu_enrichment.go`) with a
  persisted `gpu_mig_recommendation_sets` table populated during the background
  engine cycle. The MIG list handler now reads directly from SQL with full keyset
  pagination, sorting (`cluster`, `namespace`, `confidence`, `gpu_idle_state`,
  `term`), and filtering (`term`, `gpu_idle_state`, `cluster`, `namespace`,
  `workload`). Provides exact `meta.count` via `COUNT(*)`. Grouped queries
  (`group_by[cluster]`, `group_by[project]`) are also SQL-backed. Migration
  `000165` creates the table with composite primary key and keyset indexes.
  Retention sweep added to the GPU plugin.

- **Node Request vs Usage Gap Chart ([#23](https://github.com/pgarciaq/ros-ocp-backend/issues/23)):**
  Visual Insights chart showing the gap between aggregate resource requests and
  actual P95 usage on nodes. Exposes `max_cpu_requests_mc` and `max_mem_requests_kib`
  from `daily_node_digests` on the node detail endpoint. Frontend renders two area
  charts (CPU/Memory) where the shaded gap between the request line and usage line
  highlights overcommitted resources. No migration needed — columns already existed
  since migration 000052.

- **Savings Waterfall Dashboard ([#25](https://github.com/pgarciaq/ros-ocp-backend/issues/25)):**
  Horizontal bar chart in the Efficiency tab showing potential monthly savings
  broken down by optimization category (Container, GPU, Node, PVC, Snapshot, VM).
  Uses the existing `/recommendations/openshift/savings-summary` endpoint's
  `by_plugin` field. Bars are sorted by absolute magnitude, with positive savings
  shown in blue and negative savings in red. Gated behind the
  `ROS_VISUAL_INSIGHTS_ENABLED` Unleash feature toggle. Implemented in
  `koku-ui-ros` as a federated module (`SavingsWaterfallChart`).

- **Per-pod CV for StatefulSet replica confidence ([#116](https://github.com/pgarciaq/ros-ocp-backend/issues/116)):**
  Phase 2 of replica count optimization. Computes the coefficient of variation
  (CV) of per-pod CPU usage across hourly buckets and stores it as `cpu_usage_cv_bp`
  (basis points, 0-10000) on `daily_container_digests`. StatefulSet confidence now
  uses this direct asymmetry measure when available (CV < 15% = high, 15-30% = medium,
  > 30% = low), falling back to the Phase 1 P50/P95 spread heuristic when pod
  identity is unavailable.

- **Max usage columns on daily_node_digests ([#107](https://github.com/pgarciaq/ros-ocp-backend/issues/107)):**
  Added `cpu_usage_max_mc` and `mem_usage_max_kib` columns to `daily_node_digests`.
  These store the highest single hourly aggregate CPU/memory usage for the day,
  complementing the existing P50 and P95 percentiles. Nullable for backward
  compatibility — no backfill required. Exposed on the node detail API
  (`GET /recommendations/openshift/nodes/{node}`) within `daily_digests[]`.

- **Cold-start null state support ([#59](https://github.com/pgarciaq/ros-ocp-backend/issues/59)):**
  Added `min_data_days` field to the response `meta` of all list endpoints
  (containers, namespaces, nodes, node GPU time-slicing, PVCs). The value is
  read from the term configuration for the active term (defaulting to the
  "medium" term when no `filter[term]` is specified). This enables the UI to
  detect cold-start conditions (when `data_days_available < min_data_days`)
  and show an informative empty state instead of a generic "no results" page.
  Added `MinDataDaysForTerm` helper to `internal/engine/term_config.go` with
  unit tests. Updated OpenAPI spec with the new field across all list meta schemas.

- **PVC and VM recommendation quality metrics (Tier 1 of [#117](https://github.com/pgarciaq/ros-ocp-backend/issues/117)):**
  Generalized quality metrics to PVC and VM entity types. New database tables
  `pvc_recommendation_quality` and `vm_recommendation_quality` (partitioned by
  `measured_at`), with automatic partition management and 90-day retention.
  Engine logic computes stability (old vs new recommendation comparison),
  adoption detection (current allocation ≈ old recommendation), and
  entity-specific signals: `days_above_threshold` for PVCs (days where
  usage/capacity > 95%) and `saturation_days` for VMs (days where CPU or
  memory utilization > 95% of allocated). Quality metrics are written after
  each recommendation cycle in both the ingestion and threshold-recalculation
  pipelines. New API endpoints: `GET /quality/containers` (canonical path for
  existing container quality), `GET /quality/pvcs`, `GET /quality/vms` — all
  with pagination, sorting, filtering, RBAC, and CSV export. The existing
  `/quality` endpoint remains as a backward-compatible alias.

- **GPU MIG and Snapshot recommendation quality metrics (Tier 2 of [#117](https://github.com/pgarciaq/ros-ocp-backend/issues/117)):**
  Extended quality metrics to GPU MIG and Snapshot entity types. New database
  tables `gpu_mig_recommendation_quality` and `snapshot_recommendation_quality`
  (partitioned by `measured_at`), with automatic partition management and 90-day
  retention. GPU MIG quality computes binary stability (same/different MIG profile),
  adoption (current profile matches old recommended profile), and contention days
  (days where `sm_active_max` ≥ 95% in GPU digests). Snapshot quality detects
  adoption by tracking snapshots that disappear from inventory after receiving a
  delete/stale recommendation. Quality metrics are written before reconciliation
  deletes adopted rows. New API endpoints: `GET /quality/gpu`,
  `GET /quality/snapshots` — both with pagination, sorting, filtering, RBAC, and
  CSV export.

### Changed

- **Migrate container abandoned detection to `idle_state=zombie` classification:**
  `ClassifyIdleState` now detects zero-usage containers as zombie immediately (early zombie
  path), regardless of the 14-day observation window. `DetectAbandoned()` function removed.
  Notification code 8 (`ABANDONED_WORKLOAD`) removed — zombie containers now emit code 5
  (`IDLE_WORKLOAD`). Fleet summary `abandoned_containers` count now queries
  `idle_state = 'zombie'` instead of `notification_codes @> ARRAY[8]`. Savings recalculation
  reads `idle_state` column instead of checking for code 8. Category assignment (`category`,
  `category_cpu`, `category_memory`) is suppressed for idle/zombie containers (set to NULL).
  ([Issue #86](https://github.com/pgarciaq/ros-ocp-backend/issues/86))

### Added

- **Integration tests for hourly heatmap and VM activity endpoints:**
  Added `handlers_node_hourly_test.go` (6 tests) and `handlers_vm_hourly_test.go`
  (7 tests) covering happy-path response shapes, empty data, missing/invalid
  parameters, custom `days` param, max-days capping, and RBAC cluster filtering
  for `GET /node/{id}/hourly-utilization` and `GET /vm/hourly-activity`.
  Replica optimization response shape was verified as already well-covered by
  existing node recommendations integration tests.
  ([Issue #120](https://github.com/pgarciaq/ros-ocp-backend/issues/120))

- **Quality metrics dashboard UI (Phase 1):** New "Quality" tab on the HCCM
  Optimizations page, gated by `cost-management.koku-ui-hccm.quality-dashboard`
  Unleash flag (default off). Displays recommendation stability (line chart),
  adoption rate (area chart), OOM-after-recommendation events (bar chart), summary
  KPI cards, a sortable data table, and CSV download. Backed by the existing
  `GET /recommendations/openshift/quality` API endpoint.
  ([Issue #50](https://github.com/pgarciaq/ros-ocp-backend/issues/50))

- **Replica count optimization (Phase 1):** New recommendation type that suggests
  an optimal replica count for Deployments and StatefulSets based on per-replica
  P95 resource utilization. Adds three columns to `recommendation_sets`:
  `recommended_replicas`, `replica_confidence`, `replica_explanation`. Target
  utilization is configurable via `ROS_REPLICA_TARGET_UTILIZATION_PCT` env var
  (default 70%, valid range 10–95%). Deployments have a minimum floor of 2
  replicas (HA), StatefulSets min 1. DaemonSets are excluded. Confidence uses
  a P50/P95 CPU spread heuristic (Deployments always high; StatefulSets vary
  by spread). Savings calculation includes both per-replica sizing savings and
  replica reduction savings for freed replicas. Exposed via `replica_optimization`
  object in the container detail API response.
  ([Issue #98](https://github.com/pgarciaq/ros-ocp-backend/issues/98),
  [ADR-0309](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0309-replica-count-optimization-phase1.md))

- **Node utilization cold-start signal (`meta.data_days_available`):** The node
  utilization recommendations endpoint (`GET /recommendations/openshift/nodes`) now
  returns `data_days_available` in the response `meta` object, reporting the number
  of distinct days of `daily_node_digests` data for the queried cluster(s). The UI
  compares this against `min_data_days` from the terms API to distinguish cold-start
  (insufficient data) from genuine "no recommendations" scenarios.
  ([Issue #84](https://github.com/pgarciaq/ros-ocp-backend/issues/84))

- **`group_by` support for Node, GPU, and VM tabs:** Added `group_by[cluster]` to
  Node utilization and GPU time-slicing list endpoints; `group_by[cluster]` and
  `group_by[project]` to GPU MIG; `group_by[cluster]` and `group_by[namespace]`
  to VM recommendations. When a `group_by` parameter is present, the endpoint
  returns aggregated rows with the group key, count, and summed estimated monthly
  savings (where applicable). Follows the existing Storage/Quota group-by pattern.
  ([Issue #112](https://github.com/pgarciaq/ros-ocp-backend/issues/112))

- **VM `node` and `is_power_off_candidate` filters:** Added `filter[node]` (string) and
  `filter[is_power_off_candidate]` (boolean) query parameters to the VM recommendations
  list endpoint. Follows the same parsing patterns as existing boolean filters.
  ([Issue #108](https://github.com/pgarciaq/ros-ocp-backend/issues/108))
- **GPU MIG `workload` filter:** Added `filter[workload]` (multi-value) query parameter
  to the GPU MIG recommendations list endpoint. Uses post-fetch filtering consistent
  with existing `project` and `gpu_idle_state` filters.
  ([Issue #109](https://github.com/pgarciaq/ros-ocp-backend/issues/109))

- **Node hourly utilization heatmap API:** New `GET /recommendations/openshift/node/{id}/hourly-utilization`
  endpoint returns per-hour CPU/memory aggregates and max pod count for a specific node over
  a configurable date range (default 14 days, max 90). Used by the frontend to render
  hour-of-day × day-of-week utilization heatmaps on the node breakdown page. Includes new
  `hourly_node_digests` partitioned table (monthly range partitions on `report_date`), hourly
  aggregation in the node ingestion pipeline (reuses existing `NodeDayAccumulator` per-hour
  buckets), and retention cleanup. Gated by `ROS_VISUAL_INSIGHTS_ENABLED` and
  `ROS_HOURLY_NODE_DIGESTS_ENABLED` (both default true).
  ([Issue #16](https://github.com/pgarciaq/ros-ocp-backend/issues/16))

- **VM hourly activity heatmap API:** New `GET /recommendations/openshift/vm/hourly-activity`
  endpoint returns per-hour CPU/memory/IO aggregates for a specific VM over a configurable
  date range (default 14 days, max 90). Used by the frontend to render hour-of-day ×
  day-of-week activity heatmaps revealing idle periods. Includes new `hourly_vm_digests`
  partitioned table (monthly range partitions on `report_date`), hourly aggregation in
  the VM ingestion pipeline, and retention cleanup. Gated by `ROS_VISUAL_INSIGHTS_ENABLED`
  and `ROS_HOURLY_VM_DIGESTS_ENABLED` (both default true).
  ([Issue #13](https://github.com/pgarciaq/ros-ocp-backend/issues/13))

- **Fleet heatmap API:** New `GET /recommendations/openshift/fleet-heatmap` endpoint
  returns per-node utilization data for fleet-wide heatmap visualization. Each node
  includes a server-computed utilization band (idle/low/moderate/healthy/hot) based
  on the selected metric's p95 value and idle state. Supports `metric` (cpu/memory),
  `filter[term]`, `filter[engine]`, and `filter[cluster]` query params. Includes
  RBAC-aware caching (LRU+TTL, 5 min, 256 entries) with invalidation wired into
  recommendation ingest, savings/threshold recalculations, retention sweeps, sources
  cleanup, and business hours settings. Gated by `ROS_VISUAL_INSIGHTS_ENABLED`.
  ([Issue #24](https://github.com/pgarciaq/ros-ocp-backend/issues/24))

- **Node daily digests in detail API:** The `GET /recommendations/openshift/nodes/{node}`
  endpoint now includes a `daily_digests` array with per-day CPU and memory P50/P95
  utilization values plus allocatable capacities from the `daily_node_digests` table.
  Supports `start_date` and `end_date` query params (default: last 14 days).
  Gated by `ROS_VISUAL_INSIGHTS_ENABLED`.
  ([Issue #20](https://github.com/pgarciaq/ros-ocp-backend/issues/20))

- **GPU VRAM capacity in API responses:** Container detail, MIG recommendation,
  and GPU summary endpoints now include `total_fb_mib` (total VRAM capacity in MiB)
  from the GPU catalog. Populated automatically for all 17 recognized GPU models;
  omitted (null) for unrecognized models. Enables frontend VRAM utilization gauges
  without additional API calls.
  ([Issue #21](https://github.com/pgarciaq/ros-ocp-backend/issues/21))

- **Recommendation categories (undersized/oversized/optimized):** Container and
  namespace recommendations now include `category`, `category_cpu`, and
  `category_memory` fields classifying each recommendation based on variation
  percentage thresholds (±10% dead zone). The conservative rule applies: undersized
  wins when CPU and memory disagree. PVC, VM, and quota endpoints derive `category`
  from their existing classification fields (no new DB columns). New
  `filter[category]=undersized|oversized|optimized` query parameter supported on
  container and namespace list endpoints. Migration 000155 adds the columns and
  partial indexes.
  ([Issue #81](https://github.com/pgarciaq/ros-ocp-backend/issues/81))

- **Business-hours boxplot overlay:** Container and namespace detail endpoints now
  include an optional `business_hours_plots` field alongside the existing `plots`
  field. When business-hours digests exist, the field contains utilization percentile
  data (P50/P95/P99/Max) computed from business-hours schedule only, enabling
  side-by-side comparison on the frontend charts. Omitted when no business-hours
  data is configured.
  ([Issue #18](https://github.com/pgarciaq/ros-ocp-backend/issues/18))

- **Namespace quota headroom trend endpoint:** New
  `GET /recommendations/openshift/quota/:quota-id/trend` returns per-day quota
  hard limit vs actual used values for CPU request (millicores) and memory request
  (bytes). The gap between hard and used represents headroom. Defaults to the last
  30 days. Gated by `ROS_VISUAL_INSIGHTS_ENABLED` and the `quota` plugin.
  ([Issue #14](https://github.com/pgarciaq/ros-ocp-backend/issues/14))

- **Snapshot cost-by-type aggregation endpoint:** New
  `GET /recommendations/openshift/snapshots/cost-by-type` returns snapshot storage
  costs grouped by `recommendation_type` (orphaned, stale, active, etc.) with total
  cost in cents and count. Gated by `ROS_VISUAL_INSIGHTS_ENABLED`.
  ([Issue #19](https://github.com/pgarciaq/ros-ocp-backend/issues/19))

### Changed

- **Auto-detect SaaS mode for heavy API statement timeout:** When Clowder is
  detected (`ACG_CONFIG` set), `ROS_HEAVY_API_STATEMENT_TIMEOUT_MS` defaults to
  28000ms instead of 45000ms to stay within the ~30s ingress/gateway budget. On-prem
  deployments retain the 45000ms default. Explicit env var always overrides.
  ([Issue #44](https://github.com/pgarciaq/ros-ocp-backend/issues/44),
  [ADR-0308](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0308-auto-lower-heavy-api-timeout-saas.md))

- **GPU MIG list SQL-backed keyset pagination:** The GPU MIG recommendations
  list endpoint now delegates pagination to SQL (`ListGPUMIGKeysPage` with real
  `limit`, `offset`, and keyset `seek`) instead of fetching all keys in-memory.
  `meta.count` uses `CountGPUMIGKeys` for the total distinct-key count. Pages
  may be under-full after in-memory MIG/idle/term filtering (tracked in #102).
  ([Issue #71](https://github.com/pgarciaq/ros-ocp-backend/issues/71))

- **Consolidated hand-rolled LRU caches onto `hashicorp/golang-lru/v2`:** Replaced
  four custom bounded-LRU+TTL cache implementations (RBAC permissions, cost/effective
  rates, fleet summary, savings summary) with `expirable.NewLRU` from the hashicorp
  library already used by `termConfigCache`. Created a shared generic
  `cache.RemoveByPrefix` helper for prefix-based invalidation. Background expiry
  replaces lazy-on-read expiry. Prometheus metrics renamed from `*_evictions_total`
  to `*_removals_total`; `*_lazy_expiry_total` counters dropped. Grafana dashboard
  and documentation updated accordingly. No API or behavioral changes.
  ([Issue #95](https://github.com/pgarciaq/ros-ocp-backend/issues/95))

### Fixed

- **`filter[stale]` correctness and performance:** The `filter[stale]=true` and
  `filter[stale]=only` query parameters now work correctly and use the fast
  `org_container_keys` keyset pagination path instead of falling back to expensive
  `DISTINCT ON` queries. Previously, `filter[stale]=true` returned the same results
  as the default (broken) and `filter[stale]=only` returned zero rows due to
  contradictory `stale = false AND stale = true` predicates. Added `is_stale` column
  to `org_container_keys` so all stale/non-stale queries use the same optimized path.
  ([Issue #42](https://github.com/pgarciaq/ros-ocp-backend/issues/42),
  [ADR 0306](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0306-stale-filter-org-container-keys-column.md))

- **NULLS LAST consistency across keyset-paginated endpoints:** All `ORDER BY`
  clauses in keyset-paginated endpoints now include `NULLS LAST` for both ASC and
  DESC directions (container, PVC, snapshot, machineset). The shared
  `keysetSeekClause` and all endpoint-specific seek functions now correctly handle
  NULL sort values — when paginating through a column with NULLs (e.g.,
  `estimated_savings_cents`), rows with NULL sort values appear last and the cursor
  correctly advances through the NULL region by tie-breaker only.
  ([Issue #96](https://github.com/pgarciaq/ros-ocp-backend/issues/96))

### Added

- **VM I/O sparkline fields in daily_digests:** The VM detail endpoint now includes
  `disk_read_iops_p95`, `disk_write_iops_p95`, `disk_read_bps_p95`, and
  `disk_write_bps_p95` in each `daily_digests` item. These fields were already
  stored in the database but were dropped during API serialization. Gated by
  `ROS_VISUAL_INSIGHTS_ENABLED`. The frontend renders them as compact sparklines
  on the VM breakdown page.
  ([Issue #9](https://github.com/pgarciaq/ros-ocp-backend/issues/9))

- **Snapshot age distribution histogram endpoint:** New Visual Insights endpoint
  `GET /recommendations/openshift/snapshots/age-distribution` returns a histogram
  of snapshot counts grouped by configurable age buckets (default: <7d, 7-30d,
  30-90d, 90d+). Supports custom `bucket_boundaries` query parameter. Gated by
  `ROS_VISUAL_INSIGHTS_ENABLED`.
  ([Issue #15](https://github.com/pgarciaq/ros-ocp-backend/issues/15))

- **LRU eviction for term config cache:** Replaced the unbounded `map` + `sync.RWMutex`
  term config cache with a bounded LRU from `hashicorp/golang-lru/v2/expirable`. The
  cache now has mode-aware defaults (5 entries on-prem, 1000 SaaS) and supports LRU
  eviction alongside the existing 60s TTL. Configurable via
  `ROS_TERM_CONFIG_CACHE_MAX_ENTRIES`. New Prometheus metrics:
  `rosocp_term_config_cache_{size,hits_total,misses_total,evictions_total}`.
  ([Issue #35](https://github.com/pgarciaq/ros-ocp-backend/issues/35))

### Added (prior)

- **`org_namespace_keys` materialized table for namespace list pagination:** Namespace
  list queries now use a pre-materialized `org_namespace_keys` table for count and page
  selection (same pattern as `org_container_keys` for containers). The keys table is
  refreshed at the end of each namespace recommendation cycle and excludes stale
  namespaces. Tag-based filtering uses a GIN-indexed `resolved_tags` JSONB column.
  The DISTINCT ON fallback path is preserved for stale-only queries.
  ([Issue #33](https://github.com/pgarciaq/ros-ocp-backend/issues/33))
- **Parallel CSV file download within a manifest:** Files in a manifest payload are
  now downloaded and processed concurrently using bounded parallelism, reducing
  wall-clock ingestion time from `N × avg_download_time` to approximately
  `max(download_times)`. Concurrency is configurable via `ROS_MANIFEST_DOWNLOAD_WORKERS`
  (default 2). A startup warning is emitted when the product
  `ManifestDownloadWorkers × KafkaWorkers` exceeds `DBMaxConns - 2`, indicating
  potential connection pool exhaustion.
  ([Issue #41](https://github.com/pgarciaq/ros-ocp-backend/issues/41))

### Added (prior)

- **Kafka consumer lag metric:** New Prometheus gauges `rosocp_kafka_consumer_lag`
  (per-partition, labeled by `topic` and `partition`) and
  `rosocp_kafka_consumer_lag_total` (aggregate per topic) expose how many messages
  are pending processing. Each processor instance reports lag only for its assigned
  partitions, so `sum(rosocp_kafka_consumer_lag)` across replicas gives the correct
  cluster-wide total. Poll interval configurable via `KAFKA_LAG_POLL_INTERVAL_SECONDS`
  (default 30s). Stale partition labels are cleaned on rebalance; gauges reset on
  graceful shutdown.
  ([Issue #34](https://github.com/pgarciaq/ros-ocp-backend/issues/34))
- **OOM timeline endpoint:** New
  `GET /recommendations/openshift/containers/{id}/oom-timeline` returns per-day OOM
  kill counts for a container (sparse — only days with events). Supports optional
  `start_date` / `end_date` query parameters (default: last 6 months). Returns 404
  for unknown containers, 400 for invalid UUIDs or date ranges. Gated by
  `ROS_VISUAL_INSIGHTS_ENABLED` (default `true`). Enables frontend scatter-plot
  visualization of OOM event patterns over time.
  ([Issue #3](https://github.com/pgarciaq/ros-ocp-backend/issues/3),
  [ADR-0302](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0302-oom-timeline-endpoint.md))
- **CPU throttle trend in boxplot API:** Container boxplot responses now include an
  optional `cpuThrottle` field in each `plots_data` bucket. The field contains `p95`,
  `max` (in cores), and `format` ("cores"). Omitted when both values are zero (no
  throttling occurred). Enables frontend area charts showing throttle envelope
  alongside CPU usage. Namespace boxplots are unaffected (no throttle columns in
  `daily_namespace_digests`). New `ThrottlePlotDetails` struct and OpenAPI schema added.
  ([Issue #4](https://github.com/pgarciaq/ros-ocp-backend/issues/4))
- Deterministic recommendation `id` (UUID v5) on list and detail responses for node,
  PVC, quota, cluster quota, snapshot, and VM recommendations. Formulas match
  koku-ui client-side fallbacks (`internal/model/recommendation_ids.go`).
- **GPU MIG endpoint:** `filter[term]` support on `/recommendations/openshift/gpu/mig`
  allows filtering MIG recommendations by term (e.g. `short_term`, `medium_term`).
- **GPU time-slicing endpoint:** Node-level `classification` field added to
  time-slicing list responses, surfacing rightsized/oversized/undersized/idle state.
- **GPU cost rate configuration:** GPU-aware cost rate integration for savings
  estimations on GPU recommendation endpoints.

### Changed

- **GPU summary `timeslicing.count` aligned with list `meta.count`:** The summary
  endpoint now counts actionable persisted recommendations from
  `node_gpu_timeslicing_recommendations` instead of raw GPU-triple groups from
  `gpu_container_digests`. The badge count now matches the number of rows in the
  time-slicing list table. Falls back to the previous triple-count logic when no
  persisted recommendations exist yet (before the first backfill run).
  ([Issue #72](https://github.com/pgarciaq/ros-ocp-backend/issues/72))
- **COST-7274:** Removed fixed six-type `workload_type` allowlist from the API and
  idle detection settings. The `workload_type` filter now accepts any valid Kubernetes
  owner kind string (max 63 chars, no whitespace, non-empty). CRD-based workload
  types (e.g. `domain`, `virtualmachine`, `kafkanodepool`) are now queryable.
  ([ADR-0300](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0300-remove-fixed-workload-type-allowlist.md))
- Migration 000151 converts `workloads.workload_type` column from
  `sorted_workloadtype` enum to `TEXT`.
- **VM endpoint:** Renamed response field `savings` to `estimated_monthly_savings`
  for consistency with all other ROS endpoints (container, namespace, node, PVC,
  quota, cluster-quota). The `order_by` parameter accepts `estimated_monthly_savings`
  as the primary key; `savings` and `savings_amount` remain as deprecated aliases.
- **GPU time-slicing endpoint:** Renamed `total_node_savings` to
  `estimated_monthly_savings` for consistency with all other ROS endpoints.

### Fixed

- **GPU MIG:** `meta.count` now reflects the actual number of filtered entries
  after post-query filters (term, project, tag, idle state) are applied, instead
  of the pre-filter key count from the database.
- Namespace recommendations: cursor seek pagination bugs, sorting by
  `estimated_monthly_savings`, `cpu_util_p95`, `mem_util_p95`, and `pod_count`
- Node recommendations: cursor pagination fixes and `$0` savings display corrections
- Node savings pagination: cursor sort value type mismatch for mixed numeric types

### Documentation

- Added missing docs-site pages to resolve GitHub Pages 404s
- Updated branch references and development status for Phase 15

## [1.0.0-phase14] — Phase 14: Recommendation Explanations & GPU Time-Slicing Persistence

**Branch:** `pgarciaq-rosocp-superpowers-phase14`

### Planned

- Backfill mechanism for existing recommendations without explanation columns
- UI integration for explanation panels in koku-ui (Phase 5)

### Added

- Typed `expl_*` explanation columns for all native-engine recommendation types ([ADR-0296](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0296-recommendation-explanation-factors-typed-columns.md))
- Migration 000146: explanation columns on live and history recommendation tables
- Engine capture: explanation factors embedded on rec structs and persisted at write time
- `?include=explanation` query parameter on detail endpoints (comma-separated list; opt-in)
- OpenAPI schemas for `ContainerExplanation`, `GPUExplanation`, `NodeExplanation`, and related types
- User-facing documentation: [Understanding Your Recommendations](architecture/understanding-recommendations.md)
- [ADR-0296](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0296-recommendation-explanation-factors-typed-columns.md): Store recommendation explanation factors as typed columns (persist engine intermediate values at write time; expose via detail API `explanation` object)
- [ADR-0297](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0297-gpu-time-slicing-recommendation-persistence.md): GPU time-slicing recommendation persistence at ingest
- Implementation plan: [`docs/plans/recommendation-explanations.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/recommendation-explanations.md) covering container, namespace, node, GPU, PVC, quota, cluster-quota, and VM recommendation types
- Implementation plan: [`docs/plans/gpu-time-slicing-persistence.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/gpu-time-slicing-persistence.md)
- **GPU time-slicing recommendation persistence** ([ADR-0297](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0297-gpu-time-slicing-recommendation-persistence.md)): move node time-slicing from compute-at-read to compute-at-ingest
  - Migration 000145: `node_gpu_timeslicing_recommendations` table and `node_gpu_timeslicing_recommendations_history` history table
  - `ComputeAndPersistNodeGPUTimeSlicingRecs` engine function persists recommendations during ingest
  - GPU time-slicing list API reads from the persisted table with compute-at-read fallback for unmigrated rows
  - `GET /recommendations/openshift/gpu/timeslicing/history` public endpoint for historical time-slicing recommendations
  - `POST /recommendations/openshift/internal/backfill-gpu-timeslicing` admin endpoint to backfill persisted rows
  - 90-day history retention for time-slicing recommendation history
  - Sources cleaner integration for persisted time-slicing and history rows
  - OpenAPI spec updated for new endpoints and response schemas

### Fixed

- **Gap analysis finding #1 — silent zero savings**: When `KOKU_MASU_URL` is not configured (or cost data is unavailable for a namespace), savings fields are now `null` instead of `$0.00`. A `COST_DATA_UNAVAILABLE` notification code is appended to affected recommendations. A startup WARN log is emitted. `NULLS LAST` is applied unconditionally in cursor pagination for consistent sort behavior.
- **Gap analysis finding #10 — CrashLoopBackOff detection**: Documented as a known limitation. The proper fix requires adding `kube_pod_container_status_restarts_total` to the koku-metrics-operator CSV export (cross-repo change).
- **Gap analysis finding #12 — CPU/memory savings breakdown**: Added `estimated_cpu_savings_cents` and `estimated_memory_savings_cents` columns (migration 148) and exposed as `cpu_savings` / `memory_savings` in list and detail API responses alongside the aggregate `estimated_monthly_savings`.
- **Gap analysis findings #3–#16** (10 items):
  - OpenAPI: added `estimated_monthly_savings` to `order_by` enum (#3), `tags` to `RecommendationListItem` (#6), `filter[container]` parameter (#13), filter alias documentation for `cluster_uuid`/`namespace` (#14), `nullable: true` on all explanation pointer fields (#11), aligned list/detail schema drift (#16), verified `exclude[...]`/`filter[exact:...]` already documented (#7)
  - Code: fixed `businessHoursToDetail()` emitting empty `limits` object when only a `Reason` is present (#9)
  - Tests: added `TestGetNativeRecommendationSetList_OrderByEstimatedMonthlySavings` integration test (#8), `TestApplySavingsEstimates_ZeroConfiguredRates` unit test (#15)
- **Memory floor**: Added `MemFloorKiB` (default 4096 KiB = 4 MiB) to prevent 0 KiB memory recommendations when percentile computations decay to zero. Mirrors the existing CPU floor pattern. Configurable via `ROS_CONTAINER_MEM_FLOOR_KIB` / `ROS_NAMESPACE_MEM_FLOOR_KIB` env vars and the Settings API. Adds `expl_mem_floor_applied` explanation factor. Fixes gap analysis finding #2.
- `DetermineCSVType` misclassified cost management CSV files (`cm-openshift-pod-usage-*`) as `PayloadTypeContainer` due to the default fallthrough; the parser then failed with "missing required column: workload". Added `PayloadTypeUnknown` and an early-out rule for `cm-openshift-*` prefixed filenames so they are skipped.
- Container detail API: `desired_replicas` and `available_replicas` were stored in the database but omitted from the `nativeDetailSelect` SQL query, causing the API to return `null` replica counts
- Added DeploymentConfig support to replica count queries (desired/available replicas now reported for DC workloads)
- [ADR-0298](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0298-composite-key-sweep-stale-detection.md): Post-reconcile composite-key sweep (`MarkUnreportedContainersStale`) marks recommendations stale when their composite key no longer matches any current digest data (e.g., `workload_type` change from `deployment` to `statefulset`). Complements the existing cluster-level staleness check from [ADR-0224](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0224-stale-marking-precedence-last-reported-at-overrides-digest-age.md).
- [ADR-0295](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0295-integer-first-architecture.md): Documented the overarching integer-first arithmetic principle across the native engine

### Documentation

- Linked 10 orphaned documentation pages in `mkdocs.yml` (performance analysis, T-Digest feasibility, requirements, test plan, recommendation IDs, database conventions, HPA/VPA modes, query parameters, notification codes, configuration reference)
- Fixed MkDocs macros plugin conflicts: removed Jinja2-style heading ID suffixes in history-and-quality and virtual-machines pages
- Clarified configuration page labels: "Deployment Configuration" vs "Configuration Reference (Operations)"
- Updated testing page with current test counts (~5,400 total across all repos; ~3,100 added by native engine effort)
- Updated `repo_url` in `mkdocs.yml` to point to the current phase branch

### Removed

- `ROS_USE_NATIVE_ENGINE` — removed; native engine is unconditionally active (see [ADR-0157](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0157-ros-enabled-plugins-replaces-native-flag.md))
- `ROS_ENABLE_VM_RECS` — removed; VM plugin controlled by `ROS_ENABLED_PLUGINS`/`ROS_DISABLED_PLUGINS`
- `DISABLE_NAMESPACE_RECOMMENDATION` — removed; was dead code
- **GPU time-slicing read-time fallback:** Removed the fallback in
  `gpu_enrichment.go` that re-computed time-slicing recommendations at API read
  time when persisted cross-references were missing. All GPU time-slicing data is
  now served exclusively from the persisted table populated during ingestion,
  reducing latency for GPU-enriched container list requests.
  ([Issue #27](https://github.com/pgarciaq/ros-ocp-backend/issues/27))

---

## [2026-06-14]

Phase 13 performance, API contract, and hardening work (branch `pgarciaq-rosocp-superpowers-phase13`).

### Added

- Per-phase Prometheus pipeline histograms (`rosocp_pipeline_phase_duration_seconds`) for `download`, `parse_digest`, `write_digests`, `recommend`, `write_recommendations`, `post_process`, and `metadata_refresh`
- End-to-end pipeline duration histogram (`rosocp_pipeline_total_duration_seconds` with `status=success|error`)
- Grafana dashboard panels for total pipeline duration and per-phase heatmap
- `make test-short` for fast local unit tests (`go test -short ./...`, skips Docker/testcontainers)
- Prometheus counter `rosocp_csv_rows_skipped_total{report_type}` for skipped CSV parse rows
- Migration 000144: per-table autovacuum tuning (`fillfactor=85`) for `recommendation_sets` and `container_usage_samples`
- Processor shutdown drain: Kafka consumer waits for in-flight handlers on SIGTERM (`ROS_SHUTDOWN_TIMEOUT_SECONDS`, default 30s)
- `ROS_SAMPLE_RETENTION_DAYS` (default 45) for shorter retention of `container_usage_samples` and `namespace_usage_samples` partitions, independent of digest retention

### Changed

- Savings recalculation uses `pgx.Batch` (chunk 500) instead of per-row UPDATEs; reduces 3,000+ round-trips to ~6 batch sends per cluster (performance audit v2 DB-N1)
- GPU list enrichment scopes digest queries to page containers via `unnest` filter instead of scanning full cluster; reduces GPU-heavy list API p95 by 30–80% (performance audit v2 API-N1)
- Tag sync replaces per-namespace UPDATE loop with single `unnest`-based batch UPDATE; reduces 200+ statements to 2 regardless of namespace count (performance audit v2 DB-N2)
- Namespace CSV ingestion streams rows incrementally (mirrors container `forEachCSVRow` path) instead of materializing the full file in memory; usage samples flush every 1000 rows and digest groups flush at `ROS_INGEST_FLUSH_BATCH_SIZE` (performance audit B-2)
- **Breaking (plots):** Container and namespace detail `plots_data` buckets now expose digest-based percentile bands (`p50`, `p95`, `p99`, `max`) instead of query-time boxplots (`min`, `q1`, `median`, `q3`, `max`). All terms use daily buckets. Update UI chart components accordingly (ADR-0292, performance audit E-2).
- **Breaking (Prometheus):** Removed high-cardinality `org_id`, `cluster_uuid`, `cluster_id`, and `source_id` labels from fleet metrics. Tenant context is now emitted via structured logs at metric call sites. Affected metrics: `rosocp_analytics_incomplete_total` (`error_type` only), `ros_recommendation_stability` / `ros_recommendation_adoption_rate` / `ros_recommendation_oom_rate` (gauges → unlabeled histograms), `ros_reship_in_progress` (per-org/cluster gauge → fleet-wide concurrent gauge), `ros_reship_*` counters/histograms (unlabeled except `reason` on provider resolution failures), `ros_threshold_recalculation_total` / `ros_savings_recalculation_total` (`recommendation_type`, `status` only), coalescing counters (`rosocp_*_coalesced_total`), `ros_ingestion_file_failures_total` (`report_type`, `error_class` only), `rosocp_internal_endpoint_calls_total` (`endpoint`, `sa_name` only). Update Grafana dashboards and alert rules that filter by org/cluster labels.
- Container list API: paginate `org_container_keys` directly for identity/cluster-metadata sorts instead of `DISTINCT ON` over `recommendation_sets` (~1000× faster page selection at 200k+ containers; performance audit M2)
- VM CSV parse errors: per-row logs downgraded to debug; one summary warn per file when rows are skipped

- Container recommendation list API: use slim list DTO (`BuildListResponse`) instead of full detail assembly; preserves list UI fields while omitting plots and duplicate notification nesting (performance audit A-1)
- Namespace recommendation list API: use slim list DTO (`BuildNamespaceListResponse`) with the same default projection (`short_term` cost); detail unchanged (performance audit S4, H-4)
- List handlers skip GPU/business-hours/currency enrichment when `limit <= 1` (count-only badge/summary calls; performance audit H-4)
- **Breaking (notifications):** Container/namespace detail responses emit `notifications` only on `recommendation_engines.<engine>`; top-level and term-level notification maps removed. List rows expose `recommendations.notification_codes` (integer array) instead of `recommendations.notifications`. Update UI to read engine-level maps on detail and codes on list (ADR-0293, performance audit A-2).
- API middleware: parse `x-rh-identity` once in identity middleware and reuse the cost-management entitlement flag in entitlement middleware (performance audit A-4)
- CSV ingest: single-transaction fast path now requires row count ≤ 25,000 and digest group count ≤ 5,000 (was row count ≤ 50,000 only); large single-file manifests fall through to incremental flush sooner (performance audit B-5)
- List API `Collection` responses use generic `Collection[T]` with typed `data` slices instead of `[]interface{}`, avoiding per-item heap boxing (performance audit A-3)
- Container image build strips debug symbols via `-ldflags="-s -w"` (~30% smaller binary; performance audit I-1)

### Fixed

- Retention sweep now deletes aged rows from non-partitioned recommendation tables (`node_recommendations`, `namespace_recommendation_sets`, `pvc_recommendation_sets`) using `ROS_RETENTION_MONTHS`; fleet summary cache is invalidated for affected orgs

### Added

- ADR-0291: Integer micro-cents savings computation — unified `savings_int.go` helpers replace per-module float64 billing math
- ADR-0288: Precomputed decay weight lookup tables — lazy `sync.Map` tables keyed by integer half-life hours replace per-row `math.Exp` in the digest hot path; documents auto-derive (`window_days × 12`) and ~0.2% quantization accuracy
- Public docs: `docs-site/architecture/decay-weights.md` with decay curve charts under `docs-site/architecture/charts/`
- ADRs 0258-0287: Historical phase decisions — Kruize elimination, per-container granularity, three-term architecture, shadow mode rejection, operator CSV contract, framework/language inheritance, phase deferrals, migration strategy, governance process
- ADRs 0208-0257: Comprehensive coverage for settings architecture, business hours reship, notifications model, staleness semantics, tag sync, effective rates, snapshots, reship concurrency, migration strategy, configuration catalog, plugin system details, API contract decisions, quota/PVC algorithms
- ADRs 0172-0207: Comprehensive architecture decision coverage for idle detection, savings methodology, list query performance, threshold recalculation, node/VM/GPU algorithms, API design patterns, Kafka tuning, RBAC semantics, and retention mechanics
- ADR-0166: Per-file report_file_status tracking with manifest completeness gating
- ADR-0167: Cost-management entitlement middleware (defense-in-depth)
- ADR-0168: Disabled plugin route guards before Echo catch-all
- ADR-0169: Allowlisted native SQL query fragments
- ADR-0170: MachineSet Tier-1 aggregation over node recommendations
- ADR-0171: Streaming recommendation batches for memory bounding
- ADR-0165: Defer recommendations for synthesized manifests (quiet-period debouncer)

### Changed

- CSV ingest: digest group buffers store slim `metricSample` values (~120B) instead of full `MetricRow` structs (~456B+heap strings) between incremental flushes, reducing peak in-memory digest grouping by ~5–10× (performance audit B-1)
- Default `ROS_DB_MAX_CONNS` lowered from 10 to 5 to reduce on-prem connection pressure against bundled PostgreSQL (`max_connections=100`); `DB_POOL_SIZE` retained as a deprecated alias
- Recommendation engine: adaptive margin uses integer-only `ComputeAdaptiveMarginScaledDirect` instead of float CV detour per container rec (performance audit M5)
- Savings estimation: unified integer micro-cents computation in `savings_int.go` replaces duplicated float64 math across container, node, PVC, VM, GPU, and quota engines; rates convert once at load, cents written at output (ADR-0291, performance audit P1-1)
- Query performance: remove redundant `rh_accounts` joins for org scoping on `recommendation_quality`, native/legacy container detail, and native namespace detail queries — filter denormalized `org_id` directly (performance audit P1-4)
- CSV ingest: remove per-row Prometheus gauge update for in-memory digest groups; gauge updates only at flush boundaries (performance audit B-4)
- Notification catalog: `GET /recommendations/openshift/notification-codes` returns `Cache-Control: public, max-age=86400` for static in-memory catalog responses (performance audit A-6)
- GPU classification persistence: `StoreGPUClassifications` uses chunked `pgx.Batch` updates (500 per round-trip) instead of per-container `Exec` (performance audit Q6)
- Idle classification: replace window P95 sort with max-of-daily-P95 for container and GPU idle checks — O(N) scan, no sort allocations; conservative bound may classify fewer workloads as idle when single-day spikes exist (ADR-0290, performance audit Q4)
- PVC recommendation persistence: `WritePVCRecommendations` uses chunked `pgx.Batch` upserts (500 per round-trip) instead of per-PVC `Exec`, reducing database latency for large clusters
- Recommendation engine: fuse CPU and memory weighted-percentile passes into a single `RecommendCPUAndMemory` call (~40–50% fewer digest row walks per container-term-engine)
- Recommendation engine: `windowBounds` returns index ranges for zero-copy term window slicing instead of copying `DigestRow` structs
- Org metadata refresh (`org_container_keys`, `org_recommendation_stats`, fleet summary cache invalidation) deferred to once per reconcile cycle via `RefreshOrgMetadata` instead of after every 500-container write batch — 50–90% reduction in recommendation write time for large orgs (ADR-0289)
- Decay weighting: `DecayWeight()` uses precomputed lookup tables for integer half-lives (plugin defaults and auto-derived `window_days × 12`); non-integer half-lives still use `math.Exp`. When a tenant overrides `window_days` but leaves `decay_halflife_hours` NULL, half-life auto-derives as `window_days × 12` hours
- Corrected ADRs 0084, 0161 with status updates reflecting actual implementation scope
- Updated ADRs 0011, 0013, 0038, 0043, 0132 with status updates cross-referencing new ADRs
- Expanded ADRs 0088, 0102, 0112, 0133, 0136, 0139, 0140, 0145, 0151, 0163 with implementation details
- Fixed ADR-0133 logrus/zerolog drift
- Fixed entitlement middleware code comment (ADR-0149 → ADR-0167)
- Added ADR code comments in 5 key architectural files
- Expanded ADRs 0050, 0086, 0112, 0118, 0125, 0135, 0136, 0162 with post-v4.0 hardening context
- Fixed ADR-0086 implementation reference (custom recalcFlight, not x/sync/singleflight)
- Fixed code comment in manifest debouncer to cite ADR-0165 instead of ADR-0050

### Added

- Adversarial due diligence review v5.0: cumulative integration validation of #77–#84 fixes; zero new findings; all 85 review items closed. (`rosocp_savings_summary_cache_size`, evictions, invalidations, lazy expiry) matching fleet cache parity (adversarial review finding #81 resolved).
- OpenAPI reusable `ForbiddenEntitlementOrRBAC` and `ForbiddenEntitlementOrSettingsLocked` response components; all v1 paths now reference shared 403 components (adversarial review finding #83 resolved).
- ADR cross-reference comments on manifest debouncer, config validation, savings/threshold recalc guards, and savings cache (adversarial review finding #84 resolved).

### Fixed

- CI architectural path manifest expanded with debouncer, config validation, and recalc guard files; workflow filters synced (adversarial review finding #82 resolved).
- Startup config validation warnings for internal tags auth without SA allowlist, permissive/empty CORS in production, and org allowlist with auth disabled (`ValidateConfig`; adversarial review finding #67 resolved).
- Savings summary default rollup cached in memory with same TTL/invalidation as fleet summary; metrics `rosocp_savings_summary_cache_hits_total` and `rosocp_savings_summary_cache_misses_total` (adversarial review finding #68 resolved).
- Fleet summary cache: configurable capacity (`ROS_FLEET_SUMMARY_CACHE_CAPACITY`), Prometheus metrics (hits/misses/evictions/invalidations/lazy expiry), LRU lazy-expiry cleanup via `container/list`, and invalidation on threshold settings, business-hours settings, and savings recalculation triggers (adversarial review findings #65, #66, #69 resolved).
- Manifest debouncer: generation counter prevents double-fire when quiet-period timers race with `Stop()`; shutdown stops pending timers and skips callbacks via processor lifecycle and `asyncjobs` hook (adversarial review findings #79, #80 resolved).
- Fleet and savings summary caches invalidate after retention stale-recommendation purge and Sources destroy analytics cleanup (adversarial review finding #77 resolved).
- Async savings/threshold/reship recalc now invalidates fleet and savings summary caches after coalesced work completes, in addition to pre-trigger invalidation, preventing stale cached aggregates during the recalc window (adversarial review finding #78 resolved).
- Defer recommendation engines for synthesized manifest IDs (`synth-*`) until `ROS_SYNTH_MANIFEST_QUIET_PERIOD` (default 30s) expires with no new file registrations; metric `rosocp_manifest_recommendation_deferred_total` (adversarial review finding #61 resolved).
- Single-flight coalescing for savings recalc, reship, and threshold recalc now uses the latest caller parameters on trailing runs (finding #62 resolved).
- Fix IPv6 private address bypass in CSV URL SSRF protection (adversarial review finding #64 resolved).

### Added

- OpenAPI `ForbiddenEntitlement` response component documenting `cost_management` entitlement requirement on all v1 paths (adversarial review finding #70 resolved).
- `// ADR-NNNN` cross-reference comments at key architectural decision points in Go source (adversarial review finding #74 resolved).

### Changed

- CI governance path files (`.github/openapi-paths.txt`, `.github/architectural-paths.txt`) expanded with maintenance comments and broader globs; workflow filters synced (adversarial review finding #71 resolved).
- Pin `govulncheck@v1.1.4` in CI for reproducible vulnerability scans (adversarial review finding #72 resolved).

- Notification code **77** (`SPARSE_DATA`, INFO): fires when `data_days` is at or below `sparse_data_threshold` (default 2) for container, namespace, node, and PVC recommendations — orthogonal to `LOW_CONFIDENCE` (code 1). Configurable via `sparse_data_threshold` on container/namespace Settings API (`ROS_CONTAINER_SPARSE_DATA_THRESHOLD`, `ROS_NAMESPACE_SPARSE_DATA_THRESHOLD`); migration `000143`.
- Internal endpoint audit logging and metric `rosocp_internal_endpoint_calls_total` (labels `endpoint`, `org_id`, `sa_name`); optional org allowlist via `ROS_INTERNAL_ALLOWED_ORGS` (finding #63 resolved mitigated).
- Advisory CI workflow [`.github/workflows/openapi-changelog-check.yml`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/.github/workflows/openapi-changelog-check.yml): warns when API-affecting paths (see [`.github/openapi-paths.txt`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/.github/openapi-paths.txt)) change without `openapi.json` updates, or when Go files change without `CHANGELOG.md` updates (finding #53 resolved).
- Advisory CI workflow [`.github/workflows/adr-reminder.yml`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/.github/workflows/adr-reminder.yml): reminds authors to review or create ADRs when architectural paths change (see [`.github/architectural-paths.txt`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/.github/architectural-paths.txt)) (finding #54 resolved).
- `govulncheck` CI workflow [`.github/workflows/govulncheck.yml`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/.github/workflows/govulncheck.yml) on PRs and weekly schedule (finding #60 resolved).

### Changed

- Remove unused `aws-sdk-go` v1 phantom dependency (adversarial review finding #60 resolved as non-issue); migrate S3 readiness check to `aws-sdk-go-v2`.

- Cost-management entitlement middleware on v1 API routes: rejects requests without `entitlements.cost_management.is_entitled=true` unless `DEVELOPMENT=true` (finding #35 resolved).
- Internal tag endpoint bearer auth in db mode via `ROS_INTERNAL_TAGS_AUTH_REQUIRED` (default `true`) (finding #37 resolved).
- API shutdown context for async threshold/savings recalc and masu reship jobs with 30s drain grace (finding #47 resolved).
- In-memory LRU fleet summary cache with `ROS_FLEET_SUMMARY_CACHE_TTL` (default 300s), invalidated on recommendation ingest (finding #52 resolved).
- Serialized Kafka offset commits when `ROS_KAFKA_PARALLEL=true` via `kafka.CommitMessage` mutex (finding #57 resolved).
- Configurable history default date window `ROS_HISTORY_DEFAULT_DAYS` (default 30) when `start_date`/`end_date` omitted (finding #51 resolved).

- Adversarial due diligence review **v2.0** ([`docs/audits/adversarial-review.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/audits/adversarial-review.md)): fresh audit acknowledging v1.6 remediations (#1–#31) and documenting 29 new findings (#32–#60) across ingestion edge cases, GPU fleet-scale performance, auth hardening gaps, and governance.
- SSRF DNS fail-closed in production: unresolved hostnames block CSV fetch when `DEVELOPMENT=false` (adversarial review finding #34 resolved).
- Per-org single-flight coalescing for savings recalculation and business-hours reship with metrics `rosocp_savings_recalc_coalesced_total` and `rosocp_reship_coalesced_total` (finding #36 resolved).
- Bounded LRU cache for RBAC permissions with `ROS_RBAC_CACHE_MAX_ENTRIES` (default 500) and metrics `rosocp_rbac_cache_size`, `rosocp_rbac_cache_removals_total` (finding #40 resolved).
- Architecture Decision Records: 162 ADRs in [`docs/adr/`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/README.md) with index, covering engine, data model, API, ingestion, plugins, cost, tags, deployment, testing, security, Kafka, and configuration decisions (adversarial review finding #30 resolved).
- Bounded LRU cache for masu effective-rates with `ROS_COST_CACHE_MAX_ENTRIES` (default 1000) and metrics `rosocp_cost_cache_size`, `rosocp_cost_cache_removals_total` (finding #29 mitigated).
- Architecture doc for deterministic recommendation IDs and org_id detail-query invariant (finding #27 verified).
- Threshold recalculation single-flight coalescing per `(org_id, recommendation_type)` with metric `rosocp_threshold_recalc_coalesced_total` (findings #11, #28 mitigated).
- Optional deep readiness checks: `ROS_READINESS_CHECK_KAFKA`, `ROS_READINESS_CHECK_S3` (default `false`); S3 bucket settings `ROS_READINESS_S3_*` (finding #17 mitigated).
- `ROS_API_MAX_NODE_RESULTS` (default `1000`) hard cap for node utilization and GPU time-slicing list endpoints (finding #22 mitigated).
- Migration CI lint [`scripts/lint-migrations.sh`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/scripts/lint-migrations.sh), [`docs/operations/large-table-migrations.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/large-table-migrations.md), and [`deploy/migrations/concurrent-index-job.yaml`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/deploy/migrations/concurrent-index-job.yaml) (finding #24 mitigated).
- Configurable strict analytics ingestion mode (`ROS_INGEST_STRICT_ANALYTICS`, default `true`): when enabled, history/quality write failures block recommendation persistence and Kafka offset commit (message retried). Set `false` for degraded mode.
- Security hardening env vars: `DEVELOPMENT`, `ROS_API_MAX_OFFSET`, `ROS_CSV_DENY_PRIVATE_NETWORKS`, `ROS_LOG_POISON_PAYLOAD`, `ROS_HOUSEKEEPER_SHUTDOWN_GRACE_SECS`.
- Startup validation for CSV SSRF allowlist, tag dev token, and tag SA allowlist (`ValidateSecurityConfig`, `ValidateTagAuthConfig`).

### Changed

- History CSV export uses `RECORD_LIMIT_CSV` (default 1000) instead of the paginated list limit (finding #50 resolved).
- Native container detail lookup uses indexed `container_id` only; pre-migration composite-key fallback removed (finding #59 resolved).
- GPU MIG list (`GET /recommendations/openshift/gpu/mig`) uses SQL key pagination (`ListGPUMIGKeysPage`) instead of loading all clusters into memory (finding #48 resolved).
- GPU time-slicing list rejects unsupported `order_by` values and uses SQL triple pagination for JSON and CSV exports; in-memory fleet fallback removed (finding #49 resolved).
- Plugin ingest hook failures set `clusters.ingest_hooks_failed` and expose `ingest_hooks_failed` / `ingest_hooks_failed_at` on container list responses (finding #43 resolved).
- Business-hours settings changes log masu reship cluster count and return a warning when re-ingestion is triggered (finding #46 resolved).
- `ROS_CSV_MAX_BODY_BYTES` default lowered from 512 MiB to 100 MiB (finding #56 resolved).
- CORS middleware restricts origins via `ROS_CORS_ALLOWED_ORIGINS`; production defaults deny cross-origin unless configured (finding #42 resolved).

- `ROS_INGEST_STRICT_ANALYTICS` now defaults to `true` (strict mode). Set `false` explicitly for degraded mode (finding #45 resolved).
- Kafka consumer no longer logs message payload prefixes at DEBUG; metadata only (finding #38 resolved).

- Legacy Kafka messages without `metadata.manifest_id` now receive a deterministic synthesized manifest ID (`synth-` prefix) derived from `(org_id, cluster_uuid, date)` or a payload fingerprint, enabling per-file tracking and recommendation gating. Emits `rosocp_ingest_manifest_id_synthesized_total` and a WARN log when synthesis occurs (adversarial review finding #32 resolved).

- Money formatting (`FormatCentsToAmount`) uses integer cents division instead of float64 to avoid display rounding errors (finding #26 mitigated).
- Container ingestion degraded mode now sets `clusters.analytics_incomplete`, emits structured warnings, and increments `rosocp_analytics_incomplete_total` when history or quality writes fail (adversarial review finding #9 mitigated).
- GORM now shares the pgxpool via `stdlib.OpenDBFromPool`; `ROS_DB_MAX_CONNS` governs all database connections per process (adversarial review finding #7 mitigated).
- ILIKE filter values escape `%`, `_`, and `\` with `ESCAPE '\\'` (finding #13 mitigated).
- CSV URL fetch requires explicit allowlist in non-development mode; private networks denied by default (finding #12 mitigated).
- Poison Kafka message logs redact payload by default; optional `ROS_LOG_POISON_PAYLOAD` for debug preview (finding #20 mitigated).
- Housekeeper handles SIGTERM/SIGINT with configurable grace period (finding #19 mitigated).
- History endpoints enforce `MAXIMUM_COUNT_PER_QUERY_PARAM` on filter params (finding #25 mitigated).
- `offset` query parameter capped at `ROS_API_MAX_OFFSET` (default 10000) (finding #14 mitigated).
- Tag auth: `ROS_TAGS_DEV_TOKEN` blocked outside development; empty SA allowlist blocked in api mode (findings #15, #16 mitigated).
- GPU time-slicing list uses SQL triple pagination (`CountNodeGPUTriples` / `ListNodeGPUTriplesPage`) instead of loading all clusters into memory (finding #22 mitigated).

---

## [2026-06-10]

### Added

- Kafka DLQ (Dead Letter Queue) support: messages that fail processing after 5 retries (configurable via `ROS_KAFKA_MAX_TRANSIENT_RETRIES`) are routed to `hccm.ros.events.dlq` with forensic metadata headers, unblocking the consumer partition.
- New Prometheus metrics: `rosocp_kafka_dlq_messages_total`, `rosocp_kafka_retries_total`
- New configuration: `ROS_KAFKA_MAX_TRANSIENT_RETRIES`, `ROS_KAFKA_DLQ_TOPIC`
- Incremental digest flush during streaming ingest (`ROS_INGEST_FLUSH_BATCH_SIZE`, default 1000) with metrics `rosocp_ingest_groups_in_memory`, `rosocp_ingest_flush_total`, `rosocp_ingest_flush_duration_seconds`
- Ingestion-specific DB statement timeout (`ROS_DB_INGEST_STATEMENT_TIMEOUT`, default 120s) via `SET LOCAL` on batch transactions; API timeout configurable via `ROS_DB_STATEMENT_TIMEOUT` (default 25s)

### Changed

- Kafka commit resilience: consumer commits offsets only after successful processing; transient failures retry with backoff before DLQ routing (findings #1 and #2 from adversarial review).
- Streaming ingest flushes container-day digest groups incrementally instead of holding the full map until EOF (adversarial review finding #8).

### Fixed

- Native list pagination dropping `workload_type` filter on re-join to `org_container_keys`
- `workload_type` and namespace tag list filters on the org-keys pagination path
- Namespace tag filters crashing legacy SQL path when tags enabled
- E2E blockers: terms handler, fleet summary counts, `workload_type` filter
- Large-cluster ingestion no longer hits the 25s global `statement_timeout` on batch upserts (adversarial review finding #21)

---

## [2026-06-01] — Phase 12: API Polish, Savings Unification & Snapshot

### Added

- Unified `MoneyAmount` savings format (`value` + `units`) across all list APIs with `meta.currency` on responses (migrations 000074, 000132–000138)
- `confidence_level` on node, GPU MIG, and GPU time-slicing recommendations (migration 000133)
- Keyset pagination for PVC and snapshot list endpoints with `has_next` / `next_cursor` (migrations 000134, 000139)
- Snapshot summary endpoint with `filter[recommendation_type]`, `group_by[namespace]`, MoneyAmount costs, and CSV export
- Snapshot settings API with `inventory_fresh_hours`, validation, and async recalculation
- `GET /recommendations/openshift/notification-codes` public catalog endpoint
- `GET /recommendations/openshift/machinesets` aggregation endpoint
- `GET /recommendations/openshift/namespaces/{id}/history` namespace recommendation history
- Node detail API with savings recalculation and fleet consolidation notifications
- Namespace quota recommendations extended for storage and pods with `capacity_freed` exposure
- Per-ResourceQuota identity and extended quota resources (storage, pods)
- Cluster-quota savings recalculation; quota and cluster-quota async recalc on settings PUT
- PVC `vm_name` from storage CSV ingestion exposed on PVC recommendation API
- `filter[term]` on container list API; normalized to `short_term` convention across node APIs
- `filter[project]` as canonical namespace filter alias across all ROS list endpoints
- CSV export (`format=csv`) on remaining list endpoints; expanded columns for PVC, VM, and container exports
- Tag filtering on VM, quota, cluster-quota, and history endpoints
- `ROS_TAGS_ENABLED` default changed to `true`
- Batch analytics refactored into explicit history and quality pipeline hooks
- Migration 000140: `report_file_status` for ingestion file tracking

### Changed

- Renamed `SavingsObject` to `MoneyAmount`; fleet savings `by_plugin` values migrated to structured format
- Savings stored as integer cents internally (P1 fixed-point migration path)
- Standardized two-decimal savings display in JSON and CSV (`currency` column alongside numeric value)
- Idle/zombie detection improvements with dual-engine integration tests

### Fixed

- GPU time-slicing pagination limiting expanded recommendations (triple SQL path and standard path)
- Container and namespace keyset pagination overlap producing duplicate rows
- `filter[term]` normalization on PVC list API
- Savings recalculation endpoint `conn busy` error under concurrent load
- Healthy PVC upserts now return empty `notification_codes` array instead of null
- GPU tag filter gating and tag SQL for list queries
- VM notification code descriptions aligned with `mapping.go`
- Migration roundtrip and `ReadOldRecommendations` test failures
- Staleness threshold default to 48h with `ROS_STALE_DATA_THRESHOLD_HOURS` alias
- `filter[stale]` on namespace list with `STALE_DATA` notification on stale rows
- Cluster-quota notification catalog filter codes; object-count wired into CRQ utilization, risk, and blocking

---

## [2026-05-31] — Phase 11: Virtual Machine Recommendations

### Added

- VM recommendations plugin (Preview/Beta): vCPU, memory, and disk right-sizing with notification codes 50–63 (migrations 000089–000107)
- VM monthly savings estimates from Koku `effective_rates`; VM savings in fleet summary with `vm_cost_per_month`
- VM placement recommendations: correlated workload detection, NUMA node memory heuristic, codes 60–63
- VM power-off scheduling recommendation
- VM storage tiering notifications (simplified) and Network QoS notifications (SR-IOV/DPDK suggestions)
- Sequential vs random disk I/O profiling for VMs
- Production-quality vGPU time-slicing recommendations with read-time savings
- VM history endpoint with retention behavior; VM settings API with `settings_locked` and dedicated `/settings/vm` routes
- GPU classification thresholds exposed in VM Settings API; `cpu_adaptive_margin_enabled` setting
- Server-side filters: `is_network_bound`, `guest_os`
- Backward compatibility for partial operator upgrades (GPU columns, `restart_count`, VM preferences)
- Comprehensive notification codes reference (internal + public docs-site)
- Dedicated `/settings/{type}` endpoints; `/settings/thresholds?recommendation_type=` deprecated

### Changed

- n1 network-optimized VM recommendations enabled (active, not deferred)
- vGPU profiles and `gpu_catalog.yaml` MIG profiles aligned with NVIDIA documentation
- OpenAPI spec comprehensively updated for VM, GPU, nodes, quotas, and all settings endpoints

### Fixed

- VM test plan counts and notification matrix coverage
- Unit test failures for partitions, notifications, and migrations
- `TestDefinitionsMatchDB`: sync notification codes 58–59

---

## [2026-05-27] — Phase 10: Quota & ClusterResourceQuota Recommendations

### Added

- Namespace quota recommendation plugin with `GET /recommendations/openshift/quota` list and detail endpoints
- Quota settings API with 3-tier resolution (org → cluster → namespace) at `GET/PUT/DELETE /recommendations/openshift/settings/quota`
- ClusterResourceQuota (CRQ) recommendation plugin with list, detail, and settings endpoints
- CRQ settings API with env-var defaults and 3-tier resolution
- `DetermineCSVType` refactor supporting nise-style filenames; integration test for filename detection
- Comprehensive quota and CRQ unit and integration tests
- OpenAPI spec, API cheatsheet, and Bruno collection entries for quota endpoints

### Fixed

- Quota plugin docs-site alignment, default values, registry messages, redundant hooks
- Quota used columns wired in ingestion with backward-compatible handling for older operator versions

---

## [2026-05-21] — Phase 8–9: Tags, Idle Detection, Business Hours & Performance

### Added

- **Tag filtering**: Koku-aligned `filter[tag:key]` and legacy `tag=key:value` syntax on container, namespace, node, GPU, VM, quota, CRQ, and history list APIs; `meta.warnings` on empty tag-filter results
- Tag sync receiver reading Koku tag tables directly (on-prem) with SA auth, full-replace semantics, and `GET /recommendations/openshift/tags/status` endpoint (migration 000082)
- Fleet savings summary `group_by[tag:key]` for per-tag-value container savings
- `ROS_TAGS_SYNC_MAX_BODY_MIB` env var (replaces undocumented `ROS_TAGS_SYNC_MAX_BODY_BYTES`)
- **Idle/zombie detection**: inline engine classification with DB persistence, settings API, notification codes, and GPU idle/zombie detection (migration 000083)
- Phased plugin execution model (Phase 1 Produce / Phase 2 Enrich / Phase 3 Post-process with barriers)
- **Business hours**: schedule domain logic, org/cluster/namespace settings API (`GET/PUT/DELETE`), dual-stream ingestion and recommendation engine, reship client with single-flight lock and retry poller, IANA timezone support via `tzdata` in container image (migrations 000076–000081)
- Env vars: `ROS_BUSINESS_HOURS_ENABLED`, `ROS_BUSINESS_HOURS_RESHIP_FORWARD_ONLY_FALLBACK`, `ROS_RESHIP_POLLER_INTERVAL_SECS`, `ROS_RESHIP_MAX_RETRIES`, `ROS_RESHIP_CONCURRENCY`
- **Threshold settings API** with per-org TTL cache and async recalculation after changes (migration 000073)
- **Keyset pagination** for container and namespace lists with opaque cursors, `has_next`, `next_cursor`, and `after` query parameter (migration 000079+)
- `org_container_keys` table for efficient list pagination at 200k+ containers per org
- Per-phase Prometheus histograms: `rosocp_pipeline_phase_duration_seconds`
- Counters: `rosocp_recommendations_written_total`, `rosocp_ingestion_errors_total`
- Structured logging with `org_id`, `cluster_uuid`, and `request_id`; Echo RequestID middleware
- Operational runbook (`docs/operations/runbooks.md`)
- MkDocs public documentation site (`docs-site/`) with CI deployment from feature branches
- Per-plugin configurable recommendation terms
- Centralized `internal/config.Config` struct replacing scattered `os.Getenv` calls
- Plugin registry with `ROS_ENABLED_PLUGINS` (fatal if both `kruize` and native plugins enabled)
- Gzip middleware for API responses over 1KB
- RBAC permissions in-memory cache with configurable TTL (`ROS_RBAC_CACHE_TTL`)
- Configurable Kafka consumer worker pool (`ROS_KAFKA_PARALLEL`, `ROS_KAFKA_WORKERS`)
- PostgreSQL `statement_timeout` (25s default) on pool and GORM connections
- pgx pool tuning env vars: `ROS_DB_MAX_CONNS`, `ROS_DB_MIN_CONNS`, `ROS_DB_ACQUIRE_TIMEOUT_SECS`, etc.

### Changed

- Recommendation pipeline refactored to streaming architecture (batch-of-500, O(batch) memory)
- All engine/ingestion packages use centralized `internal/logging` package
- API handlers use consistent `hlog` pattern with org_id + request_id context
- GPU filters pushed to SQL for correct pagination (removed in-memory post-query filtering)
- Fixed-point integer storage for savings (cents), GPU digest metrics (basis points), and node sizing (millicores/KiB)
- P0 query rewrites: filter `org_id` directly instead of `rh_accounts` join
- Performance optimizations: fused weighted percentile pass, parallel GPU/node processing, batched business-hours enrichment, request-scoped enrichment cache, eliminated separate COUNT query in list APIs, streaming CSV ingestion

### Fixed

- GPU pagination returning incomplete pages when filters applied post-query (#496)
- `rosocp_partition__missing_error_total` metric name double-underscore (#329)
- Missing ingestion error counter (#330)
- Engine math edge cases: negative savings, zero-division in margin (#256, #262, #263)
- `workload_type` missing from PKs causing silent data collisions (#346, #349)
- Business hours: namespace prune on PUT, reship clearing, cluster-scoped prune logic
- Threshold settings: `locked_fields` null handling, unknown field validation
- Integer cents and fixed-point math for monetary precision

---

## [2026-05-18] — Phase 6–7: Plugin Architecture & Production Hardening

### Added

- Plugin framework: registry, trait interfaces (Producer/Enrich/Retention/APIProvider), and plugins for container, namespace, GPU, node, PVC, snapshot, quota, cluster-quota, VM, and Kruize legacy marker
- `ROS_ENABLED_PLUGINS` replaces `ROS_USE_NATIVE_ENGINE` boolean
- Streaming recommendation pipeline with per-phase metrics and operational runbook
- GPU catalog extracted to YAML with unrecognized model alerting
- Upgrade runbook for Kruize-to-native migration safety
- Contract test for Koku `effective_rates` API
- `.env` file support via godotenv for local development
- Comprehensive developer guide in `CONTRIBUTING.md`
- Clowdapp database version bumped from 13 to 16

### Changed

- `KAFKA_AUTO_COMMIT` default flipped to `false` (manual commit after processing)
- GPU threshold globals replaced with `GPUThresholds` struct
- Background deletion of Kruize-era tables before cluster CASCADE

### Fixed

- P0 security: IDOR, SSRF hardening, fleet RBAC enforcement
- P0 data safety: snapshot reconcile guard, scoped partition creation
- P0/P1 pipeline reliability: transactions, batching, Kafka commits
- P1 API correctness and silent failures (503 on DB errors)
- P2 audit: cascade delete on source removal, node PK completeness, `/readyz` endpoint, Prometheus metrics, probe config, SQL-level pagination for node/GPU handlers
- Dead code and naming issues (#383, #386, #390, #391, #393, #396–#398)
- Migration safety: regex validation for `cluster_uuid::uuid` cast (000041), deadlock prevention between 000058 and `PersistNodeRecommendations`, safe index rebuild for 000045 on large databases
- Reconciliation audit: 52 unmarked P0–P2 issues resolved; 490-issue audit closed

---

## [2026-05-01] — Phase 6: Native Engine Feature Complete (v1.0)

Initial release of the native Go recommendation engine replacing Kruize for production workloads.

### Added

- **Container recommendations**: decay-weighted CPU/memory percentiles with adaptive margin, dual cost/performance outputs, idle detection, trend slope notifications
- **Namespace recommendations**: aggregate boxplots, P60/P98/P99 memory percentiles, memory trend slope notification (migrations 000031–000036)
- **GPU recommendations**: DCGM PROF_ profiling metrics (SM_ACTIVE, PIPE_TENSOR_ACTIVE, DRAM_ACTIVE), workload classification (idle, underutilized, memory_bound, well_utilized), MIG profile selection, Tier 1/Tier 2 model support (migrations 000042–000045)
- **GPU time-slicing**: node-level time-slicing recommendations with pagination, RBAC, and dollar savings (migration 000044)
- **GPU API restructure**: `/gpu/timeslicing`, `/gpu/mig`, `/gpu/summary`; node CPU/memory at `/nodes`
- **Node utilization**: underutilized, overcommitted, stranded resource detection with EMA-smoothed imbalance score; term-based windowing (short/medium/long)
- **Node right-sizing engine** with configurable thresholds and EMA smoothing (migrations 000052–000054)
- **PVC right-sizing**: oversized, near-full, orphaned, growth trend detection (migration 000048, 000064)
- **Snapshot staleness detection** end-to-end with inventory retention sweep
- **Idle/abandoned workload detection** with full savings estimation
- **Adoption detection** (15% tolerance matching)
- **Stale data detection** and lifecycle management
- **Estimated monthly savings** via Koku `effective_rates` integration including distributed costs
- **Replica count** (`pod_count_min/max/avg`) from operator `workload_pod_count` column (migration 000039)
- **Custom term configuration API**: `GET/PUT/DELETE /recommendations/openshift/settings/terms`
- **Unified settings API** with env-var locking and cost model gap analysis
- **Recommendation history and quality tracking** APIs with CSV export (migrations 000030+)
- **Fleet summary endpoint** with savings aggregation
- **Historical tracking**: partitioned `recommendation_history` and `recommendation_quality` tables with separate retention policies
- **Query-time boxplots** from raw `container_usage_samples` and `namespace_usage_samples`
- **Notification codes**: persisted definitions with API mapping (migration 000027); always returned in list/detail responses
- **OOM feedback**: logarithmic memory bump from `oom_count` CSV column (`ROS_OOM_BASE_BUMP`, `ROS_OOM_MAX_BUMP`)
- **Quality metrics**: stability, adoption, OOM rate, recommendation age
- **Kruize vs Native comparison tool** for quantitative algorithm verification
- **CSV export**, current values, stale detection on all container/namespace list endpoints
- **cluster_uuid TEXT → UUID** migration (000041) fixing join operator errors
- **Limit variation**, integer percentages, whole MiB rounding on recommendations
- **Composite indexes** for native list query performance (migration 000061)
- Container image updated to `ubi10/go-toolset:1.25`

### Changed

- Native list API response aligned with Kruize-compatible JSON shape for UI backward compatibility
- Legacy Kruize fallback removed from native recommendation handlers
- Namespace recommendations enabled by default with Unleash kill switch
- Namespace recommendation feature flag gating removed

### Fixed

- Container memory P60/P98/P99 parity: pipeline now stores all percentiles in `daily_container_digests` (migration 000035)
- Namespace memory trend slope notification (previously discarded by evaluator)
- Phase 6 critical audit: write bugs, integration tests, migration 000034
- GPU ingestion pipeline wired end-to-end (digest upsert, query, API enrichment)
- GPU savings: `$0` vs `null` semantics for well-utilized GPUs; org_id prefix mismatch calling Koku
- Short-term recommendations anchored to latest digest date
- Fleet summary query using `medium` term instead of `medium_term`
- Three correctness bugs in recommendation engine
- Migration renumbering conflicts resolved (000023–000043 range consolidated)

---

## [2026-04-30] — Phase 5: History, Boxplots & Retention

### Added

- Recommendation history tracking in partitioned monthly tables
- Raw `container_usage_samples` table for query-time boxplot assembly (exact five-number summaries via `percentile_cont`)
- Retention sweep for digests, samples, history, and quality tables with configurable periods (`ROS_RETENTION_MONTHS`, `ROS_HISTORY_RETENTION_DAYS`)
- Strongly-typed `DetailResponse` struct replacing raw JSON manipulation for Kruize-compatible UI shape

### Changed

- Native detail response matches Kruize-compatible UI JSON shape

### Fixed

- Test failures from Phase 5 DetailResponse shape change

---

## [2026-04-29] — Phase 4: OOM Feedback & Quality Tracking

### Added

- OOM bump for memory recommendations: `bump = 1 + 0.15 × log₂(1 + oom_count)`, capped at 1.60×
- Recommendation quality writer with 4 metrics: stability, adoption, OOM rate, recommendation age
- Auto-create digest partitions on first write
- E2E test for OOM pipeline (cross-repo: operator `oom_count` column, nise test data, backend parser)
- Safety clamps and tuple filter on quality writer keys including `WorkloadType`

### Changed

- Native CSV parser columns aligned with operator/nise output (`cpu_request`, `mem_request`, etc.)
- Legacy GORM query compatible with native engine rows
- API always returns `notification_codes` and `notifications` arrays (never omitted)

### Fixed

- Pipeline ordering: quality writer runs after recommendation write, skipped on read failure
- Compare tool uses operator column names and includes `oom_count`

---

## [2026-04-25] — Phases 1–3: Native Go Recommendation Engine Foundation

### Added

- Native Go recommendation engine with "read once, compute N terms" architecture
- Daily digest schema: `daily_container_digests`, `daily_namespace_digests` with RANGE monthly partitioning (migrations 000025–000028)
- Test infrastructure: testcontainers PostgreSQL 16, golang-migrate, deterministic fixtures
- CSV parsing with float→int64 conversion, NaN/Inf validation, stable row ordering
- Digest computation pipeline: exact percentiles on ~96 int64 values per day
- Decay-weighted percentile recommendations with adaptive margin and 25mc CPU floor
- Dual cost/performance recommendation outputs per term
- Notification code persistence and mapping (Phase 3)
- API fallback handlers, `container_id` migration, scale benchmarks (Phase 2)
- Exclude and exact filter support for container List API
- Percentage sorting columns for recommendations (RHINENG-20862, RHINENG-25638)
- Kruize vs Native Engine comparison tool and documentation

### Changed

- Go upgraded to 1.25; dependencies updated

---

## [2026-04-20] — Phase 0: Critical Robustness Fixes

### Added

- HTTP client timeout (30s default via `GLOBAL_HTTP_CLIENT_TIMEOUT_SECS`) on all outbound calls including Kruize REST
- Dead-letter handling for poison Kafka messages with max retry count
- Context cancellation checks in long-running CSV processing

### Fixed

- RBAC nil pointer panic when permissions service returns error
- API returning HTTP 200 on database failure (now 503)
- Kafka type assertion panics on unexpected message types
- Kafka subscribe failure silently ignored (now exits consumer)
- Non-deterministic CSV row order from map iteration
- GORM insert errors silently swallowed
- Date parse errors returning zero time instead of error
- Kafka payload logged at Info level (moved to Debug with truncation)
- SendMessage failure not propagated to caller

---

## Migration Reference

Operators upgrading from Kruize or earlier native-engine builds should run **all**
migrations in the release they are deploying — `migrate … up` applies through the
head of `migrations/`, and the [upgrade runbook](operations/upgrade-runbook.md)
derives the expected version from that directory. Do not verify against a number
copied from a changelog: it goes stale. Key migration groups:

| Range | Purpose |
|-------|---------|
| 000025–000028 | Daily digests, notification codes, relational recommendation_sets columns |
| 000030–000036 | Usage samples, namespace percentiles, container memory P60/P98/P99 |
| 000039–000045 | Pod count, UUID types, GPU digests, node name on GPU digests |
| 000048–000064 | PVC and snapshot notification codes, PVC term column |
| 000052–000054 | Node digests and node recommendations |
| 000073–000074 | Threshold settings, savings integer cents |
| 000076–000083 | Business hours schema, tag sync metadata, idle state columns |
| 000089–000107 | VM recommendations, enhancements, savings, power schedule |
| 000110–000140 | Namespace schedule type, node idle state, PVC VM name, keyset indexes, savings cents renames, snapshot costs, report file status |

See the [upgrade runbook](operations/upgrade-runbook.md) for Kruize-to-native migration steps and pre-migration `CONCURRENTLY` index guidance for large production databases.
