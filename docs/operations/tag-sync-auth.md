# Tag Sync Authentication

Authentication for tag data transfer depends on deployment mode (`ROS_TAGS_SOURCE`).

| Mode | Chart default (cost-onprem) | Binary default (`internal/config`) | When to use |
|------|----------------------------|-----------------------------------|-------------|
| **`api`** | `api` | `db` | **Primary path** — Koku pushes resolved tags via HTTP (chart default for on-prem; required for SaaS) |
| **`db`** | — | `db` | **Advanced** — shared PostgreSQL instance; ROS reads Koku tenant tables at query time |

---

## `api` mode: ServiceAccount authentication (primary)

When `ROS_TAGS_SOURCE=api` (cost-onprem chart default and SaaS), Koku pushes resolved
namespace tags via HTTP after summarization, tag settings changes, and a 6-hour safety-net.
Internal endpoints are **not** exposed through public ROS identity/RBAC middleware — access
is restricted to in-cluster callers with valid Kubernetes ServiceAccount identity.

| Method | Path |
|--------|------|
| `POST` | `/api/cost-management/v1/internal/tags/sync` |
| `GET` | `/api/cost-management/v1/internal/tags/status` |

---

### Current: Kubernetes ServiceAccount TokenReview

Koku pushes resolved tags from the worker/listener pod:

```
Authorization: Bearer <service-account-token>
```

On the ROS side, [`internal/tags/auth.go`](../../internal/tags/auth.go) validates via
the Kubernetes **TokenReview API**:

```mermaid
sequenceDiagram
    participant KW as Koku worker
    participant ROS as ROS API
    participant K8s as Kubernetes API
    KW->>KW: read projected SA token (audience ros-api)
    KW->>ROS: POST internal tags sync with Bearer token
    ROS->>K8s: TokenReview {token, audiences:[ros-api]}
    K8s-->>ROS: authenticated, user=system:serviceaccount:<ns>:<name>, audiences echoed
    ROS->>ROS: exact allowlist match on namespace:name
    ROS-->>KW: 200 OK with updated row count
```

1. Koku reads a **projected** ServiceAccount token whose audience is `ros-api`
   (`ROS_TAGS_SA_TOKEN_PATH`; chart: `/var/run/secrets/ros/token`). The pod's default mount is
   not used — its audience is the API server's.
2. ROS reads its own pod ServiceAccount token (`KUBERNETES_SA_TOKEN_PATH`) as the reviewer
   identity and POSTs `TokenReview` to `KUBERNETES_TOKEN_REVIEW_URL`
   (default `https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews`)
   with `spec.audiences: [ROS_TAGS_TOKEN_AUDIENCE]` (default `ros-api`).
3. The request is accepted only when the API server returns `status.authenticated: true`,
   **echoes that audience** in `status.audiences`, and the username starts with
   `system:serviceaccount:`. The audience echo is the #1067 fix: forwarding the token's own
   `aud` let a token minted for another service (for example `koku-api`) authenticate here.
4. ROS matches the whole qualified identity against `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`
   entries — exact string equality against `namespace:name` or
   `system:serviceaccount:namespace:name`. Bare names are rejected at startup outside
   development: a bare `koku` matched an SA named `koku` in any namespace (#1067).
5. ROS logs `caller_sa`, `target_org_id` and `action`; rejections log the failed check as a
   warning while the HTTP response stays a generic `401`.

**Required RBAC:** creating a `TokenReview` is itself authorized. The ROS ServiceAccount must
be bound to `system:auth-delegator`; the chart renders that ClusterRoleBinding when
`ros.internalAuth.enabled` is true.

**Why TokenReview:**

- Zero shared secrets to distribute inside the cluster.
- Native Kubernetes identity — caller must be a real pod ServiceAccount.
- Standard RBAC: grant the Koku worker SA permission to reach ROS internal routes
  (NetworkPolicy on-prem), and the ROS SA `system:auth-delegator`.

**Dev fallback:** When `ROS_TAGS_DEV_TOKEN` is set **and** `DEVELOPMENT=true`, matching bearer tokens are accepted
with a warning log. Use only for local/docker-compose where TokenReview is unavailable.
Startup **fails** if the dev token is set outside development mode.
Set the **same** token on Koku (`ROS_TAGS_DEV_TOKEN`) and ROS.

**Production (api mode):** `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS` must be non-empty and every
entry qualified. An empty allowlist (which would accept any authenticated SA) and a bare name
are both fatal at startup outside development.

Public, example-driven version of this section:
[`docs-site/configuration.md` → Authentication](https://github.com/pgarciaq/ros-ocp-backend/blob/main/docs-site/configuration.md#authentication-api-source-only).

### Internal `org_id` scope (by design)

Internal endpoints (`POST /internal/tags/sync`, `GET /internal/tags/status`, `POST /internal/recalculate-savings`) authenticate the **caller** ServiceAccount but do **not** bind the request `org_id` to the caller's tenant. This is intentional: Koku/Masu invoke ROS on behalf of arbitrary tenants using cluster-internal credentials. Defense-in-depth relies on:

- **NetworkPolicy** restricting who can reach internal routes (on-prem chart default)
- **`ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`** allowlist (production)
- **Structured audit logging** on each internal call (`caller_sa`, `target_org_id`, `action`)
- **`rosocp_internal_endpoint_calls_total`** metric (labels `endpoint`, `org_id`, `sa_name`) for anomaly detection
- **Optional `ROS_INTERNAL_ALLOWED_ORGS`** comma-separated allowlist when operators want to restrict target orgs (empty = all allowed, default)

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_TAGS_ENABLED` | `true` | Master switch for tag sync API and list filters (cost-onprem chart default) |
| `ROS_TAGS_SOURCE` | `api` (chart) / `db` (binary) | Must be `api` for push endpoints to accept traffic (`db` is advanced shared-PostgreSQL only) |
| `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS` | (empty) | Comma-separated SA entries in `namespace:name` form; a bare name is refused at startup; empty is fatal outside development (it would accept any authenticated SA) |
| `ROS_TAGS_DEV_TOKEN` | (empty) | Dev-only static bearer token |
| `ROS_TAGS_TOKEN_AUDIENCE` | `ros-api` | Audience pinned in the TokenReview request; the response must echo it |
| `KUBERNETES_SA_TOKEN_PATH` | `/var/run/secrets/kubernetes.io/serviceaccount/token` | ROS's own SA token, used as the TokenReview credential |
| `KUBERNETES_TOKEN_REVIEW_URL` | `https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews` | TokenReview endpoint |
| `ROS_INTERNAL_ALLOWED_ORGS` | (empty) | Optional comma-separated org IDs internal endpoints may target; empty allows all |

Implementation: [`internal/tags/auth.go`](../../internal/tags/auth.go),
[`internal/api/handlers_tags_sync.go`](../../internal/api/handlers_tags_sync.go).

---

## Tag lifecycle and auth interaction (api mode)

Authentication gates **who** may push; lifecycle events determine **when** pushes occur.

| Scenario | Sync triggered? | Auth required? | ROS state if sync fails |
|----------|-----------------|----------------|-------------------------|
| Tag key enabled in Settings | Yes (immediate) | Bearer token | Previous tags retained |
| Tag key disabled | Yes (immediate) | Bearer token | Stale until success |
| OCP summarization complete | Yes (per tenant) | Bearer token | Stale until success |
| Periodic safety-net (6h) | Yes (all tenants) | Bearer token | Stale until success |
| Invalid/missing token | N/A | **401/403** | Unchanged |
| ROS pod restart | N/A | N/A | Tags persisted in DB |

Failed auth does **not** corrupt tag data — ROS rejects the request before the
full-replace transaction begins.

---

## Manual sync (api mode)

Operators can force a tag push without waiting for the next summarization cycle or
6-hour safety-net.

### Masu API

When the endpoint is exposed in your deployment:

```bash
curl -s "http://localhost:5042/api/cost-management/v1/sync_ros_tags/?schema=org1234567"
```

Use the full tenant schema name (`org1234567` for org_id `1234567`).

### Django shell (Koku)

```python
from masu.processor.ros_tag_sync import sync_ros_ocp_tags

# Single tenant
sync_ros_ocp_tags.delay("org1234567")

# All tenants (same fan-out as periodic safety-net)
from masu.processor.ros_tag_sync import sync_ros_ocp_tags_periodic
sync_ros_ocp_tags_periodic.delay()
```

### Celery CLI (Koku worker pod)

```bash
celery -A koku call masu.processor.ros_tag_sync.sync_ros_ocp_tags --args='["org1234567"]'
```

Requires `ROS_TAGS_ENABLED=true` and `ROS_TAGS_SOURCE=api` on the worker; otherwise the
task exits immediately as a no-op.

---

## Failure modes and recovery (api mode)

### TokenReview unavailable

**Symptoms:** ROS logs `service account reviewer token unavailable` or TokenReview HTTP errors.
Koku push requests return **401 Unauthorized** even with a valid projected worker token.

**Common cause (on-prem):** The ROS ServiceAccount lacks permission to call the Kubernetes
TokenReview API. ROS must hold the cluster `system:auth-delegator` ClusterRole (or equivalent
`create` on `tokenreviews.authentication.k8s.io`). The cost-onprem chart creates a
`ClusterRoleBinding` for `ros-backend` when `ros.internalAuth.enabled=true` (default).

**Verify binding:**

```bash
kubectl get clusterrolebinding -l app.kubernetes.io/instance=cost-onprem | grep ros-auth-delegator
```

**Causes:** ROS API pod not running with a mounted SA token; missing `system:auth-delegator`
binding for the ROS ServiceAccount; wrong `KUBERNETES_TOKEN_REVIEW_URL`; API server unreachable.

**Recovery:**

1. Verify ROS deployment has `automountServiceAccountToken: true`.
2. Confirm in-cluster DNS to `kubernetes.default.svc`.
3. For local dev, set `ROS_TAGS_DEV_TOKEN` on both Koku and ROS.

### Caller token rejected

**Symptoms:** `token not authenticated` (often with the API server's audience text
`token audiences ["https://kubernetes.default.svc"] is invalid for the target audiences
["ros-api"]`) or `service account "…" is not allowed`. `token review did not confirm
audience` is the defensive variant, raised when the token authenticates but the reviewed
audiences still omit `ROS_TAGS_TOKEN_AUDIENCE`.

**Causes:** Expired projected token; SA's qualified identity not in
`ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`; token minted without `audience: ros-api` (an audience
mismatch is the most common on a fresh install — Koku's *default* pod token has the wrong
audience); non-SA user token.

**Recovery:**

1. Confirm Koku worker uses the expected ServiceAccount and the **projected** token volume
   (`audience: ros-api`), not the default mount.
2. Add the qualified identity to `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`
   (`namespace:name` or `system:serviceaccount:namespace:name`). Leaving it empty is not an
   option outside development — startup refuses it.
3. Reproduce with a token you mint yourself:
   `kubectl -n <ns> create token <sa> --audience=ros-api --duration=10m`, then call
   `GET /internal/tags/status?org_id=<id>` with it.

### Koku cannot read SA token

**Symptoms:** Koku log `service account token unavailable for ROS tag sync`.

**Recovery:** Set `ROS_TAGS_DEV_TOKEN` for dev, or fix SA token mount on Koku worker.

### Sync succeeds but filters stale

**Symptoms:** `GET /internal/tags/status` shows old `synced_at`.

**Causes:** Network partition after summarization; Celery task backlog; `ROS_TAGS_ENABLED=false`
on Koku; `ROS_TAGS_SOURCE` not set to `api`.

**Recovery:** Wait for 6-hour periodic sync or manually trigger summarization/tag settings change.
Monitor Koku `ROS tag sync failed` logs.

### Partial org corruption (theoretical)

Full-replace runs in a transaction — a mid-sync crash rolls back. Worst case: last **successful**
sync remains visible (eventual consistency, not data loss).

---

## Monitoring (api mode)

### Koku worker logs

The Celery task `masu.processor.ros_tag_sync.sync_ros_ocp_tags` runs inside `koku-worker`.
Search worker logs for sync lifecycle messages:

```bash
# Kubernetes
kubectl logs -l app=koku-worker --tail=500 | grep -E "ROS tag sync"

# Docker Compose
docker compose logs koku-worker --tail=200 | grep -E "ROS tag sync"
```

| Log message | Meaning |
|-------------|---------|
| `ROS tag sync completed` | Push succeeded; context includes `namespace_count`, `updated`, `synced_at` |
| `ROS tag sync failed` | Push failed; context includes `schema`, `org_id`, `error` |
| `ROS periodic tag sync scheduled` | 6-hour safety-net queued tasks for all tenants |
| `service account token unavailable for ROS tag sync` | Koku cannot read bearer token — fix SA mount or set `ROS_TAGS_DEV_TOKEN` |

### ROS freshness endpoint

```bash
curl -s -H "Authorization: Bearer $TOKEN" \
  "${API_URL}/api/cost-management/v1/internal/tags/status?org_id=1234567"
```

Use bare `org_id` (not `org1234567`). Response fields:

| Field | Purpose |
|-------|---------|
| `synced_at` | ISO-8601 UTC timestamp of last successful push |
| `tag_keys` | Enabled-key catalog from last sync |

**Alert threshold:** `synced_at` older than **~6 hours** during normal operations indicates
a stuck pipeline (event triggers and periodic safety-net both failing).

Compare `synced_at` to the last OCP manifest completion time for the org.

### Suggested alerts

| Signal | Source | Suggested alert |
|--------|--------|-----------------|
| Sync failures | Koku log `ROS tag sync failed` | > N failures in 1h per org |
| Stale `synced_at` | `GET /internal/tags/status` | `synced_at` older than 6–7h |
| Auth failures | ROS API 401/403 on `/internal/tags/*` | Spike in unauthorized pushes |
| Zero `updated` rows | Sync response `updated: 0` with non-empty payload | Investigate missing `org_container_keys` rows |
| Removed keys | ROS log `tag sync: removed tag key` | Informational (expected on disable) |

**On-prem (`db` mode):** Monitor Koku summarization completion instead — no `synced_at` push metadata.

---

## Advanced: Shared-PostgreSQL mode (`db`)

When ROS and Koku share a PostgreSQL instance and operators set `ROS_TAGS_SOURCE=db`,
ROS reads tag data **directly from Koku tenant tables**:

- `org{org_id}.reporting_enabledtagkeys` — enabled OCP tag keys, checked at query time
- `org{org_id}.reporting_ocpusagepodlabel_summary` — pod label values per report period
- `org{org_id}.reporting_ocpstoragevolumelabel_summary` — storage-volume label values per report period
- `org{org_id}.reporting_ocpusagereportperiod` — report period start per cluster (the join
  that turns a label-summary row into a cluster, and the window bound)
- `org{org_id}.reporting_ocptags_values` — the tag catalog the catalog endpoints read
  (distinct `(key, value)` with cluster/namespace/node arrays); no filter reads it

ROS's database role therefore needs `SELECT` on all five; the label summaries and the
report period table are the ones a grant written for the pre-#815 reader will be missing.

There is **no HTTP push** from Koku for tag filtering in `db` mode. ROS uses its database
credentials to query Koku schemas on the same PostgreSQL server.

Internal push endpoints (`POST /internal/tags/sync`, `GET /internal/tags/status`) remain
registered but are not used for the on-prem `db` data path. When called, they require bearer
TokenReview auth when `ROS_INTERNAL_TAGS_AUTH_REQUIRED=true` (default) — set
`ROS_INTERNAL_TAGS_AUTH_REQUIRED=false` for local dev without service account tokens.

**What you configure:**

| Variable | Purpose |
|----------|---------|
| `ROS_TAGS_ENABLED=true` | Enables tag list filters |
| `ROS_TAGS_SOURCE=db` | Selects direct DB reads (binary default; override chart `api` default) |

No Koku-side tag sync env vars are required in `db` mode.

---

## Future: mTLS (SaaS)

**Planned upgrade** for SaaS and high-security on-prem deployments: mutual TLS between
Koku worker and ros-ocp-backend pods.

### Motivation

ServiceAccount tokens work well in-cluster but have operational trade-offs:

- **Token rotation** — projected SA tokens expire; misconfiguration can cause sync failures.
- **Unidirectional trust** — TokenReview validates the caller, but Koku cannot
  cryptographically verify it is talking to the real ROS API beyond TLS server cert.
- **Off-cluster callers** — TokenReview requires in-cluster access to the Kubernetes API.

mTLS establishes **bidirectional authentication** at the transport layer.

### Intended design

```
┌─────────────┐   client cert (Koku SA)    ┌─────────────┐
│ Koku worker │ ─────────────────────────▶ │ ROS API     │
│             │ ◀───────────────────────── │             │
└─────────────┘   server cert (ROS API)    └─────────────┘
         both sides verify peer certificate
```

**Implementation options:**

1. **cert-manager** — per-service certificates from a cluster CA; mount cert/key into
   Koku and ROS; configure Go `http.Client` and Echo TLS for mutual verification.
2. **Service mesh sidecar** (Istio/Linkerd) — mTLS handled by sidecars; application
   continues HTTP but traffic is encrypted and authenticated between mesh members.

**Migration path:**

1. Ship mTLS alongside TokenReview behind a feature flag.
2. Helm chart mounts cert-manager `Certificate` resources for Koku worker and ROS API.
3. Configure Koku HTTP client with client cert; ROS with client cert verification.
4. Deprecate TokenReview for tag sync once mTLS is validated in CI.
5. Remove `ROS_TAGS_DEV_TOKEN` requirement for production paths.

**What mTLS does not replace:**

- Feature gating (`ROS_TAGS_ENABLED`) — still required.
- Payload validation and org scoping — ROS still validates `org_id` and full-replace semantics.
- Periodic safety-net — still recommended until webhook-based instant sync exists.

**On-prem note:** Shared-database deployments (`db` mode) do not need push auth. The
cost-onprem chart defaults to `api` mode, which uses the TokenReview flow documented above.
mTLS applies when operators want transport-layer hardening for push sync or other ROS↔Koku HTTP integrations.

---

## Related

- Feature overview: [`../features/tag-filtering.md`](../features/tag-filtering.md)
- Tag sync data flow (api): [`tag-sync.md`](tag-sync.md)
- Configuration: [`configuration.md`](configuration.md#tag-sync)
- Public docs: [`../../docs-site/features/tag-filtering.md`](../../docs-site/features/tag-filtering.md)
- Koku integration: [`koku/docs/architecture/ros-ocp-integration.md`](../../../koku/docs/architecture/ros-ocp-integration.md)
