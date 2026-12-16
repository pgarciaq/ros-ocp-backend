# RBAC Permission Model

This document describes how ROS-OCP-Backend enforces role-based access control.

## Overview

ROS-OCP-Backend delegates authentication to the platform (3scale/turnpike in SaaS, Keycloak/Envoy in on-prem) via the `x-rh-identity` header. Authorization is enforced by querying the **RBAC service** (Red Hat's `rbac-service`) for the user's permissions.

## Middleware Chain

```
Request → IdentityMiddleware (decode x-rh-identity)
       → RbacMiddleware (query RBAC API, store permissions)
       → Handler (filter data by permissions)
```

## Permission Types

ROS uses the `cost-management` application's RBAC permissions:

| Resource Type | Meaning | Effect |
|--------------|---------|--------|
| `openshift.cluster` | Cluster-level access | Filters recommendations by cluster UUID |
| `openshift.project` | Project/namespace access | Filters recommendations by namespace |
| `openshift.node` | Node-level access | Filters node utilization data |
| `*` (wildcard) | Full access | No filtering applied |

## Permission Resolution

1. **RBAC query**: `GET /api/rbac/v1/access/?application=cost-management&limit=100`
2. **Pagination**: Follows `links.next` up to 50 pages (iterative, not recursive)
3. **Aggregation**: Permissions are grouped by resource type into a map:
   ```
   {
     "openshift.cluster": ["cluster-uuid-1", "cluster-uuid-2"],
     "openshift.project": ["namespace-a", "*"],
     "*": []
   }
   ```

## Access Control Rules

| Condition | Result |
|-----------|--------|
| No permissions returned from RBAC | **403 Forbidden** |
| `"*"` resource type present | Unrestricted access |
| `openshift.cluster` absent | Unrestricted cluster access (Koku convention) — **except** a project-only identity, which gets no cluster-grain data (see the endpoint table) |
| `openshift.cluster` contains `"*"` | Unrestricted cluster access |
| `openshift.cluster` contains specific UUIDs | Filter to those clusters only |
| `openshift.project` absent | Unrestricted namespace access |
| `openshift.project` contains `"*"` | Unrestricted namespace access |
| `openshift.project` contains specific names | Filter to those namespaces only |

**Important**: Absence of a resource type means "no restriction on that dimension" (not "no access"). This matches the Koku RBAC convention.

## Handler-Level Filtering

Each handler applies RBAC filtering via helper functions:

- `filterClustersByRBAC(permissions, clusters)` — intersects queried clusters with allowed clusters
- `getClustersForOrg(pool, orgID)` — retrieves all clusters for the org
- SQL `WHERE cluster_uuid = ANY($N)` — restricts database queries to allowed clusters
- `dataClusterScope(ctx, orgID, permissions)` — the shared cluster scope for list/count/group/CSV readers
- `dataProjectScope(permissions)` — the caller's allowed namespaces from `openshift.project`; applied to namespace-grain readers (containers, PVCs, quota) as SQL `WHERE namespace = ANY($N)`
- `readerClusterAllowed` / `readerProjectAllowed` — the detail and trend gate: an out-of-scope resolve returns **404**, indistinguishable from an unknown ID
- `clusterGrainDenied(permissions)` — a project-only identity holds no cluster grant, so cluster-grain readers (cluster-quota, HCP capacity and advisories, the instance-type catalog) return no rows

## Endpoints and Their RBAC Dimensions

| Endpoint | Filters By |
|----------|-----------|
| `GET /recommendations/openshift` | cluster, project |
| `GET /recommendations/openshift/{id}` | cluster, project |
| `GET /recommendations/openshift/gpu` | cluster |
| `GET /recommendations/openshift/gpu/timeslicing` | cluster |
| `GET /recommendations/openshift/gpu/mig` | cluster |
| `GET /recommendations/openshift/nodes` | cluster, node |
| `GET /recommendations/openshift/nodes/{node}` | cluster, node |
| `GET /recommendations/openshift/machinesets` | cluster, node |
| `GET /recommendations/openshift/history` | cluster, project |
| `GET /recommendations/openshift/quality` | cluster, project |
| `GET .../fleet-summary` | cluster |
| `GET .../namespace/recommendations` | cluster |
| `GET .../pvcs` | cluster, project |
| `GET .../quota` | cluster, project |
| `GET .../quota/detail` | cluster, project |
| `GET .../quota/{quota-id}/trend` | cluster, project |
| `GET .../cluster-quota` | cluster (a project-only identity gets no rows) |
| `GET .../cluster-quota/detail` | cluster (a project-only identity gets 404) |
| `GET .../snapshots` | cluster |
| `GET .../vm` | cluster, project (the two grants intersect) |
| `GET .../vm/detail` | cluster, project (out-of-scope namespace is 404) |
| `GET .../vms/{vm_name}/history` | cluster, project (out-of-scope namespace is an empty page) |
| `GET .../vm/hourly-activity` | cluster, project (out-of-scope namespace is an empty series) |
| `GET .../instance-types` | cluster (a project-only identity gets an empty catalog) |

### Virtual machines

VM rows are namespace-grain, so the VM readers filter by **both** dimensions (#1188): the
cluster set from `openshift.cluster`, and the namespace set from `openshift.project` as SQL
`WHERE namespace = ANY($N)`. The two grant decisions intersect — a project grant narrows the
list, a cluster grant alone keeps the unqualified namespace dimension, and a node-only identity
reads no VM rows. Detail routes return **404** for a namespace outside the grant (indistinguishable
from an unknown VM, the same convention as the container routes) and the history/hourly
collections return an empty page.

`GET .../instance-types` is the exception, because its payload is one cluster's inventory
(instance types, collection time, configured preference counts) with no namespace column: a
project-only identity is **denied** there and reads the empty catalog shape, the same answer
node-only identities get. There is no `openshift.vm` resource type yet; dedicated VM scope is
tracked in **COST-7240**.

## Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `RBAC_ENABLE` | `true` | Enable/disable RBAC enforcement |
| `RBAC_HOST` | (from Clowder) | RBAC service hostname |
| `RBAC_PORT` | (from Clowder) | RBAC service port |
| `RBAC_PROTOCOL` | `http` | Protocol for RBAC calls |

When `RBAC_ENABLE=false`, no RBAC middleware is applied (all users get full access). This is used in development and on-prem deployments where Keycloak provides authorization instead.

## Node recommendations

Node list, detail, CSV export, and MachineSet aggregation require the
`cost-management:openshift.node:read` permission (resource type `openshift.node` in the
aggregated permission map). Cluster scoping still applies via `openshift.cluster` when
that resource type is present on the caller's roles.

| Caller state | HTTP result | Data |
|--------------|-------------|------|
| Zero ROS permissions (RBAC returns no cost-management ACLs) | **403 Forbidden** | — (rejected in `Rbac` middleware before the handler) |
| Valid ROS permissions but no `openshift.node` scope (or node names that do not match) | **200 OK** | Empty `data[]` / empty machineset list (filtered in handler) |
| `openshift.node` wildcard (`*`) or matching node names | **200 OK** | Rows for allowed clusters and nodes |

Handlers apply `filterClustersByRBAC` and `filterNodeRecsByRBAC` (see
[`handlers_node_utilization.go`](../../internal/api/handlers_node_utilization.go)).
Missing node permission does **not** return 403; it returns an empty result set so
callers with container-only access are not blocked from other ROS endpoints.

## Security Notes

- The RBAC query forwards the user's `x-rh-identity` header to the RBAC service
- Pagination URLs are validated to start with `/api/rbac/` to prevent SSRF via crafted `links.next`
- Maximum 50 pages prevents unbounded memory growth from a misbehaving RBAC service
