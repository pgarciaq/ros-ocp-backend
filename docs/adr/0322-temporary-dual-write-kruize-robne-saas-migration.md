# ADR-0322: Temporary dual-write for Kruize-to-robne SaaS migration

## Status

Superseded by the [dual-write plan](../plans/dual-write-plan.md) (2026-08-11) —
the validation-first hard cutover replaced the dual-write window before it
opened, so the temporary supersession of
[ADR-0104](0104-kruize-mutually-exclusive-native.md) and
[ADR-0262](0262-shadow-mode-native-engine-explicitly-rejected.md) never took
effect; no successor ADR exists.

The rollout direction changed in
[`docs/plans/dual-write-plan.md`](../plans/dual-write-plan.md) (see its status
banner) and [`docs/plans/robne-upstreaming-plan.md`](../plans/robne-upstreaming-plan.md).
No dual-write code shipped: at head there is no Go reference to
`DUAL_WRITE_ENABLED` or `KRUIZE_WORKER_CONCURRENCY`, no `kruize_shadow` schema,
and no shadow metrics. The operator page and the dual-write runbook section were
removed in [#1057](https://github.com/pgarciaq/ros-ocp-backend/issues/1057) so
that nobody follows a playbook for a mode that does nothing. This ADR is kept as
the design record.

## Context

The native Go engine (robne) has replaced Kruize as the primary recommendation
engine in upstream and on-prem deployments. To upstream robne into the SaaS
production environment (console.redhat.com), Engineering requires a period of
simultaneous operation: both engines process the same CSV data, but only one
engine's recommendations are served to each customer (`org_id`).

ADR-0104 enforced mutual exclusivity between Kruize and native plugins.
ADR-0262 explicitly rejected shadow tables and dual-write to production tables.
Both decisions were correct at the time — they simplified the initial native
engine development and prevented accidental dual-serve bugs. Now that robne is
proven in upstream and on-prem, the migration to SaaS production requires a
controlled dual-write window with per-org routing.

### Why not offline comparison only?

The offline `cmd/compare` CLI ([ADR-0140](0140-kruize-vs-native-comparison-tool.md))
validates recommendation math but cannot prove robne's operational behavior
under real SaaS production load, with real customer data volumes, real Kafka
traffic patterns, and real infrastructure constraints. Engineering needs to
observe robne in production before committing to a full switchover.

## Decision

### 1. Dual-write on SaaS only

Both robne and Kruize process every incoming CSV for every org_id
simultaneously in SaaS deployments. On-prem always runs robne exclusively
(no change from current behavior).

### 2. Separate PostgreSQL schema for Kruize

robne writes to the `public` schema (existing behavior). Kruize writes to a
new `kruize_shadow` schema within the same database. Same table names in both
schemas — GORM models are reused with schema qualification. The schema name is
the sole discriminator; no engine column, prefix, or metadata is needed to tell
the two apart.

### 3. Asynchronous Kruize ingest

robne runs synchronously on the Kafka critical path (download CSV, digest,
recommend, write, ack Kafka). Kruize runs asynchronously in a bounded
goroutine pool off the Kafka critical path. Kruize failures never block,
retry, or fail the Kafka message. Kruize lag behind robne is expected and
acceptable.

### 4. Per-org active engine via Unleash

The `rosocp.robne-enabled` flag on the
[SaaS Unleash instance](https://insights.unleash.devshift.net/projects/default)
controls which engine is "active" (served to customers) per org_id:

- **Org in flag:** robne is active (API reads `public` schema, UI shows
  percentile bands).
- **Org not in flag:** Kruize is active (API reads `kruize_shadow` schema,
  UI shows boxplots).

The same flag drives both backend API read routing and frontend chart mode
(koku-ui-ros). On-prem defaults to robne when Unleash is absent.

### 5. Plugin exclusivity relaxation

Three gates in `internal/plugin/registry.go` enforce mutual exclusivity today.
When `DUAL_WRITE_ENABLED=true`, all three are relaxed:

1. `validateKruizePluginExclusivity()` — returns nil unconditionally.
2. `Enabled()` — returns all candidates regardless of engine mix.
3. `EnabledFor(KruizePluginName)` — returns true implicitly.

When `DUAL_WRITE_ENABLED=false` (default), all three gates behave exactly as
today. No change to existing single-engine deployments.

### 6. PM-driven migration

The PM migrates org_ids from Kruize to robne in batches over weeks by adding
org_ids to `rosocp.robne-enabled`. The PM observes robne performance in
production and makes the go/no-go decision. There is no automated parity
threshold, date cap, or migration completeness gate. The migration decision is
the PM's prerogative.

Possible signals the PM may observe (informational, not automated):

- robne generates X recommendations in S seconds; Kruize generates Y in M
  minutes.
- robne recommendation coverage vs Kruize.
- Customer-reported issues after flip (if any).
- Shadow freshness lag.

### 7. Clean teardown

When migration is complete: `DROP SCHEMA kruize_shadow CASCADE`, set
`DUAL_WRITE_ENABLED=false`, remove recommendation-poller sidecar, remove
Unleash flag, then continue ADR-0163 Phase 2/3 Kruize code removal.

### 8. Core infrastructure, not a plugin

Dual-write is core infrastructure gated by `DUAL_WRITE_ENABLED` env var, not
a new plugin in the `internal/plugin/` system. It orchestrates two existing
engines; it does not own a recommendation domain, does not parse CSVs itself,
and does not register API routes. A plugin that orchestrates other plugins
would be an anti-pattern.

## Alternatives Considered

### Continue offline comparison only (cmd/compare)

Lowest cost, zero production risk. Cannot prove operational behavior under
real SaaS load. Does not satisfy Engineering's requirement to observe robne
with real customer data in production.

### Separate database for Kruize shadow

Full isolation but requires a second connection pool, separate migration
management, and cross-database query complexity. The single-database,
dual-schema approach achieves isolation with simpler operations.

### Engine column discriminator (same tables)

Adding an `engine` column to `recommendation_sets` to distinguish Kruize from
robne rows. Risk of dual-serve bugs (query forgets the filter), inflated
savings calculations, and no clean teardown (must DELETE rows, not DROP
SCHEMA). The existing `engine` column (`'cost'`/`'performance'`) distinguishes
recommendation profiles within the native engine, not engine identity.

### Separate tables in the same schema

Using table-name suffixes instead of a separate schema: `recommendation_sets`
for robne and `recommendation_sets_kruize` for Kruize (plus `workloads_kruize`,
`workload_metrics_kruize`, `namespace_recommendation_sets_kruize`), all in the
`public` schema. Rejected for six reasons:

1. **Same silent-cross-read risk as the engine column approach.** A query that
   omits the `_kruize` suffix silently hits the robne table, exactly as a query
   that forgets an `engine` filter would. With schemas, `SET search_path TO
   kruize_shadow` makes every unqualified table name resolve within that schema
   — cross-read is structurally impossible, not dependent on developer
   discipline. The engine-column alternative (above) was rejected for the same
   category of risk; separate tables have the identical failure mode with
   different syntax (forgotten suffix vs. forgotten WHERE clause).

2. **GORM model duplication or fragile runtime table-name dispatch.** With
   schemas, the same GORM struct works for both engines — `SET search_path` is
   the only difference. With separate tables, every model needs either a
   duplicate struct with a different `TableName()` method (4 model clones, each
   with its own test surface) or runtime table-name resolution via
   `db.Table("recommendation_sets_kruize")` at every call site. Runtime dispatch
   is fragile: a single missed call site is a dual-serve bug with no
   compile-time safety net. GORM's `Scopes()` can partially automate this, but
   every new query must remember to use the scope — the same discipline problem
   as the engine-column filter, just at the ORM layer instead of SQL.

3. **Partition management duplication.** `recommendation_sets` is not
   partitioned today, but `daily_container_digests` (which robne writes to in
   `public`) is range-partitioned with dynamic partition creation at ingest
   time. If the Kruize shadow ever expanded to include partitioned tables, each
   `_kruize` counterpart would need its own partition DDL, its own
   `EnsurePartitions` code path, and its own cleanup logic. With schemas,
   partition management code is engine-agnostic — it operates on whichever
   schema is in `search_path`.

4. **Foreign key graph bifurcation.** Within the `kruize_shadow` schema,
   `recommendation_sets` can FK to `workloads` naturally because both tables
   live in the same namespace. With separate tables,
   `recommendation_sets_kruize` must FK to `workloads_kruize` (requiring a
   parallel FK graph) or FK to the shared `workloads` table
   (cross-contaminating the two engines' data). Neither option is clean.
   Schemas provide independent, self-consistent FK graphs with zero
   configuration.

5. **Migration coupling.** Every migration that alters a column, index, or
   constraint on `recommendation_sets` must be duplicated for
   `recommendation_sets_kruize`. During the migration window, this doubles the
   migration surface for those 4 tables. With schemas, `golang-migrate` runs
   against each schema independently using the same migration files — zero
   duplication.

6. **Teardown is enumeration, not a single atomic DDL.** `DROP SCHEMA
   kruize_shadow CASCADE` removes all tables, indexes, sequences, constraints,
   and partitions in one atomic statement. It cannot miss anything. Separate
   tables require an explicit `DROP TABLE` for each `_kruize` table. If a
   future change adds a fifth Kruize table and the teardown script is not
   updated, it becomes a ghost table. The schema approach is structurally
   immune to this class of error.

The only advantage of separate tables is avoiding `SET search_path` statements,
which some engineers find less familiar than table-name conventions. However,
PostgreSQL schemas are a first-class feature designed for exactly this use case
(namespace isolation within a single database), and GORM supports schema
switching natively via `Exec("SET search_path TO ...")` or schema-qualified
`Table()` calls.

### Gradual traffic shift (serve both, blend results)

Extreme complexity. Conflicting recommendation values for the same container.
No clear UX for mixed results. Rejected in ADR-0262 and still not viable.

## Consequences

- Mutual exclusivity (ADR-0104) is temporarily relaxed for SaaS deployments
  with `DUAL_WRITE_ENABLED=true`. It remains enforced everywhere else.
- Shadow mode (rejected in ADR-0262) is now accepted in a scoped form:
  separate schema, not shadow columns in production tables.
- Additional resource cost during the migration window (Kruize sidecar CPU/
  memory + async worker pool goroutines + `kruize_shadow` storage).
- Kruize shadow store may trail robne by minutes to hours. Rollback to
  Kruize-active for an org requires checking shadow freshness.
- On-prem deployments are unaffected. They never enter dual-write mode.

## Related Decisions

- [ADR-0001](0001-native-engine-over-kruize.md): Native engine over Kruize (unchanged).
- [ADR-0104](0104-kruize-mutually-exclusive-native.md): Mutual exclusivity (this ADR's temporary supersession never took effect — see Status).
- [ADR-0140](0140-kruize-vs-native-comparison-tool.md): Offline comparison CLI (remains available as fallback).
- [ADR-0259](0259-synchronous-ingest-time-engine-replaces-kruize-experiment-lifecycle.md): Synchronous ingest engine (unchanged).
- [ADR-0262](0262-shadow-mode-native-engine-explicitly-rejected.md): Shadow mode rejection (this ADR's temporary supersession never took effect — see Status).

## References

- [internal/plugin/registry.go](../../internal/plugin/registry.go) — exclusivity gates
- [internal/services/report_processor.go](../../internal/services/report_processor.go) — ingest fork point
- [internal/services/parallel_ingest.go](../../internal/services/parallel_ingest.go) — Kruize legacy path (`processLegacyFile`)
- internal/featureflags/flags.go — Unleash flag evaluation
- `internal/config` — **no** `DUAL_WRITE_ENABLED` / `KRUIZE_WORKER_CONCURRENCY`
  binding exists at head; the operator page and runbook section were removed in
  [#1057](https://github.com/pgarciaq/ros-ocp-backend/issues/1057).
