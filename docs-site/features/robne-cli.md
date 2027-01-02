# robne CLI — Standalone Offline/Batch Recommendations

> **Last verified:** 2026-12-23

!!! success "Status: Phase 1, 2a, container pgdigest INSERT/SELECT, 2b stdout, 2c other-entity rec upsert, other-entity digest INSERT, other-entity Path A SELECT, snapshot stdout, business hours, Phase 3 `diff` / container `explain`, other-entity `explain`, `robne version`, and HCP fleet-capacity ([#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700)) shipped"
    Parent issue: [#99](https://github.com/pgarciaq/ros-ocp-backend/issues/99).
    Implementation: [#469](https://github.com/pgarciaq/ros-ocp-backend/issues/469),
    [#471](https://github.com/pgarciaq/ros-ocp-backend/issues/471),
    [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463),
    [#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474),
    namespace + node/GPU + PVC + VM + quota + cluster-quota slices of [#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472),
    [#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473),
    [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481),
    [#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482),
    [#478](https://github.com/pgarciaq/ros-ocp-backend/issues/478),
    [#479](https://github.com/pgarciaq/ros-ocp-backend/issues/479),
    [#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480),
    [#490](https://github.com/pgarciaq/ros-ocp-backend/issues/490),
    [#489](https://github.com/pgarciaq/ros-ocp-backend/issues/489),
    [#492](https://github.com/pgarciaq/ros-ocp-backend/issues/492).
    Contract: [`docs/plans/robne-cli-spec.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/robne-cli-spec.md)
    (not on this MkDocs nav). Build: `make robne` or `make build-all` → `bin/robne`.
    Remaining 2b under **#472** is none. Snapshot stdout is **shipped**. Business hours (container + namespace dual streams, JSON v10) is **shipped**. CLI JSON node/GPU/timeslicing/VM BH siblings ([#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)) are **shipped** (full CLI DTOs; envelope **11**; product nests stay thin). YAML `business_hours` + `--plugins node|gpu|vm` is allowed. BH sibling `notification_codes` **79–82** ([#492](https://github.com/pgarciaq/ros-ocp-backend/issues/492)) is **shipped**. Phase 3 (`diff` / container `explain`) is **shipped**. Other-entity `explain` is **shipped** (`--schedule business_hours` for node/gpu/vm). `robne version` (binary identity + envelope capability, including `business_hours_plugins`=11) is **shipped**. Product node/GPU/timeslicing/VM APIs ([#484](https://github.com/pgarciaq/ros-ocp-backend/issues/484)/[#485](https://github.com/pgarciaq/ros-ocp-backend/issues/485)/[#491](https://github.com/pgarciaq/ros-ocp-backend/issues/491)/[#486](https://github.com/pgarciaq/ros-ocp-backend/issues/486)) stay **thin detail nests**. Overnight Settings PUT ([#488](https://github.com/pgarciaq/ros-ocp-backend/issues/488)) is **shipped**.
    The old [planned-features URL](../planned-features/robne-cli.md) is a
    bookmark stub.

!!! info "Quick Facts"
    **Tool:** `robne` — standalone CLI binary (ADR-0305)  
    **Library:** librobne — same algorithms as ros-ocp-backend and robne-operator.
    How to import and call it: [Integrating librobne](../architecture/librobne.md).
    HTML API browse: https://pgarciaq.github.io/ros-ocp-backend/pkg/ .
    (https://pgarciaq.github.io/ros-ocp-backend/architecture/librobne/).  
    **Input:** NISE ROS CSVs (container; namespace; node/GPU from the same container ROS; PVC from storage CSVs; VM from `ocp_ros_vm_usage` / `ros-openshift-vm-usage`; quota from namespace ROS; ClusterResourceQuota from `ocp_ros_cluster_quota` / `ros-openshift-cluster-quota`; snapshot inventory from `ocp_snapshot_inventory` / `ros-openshift-snapshot`; HCP fleet-capacity snapshots from `ros-openshift-hcp-capacity-*` — management-cluster payloads only). Default `--plugins` is **all shipped plugins** (implicit skip when a dedicated CSV is missing). Pin `--plugins` to override. koku-metrics-operator package tarball/dir, or this CLI’s digest tables (`--input postgres://`)
    **Output:** JSON, CSV, table to stdout (Phase 1; namespace/node/GPU/PVC/VM/quota/cluster-quota/snapshot JSON siblings on version 2/3/4/5/6/7/8/9; business-hours siblings on version 10 when business hours is on; 11 when node, gpu, or vm is also on; HCP fleet-capacity `hcp_recommendations` sibling on version 12; 13 when `hcp_advisories` are emitted); PostgreSQL upsert of recs + container and other-entity digests (Phase **2a** + [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463) + [#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474) + **2c** [#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473) + [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) + Path A [#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482); snapshot is files-only; BH dual-writes container/namespace digest streams)
    **Config:** user file + cwd overlay — YAML replaces top-level keys; rate card merges by cluster id ([overlay](#config-overlay-yaml-and-rate-card))  
    **Infrastructure:** None — no Kafka, no API server, no Masu, no Settings API

The **reviewable contract** lives in
[`docs/plans/robne-cli-spec.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/robne-cli-spec.md)
(not on this MkDocs nav). **This page is the public website page for the CLI**
([#99](https://github.com/pgarciaq/ros-ocp-backend/issues/99)). Overlay rules
below are the user manual. Do not add a second MkDocs CLI page that duplicates
the spec.

---

## Installing

**From source:** `make robne` → `bin/robne` (CGO-free, any platform Go
supports; the CI release builds `GOOS=linux` for `amd64` and `arm64`,
`GOOS=darwin` for `arm64`, and `GOOS=windows` for `amd64`).

**From a GitHub Release
([releases](https://github.com/pgarciaq/ros-ocp-backend/releases)):** download
the archive for your platform — `robne-cli-<version>-linux-amd64.tar.gz`,
`robne-cli-<version>-linux-arm64.tar.gz`,
`robne-cli-<version>-darwin-arm64.tar.gz`,
or `robne-cli-<version>-windows-amd64.zip` — plus `SHA256SUMS`, verify, and
unpack — the archive carries the `robne` binary (Windows: `robne.exe`) plus
the two sample config files. (Releases cut before the rename name the archives
`robne-<version>-…`; each release's `SHA256SUMS` always matches its own files.)

```bash
sha256sum --check SHA256SUMS --ignore-missing
tar xzf robne-cli-<version>-linux-<arch>.tar.gz   # windows: expand the zip
./robne version
```

The version string is `0.<phase>.YYYYMMDD-HHMM-<sha7>`: the phase branch the
commit lives on, the commit's UTC timestamp, and the first 7 characters of the
commit SHA — the same short-SHA convention as the processor image tags, so a
release joins 1:1 with the server image built from the same commit. It is
deterministic per commit (rebuilding yields the same version) and deliberately
not `v`-prefixed. One commit = one immutable release: re-releasing requires
deleting the tag and release first.

Releases are cut by pushing a `robne-<version>` tag — `make robne-release`
computes the version from HEAD and pushes it; GitHub Actions builds,
smoke-tests, and publishes both architectures. The tag is pushed before the
build, so a publish can fail and leave a tag with no release; the release notes
therefore start at the previous *published* release, and such a tag's commits
ride the next release's notes instead of falling out of the history. A cut is
refused while the newest tag has no published release (the message names the tag
and the run that failed) — repair the hole or delete the tag, then cut again.

Two companion targets wrap the decision and the verification, so a release can
be cut by a person or by a scheduled run without either re-deriving the rules:
`make robne-release-preflight` prints `cut: <tag>`, `skip: <reason>` or
`stop: <reason>` and exits `0`, `10` or `2` — `skip` means there is nothing to
release (documentation-only changes since the last tag, or a HEAD already
released) and `stop` means a human is needed (dirty tree, non-phase branch,
detached HEAD, or a checkout that is ahead of or diverged from the fork).
`make robne-release-verify TAG=<tag>` waits for the publish run and then
asserts the release object is published and carries the archives `SHA256SUMS`
lists — the tag alone is not a published release.

## What it does

The `robne` CLI reads metric data from local files or this CLI’s digest tables, computes
recommendations using librobne, and writes JSON, CSV, or a terminal table on stdout
**(a)(b)**. Phase **2a** plus pgdigest INSERT/SELECT is **(c)**: a Postgres this CLI owns (embed
schema, upgrade with the binary, upsert recs and daily digests, recompute
recs from stored days for containers and shipped 2b plugins). Other-entity digest INSERT and Path A SELECT are shipped. It is a
zero-infrastructure tool for development, testing, air-gapped operator packages
(`upload_toggle: false` + `oc cp`), and CI.

---

## Use cases

- **(a) Testing:** NISE CSVs → stdout recs, to check a new type or algorithm (no Postgres)
- **(b) Support / debug:** customer operator payload → stdout recs (no Postgres; same as (a))
- **(c) Pedestrian ROS:** daily payloads → `robne` → Postgres this CLI owns (embed migrations, upgrade when the binary is newer). Container recs (**2a**), digest INSERT ([#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463)), digest SELECT ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474)), other-entity rec upsert (**2c**, [#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)), other-entity digest INSERT ([#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481)), and other-entity Path A SELECT ([#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482)) are shipped. Namespace/node/GPU/PVC/VM/quota/cluster-quota stdout is **2b**. Snapshot files → stdout is [#478](https://github.com/pgarciaq/ros-ocp-backend/issues/478) (files-only). Business hours ([#479](https://github.com/pgarciaq/ros-ocp-backend/issues/479)) dual-writes container/namespace digest streams. Not “seed a live Helm ROS.”
- **CI / goldens:** pin `--now`, compare JSON with `robne diff` ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480))

---

## Recommend vs explain

`robne recommend` prints **what to apply** (CPU/memory requests and limits, category, idle, stale, savings). It does **not** print why. That is intentional and matches the product API: list responses stay slim; explanation factors are opt-in on detail (`?include=explanation`).

The JSON/CSV row is a portable artifact for `robne diff` and goldens. Explanation factors include trend slopes and other floats; putting them on every recommend row would churn CI whenever the *rationale* columns change even if millicores stay `58`.

To see **why** a number is that number, run `robne explain` on the **same** `--input` / `--now` / `--config` as `recommend`. `explain` re-runs the engine and prints one recommendation’s identity, recommended numbers, and snake_case explanation factors (`data_days`, percentiles, OOM bump, floors, slopes, and the matching fields for other entity types). It does not read a recommend JSON file — that file has no explanation fields.

**One entity type per run.** `--plugins` is exactly one name. Omit it for container. Two or more names is an error. YAML `plugins:` does not select the type. GPU: `--container` selects MIG; `--node` without `--container` selects timeslicing. `--schedule business_hours` is container, namespace, node, gpu, and vm ([#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)). PVC/quota/cluster-quota/snapshot error. HCP capacity explain (`--plugins hcp --scenario <name> [--observed-at <RFC3339>]`, [#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700)) also rejects `--schedule business_hours`. Product APIs keep thin detail nests ([#484](https://github.com/pgarciaq/ros-ocp-backend/issues/484)). Inapplicable flags are errors.

| `--plugins` | Required | Optional |
|---|---|---|
| `container` (default) | `--namespace` `--workload` `--container` `--term` `--engine` | `--workload-type` `--schedule` |
| `namespace` | `--namespace` `--term` `--engine` | `--schedule` |
| `node` | `--node` `--term` `--engine` | — |
| `gpu` MIG | `--namespace` `--workload` `--container` `--term` | `--gpu-model` if not unique |
| `gpu` timeslicing | `--node` `--gpu-model` `--term` | — |
| `pvc` | `--namespace` `--pvc` `--term` | — |
| `vm` | `--namespace` `--vm-name` `--term` `--engine` (`short_term` / `medium_term` / `long_term`) | — |
| `quota` | `--namespace` `--quota-name` | `--recommendation-type` if not unique |
| `cluster-quota` | `--cluster-quota-name` | `--recommendation-type` if not unique |
| `snapshot` | `--namespace` `--snapshot-name` | — |
| `hcp` ([#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700)) | `--scenario` (`request` `low_qps` `average_qps` `medium_qps` `high_qps`) | `--observed-at` (default latest) |

```bash
# 1. What to apply (list)
robne recommend --input ./ocp_ros_usage.csv --plugins container --no-user-config \
  --now 2026-08-01T02:00:00Z --format json > recs.json

# 2. Compare two runs (CI)
robne diff recs.json testdata/golden_envelope_v1.json

# 3. Why this container is 58 millicores (detail)
robne explain --input ./ocp_ros_usage.csv --no-user-config \
  --now 2026-08-01T02:00:00Z \
  --namespace app --workload api --container api --term short --engine cost

# Namespace (same --input as recommend --plugins namespace)
robne explain --input ./ocp_ros_namespace_usage.csv --plugins namespace \
  --namespace kube-system --term short --engine cost

# GPU MIG vs timeslicing (infer from flags; one type per run)
robne explain --input ./ocp_ros_usage.csv --plugins gpu \
  --namespace app --workload api --container api --term short
robne explain --input ./ocp_ros_usage.csv --plugins gpu \
  --node gpu-1 --gpu-model "NVIDIA A100-SXM4-80GB" --term short

# HCP fleet capacity (#700 — shipped)
robne explain --input ./metrics.tar.gz --plugins hcp \
  --scenario average_qps --observed-at 2026-10-25T14:00:00Z
```

Logs go to **stderr** and the payload (JSON, CSV, or table) to **stdout**, so
every `--format json` output can be redirected and parsed as one document
([#904](https://github.com/pgarciaq/ros-ocp-backend/issues/904)); pipe
`2> robne.log` when you want the logs beside it.

### HCP capacity input: identity and series

- **One cluster per input.** Every file in one directory/tarball belongs to one cluster; all capacity CSVs merge into one series.
- **Identity:** manifest `cluster_id`, else YAML `cluster_uuid`, else `"unknown"`. YAML overrides; manifest-vs-YAML disagreement is a hard error; manifest-vs-row mismatch warns on stderr (hand-copied payload tripwire).
- **Series:** files in sorted filename order, stable sort newest-first, dedup by `observed_at` keeping the last occurrence. Duplicates arise only from overlapping inputs or a recollected KMO window with changed values (KMO dedups by row string); last-wins matches backend last-write-wins. Latest = first row, independent of `--now` (age surfaces via the staleness warning).

---

## Subcommands

| Subcommand | Phase | Purpose |
|------------|-------|---------|
| `robne recommend` | 1 | Compute recommendations from input data (list: what to apply) |
| `robne validate` | 1 | Validate input format without computing |
| `robne diff` | 3 ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480)) | Compare two recommend JSON envelopes |
| `robne explain` | 3 ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480)) / 3+ ([#490](https://github.com/pgarciaq/ros-ocp-backend/issues/490)) | Why one recommendation is that number (one entity type per run; re-run; not the JSON file) |
| `robne version` | [#489](https://github.com/pgarciaq/ros-ocp-backend/issues/489) | Binary identity and JSON envelope capability table (not `--version`) |
| `robne plugins` | [#1261](https://github.com/pgarciaq/ros-ocp-backend/issues/1261) | Inspect a server binary or image's `compiled_in`/`unavailable` plugin sets (`--image` requires podman or docker; `--binary` for a host-runnable rosocp; `--expect` asserts exact equality). Bare: robne's own always-full envelope table — the CLI is registry-independent by design |

---

## Example usage

```bash
make robne   # writes bin/robne
./bin/robne version   # binary identity + plugin → envelope table (JSON version is per-run)

# Phase 1: directory of NISE or operator ROS CSVs
./bin/robne recommend --input /path/to/csvs/ --config robne.yaml --format json

# Operator package tarball (restricted network: oc cp the local package)
robne recommend --input ./metrics.tar.gz --plugins container --format table

# Namespace CSVs (NISE *ocp_ros_namespace_usage.csv or operator ros-openshift-namespace-*.csv)
robne recommend --input ./csvs/ --plugins namespace --format json
# Node / GPU from the same container ROS CSV
robne recommend --input ./csvs/ --plugins node --format json
robne recommend --input ./csvs/ --plugins gpu --format json
robne recommend --input ./ocp_storage_usage.csv --plugins pvc --format json
robne recommend --input ./ocp_ros_vm_usage.csv --plugins vm --format json
robne recommend --input ./ocp_ros_namespace_usage.csv --plugins quota --format json
robne recommend --input ./ocp_ros_cluster_quota.csv --plugins cluster-quota --format json
robne recommend --input ./ocp_snapshot_inventory.csv --plugins snapshot --format json
# Mix with containers: JSON only (CSV/table are one entity per stream)
robne recommend --input ./csvs/ --plugins container,namespace,node --format json

# Phase 3: compare two recommend JSON files (exit 1 when recs differ)
robne diff before.json after.json

# Phase 3: why one rec is that number (same --input as recommend; one entity type)
robne explain --input ./ocp_ros_usage.csv --plugins container \
  --namespace app --workload api --container api --term short --engine cost
robne explain --input ./ocp_ros_namespace_usage.csv --plugins namespace \
  --namespace kube-system --term short --engine cost

# Optional decay/staleness clock and rate card (spec §3 — --now anchors VM term windows, not container ones)
robne recommend --input ./csvs/ --now 2026-08-01T00:00:00Z \
  --rate-card card.json --format json

# Phase 2a first run (empty dedicated DB): --apply-schema bootstraps. Daily cron omits it.
# Container medium/long terms SELECT stored days. Other-entity digest INSERT
# and Path A SELECT are shipped (#481 / #482).
robne recommend --input ./csvs/ --config robne.yaml \
  --output postgres://localhost:5432/robne?sslmode=disable \
  --apply-schema
# Password: PG* env or --pg-url-file. Dedicated DB named for this CLI — not Helm. Spec §5.

# Recompute from stored digests (no CSV). --apply-schema is an error on this path.
robne recommend --input postgres://localhost:5432/robne?sslmode=disable \
  --config robne.yaml --now 2026-08-07T02:00:00Z --plugins container --format table
```

Flags stay few: `--input` (files **or** `postgres://`), `--config`, `--plugins`, `--format`, `--rate-card`, `--now`,
`--no-user-config` (same as `ROBNE_NO_USER_CONFIG=1`), `--output` /
`--pg-url-file` / `--apply-schema` (bootstrap or upgrade only; not with postgres `--input`).
`robne diff` takes two JSON paths (no `--input`). `robne explain` uses the same
`--input` as `recommend` plus **exactly one** `--plugins` name (omit for container)
and that type’s identity flags (see [Recommend vs explain](#recommend-vs-explain)).
YAML `plugins:` does not select the explain type. Inapplicable flags are errors.

---

## Configuration YAML

Engine knobs are a YAML file. **Sample:** [`cmd/robne/robne.yaml.sample`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/cmd/robne/robne.yaml.sample).

This file is **not** the Settings API and **not** `ROS_*` admin locks. `--plugins` is an
allowlist of recommenders (`container`, `namespace`, `node`, `gpu`, `pvc`, `vm`, `quota`, `cluster-quota`, `snapshot`, `hcp`), not `internal/plugins` registration.
Per-plugin term overrides (#705):

```yaml
plugin_terms:
  vm:
    - name: short_term     # the entry replaces the VM table — specify every term
      window_days: 10
      min_data_days: 5
```
Unknown keys are errors. Omitted keys use librobne compiled defaults. **Default `--plugins` is all shipped plugins** (omit the flag and YAML `plugins:`). Implicit default skips a missing dedicated CSV / empty Path A table; an explicit list errors.

Every `terms:` / `plugin_terms.container` entry must name `replica_target_utilization_pct` in **10..95**; an omitted field decodes to `0` and is a validation error naming the field and range. Non-container `plugin_terms` entries (VM, PVC, …) do not compute replicas and may omit it.

**Business hours** (`business_hours:`) is cluster-wide YAML, not a `--plugins` name and not Settings JSON nesting. Omit the key for compiled default off. When `enabled: true`, robne always keeps an unweighted `all_hours` stream and adds a second `business_hours` stream (sample `interval_start` vs the YAML window in the YAML IANA zone; `--now` does not classify hours). For OOM evidence, `all_hours` includes every sample; `business_hours` retains a container/day when any sample has positive schedule weight but only positive-weight samples contribute OOM. Zero-weight off-hours samples contribute no OOM, while positive `off_hours_weight` samples still contribute — the same rule as server BH ingestion, including CLI-persisted BH container digests. JSON `version` is **10** for container/namespace BH siblings (`business_hours_recommendations`, `business_hours_namespace_recommendations`) and **11** when node, gpu, or vm is also on ([#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)). Node/GPU/timeslicing/VM keys (`business_hours_node_recommendations`, `business_hours_gpu_recommendations`, `business_hours_gpu_timeslicing_recommendations`, `business_hours_vm_recommendations`) are **full CLI DTOs** — not the product thin nest. Arrays, never `null`; omit a key when that plugin is off; empty after weighting is still `[]` (never copy all-hours into a BH key). BH rows with sizing set `notification_codes` to **79** / **80** / **81** / **82** only ([#492](https://github.com/pgarciaq/ros-ocp-backend/issues/492)); all-hours siblings omit the key. `container_recommendations` / `namespace_recommendations` stay all_hours. `--format csv` / `table` is a hard error (one entity and one schedule stream — use JSON). Overnight (`end_time < start_time`) is allowed; the window is local wall clock in the YAML IANA zone (not elapsed duration; DST may skip or repeat an hour). Equal start/end is not. Invalid IANA timezone is an error. Overlay replaces the whole `business_hours:` key. YAML `business_hours` with explicit `--plugins node` / `gpu` / `vm` is **allowed**. Remaining entity YAML blocks (`node:`, `gpu:`, `pvc:`, `vm:`, `quota:`, `cluster-quota:`, `snapshot:`) stay errors until
that entity’s settings schema unlocks — with one deliberate exception
(#705, ADR-0346): `plugin_terms:` exposes **term windows per plugin** ahead of
the full settings schemas. Each term-bearing plugin resolves independently —
`plugin_terms.<plugin>` when configured, else its documented table (the
container family, VM and PVC tables are on
[Recommendation Engines](../architecture/recommendation-engines.md)); a present entry replaces that
plugin’s whole table (specify every term). The top-level `terms:` list stays
**container-family-scoped** — it never reaches VM or PVC. Unknown plugin keys
and the term-less plugins (quota, cluster-quota, snapshot, hcp) are errors;
`terms:` plus `plugin_terms.container` together is an ambiguity error;
validation mirrors the server’s Settings-API bounds. **Pre-release output
change** (#705’s window): VM and PVC recommendations now follow their
documented term tables — VM short widened from 1 to 7 days, PVC medium from 7
to 30 (clamped to available), and VM long-term withholds below its 15-day
minimum. `--plugins node` / `gpu` / `pvc` / `vm` / `quota` / `cluster-quota` / `snapshot` / `hcp` use compiled defaults
without unlocking those YAML blocks. Namespace has no reserved `namespace:` block — it reuses container `sizing` / `terms`. Pre-release rename (#700): the plugin spelling is `cluster-quota` (flag and YAML key); an old `cluster_quota:` YAML block now hard-errors on the unknown key — rename it. The JSON sibling key `cluster_quota_recommendations` keeps its stable snake_case spelling.

### OOM feedback environment

`robne` and the server resolve the same two environment variables through the
same `internal/config` validator:

| Variable | Default | Accepted range | Purpose |
|----------|---------|----------------|---------|
| `ROS_OOM_BASE_BUMP` | `0.15` | `(0, 1.0]` | Log-scaling factor for the post-OOM memory bump. |
| `ROS_OOM_MAX_BUMP` | `1.60` | `[1.0, 5.0]` | Maximum memory bump multiplier after OOM kills. |

They are environment settings, not `sizing:` or namespace-specific YAML keys.
The CLI loads `.env` from the current directory without overriding an existing
environment value, then validates the raw values before recommendation work. An
invalid value fails the command with the variable name and accepted range
instead of being silently replaced.

Both container and namespace paths use these values:

- Container sizing applies the logarithmic bump from the container's OOM count
  in the term window.
- Namespace sizing aggregates the **same schedule's** container OOM counts by
  namespace and UTC day, sums them once per term, and applies one logarithmic
  bump per term × cost/performance profile. `all_hours` and `business_hours`
  evidence never mix, and BH does not fall back to all-hours.

`librobne` itself is env-free: the CLI copies the resolved shared values into
every engine config it builds. Library callers must pass the values explicitly;
they are not read implicitly by `librobne`.

How files stack (replace vs merge): [Config overlay](#config-overlay-yaml-and-rate-card).

---

## `--now` (decay / staleness clock)

Container and namespace term windows end on each container's **latest digest day** — the last
N days of *that container's data* — so `--now` does not slide them. **VM term windows do slide:**
they end on the resolved engine clock, `[now-(lookback-1), now]`, so a VM whose newest digest is
older than a term's window produces no recommendation for that term instead of one built from data
that far back ([#1013](https://github.com/pgarciaq/ros-ocp-backend/issues/1013)). The processor
does the same with its run clock.

| Mechanism | Anchor |
|-----------|--------|
| **Container / namespace term windows** | Each container’s **latest digest day** — last days of *that container’s data* |
| **VM term windows** | The resolved engine clock (`--now`, YAML `now`, or max `interval_end`) |
| **Decay weighting and staleness** | The same resolved engine clock (`EngineConfig.Now`) |

Default `Now` is the last `interval_end` in the files (or `MaxAnyDigestDate` when
`--input` is Postgres; Path B after file INSERT still uses container `max(bucket_date)`). Then the clocks agree: a tarball
from last week is scored as if the cluster is still current. Pass `--now` only to **pin**
that instant (CI), to bound a Postgres SELECT window, or to ask “what would the processor say if this data arrived *today*?”
(wall-clock `--now` with old data → heavy decay and likely stale). It does **not** drop
rows from container term windows; for VM it bounds the term windows, so a `--now` far past the
data drops every VM term.

1. `--now` (RFC3339)
2. `now` in YAML
3. Max `interval_end` (else `interval_start`) in ingested rows

If no timestamp can be parsed, the CLI exits with an error. It does not silently use
`time.Now()`. Spec §3.

## Multi-payload input and HCP advisories (#721)

`--input` is **repeatable**: the first payload is the **primary** (the
recommendation cluster — for advisories, the guest whose cluster ID is the
hosted cluster's identity); additional payloads are **advisory context**
(typically the HCP management cluster's payload carrying the topology
emission with the tier label and the NodePool rows).

```bash
# Compute recommendations for the guest + the sleep advisory from the
# management cluster's topology:
robne recommend --input guest-payload/ --input mgmt-payload/ --config robne.yaml
```

The W8 non-prod sleep-candidate advisory appears in the JSON envelope as
the `hcp_advisories` sibling (matching the server's serving contract,
#717/ADR-0349): one advisory per hosted cluster, with typed per-verdict
`details` (`declared_tier`, `bh_active_peak_cpu_mc`,
`outside_bh_peak_cpu_mc`, `worker_node_count`,
`reclaim_node_hours_per_week`) plus the raw correlator `evidence` and the
ADR-0333 carry-over copy (worker capacity only — the control plane keeps
running; waking takes ~20 minutes of full reprovision).

**Semantics (ADR-0348):** the declaration (`insights.cost-management/hc-tier=non-prod`
on the HostedCluster, carried by the operator's topology emission)
classifies; the business-hours usage signature gates. A labeled cluster
with overnight workloads is **never** advised — sleeping it would break
them. The tier is read latest-wins (label changes and removal take effect
on the next collection cycle). The schedule resolves against the org-wide
or cluster-level business-hours schedule only (namespace-scoped schedules
never define a hosted cluster's hours); an org with no org/cluster
schedule gets no sleep advisories.

**Configuration** (`sleep_advisory` in the YAML):

```yaml
business_hours:
  enabled: true
  timezone: UTC
  days: [monday, tuesday, wednesday, thursday, friday]
  start_time: "09:00"
  end_time: "17:00"
sleep_advisory:
  window_days: 14              # trailing signature window
  bh_activity_floor_mc: 10     # daily per-workload BH CPU counting as active
  outside_bh_idle_floor_mc: 10 # daily per-workload CPU outside BH that breaks the signature
  platform_namespaces:         # synced cost-groups exclusions (optional;
    - "kube-%"                 #   compiled defaults always apply alongside)
    - "openshift-%"
    - "my-team-namespace"
```

**Design record:** [ADR-0350](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0350-robne-multi-payload-input.md)
(the multi-payload input contract); deferred input-model generalizations in
[#725](https://github.com/pgarciaq/ros-ocp-backend/issues/725).

### Zombie advisory (#722)

The W3 unused-hosted-cluster advisory (verdict `review_unused_hosted_cluster`,
ADR-0333) appears in the same `hcp_advisories` sibling. Two lanes evaluate
independently:

- **Standard lane**: a trailing idle window (default 14 days) where every
  covered day shows zero active non-system workloads on the **guest**
  payload, plus a provisioned control plane on the **management** payload
  (CP CPU requests above the 100mC floor in the association namespace).
- **Short lane** (#674): when the NodePool rows read all-pools-zero
  (spec=0 AND status=0) on every covered day of a short window (default
  3 days), the same dual legs evaluate over that window — the advisory
  carries `lane:short-3d` evidence.

```bash
robne recommend --input guest-payload/ --input mgmt-payload/ --format json
```

The management payload must carry container CSVs in the association
namespace (the topology's `hcpNamespace`) — the still-on leg reads the
context payload's digests. Days without digests read unknown, never
idle-by-absence; a fresh (72h) complete association snapshot is required.
Missing CP proof fires `medium`; present-but-zero CP is silence.

**Activity measure (#746/#747)**: the idle leg reads the daily
**p95** per workload, summed over BOTH digest streams when the
business-hours stream is present (robne's `business_hours` config
matching the org schedule). Partial-day activity — daytime active,
night idle — reads p95 at the active-window level, so a used cluster
is never a zombie, with or without a BH stream; the floor means "any
~5% of the day above it counts as activity."

**Copy constraint (ADR-0333, applies to any human-readable rendering):**
scaling to zero saves **worker cost only — the control plane keeps
running**. `pausedUntil` is **never** a savings mechanism; delete is the
real save. The JSON advisory carries evidence facts only, matching the
server's rows byte-for-byte.

```yaml
zombie_advisory:
  window_days: 14            # trailing idle window (1-90)
  idle_floor_mc: 10          # daily per-workload CPU counting as active
  short_window_days: 3       # pool-zero fast-lane window
  short_required_days: 3     # covered pool days required
  platform_namespaces:       # synced cost-groups exclusions (optional;
    - "kube-%"               #   compiled defaults always apply alongside)
    - "openshift-%"
```

### Headroom advisory (#723)

The W2 headroom advisory (verdict `do_not_add_workers_first`) fires only
on high-confidence triple evidence — **H && C && !N, all three legs
known**; every other combination is silence:

- **H** — hosted API latency: the max verb-group p99 over the trailing
  window vs `max(p99_threshold_s, baseline_multiple × the 7-day median
  of daily p99s)`, from the SLO CSVs identity-joined to the primary
  cluster (`hc_cluster_id`).
- **C** — control-plane stress: the trailing-day usage/requests ratio
  over the association namespaces from the management payload's digests
  vs `cp_cpu_pct`.
- **!N** — worker calm: the node recommendations robne itself computes
  carry no overcommitted (12) or scheduling-limited (74) codes.
- **Window proof** — the association snapshot must be observed no
  earlier than the window start (minus a 5-minute skew) with one
  incarnation; a recreated hosted cluster fails the proof.

```yaml
headroom_advisory:
  p99_threshold_s: 0.30    # absolute H threshold (seconds)
  baseline_multiple: 3     # multiple of the 7-day baseline median
  window_hours: 1          # trailing fire window
  cp_cpu_pct: 80           # C-leg usage/requests threshold
```

The SLO CSVs (`ros-openshift-slo-YYYYMM.csv`) may ride either payload —
rows naming other clusters are invisible by design (the identity join).

### API-tax advisory (#724)

The W5 noisy-webhook advisory (verdict `tune_noisy_webhook`) is
**cluster-scoped**: a management-plane webhook serves N hosted clusters,
so the advisory carries an empty `hosted_cluster_id` — naming one would
be misattribution. It fires for the hottest webhook on the primary
payload's api-tax CSVs (`ros-openshift-apitax-YYYYMM.csv`) when either:

- the per-webhook p99 is **>= 2.0 s** (admission webhook p99s live in
  milliseconds; 2 s is unambiguous pain), or
- the rejected rate is **>= 5%** (a material rejection share).

The p99 comes from the same histogram math as the headroom H leg, with
per-source coherence: a webhook's snapshots from different Prometheus
jobs never mix into one histogram. Counter resets resolve to the
post-reset value. The thresholds are consts, not knobs (precision-first:
advisories must be rare and credible); the fire window shares
`headroom_advisory.window_hours`.

## Manpages and offline docs (#703)

`make man` regenerates roff manpages (`docs/man/man1/robne.1` plus one page
per subcommand) and a markdown tree (`docs/man/markdown/`) from the live
command tree, so the pages cannot drift from `--help`. The output is
committed to the repository and CI fails when it no longer matches the tree
(`make man-check`). Preview without installing: `man -M docs/man robne`
(works on Linux and macOS; on macOS, permanent install is a copy into
`/opt/homebrew/share/man/man1` or any `MANPATH` directory). Windows has no
`man` command — read `docs/man/markdown/` or `--help`.

**Full command reference, no checkout needed:** the markdown tree is
[browsable on GitHub](https://github.com/pgarciaq/ros-ocp-backend/tree/{{ git_branch }}/docs/man/markdown) —
[`robne.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/man/markdown/robne.md)
plus one page per subcommand (`robne_recommend.md`, `robne_explain.md`, …),
each with the complete flag tables and examples rendered from the same
command tree the CI drift check guards.

## Shell completion

Cobra adds a `completion` subcommand by default:

```bash
./bin/robne completion bash   # also: zsh, fish, powershell
```

It prints a script to stdout. Source it or install it in the usual completion directory.

---

## Input formats

| Format | Source | Phase |
|--------|--------|-------|
| Directory or `.csv` | NISE `--write-monthly --ros-ocp-info`, or unpacked operator CSVs | 1 |
| `.tar.gz` | Operator local package (`upload_toggle: false`) or a NISE tarball | 1 |
| Directory of `.tar.gz` / `.tgz` | One payload per month or per cluster, merged as one input ([#974](https://github.com/pgarciaq/ros-ocp-backend/issues/974)) | 1 |
| PostgreSQL digest tables | This CLI’s `daily_container_digests` (`--input postgres://`) | **2d** ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474)) **shipped** |
| Prometheus JSON | Export from PromQL | Later (not 2a) |

A directory may hold several payloads: their members merge exactly like members
of one payload, so per-month tarballs of the same cluster load as one input
while distinct clusters still trip the single-cluster guard. A directory
holding a payload **and** its extracted CSVs is rejected
([#974](https://github.com/pgarciaq/ros-ocp-backend/issues/974)) — loading both
would count every row twice, and the CLI cannot tell which form is current. The
error names both sets. Cost-only CSVs (`cm-openshift-*`, `ocp_pod_usage`) beside
payloads stay harmless: they never load ROS rows, so they are skipped as usual.

One `--input` path. Detect by filename (`DetermineCSVType`: `ocp_ros_usage` and
`ros-openshift-container-` for containers; `ocp_ros_namespace` and
`ros-openshift-namespace-` for namespace — classified **before** `ocp_ros_usage`)
**and** header names. Default `--plugins` (all shipped) **skips** a plugin whose dedicated CSV is missing.
An **explicit** `--plugins` / YAML `plugins:` **errors** when that plugin’s input is missing. Cluster-quota files (`ocp_ros_cluster_quota` / `ros-openshift-cluster-quota-`,
classified **before** namespace) need the `cluster-quota` plugin. Snapshot files (`ocp_snapshot_inventory` / `ros-openshift-snapshot-*` / `cm-openshift-snapshot-inventory`,
classified **before** blanket `cm-openshift-*`) need the `snapshot` plugin.

A classified **primary** ROS file (container, namespace, storage, VM usage, cluster-quota, snapshot) that is **present** but missing required columns is an error for both a directory and a `.tar.gz` ([#506](https://github.com/pgarciaq/ros-ocp-backend/issues/506)). Cost-only / unknown names in a mixed input are skipped. Malformed VM-PVC / VM-GPU companions still degrade. Missing file ≠ broken headers.

**Cost-only files** (`cm-openshift-pod-usage`, NISE without `--ros-ocp-info`) are
rejected with an error that names the missing ROS columns.

Bad numeric or timestamp rows are skipped (`skipped N unparseable rows` on stderr).
The command continues if any rows remain. If every data row in a ROS file is
unparseable, that is an error.

When a directory yields no ROS input, the error names what it considered and
could not use — a skipped companion CSV with its reason, a subdirectory (the
loader is one level deep; pass it directly), or a payload with no ROS CSV
inside — so “no ROS … CSV found” is never the whole story
([#974](https://github.com/pgarciaq/ros-ocp-backend/issues/974)).

**NISE vs operator headers** can diverge by **order** (parser is name-based; missing optional names zero-fill). Operator `csvHeader()` is the contract. NISE `OCP_ROS_USAGE_COLUMN` now includes the six names from [#465](https://github.com/pgarciaq/ros-ocp-backend/issues/465) (`node_allocatable_*`, `instance_type`, `cpu_throttle_container_min`, `gpu_uuid`). NISE still emits one row per container (`gpu_uuid` = first GPU). Details: spec §4.

**One cluster per `--input`.** NISE `nise report ocp --ocp-cluster-id` is one cluster
per invocation (YAML `generators:` are workloads on that cluster, not extra clusters).
Neither NISE `OCP_ROS_USAGE_COLUMN` nor the operator ROS container header currently
includes `cluster_id`; YAML `cluster_uuid` applies to the whole input. Do not dump two
NISE runs into one directory — the CLI cannot tell them apart. If rows ever contain
more than one `cluster_id`, Phase 1 errors.

**Tarball `./` prefix:** `tar czf archive.tar.gz .` stores `./ocp_ros_usage.csv`.
The CLI strips `./` before matching. The koku listener still does exact-string
match — tracker [#466](https://github.com/pgarciaq/ros-ocp-backend/issues/466);
keep `--transform='s|^\./||'` until koku ships. Spec §8.

---

## Output formats

| Format | Target | Phase |
|--------|--------|-------|
| JSON | stdout, versioned envelope | 1 |
| CSV | stdout, spreadsheet (same snake_case row keys as JSON) | 1 |
| Table | stdout, terminal | 1 |
| PostgreSQL | Product `recommendation_sets` (native denormalized keys; no `workloads` INSERT) plus other-entity rec tables and daily digest tables | **2a** ([#471](https://github.com/pgarciaq/ros-ocp-backend/issues/471)) + **2c** ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)) + [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463) / [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) |
| SQLite | — | **Not 2a.** Spec §5 (JSON is the local artifact; PG is product upsert). |

**JSON contract ([#470](https://github.com/pgarciaq/ros-ocp-backend/issues/470)):** an object, not a bare array:

```json
{
  "version": 1,
  "cluster_id": "cluster-a",
  "now": "2026-08-01T02:00:00Z",
  "skipped_rows": 0,
  "container_recommendations": [ { "namespace": "app", "term": "short", "engine": "cost", "rec_cpu_request_mc": 58, "estimated_savings_cents": null } ]
}
```

Row keys match the CSV header. Missing savings are JSON `null` (not omitted). Pin `--now` in CI. Phase 3 `robne diff` diffs this envelope. Spec §5.

That `"version"` integer is **this run** (max plugin sibling; 10 when business hours is on; 11 when node, gpu, or vm is also on; 12 when hcp is on; 13 when `hcp_advisories` are emitted), not which `robne` you installed. `robne version` ([#489](https://github.com/pgarciaq/ros-ocp-backend/issues/489)) prints binary identity (`make robne` injects `git describe`; `go build` stays `devel`) and the plugin → envelope bump table. `business_hours` in that table is the YAML bump, not a `--plugins` name. There is no `--version` flag.

When `--plugins` includes `namespace`, `version` is at least **2** and the envelope adds sibling
`namespace_recommendations` (always an array, never `null`). `--plugins node` is version **3**
(`node_recommendations`); `--plugins gpu` is version **4** (`gpu_recommendations` and
`gpu_timeslicing_recommendations`); `--plugins pvc` is version **5**
(`pvc_recommendations`); `--plugins vm` is version **6** (`vm_recommendations`;
timeslicing is a column on the VM row); `--plugins quota` is version **7**
(`quota_recommendations`; same namespace ROS CSV; empty array when no `quota_name`); `--plugins cluster-quota` is version **8**
(`cluster_quota_recommendations`; dedicated CRQ CSV; empty `namespaces` sums all in-memory namespace quota recs; memory is **bytes**); `--plugins snapshot` is version **9**
(`snapshot_recommendations`; inventory CSV; empty `notification_codes` is `[]`; files-only). `--plugins hcp` is version **12** (`hcp_recommendations`; capacity CSV; full observation series newest-first; the ladder assigns capacity after business hours, so BH+hcp emits v12 carrying both siblings); 13 when `hcp_advisories` are emitted. When YAML `business_hours.enabled` is true, `version` is **10** when business hours is on, or 11 when node, gpu, or vm is also on, and the envelope adds `business_hours_recommendations` and `business_hours_namespace_recommendations` (always arrays). `container_recommendations` stays container-only all_hours. CSV/table cannot mix
plugins **or** schedule streams — use JSON. Spec §5 / §7 / [ADR-0336](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0336-robne-json-entity-sibling-arrays.md).
`--output postgres://` upserts recs for shipped 2b plugins ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)) and INSERTs other-entity daily digests ([#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481)) — not snapshot. It also persists the tarball manifest's cluster-topology classification on the `clusters` row (`dedicated`/`hosted`/`management`, `unknown` when the input carries no manifest) ([#407](https://github.com/pgarciaq/ros-ocp-backend/issues/407)). With business hours on, it dual-writes container and namespace `business_hours` digest rows; namespace recs stay all-hours like container ([#516](https://github.com/pgarciaq/ros-ocp-backend/issues/516)). `--input postgres://`
SELECTs stored days for listed plugins ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474) containers, [#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482) other entities) and recomputes recs; empty own-table SELECT is an error when the plugin is **explicit**; implicit default skips. Explicit `--plugins snapshot` with Path A is a hard error. Path A plus `business_hours.enabled` and no `business_hours` digest rows (after dropping empty plugins) is a hard error — no fallback to all_hours.

```bash
jq '.container_recommendations[] | select(.term=="short" and .engine=="cost") | .rec_cpu_request_mc'
```

Phase **2a** PostgreSQL is use case **(c)**: this binary **embeds** product `migrations/`.
`--apply-schema` on bootstrap or upgrade (never `Down()`). Daily upsert at head
needs no extra flag. Ensures `rh_accounts` / `clusters` with `source_id=robne`;
**refuses** if any cluster has another `source_id` (Helm/Sources). Dedicated
database. No CLI UI — inspect with `psql`. Spec §5.

Digest **INSERT** (pgdigest, [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463)
containers + [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) other entities)
and digest **SELECT** ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474) containers +
[#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482) other entities)
**shipped:** `--output` upserts `all_hours` container digests and
other-entity daily rows, SELECTs `[end − MaxWindowDays, end]`
for listed plugins, then upserts recs. A PVC day is **replaced** on a second
write, exactly as ingest does after
[#1166](https://github.com/pgarciaq/ros-ocp-backend/issues/1166): `sample_count`,
the mean and the extrema become the later delivery's, never a sum of both.
Quota digest upserts still merge like ingest
(`GREATEST`/`LEAST`, [#505](https://github.com/pgarciaq/ros-ocp-backend/issues/505));
YAML `org_id` must match existing PVC rows for that `cluster_uuid`
([#508](https://github.com/pgarciaq/ros-ocp-backend/issues/508)); a mismatched
tenant still merges into the original row. Container, namespace usage, node,
GPU, and VM stay last-write-wins. `--input postgres://` recomputes from
stored days (`validate` stays files-only; `--apply-schema` is an
error on that path). Nested quota/CRQ reconstruct supporting days from the
CLI-owned DB even when those plugins are off. Daily operator payloads are ~one
day of CSV; stored digests keep medium/long history.

---

## Rate card (dollars)

Savings need a JSON rate card. **Sample:** [`cmd/robne/rate-card.json.sample`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/cmd/robne/rate-card.json.sample).
Omit every file for sizing-only output. Money stays JSON (not `~/.rate-card.yaml`).

How files stack (merge by cluster id): [Config overlay](#config-overlay-yaml-and-rate-card).

**Rates are per cluster, per CPU architecture, and per GPU model.**
`by_architecture` **replaces** `default_dollars_per_core_hour` for that arch — it is
**not** added to the default. Same for `gpu.by_model` vs `default_dollars_per_gpu_month`.
Lookup per row: instance type → architecture → default. Missing cluster → error.

| Deposit | JSON location |
|---------|----------------|
| $/core-hour (CPU) | `clusters.<uuid>.cpu.default_dollars_per_core_hour`; exceptions in `by_architecture` |
| $/GiB-hour (RAM) | `clusters.<uuid>.memory.default_dollars_per_gib_hour` |
| GPU | `clusters.<uuid>.gpu.by_model`; monthly default only as unknown-model fallback |
| $/GiB-month storage | `clusters.<uuid>.storage.default_dollars_per_gib_month` |

A flat top-level `cpu_dollars_per_core_hour` is rejected. The CLI converts to integer
micro-cents (`$1` = `100_000_000`) at the boundary. No Masu HTTP. Full schema: spec §6.

`librobne` `RateCard` is still a single scalar today; the CLI catalog **resolves per row**.
**`by_architecture` stays.** Do not remove it. ROS container CSV has no `node_architecture`
column yet, so the lookup falls through to `default_*` until operator/NISE emit the
column. Mixed POWER/ARM today: two cluster keys. When the column exists, one cluster + `by_architecture` works.

**GPU rates** on the container plugin path are stored on the resolved card but
`ApplySavingsEstimates` for containers does not use GPU. That is correct for Phase 1
(container CPU/RAM only). Do not imply container savings include GPU. Keep resolving
GPU onto the card for Phase **2b** GPU plugins.

Backend GPU savings also uses one `gpu_cost_per_month` — do not copy that into the CLI.

---

## Config overlay (YAML and rate card)

Robne reads **at most one user file** plus **at most one project/flag file** per kind.
It does **not** stack `$XDG…`, `~/.config/…`, and `~/.*` as three overlays.

### Shared search

**User file** — first existing wins:

| Kind | 1 (if `XDG_CONFIG_HOME` is an absolute path) | 2 | 3 |
|------|------------------------------|---|---|
| Engine YAML | `$XDG_CONFIG_HOME/robne/robne.yaml` | `~/.config/robne/robne.yaml` | `~/.robne.yaml` |
| Rate card | `$XDG_CONFIG_HOME/robne/rate-card.json` | `~/.config/robne/rate-card.json` | `~/.rate-card.json` |

A relative `XDG_CONFIG_HOME` is ignored with a warning (the XDG spec requires an absolute path), so the resolved config never depends on the working directory.

**Then overlay** (skipped when the matching flag is passed, so CI does not pick up a laptop cwd file):

| Kind | Cwd file | Flag that skips cwd |
|------|----------|---------------------|
| Engine YAML | `./robne.yaml` | `--config PATH` |
| Rate card | `./rate-card.json` | `--rate-card PATH` |

`ROBNE_NO_USER_CONFIG=1` skips the user YAML **and** the user rate card. It does **not** skip cwd files or `--config` / `--rate-card`.

`--config` / `--rate-card` still overlay the user file unless that env is set.

After YAML files load, `--plugins` and `--now` override `plugins` and `now`.

### Replace vs merge (they differ)

| | `robne.yaml` | `rate-card.json` |
|--|--------------|------------------|
| **Merge unit** | Top-level key (`sizing`, `idle`, `terms`, …) | Cluster id under `clusters` |
| Inside that unit | Later value **replaces the whole key**. No deep-merge of `sizing:` — except `idle:`, which merges per field | Later **cluster object replaces that cluster**. No deep-merge of `cpu.by_architecture` |
| Keys only in the earlier file | Kept, if the later file omitted that top-level key | Other cluster ids **remain** |

**YAML — whole `sizing:` replaced:**

User `~/.config/robne/robne.yaml`:

```yaml
sizing:
  # full block from cmd/robne/robne.yaml.sample (cpu_cost_percentile: 0.60, min_margin: 1.15, …)
idle:
  enabled: true
```

Project `./robne.yaml`:

```yaml
plugins:
  - container
sizing:
  cpu_cost_percentile: 0.80
  cpu_perf_percentile: 0.98
  mem_cost_percentile: 0.95
  mem_perf_percentile: 1.0
  min_margin: 1.15
  max_margin: 1.50
  limit_multiplier: 1.05
  cpu_floor_mc: 25
  mem_floor_kib: 4096
  idle_cpu_threshold_mc: 10
  idle_mem_threshold_kib: 10240
  mem_trend_slope_threshold: 100.0
  low_confidence_threshold: 0.5
  sparse_data_threshold: 2
```

Effective: `plugins` = `[container]`; `idle.enabled` still `true`; `sizing` is **exactly**
the project block. User `min_margin` is **gone** unless you repeat it.

!!! warning "Incomplete `sizing:` block"
    Because replace is whole-key, a project file that lists only one percentile is an
    **error** (it would otherwise zero `min_margin`, floors, and the rest). Copy the
    sample’s full `sizing:` block, or omit the `sizing:` key entirely to keep compiled
    defaults. Do not rely on a partial overlay.

!!! note "`idle:` merges field by field"
    `idle:` is the exception to whole-key replacement. A file that sets only
    `exclude_namespaces` keeps the compiled `enabled`, thresholds, `burst_ratio`,
    `min_observation_days` and `exclude_workload_types`; a field you do write
    replaces that field. An explicit empty list (`exclude_namespaces: []`) clears
    the default list. The sample’s `sizing:` rule does not apply here — omitting
    `idle:` still keeps the compiled block.

**Rate card — merge by cluster id, replace whole cluster:**

User card has `cluster-power-prod` and `cluster-arm-gpu`. Project `./rate-card.json`
has only `cluster-power-prod`. Effective: `cluster-arm-gpu` still from the user file;
`cluster-power-prod` is **exactly** the project object (nested `by_architecture` from
the user file for that cluster is **gone**).

**Inside one cluster, `by_architecture` is a lookup**, not an add-on: an `arm64` row
with default `0.031` and `by_architecture.arm64: 0.022` uses **0.022**, not `0.053`.
Spec §§2 and 6.

**CI:** commit `./robne.yaml` / `./rate-card.json` in the repo, or pass `--config` /
`--rate-card`. Do not rely on a developer’s home files.

---

## Architecture

```
Input Sources              CLI                          Output Targets
┌──────────────┐     ┌─────────────┐              ┌──────────────┐
│ NISE CSVs    │────▶│             │──────────────▶│ JSON / CSV   │  Phase 1 stdout
│ Operator tgz │────▶│  robne CLI  │──────────────▶│ Table (tty)  │
│ PostgreSQL   │────▶│  (librobne) │──────────────▶│ PostgreSQL   │  2a upsert / 2d read
└──────────────┘     └─────────────┘              └──────────────┘
```

---

## Entity type coverage

All types supported by librobne, enabled via `--plugins` / YAML `plugins`:

- Container (**Phase 1**)
- Namespace (**Phase 2b** slice of [#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472) — files → stdout shipped; PG rec upsert **2c** [#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473) shipped; digest INSERT [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) shipped)
- Node, GPU (MIG + time-slicing) (**Phase 2b** — stdout shipped from container ROS; **2c** rec upsert shipped; digest INSERT [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) shipped)
- PVC (**Phase 2b** — storage CSV stdout shipped; **2c** rec upsert shipped; digest INSERT [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) shipped)
- VM (**Phase 2b** — VM usage CSV stdout shipped; optional pvc/gpu companions degrade; **2c** rec upsert shipped; digest INSERT [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) shipped)
- namespace quota (**Phase 2b** — stdout shipped from namespace ROS optional quota columns; **2c** rec upsert shipped; digest INSERT [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) shipped)
- cluster quota (**Phase 2b** — CRQ CSV stdout shipped; empty `namespaces` sums all in-memory namespace quota recs; **2c** rec upsert shipped; digest INSERT [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481) shipped)
- snapshot ([#478](https://github.com/pgarciaq/ros-ocp-backend/issues/478) — inventory CSV stdout shipped; files-only, not 2b, not Path A)
- HCP fleet-capacity ([#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700) — capacity CSV stdout shipped; management-cluster payloads only; envelope 12 `hcp_recommendations` sibling with the full observation series; files-only, no Path A; validate/diff/explain selectors)

Node/GPU still need **container ROS CSV**. PVC needs a **storage** CSV (`ocp_storage_usage` / `ros-openshift-storage`).
VM needs a **usage** CSV (`ocp_ros_vm_usage` / `ros-openshift-vm-usage`).
Quota needs a **namespace ROS CSV** (`ocp_ros_namespace_usage` / `ros-openshift-namespace`).
Cluster quota needs a **CRQ CSV** (`ocp_ros_cluster_quota` / `ros-openshift-cluster-quota`).
Snapshot needs an **inventory CSV** (`ocp_snapshot_inventory` / `ros-openshift-snapshot`).

---

## Phasing

| Phase | Scope |
|-------|-------|
| **Phase 1** | Container from NISE **or** operator tarball/dir → JSON/CSV/table. YAML, `--plugins`, `--now`, `--rate-card`, `validate`. `librobne/csv` lands here. **Shipped.** |
| **Phase 2a** | Use case (c): embed migrations, `migrate.Up()`, ensure cluster, container upsert ([#471](https://github.com/pgarciaq/ros-ocp-backend/issues/471)). **Shipped.** |
| **pgdigest** | Container digest INSERT into this CLI’s DB ([#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463)). **Shipped.** |
| **Phase 2b** | Other entity CSVs → stdout envelopes ([#472](https://github.com/pgarciaq/ros-ocp-backend/issues/472)). **Namespace + node/GPU + PVC + VM + quota + cluster-quota stdout shipped.** Remaining 2b under #472 is none. Snapshot is [#478](https://github.com/pgarciaq/ros-ocp-backend/issues/478) (**shipped**). |
| **Phase 2c** | Other entity rec upsert ([#473](https://github.com/pgarciaq/ros-ocp-backend/issues/473)). **Shipped.** Not digests. |
| **Phase 2d** | Recompute from **this CLI’s** container digest tables ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474)). **Shipped (container-only).** |
| **Other-entity digest INSERT** | [#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481). **Shipped.** [#505](https://github.com/pgarciaq/ros-ocp-backend/issues/505): quota merges like ingest; [#1166](https://github.com/pgarciaq/ros-ocp-backend/issues/1166): PVC **replaces** the day like ingest; other entities LWW. [#508](https://github.com/pgarciaq/ros-ocp-backend/issues/508): YAML `org_id` must match existing PVC rows for that cluster. Persist built days. |
| **Other-entity digest SELECT** | Path A for 2b plugins ([#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482)). **Shipped.** Nested chain from stored days; empty own-table SELECT is an error when explicit; implicit default skips. Snapshot has no Path A. |
| **Snapshot stdout** | Inventory CSV → stdout ([#478](https://github.com/pgarciaq/ros-ocp-backend/issues/478)). **Shipped.** JSON v9. Files-only. Default `--plugins` is all shipped plugins. |
| **Business hours** | YAML `business_hours:` dual digest streams ([#479](https://github.com/pgarciaq/ros-ocp-backend/issues/479)). **Shipped** (container + namespace JSON v10). CLI JSON node/GPU/timeslicing/VM siblings ([#487](https://github.com/pgarciaq/ros-ocp-backend/issues/487)) **shipped** (full DTOs, envelope **11**). BH sibling codes 79–82 ([#492](https://github.com/pgarciaq/ros-ocp-backend/issues/492)) **shipped**. csv/table hard error. Product APIs stay thin detail nests ([#484](https://github.com/pgarciaq/ros-ocp-backend/issues/484)/[#485](https://github.com/pgarciaq/ros-ocp-backend/issues/485)/[#491](https://github.com/pgarciaq/ros-ocp-backend/issues/491)/[#486](https://github.com/pgarciaq/ros-ocp-backend/issues/486)). |
| **Phase 3** | Diff, container explain, CI helpers ([#480](https://github.com/pgarciaq/ros-ocp-backend/issues/480)). **Shipped.** |
| **explain other entities** | Extend `robne explain` ([#490](https://github.com/pgarciaq/ros-ocp-backend/issues/490)). **Shipped.** One entity type per run. |
| **binary identity** | `robne version` ([#489](https://github.com/pgarciaq/ros-ocp-backend/issues/489)). **Shipped.** Per-run JSON `version` unchanged. |
| **HCP fleet-capacity** | Capacity CSV → `hcp_recommendations` sibling, validate/diff/explain, shared parser with backend ingestion ([#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700)). **Shipped.** Envelope 12; two pre-release renames: plugin spelling `cluster_quota`→`cluster-quota` (rename the key in your robne.yaml) and JSON root `recommendations`→`container_recommendations`. |

---

## Relationship to other planned features

- **Depends on** librobne (ADR-0303, issue #94 — extract complete)
- **Standalone binary**, not a subcommand of ros-ocp-backend (ADR-0305)
- **CSV helpers:** [#463](https://github.com/pgarciaq/ros-ocp-backend/issues/463) csv half rode with Phase 1; **pgdigest** INSERT **shipped (containers)**; recommend-path SELECT **shipped (containers)** ([#474](https://github.com/pgarciaq/ros-ocp-backend/issues/474)); other-entity digest INSERT **shipped** ([#481](https://github.com/pgarciaq/ros-ocp-backend/issues/481)); other-entity Path A SELECT **shipped** ([#482](https://github.com/pgarciaq/ros-ocp-backend/issues/482)). Operator must never import those packages or rec-persist SQL.
- **Complements [Local Mode](../planned-features/local-mode.md)** — CLI = offline/batch; operator = real-time on-cluster
- **Complements ros-ocp-backend** — CLI = no infrastructure; backend = full pipeline

---

## Prerequisites

- librobne library extraction (issue #94) — done
- Greenlight of [`docs/plans/robne-cli-spec.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/plans/robne-cli-spec.md) — **done** (2026-08-16)

---

## Limitations

- No real-time collection — static snapshots only
- No API server — use ros-ocp-backend or robne-operator for API access
- No Masu, Kafka, Settings API, admin locks, or FX caches
- No cost/savings without a rate card
- No tag enrichment or cloud tag correlation (central-only)
- Remaining entity YAML blocks (`node:`, `gpu:`, `pvc:`, `vm:`, `quota:`, `cluster-quota:`, `snapshot:`) stay reserved
- CLI BH siblings for node/GPU/timeslicing/VM are full DTOs (envelope 11); product APIs stay thin detail nests ([#484](https://github.com/pgarciaq/ros-ocp-backend/issues/484)/[#486](https://github.com/pgarciaq/ros-ocp-backend/issues/486)). PVC/quota/snapshot have no BH.
- NISE still emits one ROS container row per container; N GPU-identity rows are [#502](https://github.com/pgarciaq/ros-ocp-backend/issues/502)
