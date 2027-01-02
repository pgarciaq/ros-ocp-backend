# Configuration Reference

> **Last verified:** 2027-01-02

Environment variables for ROS-OCP Backend deployments. Set these on the
**API**, **processor**, and **recommendation-poller** (Kruize-legacy only —
native computes inline in the processor) Deployments as needed —
each process reads the same config struct but uses different subsets (for
example, Kafka variables apply to the processor; RBAC cache applies to the API).

!!! tip "Authoritative reference"
    For **every** default, env var, Settings API endpoint, JSON field name, and
    lock behavior (container, namespace, node, GPU, PVC, VM, quota, cluster-quota,
    snapshot, idle, business hours, global lock, infrastructure), use the
    **[Configurability Reference](architecture/configurability.md)**. This page
    focuses on deployment-oriented subsets.

In Red Hat OpenShift with the cost-onprem Helm chart or Clowder, database,
Kafka, and RBAC connection settings are usually injected by the platform. The
variables below are the ones operators most often tune explicitly.

---

## Global Settings Lock

Set `ROS_SETTINGS_LOCKED=true` to freeze **all** tenant Settings API overrides at compiled
defaults (same effect as clearing every org's settings rows). PUT and DELETE on settings routes
return `403 Forbidden` with `{"error":"settings are locked by platform administrator","locked":true}`.
GET responses include `settings_locked: true` and `locked_fields: ["*"]`.

Per-feature opt-outs (`ROS_SETTINGS_LOCKED_VM=false`, etc.) apply only when the global lock is on.
Individual admin env vars (for example `ROS_CONTAINER_CPU_COST_PERCENTILE`) still override defaults
on read even under the global lock.

### Startup log

When the API or processor starts with the global lock enabled, ROS logs a warning and lists any
per-feature opt-outs, for example:

```
ROS_SETTINGS_LOCKED=true: all tenant settings overrides will be ignored; compiled defaults enforced
ROS_SETTINGS_LOCKED: per-feature opt-out (tenant API allowed): vm
```

### Reset to defaults (DELETE)

When settings are **not** locked, `DELETE` removes tenant overrides for that route and returns
`204 No Content`. Examples:

| DELETE path | Effect |
|-------------|--------|
| `/recommendations/openshift/settings/snapshot` | Clear snapshot staleness overrides |
| `/recommendations/openshift/settings/vm` | Clear VM threshold / disk / I/O overrides |
| `/recommendations/openshift/settings/vm/terms` | Clear VM term-window overrides |
| `/recommendations/openshift/settings/container` | Clear container threshold overrides |
| `/recommendations/openshift/settings/terms?recommendation_type=<plugin>` | Clear generic term overrides for that plugin |

Other settings routes (quota, cluster-quota, idle-detection, business-hours) support DELETE as documented in
[Configurability — Settings API Routes](architecture/configurability.md#settings-api-routes).

### Generic terms lock

`GET/PUT/DELETE .../settings/terms?recommendation_type=<plugin>` is blocked when **either** the
plugin type is locked (e.g. `ROS_SETTINGS_LOCKED_VM` for `recommendation_type=vm`) **or** the generic
`ROS_SETTINGS_LOCKED_TERMS` lock is on. VM-only term windows at `/settings/vm/terms` use only the `vm` lock.

See [Configurability — Global Settings Lock](architecture/configurability.md#global-settings-lock)
for the full variable list and business-hours behavior.

---

## Performance Tuning

Added during native-engine performance optimization (parallel ingestion,
connection pooling, RBAC caching, threshold recalc fan-out, reship concurrency).

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_KAFKA_PARALLEL` | `true` | Enable parallel Kafka message processing. |
| `ROS_KAFKA_WORKERS` | `3` | Worker goroutines when parallel mode is on. Messages on the same Kafka partition are still processed serially. |
| `ROS_RBAC_CACHE_TTL` | `60` | RBAC permission cache TTL in seconds. `0` disables caching. |
| `ROS_RBAC_CACHE_MAX_ENTRIES` | `500` | Max entries in the in-memory RBAC permission LRU cache. Observable via `rosocp_rbac_cache_size` and `rosocp_rbac_cache_removals_total` (see [Monitoring](monitoring.md)). |
| `ROS_THRESHOLD_RECALC_CONCURRENCY` | `3` | Max parallel clusters during threshold recalculation. Coalesced duplicate triggers appear on `rosocp_threshold_recalc_coalesced_total`. |
| `ROS_DB_MIN_CONNS` | `2` | Minimum pgxpool connections. |
| `ROS_DB_MAX_CONN_LIFETIME` | `30` | Max connection lifetime in **minutes**. |
| `ROS_DB_MAX_CONN_IDLE_TIME` | `5` | Max idle connection time in **minutes**. |
| `ROS_DB_STATEMENT_CACHE_MODE` | `describe` | pgx statement cache mode (`describe`, `prepare`, `describe_exec`). |
| `ROS_DB_MAX_CONNS` | `10` | Maximum pgxpool connections per process. GORM and pgxpool share this single pool; all DB paths honor the same limit. Coordinate `ROS_DB_MAX_CONNS` × replica count against PostgreSQL `max_connections`. Legacy alias: `DB_POOL_SIZE` (deprecated). Local `.env.example` may suggest `5` as a lighter override. |
| `ROS_DB_ACQUIRE_TIMEOUT_SECS` | `5` | Pool acquire timeout. `0` = no limit. |
| `ROS_DB_CONNECT_TIMEOUT_SECS` | `10` | Bound on one connection attempt: dial, TLS, startup handshake **and** the `SET statement_timeout` session setup. Non-positive values fall back to `10` — there is no "unbounded" setting, because a peer that accepts TCP and stops answering would otherwise park pool construction forever ([#1122](https://github.com/pgarciaq/ros-ocp-backend/issues/1122)). Raise it only for a genuinely slow TLS/auth path; the worst case per attempt is 2× this value (startup budget + session-setup budget). |
| `ROS_DB_STATEMENT_TIMEOUT` | `25` | Session statement timeout in **seconds** for API connections. |
| `ROS_DB_INGEST_STATEMENT_TIMEOUT` | `120` | Per-transaction ingest timeout in **seconds** (`SET LOCAL` on batch writes). |
| `ROS_INGEST_FLUSH_BATCH_SIZE` | `math.MaxInt32` (unset) | **Staged-path only** (the Kafka/manifest batch): overrides the default 8,192-group threshold at which in-memory digest groups spill to disk before finalize. The streaming per-file paths ignore this knob (#822 — their mid-stream flush replaced complete container-day digests with fragments). Stream-path memory scales with the input file (`ROS_CSV_MAX_BODY_BYTES`, 500 MiB default). The staged path's BH sample-count accounting has a pre-existing defect when the knob is set small — [#858](https://github.com/pgarciaq/ros-ocp-backend/issues/858). |
| `ROS_INGEST_STRICT_ANALYTICS` | `true` | When `true` (default), block recommendation persistence and Kafka commit if history or quality writes fail (message retried). Set `false` for degraded mode: write recommendations and surface gaps via `rosocp_analytics_incomplete_total` and `analytics_incomplete` on container list responses. |
| `ROS_RESHIP_CONCURRENCY` | `2` | Parallel masu reship calls per org. |

### Go runtime memory (`GOMEMLIMIT`)

Go 1.19+ reads `GOMEMLIMIT` automatically. It sets a soft heap ceiling so the garbage
collector runs more aggressively before the cgroup OOM killer terminates the process.

| Variable | Default | Description |
|----------|---------|-------------|
| `GOMEMLIMIT` | (unset locally) | Soft memory limit for the Go runtime. Use Go unit format (`922MiB`), not Kubernetes `Mi`/`Gi`. |

The cost-onprem Helm chart sets this via `ros.goMemLimit` (~90% of each component's
container memory limit). Update those values when you change ROS memory limits.

!!! tip "Tuning order"
    Increase Kafka workers first if CPU is idle and ingestion lag is high. Then
    adjust `ROS_DB_MAX_CONNS` if you see pool timeouts. Raise reship concurrency
    only after confirming masu can handle the load.

---

## Database

| Variable | Default (local dev) | Description |
|----------|---------------------|-------------|
| `DB_HOST` | `localhost` | PostgreSQL hostname. |
| `DB_PORT` | `15432` | PostgreSQL port. |
| `DB_NAME` | `postgres` | Database name. |
| `DB_USER` | `postgres` | Database user. |
| `DB_PASSWORD` | `postgres` | Database password. |
| `DB_SSL` | `disable` | SSL mode. |
| `DB_CA_CERT` | (empty) | CA certificate path for TLS. |

Pool tuning variables are listed under [Performance Tuning](#performance-tuning).

---

## Kafka

| Variable | Default | Description |
|----------|---------|-------------|
| `KAFKA_BOOTSTRAP_SERVERS` | `localhost:29092` | Broker addresses (comma-separated). |
| `KAFKA_CONSUMER_GROUP_ID` | `ros-ocp` | Consumer group ID. |
| `KAFKA_AUTO_COMMIT` | `false` | Auto-commit offsets. Must stay `false` on the processor: with `true` the offset is committed about 5 seconds after the message is read, before processing finishes, so transient failures are never retried or dead-lettered. |
| `UPLOAD_TOPIC` | `hccm.ros.events` | Upload event topic (processor). |
| `SOURCES_EVENT_TOPIC` | `platform.sources.event-stream` | Sources lifecycle events. |

Parallel processing: `ROS_KAFKA_PARALLEL`, `ROS_KAFKA_WORKERS` (see Performance Tuning).

### Kafka resilience

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_KAFKA_MAX_TRANSIENT_RETRIES` | `5` | How many times a message is retried before it is moved to the Dead Letter Queue. Increase in environments with intermittent storage or database connectivity issues. |
| `ROS_KAFKA_DLQ_TOPIC` | `hccm.ros.events.dlq` | Topic that stores messages that could not be processed after all retries. Requires a Kafka topic (Helm/cost-onprem chart creates it automatically). |

---

## API and HTTP

| Variable | Default | Description |
|----------|---------|-------------|
| `API_PORT` | `8000` | REST API port. |
| `PROMETHEUS_PORT` | `9000` (Helm) / `5005–5007` (local) | Metrics scrape port. |
| `READ_HEADER_TIMEOUT` | `15` | HTTP read-header timeout (seconds). |
| `GLOBAL_HTTP_CLIENT_TIMEOUT_SECS` | `30` | Outbound HTTP client timeout. |
| `MAXIMUM_COUNT_PER_QUERY_PARAM` | `5` | Max values per repeated query param. |
| `ROS_API_MAX_OFFSET` | `10000` | Max `offset` before HTTP 400; use keyset pagination for deeper pages. |
| `ROS_SETTINGS_MAX_BODY_MIB` | `1` | Max request body size (MiB) for settings writes (`PUT`/`POST`/`PATCH`/`DELETE` under `/recommendations/openshift/settings/`); larger bodies answer HTTP 413. |
| `ROS_API_MAX_NODE_RESULTS` | `1000` | Max rows per node utilization / GPU time-slicing list request. |
| `ROS_READINESS_CHECK_KAFKA` | `false` | Opt-in Kafka broker check on `/readyz`. |
| `ROS_READINESS_CHECK_S3` | `false` | Opt-in S3 bucket HEAD check on `/readyz`. |
| `ROS_HEALTHZ_MAX_GOROUTINES` | `5000` | Fail `/healthz` when goroutine count exceeds this threshold. |
| `ROS_HEALTHZ_MAX_GC_PAUSE_MS` | `100` | Fail `/healthz` when the last GC pause exceeds this many milliseconds. |
| `DEVELOPMENT` | `false` | Local dev only — relaxes CSV allowlist and tag dev-token checks. Never enable in production. |
| `RECORD_LIMIT_CSV` | `1000` | CSV export row limit per batch. |
| `CSV_STREAM_INTERVAL` | `100` | CSV streaming flush interval (rows). |

### List pagination (`after` cursor)

Container and namespace list endpoints support **keyset pagination** via `?after=<opaque base64url cursor>`.
When `after` is set, `offset` is ignored. Responses include `meta.has_next` and `meta.next_cursor`
for the next page. Other list endpoints remain offset-only by design.

**Authoritative reference:** [API Pagination](pagination.md) — endpoint matrix, client patterns,
and when offset-only routes would need keyset.

Quick example:

```
GET /recommendations/openshift?limit=100
GET /recommendations/openshift?limit=100&after=<meta.next_cursor>
```

### CSV download security (processor)

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_CSV_ALLOWED_HOSTS` | (empty) | Hostname allowlist for presigned CSV URLs. Required when not in development mode. |
| `ROS_CSV_DENY_PRIVATE_NETWORKS` | `true` | Block private/link-local/loopback targets (IPv4 and IPv6). |
| `ROS_CSV_MAX_BODY_BYTES` | `524288000` (500 MiB) | Max CSV download size (bytes). Lower if processor memory is constrained. Values ≤ 0 fall back to 100 MiB. |
| `ROS_CSV_DOWNLOAD_TIMEOUT_SECS` | `120` | CSV fetch timeout (seconds). |

### CORS (API)

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_CORS_ALLOWED_ORIGINS` | (empty) | Comma-separated browser origins allowed for CORS. Empty + `DEVELOPMENT=true` allows `*`. Empty in production denies cross-origin requests. |

---

## RBAC

| Variable | Default | Description |
|----------|---------|-------------|
| `RBAC_ENABLE` | `true` (prod) / `false` (local) | Enable RBAC authorization on API. |
| `RBACHost` | (platform) | RBAC service host. |
| `RBACPort` | (platform) | RBAC service port. |
| `RBACProtocol` | `http` | RBAC URL scheme. |
| `ROS_RBAC_CACHE_TTL` | `60` | Permission cache TTL (seconds). See Performance Tuning. |
| `ROS_RBAC_CACHE_MAX_ENTRIES` | `500` | Max RBAC cache entries (LRU). Observable via `rosocp_rbac_cache_size` and `rosocp_rbac_cache_removals_total`. |

---

## Feature Flags and Plugins

Plugin toggles load into `Config.EnabledPlugins` / `Config.DisabledPlugins` via
`internal/config/config.go` and are applied in `internal/plugin/registry.go`.

### Plugin enablement

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_ENABLED_PLUGINS` | (empty) | Comma-separated **allowlist**. Empty = all native plugins enabled. Non-empty = **only** listed plugins run. |
| `ROS_DISABLED_PLUGINS` | (empty) | Comma-separated **denylist**. Used for enablement only when the allowlist is empty; removes plugins from the default set. Enablement ignores it when `ROS_ENABLED_PLUGINS` is set, but retired-name validation still checks it — `slo` here is fatal even with an allowlist set. |
**Available plugins** (sorted by execution order): `container`, `gpu`, `node`, `pvc`, `quota`, `cluster-quota`, `snapshot`, `vm`, `hcp`, `namespace`

- **Unknown names warn.** An allowlist entry that matches no registered plugin (for example the retired `kruize` name) logs a warning. If the allowlist matches **no** registered plugin at all, startup is **fatal**; a mixed list such as `kruize,container` warns and starts with the registered plugins.
- **The retired `slo` name is fatal.** `slo` was fused into `hcp` (#1240), so listing it in either `ROS_ENABLED_PLUGINS` or `ROS_DISABLED_PLUGINS` refuses startup with a `level=fatal` log naming `slo` as retired and `hcp` as the fusion target (`plugin registry: ROS_ENABLED_PLUGINS lists "slo", a retired plugin name (fused into "hcp"); remove it`). A stale allowlist would otherwise silently drop both fused CSV claims' plugin dispatch and `hcp`'s history-retention declaration: the core fallback still ingests both payloads and still sweeps both declared history tables (they are core-listed), and the correlator-owned `hcp_correlation_advisories` keeps its `expires_at` self-clean either way. The rejection is exact-name only — `slox` / `slo2` keep the benign unknown-name path above.
- **An unknown denylist entry is benign.** It logs a "no effect" warning and never blocks startup.

**Disable namespace recommendations:**

```bash
ROS_DISABLED_PLUGINS=namespace
# or
ROS_ENABLED_PLUGINS=container,gpu,node,pvc,quota,cluster-quota,snapshot,vm,hcp
```

- **`container` is effectively always-on** (core fallback digests container CSVs with no claimer, generation is ungated, routes are unconditional — zero `EnabledFor("container")` checks exist). Omitting it from the allowlist changes nothing. `namespace` stops at ingest (no fallback) but its routes stay registered.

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

### Data collection policy (operator + server)

What gets collected, where it is gated, and how to opt out. The `cost_management_optimizations` namespace label is **one input to collection for two entity classes** — its meaning is frozen, never stretched:

| Entity class | Collected when | Ingested when | Generation | Served when | Opt-out |
|---|---|---|---|---|---|
| Containers | ns label opt-in **or** HCP auto-include | container CSV + plugin enabled | ungated (core) | always (core) | remove label (non-HCP); none for HCP v1 per #405 |
| Namespace recs | ns label opt-in (ROS usage series verified gated; the all-namespaces file is the *cost* pipeline, a different contract) | ns plugin enabled | ungated (core) | always (core) | remove label |
| HCP containers | HCP auto-include, no manual label | same as containers | guardrail profile (#584), never excluded | same (+ W1 guardrails) | none in v1 (explicit decision) |
| VMs (+VM PVC/GPU) | always, **even in unlabeled namespaces** (VM queries carry no gate; collection auto-detects KubeVirt CRD) | VM plugin enabled | gated | VM plugin enabled, else 404 | disable VM plugin. Per-VM label gating: coherent, unbuilt |
| Nodes | always (ungated) | node digest tables (gated on `node` plugin) | gated (#591) | `node` plugin gate, else 404 | disable `node` plugin. Selection ("nodes X,Y,Z", "this cluster") is serving-time: `filter[node]`, `filter[cluster]`, RBAC — no role filter exists. Collection stays whole-cluster: partial-cluster data would poison capacity math |
| Cluster quota | always (ungated; cluster-scoped, structurally un-gateable by ns labels) | cluster-quota plugin | gated | cluster-quota plugin gate, else 404 | disable plugin |
| Standalone PVC | cost-storage pipeline, all namespaces (gating PVCs would mean gating cost). Per-PVC label gating: coherent, unbuilt (would ride new label joins, not cost files) | pvc plugin enabled | gated (#591) | pvc plugin gate, else 404 | disable `pvc` plugin (stops recs, not collection) |
| GPU frame-buffer | ns label opt-in (with HCP branch). Per-GPU labels impossible (no labelable object); VM-GPU mapping follows VM rows | gpu plugin path | gated | gpu plugin gate, else 404 | remove label (non-HCP) |
| Snapshot | live K8s API reads, no gating observed. Per-snapshot label gating: coherent and cheap (API list selector), unbuilt | snapshot fallback digests | gated (#591) | `snapshot` plugin gate, else 404 | disable `snapshot` plugin (stops recs, not collection) |
| Fleet (future) | undecided | undecided | undecided | undecided | must be explicit |

Rules: (1) label meaning frozen — namespace-scoped opt-in; (2) "unlabeled ns ⇒ no container collection" is a promise; (3) every auto-include gets the #405 treatment (explicit decision + justification, never silent); (4) no new entity ships with all four columns undecided; (5) plugin enablement drags: `gpu`/`quota`/`node` require `container` — see [Plugin dependencies](plugin-reference/index.md#plugin-dependencies).

### Management-overhead namespace label list (management clusters)

Per [ADR-0342](architecture/adrs.md) (label wins over the `kube-*`/`openshift-*`
exclusion), an HCP management cluster's own platform namespaces are contributed to
the management-overhead view by applying the label **per namespace, per cluster**.
The operator ships no default include list and none may be compiled in
([ADR-0342 guidance](architecture/adrs.md)) — so this list is the operational
instantiation of that policy, not an architecture record: it evolves as the fleet
evolves.

**Important: documentation is not opt-in.** Namespaces are collected only when the namespace object itself carries the label on that cluster. Adding a name to this list (or any other doc) changes nothing; run the label command. One-command reversible: `oc label namespace <ns> cost_management_optimizations-`.

Included list:

| Namespace | Why |
|---|---|
| `multicluster-engine` | MCE operator + console + observability |
| `hive` | Hive control plane powering hosted-cluster provisioning |
| `hypershift` | Hosted control-plane operator |
| `koku-metrics-operator` | The metrics collector's own pods |
| `ros-demo` | Bundled demo workload |
| `openshift-monitoring` | Platform Prometheus/Thanos/Alertmanager |
| `openshift-user-workload-monitoring` | Per-hosted-cluster metering load |
| `klusterlet-<hosted-cluster>` | Per-hosted-cluster agent namespaces on the management cluster (`klusterlet-hc01`, `klusterlet-hc02`, …) |
| `open-cluster-management-agent`, `open-cluster-management-agent-addon`, `open-cluster-management-hub` | Hosted-cluster registration/support plumbing |
| `local-cluster` | MCE's own hub-import namespace |

Deliberately **not** included (do not label these to "fix" missing data):

- `openshift-etcd`, `openshift-kube-apiserver` — the management cluster's own control plane (never label; SRE domain per the #694 decisions).
- The remaining `openshift-*` platform/operator namespaces — no unlabeled fleet-wide collection; labeling everything would dilute the management-overhead view.
- Hosted evidence namespaces (`<hosted-cluster>-infra`, `-infra-<hosted-cluster>`) — no label needed; they enter the HCP view via snapshots.

When a **new management cluster** joins the fleet, re-apply this same list there; the decision travels by documentation, not by automation.

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_BUSINESS_HOURS_ENABLED` | `true` | Business-hours feature, dual-stream ingestion, reship poller. |
| `ROS_THRESHOLD_RECALCULATION_ENABLED` | `true` | Recalculate recommendations when tenant thresholds change. |
| `ROS_SAVINGS_ESTIMATES_ENABLED` | `true` | Fetch dollar savings from Koku masu (container, node, PVC, snapshot, VM). When `false`, VM API `savings` is always `null`. |
| `ROS_SAVINGS_RECALCULATION_ENABLED` | `true` | Allow `POST /internal/recalculate-savings` after Koku cost model rate changes. When `false`, savings refresh only on the next ingestion cycle. Requires `ROS_SAVINGS_ESTIMATES_ENABLED` and `KOKU_MASU_URL`. |

---

## Centralized configuration

All production environment variables load through `internal/config/config.go` (Viper +
`Config` struct). Per-plugin term overrides use dynamic keys
`ROS_TERMS_<PLUGIN>_<TERM>_<FIELD>` read via `config.EnvString` in `internal/config/env.go`.

| Variable(s) | Config field / accessor | Purpose |
|-------------|-------------------------|---------|
| `ROS_ENABLED_PLUGINS`, `ROS_DISABLED_PLUGINS` | `EnabledPlugins`, `DisabledPlugins` | Plugin allowlist/denylist |
| `ROS_TERMS_<PLUGIN>_<TERM>_<FIELD>` | `config.EnvString` | Term window overrides (`WINDOW_DAYS`, `MIN_DATA_DAYS`, `DECAY_HALFLIFE_HOURS`) |
| `ROS_CSV_*`, `KUBERNETES_*` | `CSV*`, `Kubernetes*` fields | CSV download limits and SSRF controls; tag sync TokenReview |
| `ROS_API_MAX_OFFSET`, `DEVELOPMENT`, `ROS_LOG_POISON_PAYLOAD`, `ROS_HOUSEKEEPER_SHUTDOWN_GRACE_SECS` | Security / ops fields | Pagination cap, dev mode, poison log redaction, housekeeper shutdown |

Example term override: `ROS_TERMS_CONTAINER_LONG_WINDOW_DAYS=45` locks the container long-term window.

---

## Koku / Masu Integration

| Variable | Default | Description |
|----------|---------|-------------|
| `KOKU_MASU_URL` | (empty) | Koku masu API base URL for `effective_rates` (required for non-null VM `savings` and fleet `by_plugin.vm`). |
| `ROS_COST_CACHE_MAX_ENTRIES` | `1000` | Max entries in the in-memory LRU cache for masu `effective_rates` (5-minute TTL per entry). Observable via `rosocp_cost_cache_size` and `rosocp_cost_cache_removals_total`. |
| `ROS_RESHIP_POLLER_INTERVAL_SECS` | `60` | Business-hours reship retry interval. Duplicate reship triggers coalesce on `rosocp_reship_coalesced_total`. |
| `ROS_RESHIP_MAX_RETRIES` | `10` | Max consecutive reship failures. |
| `ROS_RESHIP_CONCURRENCY` | `2` | Parallel reship calls (see Performance Tuning). |
| `ROS_BUSINESS_HOURS_RESHIP_FORWARD_ONLY_FALLBACK` | `false` | Forward-only fallback after reship exhaustion. |

### Savings recalculation callback (Koku worker / masu)

After cost model costs are applied, Koku can notify ROS to recompute persisted dollar
savings without re-ingesting CSVs. Configure on the **Koku** side (not ROS):

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_API_HOST` | (unset) | ROS API hostname (e.g. `cost-onprem-ros-api.cost-onprem.svc.cluster.local`). When unset, Koku skips the callback unless `ROS_OCP_BACKEND_URL` is set. |
| `ROS_API_PORT` | `8000` | ROS API port when using `ROS_API_HOST`. |
| `ROS_OCP_BACKEND_URL` | `http://cost-onprem-ros-api:8000` | Fallback base URL when `ROS_API_HOST` is unset (cost-onprem chart). |
| `ROS_SERVICE_TOKEN` | (unset) | Optional bearer token for `POST /internal/recalculate-savings`. When unset, Koku uses the Kubernetes service account token (same path as tag sync). |

ROS gates the endpoint with `ROS_SAVINGS_RECALCULATION_ENABLED` (see Feature Flags).
Details: [Cost Integration — Savings recalculation](architecture/cost-integration.md#savings-recalculation-after-cost-model-changes).

---

## Retention and Data Lifecycle

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_RETENTION_MONTHS` | `6` | Digest partition retention (months). |
| `ROS_HISTORY_RETENTION_DAYS` | `90` | Container recommendation history and quality partition retention. |
| `ROS_VM_REC_HISTORY_RETENTION_DAYS` | `90` | VM recommendation history snapshot retention (`vm_recommendation_history`). Exposed read-only as `history_retention_days` on `GET /settings/vm`. See [Configurability — VM](architecture/configurability.md#vm--admin-only-no-settings-api-field). |
| `ROS_STALENESS_THRESHOLD_HOURS` | `48` | Hours before recommendations marked stale. |
| `ROS_STALE_DATA_THRESHOLD_HOURS` | (alias) | Same as `ROS_STALENESS_THRESHOLD_HOURS`. |
| `ROS_CLUSTER_LIVENESS_HOURS` | `336` | Mark a cluster's recommendations stale when its last report is older than this (14 days). Independent of `ROS_MAX_LOOKBACK_DAYS`. |
| `ROS_STALE_CLEANUP_DAYS` | `30` | Delete recommendations N days after they were marked stale. (`ROS_STALE_ARCHIVE_DAYS` deprecated alias) |
| `ROS_MAX_LOOKBACK_DAYS` | `90` | Max digest lookback for queries. |

---

## Logging and Observability

| Variable | Default | Description |
|----------|---------|-------------|
| `LOG_LEVEL` | `INFO` | `TRACE`, `DEBUG`, `INFO`, or `ERROR`. |
| `LogFormater` | JSON (prod) / `text` (local) | Log output format. |
| `SERVICE_NAME` | `rosocp` | Service name in log `service` field. |
| `CW_LOG_STREAM_NAME` | `rosocp` | CloudWatch log stream (SaaS). |

See [Monitoring](monitoring.md) for metrics tied to these settings.

---

## Idle / Zombie Detection

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_IDLE_DETECTION_ENABLED` | `true` | Master switch for inline idle/zombie classification. |
| `ROS_IDLE_ZOMBIE_CPU_MILLICORES` | `1` | P95 CPU (millicores) below this → zombie candidate. |
| `ROS_IDLE_ZOMBIE_PEAK_MILLICORES` | `10` | Peak CPU below this confirms zombie. |
| `ROS_IDLE_CPU_UTILIZATION_PCT` | `2` | P95 CPU as % of request; below → idle. |
| `ROS_IDLE_MEMORY_UTILIZATION_PCT` | `5` | P95 memory as % of request; below → idle. |
| `ROS_IDLE_BURST_RATIO` | `10` | `peak/P95` above this → bursty (stay active). |
| `ROS_IDLE_MIN_OBSERVATION_DAYS` | `14` | Minimum digest days before classifying. |
| `ROS_IDLE_EXCLUDE_NAMESPACES` | `kube-system,openshift-*` | Comma-separated namespace globs to skip. |
| `ROS_IDLE_EXCLUDE_WORKLOAD_TYPES` | `DaemonSet` | Comma-separated owner kinds to skip. |
| `ROS_IDLE_GPU_SM_ACTIVE_BP` | `500` | GPU `sm_active` P95 below this (basis points) → idle. |
| `ROS_IDLE_GPU_DRAM_ACTIVE_BP` | `500` | GPU `dram_active` P95 below this (basis points) → idle. |

See [Idle / Zombie Detection](features/idle-detection.md).

---

## ResourceQuota Recommendations

Namespace **ResourceQuota** tuning via the `quota` plugin. Thresholds resolve per
organization from the Settings API, then env vars, then compiled defaults.

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_QUOTA_HEADROOM_PERCENT` | `10` | Extra margin on recommended hard limits (10 → multiply container rec sums by 1.10). |
| `ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT` | `90` | `raise` recommendation and `high` risk when max utilization (used or rec sum vs hard) ≥ 90%. |
| `ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT` | `70` | `medium` risk when utilization ≥ 70% and below the high-risk threshold. |

**Settings API:** `GET` / `PUT` / `DELETE`
`/api/cost-management/v1/recommendations/openshift/settings/quota`
(requires `quota` plugin). JSON fields: `headroom_percent`, `high_risk_threshold_percent`,
`medium_risk_threshold_percent`, `locked_fields`. Env vars lock the corresponding field in
`locked_fields`.

See [ResourceQuota Recommendations](features/quota-recommendations.md) and
[Configurability — ResourceQuota](architecture/configurability.md#resourcequota).

---

## ClusterResourceQuota Recommendations

OpenShift **ClusterResourceQuota** tuning via the `cluster-quota` plugin. Thresholds resolve per
organization from the Settings API, then env vars, then compiled defaults.

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_CLUSTER_QUOTA_HEADROOM_PERCENT` | `10` | Margin on recommended CRQ hard values |
| `ROS_CLUSTER_QUOTA_HIGH_RISK_THRESHOLD_PERCENT` | `90` | Triggers `raise` and `high` risk |
| `ROS_CLUSTER_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT` | `70` | `medium` risk band |

**Settings API:** `GET` / `PUT` / `DELETE`
`/api/cost-management/v1/recommendations/openshift/settings/cluster-quota`

**List API:** `GET /api/cost-management/v1/recommendations/openshift/cluster-quota/`

See [ClusterResourceQuota Recommendations](features/cluster-resource-quota.md).

---

## Engine Thresholds

Platform-wide defaults for recommendation algorithms. When set, they **lock**
the corresponding tenant Settings API field. For full semantics, defaults, API
paths, JSON fields, VM settings, and workload-specific tuning examples, see
[Configurability Reference](architecture/configurability.md).

| Category | Settings API | Variable prefix |
|----------|--------------|-----------------|
| Container sizing | `/settings/container` | `ROS_CONTAINER_*` |
| Namespace sizing | `/settings/namespace` | `ROS_NAMESPACE_*` |
| Node consolidation | `/settings/node` (alias: `/settings/thresholds?recommendation_type=node`) | `ROS_NODE_*` |
| GPU classification | `/settings/gpu` | `ROS_GPU_*` |
| PVC right-sizing | `/settings/pvc` | `ROS_PVC_*` |
| OpenShift Virtualization | `/settings/vm`, `/settings/vm/terms` | `ROS_VM_*`, `ROS_TERMS_VM_*` (includes `ROS_VM_NETWORK_*`, `ROS_VM_NETWORK_QOS_*`, `ROS_VM_STORAGE_TIERING_*`, `ROS_VM_GPU_TIMESLICE_*`, `ROS_VM_ENABLE_NETWORK_SERIES`, `ROS_VM_ENABLE_PLACEMENT_CHECKS`, `ROS_VM_PLACEMENT_SKEW_RATIO`, `ROS_VM_ENABLE_SHARED_PVC_CORRELATION`, `ROS_VM_NUMA_NODE_MEMORY_GIB`, `ROS_VM_NUMA_ASSUMED_SOCKETS`, `ROS_VM_ENABLE_POWER_SCHEDULE`, `ROS_VM_POWER_OFF_MIN_IDLE_DAYS`, `ROS_VM_POWER_OFF_IDLE_RATIO_THRESHOLD`) |
| ResourceQuota | `/settings/quota` | `ROS_QUOTA_*` |
| ClusterResourceQuota | `/settings/cluster-quota` | `ROS_CLUSTER_QUOTA_*` |
| Snapshot staleness | `/settings/snapshot` | `ROS_SNAPSHOT_*` |
| Term windows (generic) | `/settings/terms?recommendation_type=<plugin>` | `ROS_TERMS_<PLUGIN>_<TERM>_*` |
| OOM feedback | — (admin only) | `ROS_OOM_BASE_BUMP`, `ROS_OOM_MAX_BUMP` |
| Replica optimization | — (admin only, container path) | `ROS_REPLICA_TARGET_UTILIZATION_PCT` (default 70, range 10–95) |
| Idle / zombie | `/settings/idle-detection` | `ROS_IDLE_*` (see section above) |
| HCP correlation | `/settings/hcp-correlation` | `ROS_HCP_*` (thresholds, windows, expiry; see HCP feature page) |

Embedded GPU hardware catalogs (`gpu_catalog.yaml`, `vgpu_profiles.yaml`) are validated against
official NVIDIA documentation. See [GPU Catalogs](architecture/gpu-catalogs.md) for data sources
and update procedures.

**Node pod scheduling headroom** (`ROS_NODE_POD_HEADROOM_*`, `/settings/node`): consolidation is
suppressed when `pod_scheduling_headroom` &lt; `pod_headroom_consolidation_gate` (default **15%**);
notification code **74** fires when headroom &lt; `pod_headroom_notification_threshold` (default
**10%**). Requires `pod_capacity` in operator CSV / digests. See
[Configurability — Node](architecture/configurability.md#node) and
[List API — Node recommendations](architecture/configurability.md#list-api--node-recommendations).

---

## Tag Sync

Tag filtering is **enabled by default** on ROS (`ROS_TAGS_ENABLED=true` in the cost-onprem
Helm chart). Filterable tag keys are controlled in **Settings → Tags**; if none are enabled,
tag filters return all results with `meta.warnings`. Set `ROS_TAGS_ENABLED=false` only to
disable tag filters entirely. **How tags reach list queries** is controlled by
`ROS_TAGS_SOURCE`:

| Value | Deployment | Mechanism |
|-------|------------|-----------|
| `api` (default) | On-prem — cost-onprem chart | Koku Celery pushes tags to ROS internal HTTP API |
| `api` | SaaS — separate databases | Koku Celery pushes tags to ROS internal HTTP API |
| `db` (advanced) | On-prem — shared PostgreSQL | ROS SQL-joins Koku tenant tag tables at query time |

Use **`api`** for the cost-onprem chart default (`ros.api.tagsSource: api`). Koku workers
push enabled tag keys and namespace tags to ROS; ROS stores them in `org_container_keys.resolved_tags`.
The chart wires `ROS_TAGS_ENABLED`, `ROS_TAGS_SOURCE=api`, projected SA tokens, and
`ROS_OCP_BACKEND_URL` on Koku Celery workers.

Use **`db`** only as an advanced option when Koku and ROS share one PostgreSQL instance
and you prefer direct table JOINs. ROS must use the chart's shared database connection to
Koku tenant schemas (`reporting_enabledtagkeys`, `reporting_ocptags_values`). Requires the
`koku-schema-grants` hook job. No Koku-side tag sync configuration is required — enable tag
keys in **Settings → Tags** only.

### ROS environment variables

| Variable | Default | On-Prem | SaaS | Description |
|----------|---------|---------|------|-------------|
| `ROS_TAGS_ENABLED` | `true` | `true` (chart default) | `true` | Master switch: list filters; push API active only when source=`api` |
| `ROS_TAGS_SOURCE` | `api` (chart) / `db` (binary) | `api` (chart default) | `api` | `api` = push into `resolved_tags`; `db` (advanced) = direct Koku PostgreSQL reads |
| `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS` | (empty) | — | Required (non-dev) | Comma-separated SA entries in `namespace:name` form allowed to call the push API; a bare name is refused at startup |
| `ROS_TAGS_DEV_TOKEN` | (empty) | — | Dev only (`DEVELOPMENT=true`) | Static bearer token; blocked at startup outside development |
| `ROS_TAGS_TOKEN_AUDIENCE` | `ros-api` | `ros-api` | Both | Audience ROS pins when reviewing a caller's token; a token minted for another audience is rejected (#1067) |
| `KUBERNETES_SA_TOKEN_PATH` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | default mount | Both | ROS's own ServiceAccount token, used as the TokenReview credential |
| `KUBERNETES_TOKEN_REVIEW_URL` | `https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews` | in-cluster | Both | TokenReview endpoint |
| `ROS_INTERNAL_ALLOWED_ORGS` | (empty) | — | Both | Optional comma-separated org IDs internal endpoints may target; empty allows all |
| `ROS_TAGS_SYNC_MAX_BODY_MIB` | `10` | — | SaaS (`api`) | Max request body size (MiB) for `POST /internal/tags/sync` |
| `ROS_INTERNAL_TAGS_AUTH_REQUIRED` | `true` | `true` | Both | Bearer auth on `/internal/tags/*` regardless of tag source; set `false` for local dev |
| `ROS_HISTORY_DEFAULT_DAYS` | `30` | `30` | Both | History endpoint default lookback when dates omitted |
| `ROS_FLEET_SUMMARY_CACHE_TTL` | `300` | `300` | Both | Fleet summary, heatmap, and savings in-memory cache TTL (seconds) |
| `ROS_FLEET_SUMMARY_CACHE_CAPACITY` | `256` | `256` | Both | Max entries in fleet/savings summary LRU cache (small entries, ~1 KB each) |
| `ROS_FLEET_HEATMAP_CACHE_CAPACITY` | `128` | `128` | Both | Max entries in fleet heatmap LRU cache. Entries are large (~200 bytes × `ROS_FLEET_HEATMAP_MAX_NODES` per entry). At defaults: 128 × 1000 × 200 B ≈ 25 MB. Raise with caution. |

Startup validation logs warnings (non-fatal) for internal auth without SA allowlist, permissive/empty CORS in production, and org allowlist with auth disabled.

Quota percentage pins are validated separately and are **fatal** when invalid: a non-integer or out-of-range
`ROS_QUOTA_*` / `ROS_CLUSTER_QUOTA_*` value would otherwise be replaced by the platform default while the settings
API still reports the field as environment-locked. The process exits instead, naming the variable, the field and the
accepted range.

### Koku environment variables (push sync — on-prem default and SaaS)

When `ROS_TAGS_SOURCE=db` (advanced on-prem only), these variables are **ignored** — Koku
does not push tags.

| Variable | Default | On-Prem (`api`, chart default) | On-Prem (`db`, advanced) | SaaS (`api`) | Description |
|----------|---------|-------------------------------|--------------------------|--------------|-------------|
| `ROS_TAGS_ENABLED` | `false` | `true` (chart wires) | Ignored | Set `true` | Enables Celery tag push tasks |
| `ROS_TAGS_SOURCE` | `db` | `api` (chart default) | `db` | `api` | Must be `api` for push sync to run |
| `ROS_OCP_BACKEND_URL` | `http://cost-onprem-ros-api:8000` | Required (chart sets) | Unused | Required | ROS API base URL (no trailing path) |
| `ROS_TAGS_DEV_TOKEN` | (empty) | Dev only | Unused | Dev only | Bearer token when SA mount missing; must match ROS |
| `ROS_TAGS_SA_TOKEN_PATH` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | `/var/run/secrets/ros/token` (projected) | Unused | Production | Path to projected SA token on Koku worker |

### On-prem default (`ROS_TAGS_SOURCE=api`)

Koku pushes resolved namespace tags after settings changes and OCP summarization (same
mechanism as SaaS). The cost-onprem chart wires push env vars on Koku Celery workers and
projects a ServiceAccount token with `audience: ros-api`.

| Method | Path | Purpose |
|--------|------|---------|
| `POST` | `/api/cost-management/v1/internal/tags/sync` | Full-replace sync for one org |
| `GET` | `/api/cost-management/v1/internal/tags/status?org_id=` | Freshness (`synced_at`, tag key catalog) |

**Example on-prem configuration (chart defaults):**

**Koku worker** (set via `cost-onprem.koku.commonEnv` when `tagsSource=api`):

```yaml
env:
  ROS_TAGS_ENABLED: "true"
  ROS_TAGS_SOURCE: "api"
  ROS_OCP_BACKEND_URL: "http://cost-onprem-ros-api:8000"
  ROS_SA_TOKEN_PATH: "/var/run/secrets/ros/token"
```

**ROS API:**

```yaml
env:
  ROS_TAGS_ENABLED: "true"
  ROS_TAGS_SOURCE: "api"
  ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS: "cost-onprem:koku"
```

### On-prem advanced (`ROS_TAGS_SOURCE=db`)

```mermaid
flowchart TD
    USER["API request"] --> ROS["ROS API"]
    ROS --> JOIN["JOIN org_container_keys<br/>to org1234567.reporting_ocptags_values"]
    JOIN --> PG[("Shared PostgreSQL")]
    KOKU["Koku summarization"] --> PG
```

ROS reads:

- `{schema}.reporting_enabledtagkeys` — enabled OCP tag keys (tag catalog + startup probe)
- `{schema}.reporting_ocptags_values` — key/value pairs with cluster and namespace arrays

Schema name is `org` + bare `org_id` (e.g. `1234567` → `org1234567`).

**No HTTP push, Celery sync, or ServiceAccount auth** is required on either service.
The push endpoint (`POST /internal/tags/sync`) returns 404 in this mode; the status
endpoint stays available and reports `source: "db"`. Requires the `koku-schema-grants` Helm hook.

**Operational risk:** ROS depends on Koku table layout (`reporting_enabledtagkeys`,
`reporting_ocptags_values`). Koku schema changes can break tag filters; the startup DB probe
only verifies table reachability, not column compatibility. Pin compatible Koku/ROS versions
and validate tag filters after Koku upgrades. Details:
[Tag Filtering → Caveats and operational risks](features/tag-filtering.md#caveats-and-operational-risks).

### SaaS (`ROS_TAGS_SOURCE=api`)

Koku pushes resolved namespace tags after settings changes and OCP summarization.
Direction is **one-way (Koku → ROS)**; Koku is the source of truth for enabled keys and
observed tag values.

| Method | Path | Purpose |
|--------|------|---------|
| `POST` | `/api/cost-management/v1/internal/tags/sync` | Full-replace sync for one org |
| `GET` | `/api/cost-management/v1/internal/tags/status?org_id=` | Freshness (`synced_at`, tag key catalog) |

#### Sync triggers and frequency

| Trigger | Celery task | When |
|---------|-------------|------|
| Tag key enabled/disabled | `sync_ros_ocp_tags` | Immediately after Settings API mutation |
| Tag mapping changed | `sync_ros_ocp_tags` | Immediately after Settings API mutation |
| OCP summarization complete | `sync_ros_ocp_tags` | After summary tables updated for provider |
| Periodic safety-net | `sync_ros_ocp_tags_periodic` | Celery Beat every **6 hours** at `:15` — all tenants |

Normal operation: the tag **catalog** syncs within **seconds** of any change. Values are not
part of that guarantee — a newly enabled key's values need the cluster's next summarization,
and a mapping change queues one automatically; see
[Tag lifecycle](features/tag-filtering.md#tag-lifecycle). Worst case (all event triggers
fail): **~6 hours** until the periodic task succeeds.

Koku implementation: [`koku/masu/processor/ros_tag_sync.py`](https://github.com/project-koku/koku/blob/main/koku/masu/processor/ros_tag_sync.py).
Beat schedule: [`koku/koku/celery.py`](https://github.com/project-koku/koku/blob/main/koku/koku/celery.py)
(`crontab(minute="15", hour="*/6")`).

#### Example SaaS configuration

**Koku worker:**

```yaml
env:
  ROS_TAGS_ENABLED: "true"
  ROS_TAGS_SOURCE: "api"
  ROS_OCP_BACKEND_URL: "http://ros-ocp-backend:8000"
  # Dev only — omit in production; use projected SA token instead:
  # ROS_TAGS_DEV_TOKEN: "dev-only-change-me"
```

**ROS API:**

```yaml
env:
  ROS_TAGS_ENABLED: "true"
  ROS_TAGS_SOURCE: "api"
  ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS: "system:serviceaccount:cost-onprem:koku-worker"
  # ROS_TAGS_DEV_TOKEN must match Koku when using dev token auth
```

#### Manual sync and monitoring

Force a sync for one tenant (Koku side):

```bash
# Masu API (when exposed)
curl -s "http://localhost:5042/api/cost-management/v1/sync_ros_tags/?schema=org1234567"

# Django shell
python manage.py shell -c \
  'from masu.processor.ros_tag_sync import sync_ros_ocp_tags; sync_ros_ocp_tags.delay("org1234567")'

# Celery CLI
celery -A koku call masu.processor.ros_tag_sync.sync_ros_ocp_tags --args='["org1234567"]'
```

Check freshness (ROS side):

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "${API_URL}/api/cost-management/v1/internal/tags/status?org_id=1234567"
```

Alert if `synced_at` is **>6 hours** old. Koku worker logs: grep for
`ROS tag sync completed` or `ROS tag sync failed`.

On failure, the failed org is retried on the next event or periodic cycle; other orgs
are unaffected. See [Tag Filtering → Push sync operations](features/tag-filtering.md#push-sync-operations-ros_tags_sourceapi).

### Authentication (api source only)

**On-prem advanced (`db`):** there is no HTTP call and no authentication between Koku and
ROS for tags — ROS reads the shared PostgreSQL tables directly (see above).

**`api`:** every internal call carries a Kubernetes **ServiceAccount token**, which ROS
verifies with the Kubernetes **`TokenReview`** API. No shared secret exists on this path.

The *mechanism* has not changed. What #1067 narrowed is how an allowlist entry is **spelled**:
`namespace:name`, because a bare name matched that ServiceAccount in *every* namespace.

#### What happens on one sync call

```mermaid
sequenceDiagram
    participant KW as Koku Celery worker
    participant ROS as ROS API
    participant K8s as Kubernetes API server
    KW->>KW: read projected SA token (audience ros-api)
    KW->>ROS: POST /internal/tags/sync, Authorization: Bearer <token>
    ROS->>K8s: TokenReview {token, audiences: [ros-api]}
    K8s-->>ROS: authenticated, user=system:serviceaccount:<ns>:<name>
    ROS->>ROS: exact allowlist match on namespace:name
    ROS-->>KW: 200 {"updated": N}
```

1. **Koku reads a projected token.** The chart mounts a ServiceAccount token whose audience
   is `ros-api` at `/var/run/secrets/ros/token` (`ROS_TAGS_SA_TOKEN_PATH`) and sends it as
   `Authorization: Bearer …`. It must not use the pod's *default* mount: that token's
   audience is the API server's, not ROS's.
2. **ROS reviews the caller's token**, using its own ServiceAccount token as the reviewer
   credential (`KUBERNETES_SA_TOKEN_PATH`), and POSTs to `KUBERNETES_TOKEN_REVIEW_URL`.
3. **All three results must hold:**

   | Check | What it rejects |
   |-------|-----------------|
   | `status.authenticated: true` | expired, revoked, or fabricated tokens |
   | the response's `status.audiences` contains `ROS_TAGS_TOKEN_AUDIENCE` (default `ros-api`) | a token minted for a different service, even from the same cluster — asking the API server to validate a token against *its own* audience is exactly the hole #1067 closed |
   | `status.user.username` starts with `system:serviceaccount:` | user tokens and static tokens |

4. **The identity must match the allowlist.** ROS compares the whole qualified identity
   against each entry of `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`:

   | Entry | Accepted | Why |
   |-------|----------|-----|
   | `cost-onprem:koku` | yes | namespace-qualified |
   | `system:serviceaccount:cost-onprem:koku` | yes | fully qualified |
   | `cost-onprem:koku, cost-onprem:koku-worker` | yes | comma-separated list |
   | `koku` | **no** | a bare name matches an SA named `koku` in any namespace; refused at startup outside development (#1067) |

   An empty allowlist is fatal at startup when `ROS_TAGS_SOURCE=api` (it would accept any
   authenticated ServiceAccount), and a warning in development.

5. **The call is audited.** ROS logs `caller_sa`, `target_org_id`, and `action`, and
   increments `rosocp_internal_endpoint_calls_total{endpoint,sa_name}`. When the token is
   rejected, ROS logs the reason as a warning and answers a generic `401` — the response
   never discloses which check failed.

#### Required RBAC

Creating a `TokenReview` is itself authorized: the ROS ServiceAccount must be bound to the
`system:auth-delegator` ClusterRole. The chart does this when `ros.internalAuth.enabled` is
`true` (`cost-onprem/templates/ros/clusterrolebinding-auth-delegator.yaml`) for
`ros.serviceAccount.name` (default `ros-backend`). Without the binding every call fails
**401** even though the caller's token is valid.

#### Example — chart defaults (nothing to set)

With `ros.api.tagsSource: api` and `ros.internalAuth.enabled: true` the chart renders:

| Where | Value |
|-------|-------|
| Koku worker | `ROS_TAGS_ENABLED=true`, `ROS_TAGS_SOURCE=api`, `ROS_OCP_BACKEND_URL=http://cost-onprem-ros-api:8000`, `ROS_SA_TOKEN_PATH=/var/run/secrets/ros/token`, projected token audience `ros-api` |
| ROS API, processor, housekeeper | `ROS_TAGS_ENABLED=true`, `ROS_TAGS_SOURCE=api`, `ROS_INTERNAL_TAGS_AUTH_REQUIRED=true`, `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS="<release-namespace>:koku"` |
| ROS ServiceAccount | `system:auth-delegator` ClusterRoleBinding |

Override the allowlist with `ros.internalAuth.allowedServiceAccounts` (qualified entries,
comma-separated for several).

#### Example — wiring it by hand

Koku worker pod, the parts that matter:

```yaml
spec:
  serviceAccountName: koku
  containers:
    - name: koku-worker
      env:
        - name: ROS_TAGS_ENABLED
          value: "true"
        - name: ROS_TAGS_SOURCE
          value: "api"
        - name: ROS_OCP_BACKEND_URL
          value: "http://ros-api:8000"
        - name: ROS_SA_TOKEN_PATH
          value: /var/run/secrets/ros/token
      volumeMounts:
        - name: ros-sa-token
          mountPath: /var/run/secrets/ros
          readOnly: true
  volumes:
    - name: ros-sa-token
      projected:
        sources:
          - serviceAccountToken:
              path: token
              expirationSeconds: 3600
              audience: ros-api
```

ROS API (also processor and housekeeper):

```yaml
env:
  - name: ROS_TAGS_ENABLED
    value: "true"
  - name: ROS_TAGS_SOURCE
    value: "api"
  - name: ROS_INTERNAL_TAGS_AUTH_REQUIRED
    value: "true"
  - name: ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS
    value: "cost-onprem:koku"
  # Defaults shown for reference — set only when your platform differs:
  # - name: ROS_TAGS_TOKEN_AUDIENCE
  #   value: "ros-api"
  # - name: KUBERNETES_SA_TOKEN_PATH
  #   value: /var/run/secrets/kubernetes.io/serviceaccount/token
  # - name: KUBERNETES_TOKEN_REVIEW_URL
  #   value: https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews
```

The reviewer permission ROS needs:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: ros-auth-delegator
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: system:auth-delegator
subjects:
  - kind: ServiceAccount
    name: ros-backend
    namespace: cost-onprem
```

#### Verify by hand

Ask the API server for a token with the pinned audience, then call the status endpoint:

```bash
TOKEN=$(kubectl -n cost-onprem create token koku --audience=ros-api --duration=10m)
curl -s -H "Authorization: Bearer $TOKEN" \
  "http://ros-api:8000/api/cost-management/v1/internal/tags/status?org_id=1234567"
```

A `200` with `synced_at` proves the whole chain — token audience, TokenReview, RBAC, and the
allowlist. A token minted without `--audience=ros-api` fails at step 3 even though it is a
valid token for the same ServiceAccount.

#### Failure modes

| Caller sees | Cause | ROS log (warning) |
|-------------|-------|-------------------|
| `401 {"message":"invalid or missing service account token"}` | any rejection; the response is deliberately generic | `token not authenticated: [… token audiences ["https://kubernetes.default.svc"] is invalid for the target audiences ["ros-api"]]` — the API server refused the audience (the usual wrong-audience shape) |
| same `401` | | `token review did not confirm audience` — authenticated, but the reviewed audiences did not include `ROS_TAGS_TOKEN_AUDIENCE` (defensive check) |
| same `401` | | `token not authenticated` — expired, revoked, or not a cluster token |
| same `401` | | `token user is not a service account` |
| same `401` | | `service account "…" is not allowed` — the qualified identity is not in the allowlist |
| same `401` | | `service account reviewer token unavailable` — ROS cannot read its own mount |
| ROS exits at startup | bare allowlist entry outside development | `entry "koku" is a bare service-account name; use namespace:name` |
| ROS exits at startup | `ROS_TAGS_SOURCE=api` with no allowlist outside development | `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS is empty with ROS_TAGS_SOURCE=api` |
| `403 {"message":"org_id is not permitted for internal endpoints"}` | `ROS_INTERNAL_ALLOWED_ORGS` excludes the target org | (no warning; the request is screened after auth) |

#### Development only

| Setting | Behaviour |
|---------|-----------|
| `ROS_TAGS_DEV_TOKEN` on **both** Koku and ROS | matching values are accepted with a warning log. **Startup fails** if set outside development mode. |
| `ROS_INTERNAL_TAGS_AUTH_REQUIRED=false` | skips token validation on `/internal/tags/*` entirely; the caller is recorded as `auth-disabled`. Never in production. |
| `DEVELOPMENT=true` | downgrades a bare allowlist entry and an empty allowlist from fatal to a warning |

**Future: mTLS** — Planned for SaaS hardening. Mutual TLS between Koku and ROS (cert-manager
or service mesh) with TokenReview retained during migration. See
[`docs/operations/tag-sync-auth.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/tag-sync-auth.md).

### Data flow and filtering

See [Tag Filtering](features/tag-filtering.md) for lifecycle scenarios, freshness guarantees,
troubleshooting, and list API syntax (`?filter[tag:key]=value1,value2`).

Internal reference: [`docs/features/tag-filtering.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/features/tag-filtering.md),
[`docs/operations/tag-sync-auth.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/tag-sync-auth.md)

**Group by tag:** `GET /recommendations/openshift/savings-summary?group_by[tag:key]=*` (or flat
`group_by=tag:key`) aggregates container savings per tag value when `ROS_TAGS_ENABLED=true`.
List endpoints support tag **filters** and `meta.warnings` on empty results; they do not support
`group_by[tag:key]` yet. With `ROS_TAGS_SOURCE=db`, startup probes `reporting_enabledtagkeys`
reachability (see [Tag Filtering](features/tag-filtering.md#advanced-on-prem-startup-health-check-ros_tags_sourcedb)).

---

## Sources API

| Variable | Default | Description |
|----------|---------|-------------|
| `SOURCES_API_BASE_URL` | (platform) | Sources API base URL. |
| `SOURCES_API_PREFIX` | `/api/sources/v3.1` | API path prefix. |

---

## List API (selected)

Deployment env vars above; query parameters and response fields for list endpoints are in
[Configurability Reference — List API](architecture/configurability.md#list-api--node-recommendations).

| Endpoint | Notable query params / fields |
|----------|-------------------------------|
| `GET /recommendations/openshift/nodes` | `filter[stranded_resource]` (`cpu`, `memory`, `none`), `filter[instance_type]`, `filter[machineset_name]`; response `pod_capacity`, `pod_scheduling_headroom` (omitempty) |
| `GET /recommendations/openshift/savings-summary` | `term` (`short`, `medium`, `long`; default `medium`) |

---

## Related Documentation

- [Monitoring](monitoring.md) — metrics and troubleshooting
- [Configurability Reference](architecture/configurability.md) — threshold semantics
- [Business Hours](features/business-hours.md) — reship behavior
- [Upgrade Runbook](operations/upgrade-runbook.md) — deployment procedures
