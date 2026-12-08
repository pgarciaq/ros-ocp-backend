# Notification codes API

> **Last verified:** 2026-12-08

`GET /api/cost-management/v1/recommendations/openshift/notification-codes`

Returns the machine-readable catalog of all notification codes (severity, name, description). The response is built from in-memory Go definitions that mirror the `notification_code_definitions` database table — no database query per request.

## Authentication

No `x-rh-identity` header is required (reference data).

## Query parameters

| Parameter | Description |
|-----------|-------------|
| `filter[plugin]` | Optional. Limit to codes used by a plugin: <!-- docsgen:begin catalog-plugin-filter -->`cluster-quota`, `container`, `gpu`, `namespace`, `node`, `pvc`, `quota`, `snapshot`, `vm`<!-- docsgen:end catalog-plugin-filter -->. |

## Response

Example: `GET /api/cost-management/v1/recommendations/openshift/notification-codes?filter[plugin]=gpu`.

<!-- docsgen:begin catalog-response-example -->
```json
{
  "meta": {
    "count": 8
  },
  "data": [
    {
      "code": 10,
      "name": "GPU_UNDERUTILIZED",
      "severity": "INFO",
      "description": "GPU utilization below threshold — consider MIG or smaller profile"
    },
    {
      "code": 26,
      "name": "GPU_IDLE",
      "severity": "INFO",
      "description": "GPU utilization below idle threshold — consider removing GPU request"
    },
    {
      "code": 27,
      "name": "GPU_MEMORY_BOUND",
      "severity": "INFO",
      "description": "GPU memory-bound — consider MIG profile with more HBM"
    },
    {
      "code": 28,
      "name": "GPU_NO_PROFILING_DATA",
      "severity": "INFO",
      "description": "No GPU profiling data available — classification limited to frame buffer"
    },
    {
      "code": 36,
      "name": "GPU_TIMESLICING_CANDIDATE",
      "severity": "INFO",
      "description": "GPU time-slicing candidate — workload may benefit from shared GPU scheduling"
    },
    {
      "code": 78,
      "name": "GPU_MULTI_DEVICE",
      "severity": "INFO",
      "description": "Workload requests more than one GPU — MIG and profile recommendations are per device; review GPU count and per-device utilization"
    },
    {
      "code": 80,
      "name": "GPU_BH_OFFICE_WINDOW",
      "severity": "WARNING",
      "description": "Business-hours GPU sizing uses the namespace office window — overnight training and off-hours bursts are excluded"
    },
    {
      "code": 81,
      "name": "GPU_TS_BH_CLUSTER_WINDOW",
      "severity": "WARNING",
      "description": "Business-hours GPU time-slicing uses the cluster office window — overnight training and off-hours bursts are excluded"
    }
  ]
}
```
<!-- docsgen:end catalog-response-example -->

Entries are sorted by `code` ascending.

## Related documentation

- [Notification codes (human-readable catalog)](../architecture/notification-codes.md)
- [Snapshot staleness](../features/snapshot-staleness.md) — VolumeSnapshot staleness detection (codes 31–35)
