# librobne

In-process, statically linked recommendation engine for OpenShift resource
optimization. Nested module of [ros-ocp-backend](https://github.com/redhatinsights/ros-ocp-backend).

Import path: `github.com/redhatinsights/ros-ocp-backend/librobne/...`

Public how-to (MkDocs search indexes this, not this README):
[Integrating librobne](https://pgarciaq.github.io/ros-ocp-backend/architecture/librobne/).
HTML API browse: [https://pgarciaq.github.io/ros-ocp-backend/pkg/](https://pgarciaq.github.io/ros-ocp-backend/pkg/).
Clone this fork at `github.com/pgarciaq/ros-ocp-backend`; do not use `pgarciaq`
as the Go import path until [#421](https://github.com/pgarciaq/ros-ocp-backend/issues/421).

The parent module has `replace => ./librobne`. After editing this tree, run
`go mod vendor` in the parent so `vendor/` stays in sync (Go vendor mode copies
the nested module; `make vendor-librobne-check` fails if they drifted). Nested
tests use this tree; parent `go test` with `vendor/` present uses the vendor
copy. The product image `.dockerignore` excludes `vendor/`, so that `go build`
uses replace. Custom images that COPY `vendor/` from a different commit than
`librobne/` can still ship a stale engine — see
[Integrating librobne](https://pgarciaq.github.io/ros-ocp-backend/architecture/librobne/).
Core packages have **no** pgx, Echo, Kafka, or GORM.
Optional `pgrec` and `pgdigest` may import pgx. Consumers scan
or parse into canonical types and call `Recommend*` with no pool. **Zero
convert loops.**

| Package | What |
|---------|------|
| `types` | Canonical container digest/rec types, RateCard, idle, notifications |
| `digest` | `ComputeDigest` / `ComputeWeightedDigest` (exact sort, nearest-lower-rank) |
| `engine` | `RecommendWorkloads` (no pool) |
| `container` | CPU/memory recommend, notifications, replica helper, `ApplySavingsEstimates` |
| `savings` | Re-export of `ApplySavingsEstimates` |
| `namespace` | `RecommendNamespaces` |
| `snapshot` | `ClassifySnapshotInventory` |
| `node` | `RecommendNodes` |
| `gpu` | MIG classify/select, timeslicing `WithSettings`, embedded catalogs |
| `vm` | `RecommendVM` |
| `pvc` | `RecommendPVCs` / `ComputePVCRecommendation` |
| `quota` | Namespace and cluster quota `Recommend*` / `Compute*` |
| `fixedpoint` | Basis-point helpers |
| `tags` | Tag-filter parse/merge/match (`ParseLegacy`, `ParseQueryParams`, `Merge`, `SplitDirections`, `Match`); parity fixtures in `tags/tagstest` |
| `bhschedule` | Window evaluation (CLI; SQL/cache stay in `internal/bhschedule`) |
| `csv` | ROS container, namespace, storage, VM, and cluster-quota CSV parse plus in-memory node/GPU daily aggregation, namespace ResourceQuota snapshots, and ClusterResourceQuota snapshots (CLI; operator must not import) |
| `pgrec` | Native container rec upsert + schema helpers (CLI + processor; operator must not import) |
| `pgdigest` | Digest INSERT + `Read*` (CLI + processor; operator must not import). PVC and quota writers merge like ingest (`GREATEST`/`LEAST`); container, namespace usage, node, GPU, and VM are last-write-wins. PVC conflict does not rewrite `org_id`; YAML `org_id` must match existing PVC rows for that cluster ([#508](https://github.com/pgarciaq/ros-ocp-backend/issues/508)). |

`Apply*` is a **separate** call after emit. Empty RateCard does not invent `"USD"`.
Quota currency is deposited on `QuotaRecConfig` by the product.

Optional `csv`, `pgrec`, and `pgdigest` are I/O packages (not core). Operator must not import them.
