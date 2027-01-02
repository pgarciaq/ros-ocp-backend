# Plugin Reference

> **Last verified:** 2027-01-02

This section documents each recommendation plugin: endpoints, settings, savings behavior,
and links to feature docs.

**All pages under `plugin-reference/` are hand-maintained** in `docs-site/plugin-reference/`
and committed to git. Edit them directly — do **not** expect `make docs-build` or CI to
regenerate them from Go source. The exception is a marked `docsgen` region — the
[trait matrix](#trait-matrix) below and each plugin page's notification-code table — which
`cmd/docsgen` renders from the plugin registry and the notification catalog
(`make docs-generate`). A plugin added through a new
`internal/plugins/import_<name>.go` blank import and listed in `KnownPlugins`
appears in both without a hand edit; a code added to a plugin's `filter[plugin]`
set appears in its table.

For product behavior (capabilities, algorithms, configuration), prefer:

- [Features](../features/index.md)
- [Configurability Reference](../architecture/configurability.md)
- [Recommendation Engines](../architecture/recommendation-engines.md)

Plugin-reference pages link into those docs and into `internal/plugins/*/`.

**Scaffold a new plugin:** `make new-plugin NAME=...` (see
[Local Development — Adding a plugin](../development.md#adding-a-plugin) and
[`cmd/newplugin`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/cmd/newplugin)).

**Trait catalog (what each trait means):** [Plugin Traits](../architecture/plugin-traits.md) — role, when to use,
who implements it. The [matrix](#trait-matrix) below is a checklist only. Go
signatures and design notes: [Plugin Architecture §4](../architecture/plugin-architecture.md#4-plugin-interfaces-trait-based).

## Refresh path

| Action | Command / path |
|--------|----------------|
| Edit a plugin page | Change `docs-site/plugin-reference/<name>.md` and commit |
| Preview the site | `make docs-serve` (does **not** overwrite plugin-ref) |
| Assemble `contributing.md` / `changelog.md` copies | `make docs-generate` (CI runs this before Pages build) |
| Regenerate every marker-delimited `docsgen` block (all families listed in `CONTRIBUTING.md`) | `make docs-generate` (runs `cmd/docsgen`) |
| Verify the committed copies were not overwritten | `make docs-check-generated` (CI runs this before Pages build) |
| Optional gomarkdoc dump (maintainers only) | `DOC_GENERATE_GOMARKDOC=1 make docs-generate` — **overwrites** curated `plugin.md` and `example.md`; review the diff carefully |

`scripts/generate-docs.sh` no longer copies `docs/architecture/` or `docs/operations/` over
`docs-site/` — those trees are curated under `docs-site/`.

## Package Hierarchy

```
internal/plugin/          ← Trait interfaces and registry
internal/plugins/         ← Aggregator (imports all production plugins)
internal/plugins/
├── container/            ← CPU/memory recommendations
├── gpu/                  ← GPU utilization and MIG/time-slicing
├── node/                 ← Node sizing and utilization
├── pvc/                  ← PVC storage right-sizing
├── quota/                ← ResourceQuota hard-limit recommendations
├── cluster-quota/        ← ClusterResourceQuota team-pool recommendations
├── namespace/            ← Namespace usage-based sizing
├── snapshot/             ← VolumeSnapshot staleness
├── hcp/                  ← HyperShift observer + SLO rollup store + fleet-capacity CSV ingest
├── vm/                   ← OpenShift Virtualization VM right-sizing
└── example/              ← Authoring template for new plugins
```

## Build-time plugin sets (compile-time enablement)

> The consolidated how-to — compiling, enabling, inspecting, and the
> incremental-only policy — lives in the [Enablement Guide](enablement.md).
> This section keeps the per-plugin reference view.

Runtime enablement selects from the plugins **compiled into the binary**. The
default is the full set: an untagged `go build`, `make build`, or an image built
without a `PLUGIN_TAGS` build arg links every production plugin and behaves
exactly as before. A reduced build physically omits plugins; it does not merely
disable them.

- **Makefile syntax:** `make build PLUGINS=vm,gpu` builds the always-present
  `container` + `namespace` pair plus `vm` and `gpu`. `PLUGINS=` takes registry
  names (comma or space separated), is validated by
  `scripts/expected_plugin_set.sh`, and fails on an unknown name before the
  compiler runs. `make plugin-tags PLUGINS=cluster-quota,vm` prints the resolved
  tags. `PLUGIN_TAGS=` is the raw-tag alternative
  (`make build PLUGIN_TAGS="ros_plugins_minimal ros_plugin_vm"`); set only one
  of `PLUGINS=` / `PLUGIN_TAGS=`.
- **Image builds:** the Dockerfile takes the raw tags as
  `--build-arg PLUGIN_TAGS="ros_plugins_minimal ros_plugin_vm"`; an empty or
  absent arg is the full build. `make docker-build PLUGINS=vm,gpu` resolves names
  the same way as `make build`.
- **Design point 6 — a per-plugin tag alone builds everything.** Every
  conditional import file is
  `//go:build ros_plugin_<name> || !ros_plugins_minimal`. Without the
  `ros_plugins_minimal` base, `!ros_plugins_minimal` is true for every file, so
  `go build -tags ros_plugin_vm` compiles the whole catalog. Reduced sets must
  always be `ros_plugins_minimal` **plus** additions; `PLUGINS=` emits that
  shape for you.
- **Inspect a binary:** `rosocp plugins` prints
  `{"compiled_in":[...],"unavailable":[...]}` — sorted arrays, `[]` when empty —
  without a database and without `Boot`/`Init`, so it works under the same
  environment whose startup fatal points at it. Startup also logs
  `Plugin registry: compiled_in_plugins: [...]`.
- **Known-but-omitted is fatal.** If `ROS_ENABLED_PLUGINS` names a catalog
  plugin that is not compiled into the binary, startup refuses before any DB
  access, names every omitted plugin, and points at `rosocp plugins`. An unknown
  name (a typo) is not this fatal; it follows the existing unknown-name handling
  above, and a compiled-out name in `ROS_DISABLED_PLUGINS` is benign. Full
  builds never take this path.
- **Fallback writers are gated by compiled presence.** The core per-file
  fallback writers for `pvc`, `snapshot`, `cluster-quota`, and `vm` do not run
  when their plugin is compiled out. The gate is registration presence, not env
  enablement: in a full build every plugin is registered, so env-disabling one
  leaves its previous fallback behavior unchanged; a minimal build stops those
  writes. Retention is not uniform: digest-class tables are swept by their
  owning plugin's `RetentionProvider`, so an omitted plugin's digest tables
  freeze while any retention provider is enabled — `container` and
  `namespace` both declare one, so this is every default build. Only a
  zero-provider allowlist (excluding every `RetentionProvider` plugin) falls
  back to the generic core sweep, whose fixed list includes node and GPU
  digests regardless of those plugins' presence. Core-owned history tables
  keep aging unconditionally either way. The exception is HCP: its SLO and
  HCP-capacity fallback writers stay alive unconditionally because core sweeps
  their tables (#1240 ruling 3), so omitting `hcp` is not a feature-wide
  exclusion of HCP payload ingest.
- **Incremental-only policy.** Build sets and env sets only ever **gain**
  plugins. Rollback and disaster-recovery restore require a **compatible build
  AND env set**: either can shrink effective membership (an older/smaller image
  or a narrower allowlist). Data written before a shrink is not adopted or
  migrated: core-owned history tables keep aging under the normal retention
  policy, but an omitted plugin's digest tables freeze instead of aging out,
  leaving a frozen backlog (no `RetentionProvider`, no core adoption). The
  omitted plugin's own tables stop receiving new rows outside the HCP fallback
  exception above. Decremental support (orphan adoption/cleanup) is tracked in
  [#1260](https://github.com/pgarciaq/ros-ocp-backend/issues/1260), not here.
- **Docs builds reject tagged `GOFLAGS`.** `make docs-generate`,
  `make docs-lint`, `make docs-drift`, `make docs-sync-check`,
  `make docs-check-generated`, and `make docs-pdf-nav-check` fail closed when
  the effective `GOFLAGS` (from the environment or `go env -w`) carries
  `-tags`/`--tags`: `cmd/docsgen` links the aggregator and would otherwise
  render a partial plugin matrix. Unset `GOFLAGS` or remove the tag flag for
  docs work.

## Trait Matrix

See also the author-facing [Plugin Traits](../architecture/plugin-traits.md) catalog for explanations of each
interface.

<!-- docsgen:begin plugin-trait-matrix -->
| Plugin | CSVIngestor | IngestHook | APIProvider | APIEnricher | RetentionProvider | TermProvider |
|--------|:-----------:|:----------:|:-----------:|:-----------:|:-----------------:|:------------:|
| cluster-quota | ✓ |  | ✓ |  | ✓ |  |
| container | ✓ |  |  |  | ✓ | ✓ (max 90d) |
| gpu |  | ✓ | ✓ | ✓ | ✓ | ✓ (max 90d) |
| hcp | ✓ | ✓ | ✓ |  |  |  |
| namespace | ✓ |  | ✓ |  | ✓ | ✓ (max 90d) |
| node |  | ✓ | ✓ |  | ✓ | ✓ (max 90d) |
| pvc | ✓ |  | ✓ |  | ✓ | ✓ (max 365d) |
| quota |  |  | ✓ |  | ✓ |  |
| snapshot | ✓ |  | ✓ |  |  |  |
| vm | ✓ |  | ✓ |  | ✓ | ✓ (max 90d) |
<!-- docsgen:end plugin-trait-matrix -->

The matrix tracks `RetentionProvider` (digest-month cutoff). `hcp` additionally
implements `HistoryRetentionProvider` — the fused `slo` plugin's history-days
declaration — for `hosted_api_bucket_rollups` and `hcp_capacity_history`;
those tables deliberately have no `RetentionProvider` row (#701, #1240).
`hcp_correlation_advisories` is deliberately not in that declaration: it is
unpartitioned and the correlator expires it by `expires_at` every run.

## Plugin dependencies

What each plugin needs from other plugins, by level (**CSVs → digests → recs** — each dependency names its level). Verified against `internal/plugins/*/plugin.go` (hooks), generation SQL, and serving handlers.

| Plugin | Requires | Level | If requirement missing |
|---|---|---|---|
| container | — | — | — (foundation) |
| namespace | — | — | — |
| node | **container** | CSVs: the streaming pipeline writes node digests while parsing container CSVs (`node/plugin.go`); the hook only handles retained `Rows` | node digests go stale (recs not needed) |
| vm | — | — | — |
| pvc / snapshot / cluster-quota | — | — | — |
| hcp | **container** | observer reads `Coverage` (not only `Rows`) through the `IngestHook`; `slo` and `hcp-capacity` CSVs ingested as bucket rollups / fleet-capacity history; routes registered only when enabled | HCP rows unobserved (no association); plugin-path claims inactive (the core per-type fallback still ingests both payloads — documented boundary); surface 404s when disabled |
| quota | **container** | recs: aggregates sum `recommendation_sets` (`engine/quota/recommend_quota.go`) | soft: aggregates read as zeros (documented one-cycle lag) |
| gpu | **container** | CSVs: the streaming pipeline writes GPU digests; retained `Rows` can drive the hook; recs (MIG history, `has_gpu` marking) | soft: core GPU recs unaffected; history + flags degrade (degradation must be user-visible via notification code, not logs-only) |
| business-hours (each variant) | its own entity (see [BH digest sources](business-hours.md#per-entity-digest-sources)) | digests of that entity + shared schedules | that variant is dead; others unaffected |

### Enablement drag (transitive closure)

Read as "enabling X must also enable…". Container digestion is always-on (core fallback), so CSV-level drags hold today by accident; rec-level drags need the container plugin actually generating.

- `gpu` ⇒ **container** (CSVs + recs) · `quota` ⇒ **container** (recs) · `node` ⇒ **container** (CSVs only)
- `business-hours` ⇒ whichever entity's BH you want (container-BH→`container`, VM-BH→`vm`, node-BH→`node`, ns-BH→`namespace`, GPU-BH→`gpu`) + BH schedules
- `container`, `namespace`, `vm`, `pvc`, `snapshot`, `cluster-quota` ⇒ nothing
- **Misconfiguration:** any `ROS_ENABLED_PLUGINS` allowlist with `gpu`, `quota`, or `node` but without `container` is silently degraded. Decided: **no auto-drag** — the allowlist is explicit intent, and container enablement has visible scope consequences (recs served, telemetry volume). Violations fail fast at startup, naming the fix. The `robne` CLI already enforces this shape (`requireExplicitFilePlugins` errors on explicit selection, prunes silently on auto-detection); the server startup validation must mirror it.
- **Per-object label gating, per-entity verdicts.** Namespace scope is the default collection-scoping unit, not the only conceivable one:
  - *VMs, PVCs, snapshots: coherent but unbuilt.* Independent units — excluding one doesn't falsify others' recs. VMs/PVCs would need per-entity label joins (~dozens of queries each); snapshots only a label selector on the existing API list call (cheapest of the three). All await demand, with documented semantics.
  - *GPUs: split.* Frame-buffer series already follow the namespace label (HCP branch included). Per-GPU labels are impossible — GPUs aren't Kubernetes objects, nothing carries the label. VM-GPU mapping follows VM policy.
  - *Nodes: declined (math).* Capacity recs over partial-cluster data are wrong recs, not fewer recs. Whole-cluster on/off is the only sound control.
  - *Cluster objects: impossible (structure).* No namespace or object label can scope cluster-level queries.
  - Same key on admin-owned vs team-owned objects would need per-entity documented semantics — a shared unlabeled meaning is not assumed.

## Controlplane guardrail profile (W1)

Management control-plane rows (HCP namespaces) take stricter floors than generic app containers, on cost and perf engines alike. Detect-and-route: every row still flows; floors only ever raise recommendations, never lower or exclude them.

| | Generic | Controlplane guardrail |
|---|---|---|
| CPU floor | 25m (`ROS_CONTAINER_CPU_FLOOR_MC`) | `max(100m, 70% of current request)` |
| Memory floor | 4MiB (`ROS_CONTAINER_MEM_FLOOR_KIB`) | `max(128MiB, 70% of current request)` |
| Replica recs | optimized (min 2 deploy / 1 StatefulSet) | suppressed for HCP groups (operators own CP topology) |

Algorithm: build the known-HCP set once per run (payload manifest topology facts; empty means off) → per container group, route by namespace membership → override floors from the **window-median** request P50 (median resists single-bucket redeploy drops; the 1-row short window falls back to the absolute leg) → skip replica optimization for guardrailed groups.

Magic numbers, explained: **70%** fires only on gross over-request (never aggressive downsize); **100m/128MiB** sit above generic noise but below any real CP need, governing ceremonial or blank requests; **25m/4MiB** generic exists to block absurd near-zero app recs. Payload manifest whose `cluster_id` mismatches the CSV cluster fails fast (mixed payload dir). Implementation: `librobne/hcp` (rules, pin, floors) + hook in `librobne/engine` + `EngineConfig.HCPNamespaces`; CLI wired from manifest (#584 Path 1), server path tracked in #590.

## Term Defaults

| Plugin | Short | Medium | Long | Max |
|--------|-------|--------|------|-----|
| container | 1d window / 1d min | 7d / 3d min | 15d / 7d min | 90d |
| gpu | 1d / 1d | 7d / 3d | 15d / 7d | 90d |
| node | 1d / 1d | 7d / 3d | 15d / 7d | 90d |
| namespace | 1d / 1d | 7d / 3d | 15d / 7d | 90d |
| pvc | 7d / 3d | 30d / 14d | 90d / 30d | 365d |
| vm | 7d / 3d | 15d / 7d | 30d / 15d | 90d |
| hcp | 1d / 1d | 7d / 3d | 15d / 7d | 90d |

## Browsing

Use the sidebar to navigate to individual plugin documentation. Each page includes package
metadata, endpoints, key filters, notification codes, savings behavior, and links to feature
and architecture docs.

| Plugin / feature | Page |
|------------------|------|
| plugin (interfaces) | [plugin](plugin.md) |
| container | [container](container.md) |
| node | [node](node.md) |
| pvc | [pvc](pvc.md) |
| gpu | [gpu](gpu.md) |
| namespace | [namespace](namespace.md) |
| quota | [quota](quota.md) |
| cluster-quota | [cluster-quota](cluster-quota.md) |
| snapshot | [snapshot](snapshot.md) |
| hcp (fused SLO rollup store) | [hcp](hcp.md) |
| vm | [vm](vm.md) |
| example (template) | [example](example.md) |
| business-hours | [business-hours](business-hours.md) (cross-cutting enrichment, not a plugin) |
| idle-detection | [idle-detection](idle-detection.md) |

## Query parameters

List endpoints use Koku-aligned bracket notation (`filter[project]`, `order_by[field]`).
See [Query Parameters](query-parameters.md) for the full bracket-syntax reference.
