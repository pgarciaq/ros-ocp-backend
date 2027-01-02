# Configuration Reference

Complete environment variable reference for ROS-OCP Backend. Values are loaded
via [Viper](https://github.com/spf13/viper) from process environment (and
`.env` in local development). In Red Hat OpenShift / Clowder deployments, many
connection settings are injected automatically from the platform.

For algorithm-specific thresholds (container percentiles, GPU classification,
snapshot staleness, etc.), see [Configurability Reference](../architecture/configurability.md).
This document focuses on **platform wiring**, **performance tuning**, and
**operational controls**.

> **Last verified:** 2027-01-02

---

## Configuration Precedence (Thresholds)

Recommendation thresholds follow a three-tier model documented in
[configurability.md](../architecture/configurability.md):

1. **Admin env var** (`ROS_*`) — locks the field platform-wide
2. **Tenant Settings API** — per-`org_id` overrides when not locked
3. **Compiled default** — hardcoded fallback in engine/plugin code

Performance env vars in this document are **platform-wide only** (not
tenant-configurable).

---

## Performance Tuning (Batches 1–3)

These variables were added or formalized during the native-engine performance
optimization work (typed columns, parallel ingestion, connection pooling, RBAC
caching, threshold recalc fan-out, reship concurrency).

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_KAFKA_PARALLEL` | `true` | Enable parallel Kafka message processing. When `true` and `ROS_KAFKA_WORKERS` > 1, messages are dispatched to a worker pool. Partition-level mutexes preserve ordering within a partition. |
| `ROS_KAFKA_WORKERS` | `3` | Number of Kafka worker goroutines when parallel mode is enabled. Increase for CPU-bound clusters with low per-message I/O; decrease if DB pool is saturated. |
| `ROS_RBAC_CACHE_TTL` | `60` (seconds) | In-memory TTL for RBAC permission lookups keyed by `X-Rh-Identity`. Set `0` to disable caching (every API request hits RBAC). |
| `ROS_THRESHOLD_RECALC_CONCURRENCY` | `3` | Max parallel clusters during async threshold recalculation after Settings API PUT. |
| `ROS_DB_MIN_CONNS` | `2` | pgxpool minimum idle connections kept open. |
| `ROS_DB_MAX_CONN_LIFETIME` | `30` (minutes) | Maximum lifetime of a pooled connection before recycle. |
| `ROS_DB_MAX_CONN_IDLE_TIME` | `5` (minutes) | Maximum idle time before a connection is closed. |
| `ROS_DB_STATEMENT_CACHE_MODE` | `describe` | pgx prepared-statement cache mode (`describe`, `prepare`, or `describe_exec`). `describe` avoids server-side prepare overhead for ad-hoc queries. |
| `ROS_RESHIP_CONCURRENCY` | `2` | Parallel masu `reship_ros` calls per org during business-hours backfill. Coordinate with masu rate limits when raising. |

Related database pool settings (pre-existing, often tuned together):

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_DB_MAX_CONNS` | `10` | pgxpool maximum connections per process (API, processor, poller — Kruize-legacy only — each have their own pool). In multi-replica deployments, total connections = `replicas × max_conns` — coordinate with PostgreSQL `max_connections`. See [horizontal scaling](performance-and-scalability.md#horizontal-scaling). |
| `ROS_DB_ACQUIRE_TIMEOUT_SECS` | `5` | Max wait when acquiring a connection from the pool. `0` = unlimited wait. |
| `ROS_HEAVY_API_STATEMENT_TIMEOUT_MS` | `28000` (SaaS) / `45000` (on-prem) | Extended `SET LOCAL` timeout for heavy endpoints (`savings-summary`, fleet-wide container list). Auto-detected based on deployment mode. |

### Gateway Timeout Alignment

Heavy API queries must complete before the upstream gateway drops the connection.
When `ACG_CONFIG` is present (Clowder/SaaS), the default is automatically lowered
to **28000ms**. On-prem deployments retain **45000ms**. An explicit
`ROS_HEAVY_API_STATEMENT_TIMEOUT_MS` env var always takes precedence.

**Formula:** `statement_timeout = gateway_budget - 2000ms`

| Environment | Gateway budget | Recommended value |
|-------------|---------------|-------------------|
| SaaS (console.redhat.com) | ~30s | `28000` (auto-detected) |
| On-prem (no gateway) | None | `45000` (default) |
| On-prem behind custom gateway | Varies | `gateway_budget - 2000` (set explicitly) |

---

## Application

| Variable | Default | Purpose |
|----------|---------|---------|
| `SERVICE_NAME` | `rosocp` | Service identifier in structured logs (`service` field). |
| `LOG_LEVEL` | `INFO` | Log verbosity: `DEBUG`, `INFO`, `ERROR`. |
| `LogFormater` | `text` (local), JSON (Clowder) | Log output format. |
| `API_PORT` | `8000` | REST API listener port. |
| `PROMETHEUS_PORT` | `5005` (local), `9000` (Clowder) | Metrics and probe port (processor/Kruize poller); API also runs a separate metrics listener on this port. |
| `READ_HEADER_TIMEOUT` | `15` (seconds) | HTTP read-header timeout for API server. |
| `RECORD_LIMIT_CSV` | `1000` | Max CSV rows per export batch. |
| `CSV_STREAM_INTERVAL` | `100` | Rows between CSV stream flush intervals. |
| `MAXIMUM_COUNT_PER_QUERY_PARAM` | `5` | Max values allowed per repeated query parameter. |
| `GLOBAL_HTTP_CLIENT_TIMEOUT_SECS` | `30` | Default timeout for outbound HTTP clients (RBAC, masu, sources). |
| `DATA_RETENTION_PERIOD` | `15` | Legacy data retention period (days). |

---

## Database

Connection parameters. In Clowder, these are set from the platform database binding.

| Variable | Default (local) | Purpose |
|----------|-----------------|---------|
| `DB_HOST` | `localhost` | PostgreSQL host. |
| `DB_PORT` | `15432` | PostgreSQL port. |
| `DB_NAME` | `postgres` | Database name. |
| `DB_USER` | `postgres` | Database user. |
| `DB_PASSWORD` | `postgres` | Database password. |
| `DB_SSL` | `disable` | SSL mode (`disable`, `require`, `verify-full`, etc.). |
| `DB_CA_CERT` | (empty) | Path to CA certificate for TLS verification. |

See **Performance Tuning** above for `ROS_DB_*` pool variables.

---

## Kafka

| Variable | Default (local) | Purpose |
|----------|-----------------|---------|
| `KAFKA_BOOTSTRAP_SERVERS` | `localhost:29092` | Broker list (comma-separated). |
| `KAFKA_CONSUMER_GROUP_ID` | `ros-ocp` | Consumer group for processor and Kruize poller. All replicas must use the **same** group ID for Kafka to distribute partitions across them — this is the mechanism for [horizontal scaling](performance-and-scalability.md#horizontal-scaling). |
| `KAFKA_AUTO_COMMIT` | `false` | Auto-commit offsets. `false` = manual commit after successful processing (recommended). |
| `UPLOAD_TOPIC` | `hccm.ros.events` | Topic for cluster upload events (processor). |
| `RECOMMENDATION_TOPIC` | `rosocp.kruize.recommendations` | Topic for Kruize recommendation requests (Kruize legacy poller). |
| `SOURCES_EVENT_TOPIC` | `platform.sources.event-stream` | Platform Sources lifecycle events. |
| `ROS_KAFKA_SESSION_TIMEOUT_MS` | `120000` | Kafka consumer `session.timeout.ms`. Must exceed the longest single-message processing time to avoid unnecessary rebalances during large manifest ingestion. |
| `ROS_KAFKA_HEARTBEAT_INTERVAL_MS` | `30000` | Kafka consumer `heartbeat.interval.ms`. Should be no more than 1/3 of `ROS_KAFKA_SESSION_TIMEOUT_MS` per Kafka documentation. |

SASL/TLS variables (`KafkaUsername`, `KafkaPassword`, `KafkaSASLMechanism`,
`KafkaSecurityProtocol`, `KafkaCA`) are injected by Clowder when Kafka auth is
enabled — not set manually in production.

See **Performance Tuning** for `ROS_KAFKA_PARALLEL` and `ROS_KAFKA_WORKERS`.

---

## RBAC

| Variable | Default (local) | Purpose |
|----------|---------|---------|
| `RBAC_ENABLE` | `false` (local), `true` (Clowder) | Enable RBAC middleware on API routes. |
| `RBACHost` | `localhost` | RBAC service hostname. |
| `RBACPort` | `9080` | RBAC service port. |
| `RBACProtocol` | `http` | RBAC URL scheme. |

See **Performance Tuning** for `ROS_RBAC_CACHE_TTL`.

---

## Koku / Masu Integration

| Variable | Default | Purpose |
|----------|---------|---------|
| `KOKU_MASU_URL` | (empty) | Base URL for Koku masu API (savings estimates, business-hours reship, currency). |
| `ROS_SAVINGS_ESTIMATES_ENABLED` | `true` | Fetch effective rates from masu for dollar savings fields. |
| `ROS_RESHIP_POLLER_INTERVAL_SECS` | `60` | Background reship retry interval (seconds). |
| `ROS_RESHIP_MAX_RETRIES` | `10` | Consecutive reship failures before the poller gives up: one error at exhaustion, then quiet; restart re-arms the budget. |
| `ROS_USER_CURRENCY_CACHE_TTL_SECONDS` | `3600` | TTL for per-org user currency cache. |
| `ROS_USER_CURRENCY_CACHE_MAX_ENTRIES` | `1000` | Max entries in user currency LRU cache. |
| `ROS_EXCHANGE_RATE_CACHE_TTL_SECONDS` | `3600` | TTL for per-org+pair exchange rate cache. |
| `ROS_EXCHANGE_RATE_CACHE_MAX_ENTRIES` | `2000` | Max entries in exchange rate LRU cache. |
| `ROS_BUSINESS_HOURS_RESHIP_FORWARD_ONLY_FALLBACK` | `false` | After max poller retries, transition the cluster to forward-only BH recommendations (clears the pending flag) instead of leaving it pending. |

See **Performance Tuning** for `ROS_RESHIP_CONCURRENCY`.

---

## Feature Flags and Plugins

---

## Feature Flags and Plugins

Recommendation domains are toggled at runtime via two environment variables that load into
`Config.EnabledPlugins` / `Config.DisabledPlugins` (`internal/config/config.go`) and are applied in
[`internal/plugin/registry.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/plugin/registry.go).

### Plugin enablement

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_ENABLED_PLUGINS` | (empty) | Comma-separated **allowlist**. When empty, all native plugins run. When non-empty, **only** listed plugins run. |
| `ROS_DISABLED_PLUGINS` | (empty) | Comma-separated **denylist**. Applied for enablement only when the allowlist is **empty**: subtracts plugins from the default set. Enablement ignores it when `ROS_ENABLED_PLUGINS` is set, but retired-name validation still checks it — `slo` here is fatal even with an allowlist set. |

**Available plugins:** `container`, `namespace`, `node`, `gpu`, `pvc`, `quota`, `cluster-quota`, `snapshot`, `vm`, `hcp`

- **Unknown names warn.** An allowlist entry that matches no registered plugin (for example the retired `kruize` name) logs a warning. If the allowlist matches **no** registered plugin at all, startup is **fatal**; a mixed list such as `kruize,container` warns and starts with the registered plugins.
- **The retired `slo` name is fatal.** `slo` was fused into `hcp` (#1240), so listing it in either `ROS_ENABLED_PLUGINS` or `ROS_DISABLED_PLUGINS` refuses startup with a `level=fatal` log naming `slo` as retired and `hcp` as the fusion target (`plugin registry: ROS_ENABLED_PLUGINS lists "slo", a retired plugin name (fused into "hcp"); remove it`). A stale allowlist would otherwise silently drop both fused CSV claims' plugin dispatch and `hcp`'s history-retention declaration: the core fallback still ingests both payloads and still sweeps both declared history tables (they are core-listed), and the correlator-owned `hcp_correlation_advisories` keeps its `expires_at` self-clean either way. The rejection is exact-name only — `slox` / `slo2` keep the benign unknown-name path above.
- **An unknown denylist entry is benign.** It logs a "no effect" warning and never blocks startup.

### Build-time plugin sets (compile-time enablement)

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

**Disable namespace recommendations** (either approach):

```bash
# Denylist (default allowlist = all native plugins). Prefer this: it says
# exactly what stops.
ROS_DISABLED_PLUGINS=namespace

# Allowlist. This is TOTAL for registry-owned claims/routes: omitting hcp
# removes its two CSV claims and the /hcp API routes (404). The core per-type
# fallback still ingests BOTH payloads (slo and hcp-capacity), so omitting hcp
# is not an ingestion stop. The list below is the whole native set minus
# namespace.
ROS_ENABLED_PLUGINS=container,node,gpu,pvc,quota,cluster-quota,snapshot,vm,hcp
```

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_BUSINESS_HOURS_ENABLED` | `true` | Business-hours routes, ingestion dual-stream, reship poller. |
| `ROS_THRESHOLD_RECALCULATION_ENABLED` | `true` | Async recalc when tenant threshold settings change. |

Unleash (feature flags) is **not** configured or read: there is no feature-flag
client in the service, and a Clowder `featureFlags` section in the environment
is ignored. Feature gating is done with `ROS_ENABLED_PLUGINS` /
`ROS_DISABLED_PLUGINS` (above).

---

## Retention and Staleness

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_RETENTION_MONTHS` | `6` | Monthly digest partition retention. |
| `ROS_HISTORY_RETENTION_DAYS` | `90` | Historical recommendation archive retention. |
| `ROS_STALENESS_THRESHOLD_HOURS` | `48` | Hours without cluster report before recommendations marked stale. |
| `ROS_STALE_CLEANUP_DAYS` | `30` | Delete stale recommendations older than N days. (`ROS_STALE_ARCHIVE_DAYS` deprecated alias still accepted.) |
| `ROS_MAX_LOOKBACK_DAYS` | `90` | Max digest lookback for recommendation queries. |

---

## Sources API

| Variable | Default | Purpose |
|----------|---------|---------|
| `SOURCES_API_BASE_URL` | `http://127.0.0.1:8002` | Platform Sources API base URL. |
| `SOURCES_API_PREFIX` | `/api/sources/v3.1` | Sources API path prefix. |

---

## CloudWatch (SaaS)

| Variable | Default | Purpose |
|----------|---------|---------|
| `CW_LOG_STREAM_NAME` | `rosocp` | CloudWatch log stream name. |
| `CwLogGroup`, `CwRegion`, `CwAccessKey`, `CwSecretKey` | (Clowder) | CloudWatch credentials and destination. |

---

## Tag Sync

Resolved OpenShift tags from Koku are stored on `org_container_keys.resolved_tags` and
exposed for list filtering when tag sync is enabled.

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_TAGS_ENABLED` | `true` | Master switch for tag list filters (and push API when source=api). Koku has a separate setting of the same name that defaults to `false`; the chart wires both. |
| `ROS_TAGS_SOURCE` | `api` (chart / deployed); `db` (binary unset) | `api` = push into `resolved_tags` (on-prem chart and SaaS default); `db` = direct Koku PostgreSQL reads (advanced). |
| `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS` | (empty) | Comma-separated Kubernetes ServiceAccounts allowed to call the push API (api source only), written `namespace:name`; a bare name is refused at startup. |
| `ROS_TAGS_DEV_TOKEN` | (empty) | Dev-only bearer token fallback for push auth (api source). |
| `ROS_TAGS_SYNC_MAX_BODY_MIB` | `10` | Max request body size (MiB) for `POST /internal/tags/sync` (api source). |
| `ROS_SETTINGS_MAX_BODY_MIB` | `1` | Max request body size (MiB) for settings writes (`PUT`/`POST`/`PATCH`/`DELETE` under `/recommendations/openshift/settings/`); larger bodies answer HTTP 413. |

When `ROS_TAGS_SOURCE=api` (chart default and SaaS), Koku pushes resolved namespace tags via
`POST /api/cost-management/v1/internal/tags/sync` using
`Authorization: Bearer <service-account-token>`. Sync freshness is available at
`GET /api/cost-management/v1/internal/tags/status?org_id=<org_id>`.

**Authentication:** Kubernetes ServiceAccount token validation via TokenReview API.
See [tag-sync-auth.md](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/tag-sync-auth.md) for current auth and the planned **mTLS** upgrade.

**Data flow and lifecycle:** [tag-sync.md](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/tag-sync.md)

List filtering supports Koku syntax `?filter[tag:key]=value1,value2` (OR within a key,
AND across keys). Fleet savings summary supports `?group_by[tag:key]=*` for per-tag-value
container savings aggregation. Empty tag-filtered lists may include `meta.warnings`.
With advanced `ROS_TAGS_SOURCE=db`, startup verifies `reporting_enabledtagkeys` is reachable.
See [features/tag-filtering.md](../features/tag-filtering.md).

---

## OOM Feedback

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_OOM_BASE_BUMP` | `0.15` | Log-scaling factor for post-OOM memory bump. Accepted range `(0, 1.0]`; anything else stops startup. |
| `ROS_OOM_MAX_BUMP` | `1.60` | Maximum memory bump multiplier after OOM kills. Accepted range `[1.0, 5.0]`; anything else stops startup. |

---

## Idle / Zombie Detection

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_IDLE_DETECTION_ENABLED` | `true` | Master switch for inline idle/zombie classification. |
| `ROS_IDLE_ZOMBIE_CPU_MILLICORES` | `1` | P95 CPU (millicores) below this → zombie candidate. |
| `ROS_IDLE_ZOMBIE_PEAK_MILLICORES` | `10` | Peak CPU below this confirms zombie. |
| `ROS_IDLE_CPU_UTILIZATION_PCT` | `2` | P95 CPU as % of request; below → idle. |
| `ROS_IDLE_MEMORY_UTILIZATION_PCT` | `5` | P95 memory as % of request; below → idle. |
| `ROS_IDLE_BURST_RATIO` | `10` | `peak/P95` above this → bursty (stay active). |
| `ROS_IDLE_MIN_OBSERVATION_DAYS` | `14` | Minimum digest days before classifying. |
| `ROS_IDLE_EXCLUDE_NAMESPACES` | `kube-system,openshift-*` | Comma-separated namespace globs to skip. |
| `ROS_IDLE_EXCLUDE_WORKLOAD_TYPES` | `DaemonSet` | Comma-separated owner kinds to skip. |

Tenant Settings API overrides for these thresholds are planned; env + defaults apply today.
See [idle-detection.md](../features/idle-detection.md).

---

## Engine Thresholds (Summary)

Platform-wide defaults for sizing and classification. Each can lock the
corresponding Settings API field when set. Full descriptions and tenant
override behavior: [configurability.md](../architecture/configurability.md).

**A variable locks a field only when it holds a non-empty value.** An exported
but empty value (`ROS_QUOTA_HEADROOM_PERCENT=`) is treated as unset: the
compiled default applies, the field stays out of `locked_fields`, and a tenant
`PUT` is accepted. The same rule governs the snapshot, quota, cluster-quota,
idle, VM and HCP settings, so a stray empty value in a deployment file cannot
report a lock that does not lock.

### Container

`ROS_CONTAINER_CPU_COST_PERCENTILE`, `ROS_CONTAINER_CPU_PERF_PERCENTILE`,
`ROS_CONTAINER_MEM_COST_PERCENTILE`, `ROS_CONTAINER_MEM_PERF_PERCENTILE`,
`ROS_CONTAINER_MIN_MARGIN`, `ROS_CONTAINER_MAX_MARGIN`,
`ROS_CONTAINER_LIMIT_MULTIPLIER`, `ROS_CONTAINER_CPU_FLOOR_MC`,
`ROS_CONTAINER_IDLE_CPU_THRESHOLD_MC`, `ROS_CONTAINER_IDLE_MEM_THRESHOLD_KIB`,
`ROS_CONTAINER_MEM_TREND_SLOPE_THRESHOLD`, `ROS_CONTAINER_LOW_CONFIDENCE_THRESHOLD`

### Namespace

`ROS_NAMESPACE_*` — same shape as container (see configurability doc).

### Node

`ROS_NODE_UNDERUTIL_THRESHOLD`, `ROS_NODE_OVERCOMMIT_THRESHOLD`,
`ROS_NODE_ALLOCATABLE_FACTOR`, `ROS_NODE_STRANDED_IMBALANCE_THRESHOLD`,
`ROS_NODE_EMA_ALPHA`, `ROS_NODE_COST_TARGET_UTILIZATION`,
`ROS_NODE_PERF_TARGET_UTILIZATION`,
`ROS_NODE_PERF_CONSOLIDATION_HEADROOM_MULTIPLIER`, `ROS_NODE_TREND_MIN_DAYS`

### GPU

`ROS_GPU_IDLE_THRESHOLD`, `ROS_GPU_UNDERUTILIZED_SM_THRESHOLD`,
`ROS_GPU_UNDERUTILIZED_TENSOR_THRESHOLD`, `ROS_GPU_MEMBOUND_DRAM_THRESHOLD`,
`ROS_GPU_MEMBOUND_TENSOR_THRESHOLD`, `ROS_GPU_FB_HEADROOM_FACTOR`,
`ROS_GPU_COMPUTE_BOUND_DRAM_THRESHOLD`, `ROS_GPU_MIG_FB_PERCENTILE`,
`ROS_GPU_CONFIDENCE_DAYS_TIER1/2/3`, `ROS_GPU_SPIKE_RATIO_THRESHOLD`,
`ROS_GPU_SPIKE_CONFIDENCE_PENALTY`, `ROS_GPU_NO_PROFILING_CONFIDENCE_FACTOR`,
`ROS_GPU_TIMESLICING_*`, `ROS_GPU_NODE_FRESHNESS_DAYS`

### PVC

`ROS_PVC_OVERSIZED_THRESHOLD`, `ROS_PVC_NEAR_FULL_THRESHOLD`,
`ROS_PVC_MIN_TREND_DAYS`, `ROS_PVC_RECOMMENDED_SIZE_MULTIPLIER`,
`ROS_PVC_MIN_RECOMMENDED_GIB`, `ROS_PVC_DAYS_TO_FULL_ALERT`

### Snapshot

`ROS_SNAPSHOT_ORPHAN_AGE_DAYS`, `ROS_SNAPSHOT_NEVER_RESTORED_DAYS`,
`ROS_SNAPSHOT_STALE_DAYS`, `ROS_SNAPSHOT_REDUNDANT_THRESHOLD`,
`ROS_SNAPSHOT_COST_PER_GIB_MONTH`, `ROS_SNAPSHOT_INVENTORY_FRESH_HOURS`,
`ROS_SNAPSHOT_INVENTORY_RETENTION_HOURS`, `ROS_SNAPSHOT_STALE_GRACE_HOURS`

### Term windows (per plugin)

Read via viper in [`internal/config/env.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/config/env.go) and applied in
[`internal/engine/term_config.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/term_config.go). Format:
`ROS_TERMS_<PLUGIN>_<TERM>_<FIELD>` where `<PLUGIN>` is the
recommendation type (`CONTAINER`, `NAMESPACE`, `NODE`, `GPU`, `PVC`, `SNAPSHOT`),
`<TERM>` is `SHORT`, `MEDIUM`, or `LONG`, and `<FIELD>` is one of:

| Field suffix | Type | Example |
|--------------|------|---------|
| `WINDOW_DAYS` | int | `ROS_TERMS_CONTAINER_LONG_WINDOW_DAYS=45` |
| `MIN_DATA_DAYS` | int | `ROS_TERMS_CONTAINER_MEDIUM_MIN_DATA_DAYS=3` |
| `DECAY_HALFLIFE_HOURS` | float | `ROS_TERMS_CONTAINER_MEDIUM_DECAY_HALFLIFE_HOURS=168` |

When set, the env var **locks** that term field platform-wide (tenant Settings API cannot override).

---

## Centralized configuration

All production environment variables are loaded through
[`internal/config/config.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/config/config.go) (viper + `Config` struct).
Per-plugin term overrides use dynamic keys (`ROS_TERMS_<PLUGIN>_<TERM>_<FIELD>`) read via
[`config.EnvString`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/config/env.go) — see [Term windows](#term-windows-per-plugin).

Plugin fields: `EnabledPlugins` (`ROS_ENABLED_PLUGINS`), `DisabledPlugins` (`ROS_DISABLED_PLUGINS`).
CSV download: `CSVMaxBodyBytes`, `CSVDownloadTimeoutSecs`, `CSVAllowedHosts`.
Kubernetes tag sync auth: `KubernetesSATokenPath`, `KubernetesTokenReviewURL`.

---

## Tuning Guidelines

### Processor throughput

Default settings are sized for typical deployments. Per the [CNCF 2025 Annual Survey](https://www.cncf.io/reports/cncf-annual-survey-2025/), the industry median is ~370 containers per cluster — at which the defaults process a full upload in under 1 second. Operators managing significantly larger clusters (5,000+ containers, top-percentile per [Datadog 2025](https://www.datadoghq.com/container-report/)) should consult the [horizontal scaling guide](performance-and-scalability.md#horizontal-scaling).

1. Start with defaults (`ROS_KAFKA_PARALLEL=true`, `ROS_KAFKA_WORKERS=3`).
2. If CPU is underutilized and `rate(rosocp_kafka_messages_processed_total[5m])`
   is below expected upstream volume, increase `ROS_KAFKA_WORKERS` (watch DB
   pool saturation via `rosocp_db_error_total` and query latency).
3. Ensure `ROS_DB_MAX_CONNS` ≥ workers + headroom for concurrent writes.

### API latency under RBAC load

1. Default `ROS_RBAC_CACHE_TTL=60` reduces RBAC HTTP round-trips per identity.
2. Lower TTL (e.g. `30`) if permission changes must propagate faster.
3. Set `0` only for debugging — every request hits RBAC.

### Threshold recalculation

1. `ROS_THRESHOLD_RECALC_CONCURRENCY` controls parallel cluster fan-out.
2. Clusters with unchanged threshold hash are skipped (`status=skipped` on
   `ros_threshold_recalculation_total`).
3. Disable entirely with `ROS_THRESHOLD_RECALCULATION_ENABLED=false` on
   constrained environments.

### Business-hours reship

1. `ROS_RESHIP_CONCURRENCY=2` balances masu load vs backfill speed.
2. Increase only after confirming masu can handle parallel `reship_ros` calls.

---

## Source

All defaults and validation logic: [`internal/config/config.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/config/config.go).

## Related Documentation

| Document | Scope |
|----------|-------|
| [Configurability Reference](../architecture/configurability.md) | Threshold semantics and Settings API |
| [Monitoring](../monitoring.md) | Metrics tied to these settings |
| [Retention](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/retention.md) | Data lifecycle env vars |
| [RBAC](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/rbac.md) | Authorization configuration |
