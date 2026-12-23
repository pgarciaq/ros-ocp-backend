# Tag Sync (Koku → ROS)

> **Applies when `ROS_TAGS_SOURCE=api`.**  
> The cost-onprem Helm chart defaults to `tagsSource: api` — Koku Celery workers push tags
> to ROS over HTTP (same path as SaaS). On-prem deployments using the advanced shared-PostgreSQL
> mode (`ROS_TAGS_SOURCE=db`) do **not** use HTTP tag sync; ROS reads Koku tenant tables
> directly — see [tag-filtering.md](../features/tag-filtering.md#on-prem-shared-database-advanced--ros_tags_sourcedb).

When Koku and ROS use separate databases, Koku pushes enabled OpenShift tag keys and
namespace-level resolved tags to ROS after settings changes, OCP summarization, and
periodic safety-net runs.

---

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| `POST` | `/api/cost-management/v1/internal/tags/sync` | Full-replace sync for one org |
| `GET` | `/api/cost-management/v1/internal/tags/status` | Per-org sync freshness (`synced_at`, tag key catalog) |

Both endpoints require bearer auth when `ROS_TAGS_SOURCE=api` — see [tag-sync-auth.md](tag-sync-auth.md).
With `ROS_TAGS_SOURCE=db` the push endpoint (`POST /internal/tags/sync`) returns **404** —
there is nothing to receive. `GET /internal/tags/status` stays available and reports
`source: "db"` with a note instead of `synced_at`, because there is no push metadata to
report ([`internal/api/handlers_tags_status.go`](../../internal/api/handlers_tags_status.go)).

### Failure responses

After authentication and request validation, the tag-sync write and each of the
status reads classifies its own underlying failure. A retryable dependency
failure answers **503**; every other failure answers **500**. Each body has
exactly `status` and `message`:

| Path | `503` message | `500` message |
|------|---------------|---------------|
| `POST /internal/tags/sync` | `failed to sync tags` | same |
| `GET /internal/tags/status` — catalog read | `failed to read tag status` | same |
| `GET /internal/tags/status` — sync-metadata read | `failed to read tag sync status` | same |

The classifier inspects wrapped causes, not error text. A nil tag provider or
sync service remains a **500** configuration failure. The public contract is
[API Specification — Internal error contract](../../docs-site/openapi.md#internal-error-contract).

---

## Sync triggers (Koku Celery)

| Task | Trigger |
|------|---------|
| `sync_ros_ocp_tags` | Tag settings mutations, OCP summarization complete |
| `sync_ros_ocp_tags_periodic` | Celery beat every 6 hours (`:15` past the hour) — all tenants |

Koku implementation: [`koku/masu/processor/ros_tag_sync.py`](../../../koku/koku/masu/processor/ros_tag_sync.py)

When `ROS_TAGS_SOURCE=db`, these tasks are no-ops.

---

## Payload semantics

```json
{
  "org_id": "1234567",
  "synced_at": "2026-05-25T18:00:00Z",
  "tag_keys": [
    {"key": "environment", "values": ["production", "staging"]},
    {"key": "team", "values": []}
  ],
  "namespace_tags": [
    {
      "cluster_uuid": "...",
      "namespace": "payments",
      "tags": {"environment": ["production"], "team": "platform"}
    }
  ]
}
```

| Field | Meaning |
|-------|---------|
| `synced_at` | ISO-8601 UTC timestamp when Koku built the payload |
| `tag_keys` | All **enabled** OCP tag keys and distinct values from the label summaries in the month window |
| `namespace_tags` | Per `(cluster_uuid, namespace)` resolved tags applied to all containers in that namespace |

Each tag value may arrive as a JSON string or an array of strings (#814): ROS
accepts both shapes and normalizes storage to **sorted, de-duplicated arrays**
(empty values and empty-only keys are dropped). Koku's builder emits the full
sorted value union per namespace as of #814 cycle 2; a bare string is still
accepted for older koku versions and for rows written before the upgrade.

The payload is built from Koku's per-report-period label summaries
(`reporting_ocpusagepodlabel_summary` + `reporting_ocpstoragevolumelabel_summary`) for
report periods in `[last month start, this month end]` — the same sources and window the
Koku Tags API uses (ADR-0353). A cluster that summarized on an older day is still in the
payload; that is the point. Values are unioned per namespace and key, sorted, and
emitted as an array (koku's #814 cycle 2 behavior); ROS keeps every value it
receives and matches any of them.

---

## Full-replace semantics

[`internal/tags/sync.go`](../../internal/tags/sync.go) implements org-scoped full replace:

1. Reset `org_container_keys.resolved_tags` to `{}` for the org.
2. Apply each `namespace_tags` entry to matching rows (`org_id`, `cluster_uuid`, `namespace`).
3. Upsert `org_tag_sync_metadata` with `synced_at` and `tag_keys` catalog.

Namespaces **not** in the payload end up with empty `resolved_tags` after step 1.
Disabled tag keys are omitted from `tag_keys` and from namespace tag maps.

---

## Rollback window (#814)

The array storage is **forward-only**. After this ROS version deploys and an org's
next push lands, that org's `resolved_tags` rows hold arrays — a rollback to a
pre-#814 binary leaves those rows unreadable until the org's **next push** rewrites
them (the sync fully replaces; the safety-net cadence is up to ~6h). Until then, for
every org that pushed since the deploy:

- tag filters silently stop matching (the old scalar containment does not match
  array storage),
- list responses drop `tags` (the old unmarshal rejects array values).

If you must roll back, force a re-push afterwards (or accept the degraded window);
rolling forward again is always safe — both shapes are read.

---

## Lifecycle scenarios

The customer-facing lifecycle table (what each event does in `api` vs `db` mode) is on the
public page: [Tag lifecycle](../../docs-site/features/tag-filtering.md#tag-lifecycle). The
mechanics this runbook owns are above: triggers, payload fields, and full-replace semantics.

---

## Storage

| Table | Column | Purpose |
|-------|--------|---------|
| `org_container_keys` | `resolved_tags` | JSONB tag map per container (namespace-level) |
| `org_tag_sync_metadata` | `synced_at`, `tag_keys` | Org-level sync freshness and enabled-key catalog |

Migration: [`000082_create_org_tag_sync_metadata.up.sql`](../../migrations/000082_create_org_tag_sync_metadata.up.sql)

---

## Implementation

- Sync service: [`internal/tags/sync.go`](../../internal/tags/sync.go)
- HTTP handlers: [`internal/api/handlers_tags_sync.go`](../../internal/api/handlers_tags_sync.go)
- Koku sender: [`koku/masu/processor/ros_tag_sync.py`](../../../koku/koku/masu/processor/ros_tag_sync.py)
- Dual-path overview: [tag-filtering.md](../features/tag-filtering.md)
