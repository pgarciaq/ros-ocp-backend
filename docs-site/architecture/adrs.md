# Architecture Decision Records

> **Last verified:** 2026-12-17

Architecture Decision Records (ADRs) document significant design choices in
ros-ocp-backend: the problem context, the decision made, and its consequences.
They preserve the reasoning behind the native recommendation engine, plugin
architecture, ingestion pipeline, API contracts, and operational policies so
future contributors can understand *why* the system works the way it does.

The project maintains **<!-- docsgen:begin adr-count -->352<!-- docsgen:end adr-count --> ADRs** in the repository under `docs/adr/`. Each
record follows [Michael Nygard's ADR template](https://cognitect.com/blog/2011/11/15/documenting-architecture-decisions).
Numbers are never reused: nine numbers in the range are retired rather than
missing (see the index note), and the absorbing record names the former number.

## Full ADR index

Browse the complete, searchable index (all numbers, titles, domains, phases, and
statuses) in the repository:

**[docs/adr/README.md](https://github.com/pgarciaq/ros-ocp-backend/tree/{{ git_branch }}/docs/adr)**

Individual ADRs are linked from that index, for example:

`https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0001-native-engine-over-kruize.md`

!!! tip "Contributing"
    When you change architectural code paths, check whether an existing ADR
    needs a status update or a new ADR should be created. CI runs an advisory
    reminder when files listed in
    [`.github/architectural-paths.txt`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/.github/architectural-paths.txt)
    are modified.

## Highlighted ADRs

These records are especially useful when onboarding or tracing cross-cutting
behavior. Each link opens the full ADR on GitHub.

| ADR | Title | Why it matters |
|-----|-------|----------------|
| [0001](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0001-native-engine-over-kruize.md) | Use native Go engine over Kruize | Foundational shift to in-process Go recommendations |
| [0003](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0003-read-once-compute-n-terms.md) | Read once, compute N terms | Core performance model for percentile-based sizing |
| [0045](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0045-daily-digest-tables-not-raw-metrics.md) | Daily digest tables, not raw metrics | PostgreSQL data model for recommendation inputs |
| [0066](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0066-keyset-after-cursor-pagination.md) | Keyset (after cursor) pagination | List API pagination contract used across resource types |
| [0088](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0088-kafka-s3-pipeline-both-modes.md) | Kafka + S3 pipeline for on-prem and SaaS | Ingestion architecture shared by deployment modes |
| [0093](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0093-chunked-pgx-batches-500.md) | Chunked pgx batches (max 500) | Memory-bounded batch flushing for ingest pipelines |
| [0099](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0099-compile-time-in-process-plugins.md) | Compile-time in-process plugins | Plugin system: no gRPC/Wasm dynamic loading |
| [0128](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0128-unify-gorm-pgxpool-stdlib.md) | Unify GORM and pgxpool via stdlib | Single connection pool eliminates exhaustion bugs |
| [0299](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0299-adopt-pgxpool-for-high-throughput-ingest.md) | Adopt pgxpool for high-throughput ingest | Why pgx was introduced; GORM vs pgx comparison; full-replacement analysis |
| [0103](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0103-phased-execution-produce-enrich-optimize.md) | Phased execution (Produce/Enrich/Optimize) | How recommendation plugins run in priority order |
| [0138](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0138-mkdocs-public-site-separate.md) | MkDocs public site separate from internal docs | Why this developer site exists alongside `docs/` |
| [0163](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0163-deprecate-kruize-plugin.md) | Deprecate and remove the Kruize plugin | Kruize removal and native-only production path |
| [0259](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0259-synchronous-ingest-time-engine-replaces-kruize-experiment-lifecycle.md) | Synchronous ingest-time engine | Replaces Kruize experiment lifecycle with ingest-time compute |
| [0262](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0262-shadow-mode-native-engine-explicitly-rejected.md) | Shadow-mode native engine rejected | Explicit rejection of dual-run validation approach |
| [0287](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0287-operator-14-day-prometheus-lookback-integration-boundary.md) | Operator 14-day Prometheus lookback | Integration boundary with koku-metrics-operator |
| [0288](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0288-decay-weight-lookup-tables.md) | Precomputed decay weight lookup tables | Eliminates per-row `math.Exp` in digest hot path |
| [0289](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0289-defer-org-metadata-refresh-end-of-reconcile.md) | Defer org metadata refresh to end of reconcile | Cuts redundant full-org scans during streaming ingest (M1) |
| [0290](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0290-max-daily-p95-for-idle-classification.md) | Max-of-daily-P95 for idle classification | O(N) idle check; conservative vs exact window P95 (Q4) |
| [0291](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0291-integer-micro-cents-savings-computation.md) | Integer micro-cents savings computation | Unified fixed-point savings math; eliminates float64 hot path (P1-1) |
| [0292](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0292-digest-based-plot-percentile-bands.md) | Digest-based percentile-band plots | Replaces query-time sample boxplots; separate `ROS_SAMPLE_RETENTION_DAYS` (E-2) |
| [0293](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0293-engine-only-notification-deduplication.md) | Engine-only notification emission | Detail: per-engine maps only; list: `notification_codes` array (A-2) |
| [0294](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0294-slim-list-contract.md) | Slim list contract | List DTOs omit plots; default `short_term` cost; skip enrichment at `limit=1` (S4, H-4) |
| [0295](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0295-integer-first-architecture.md) | Integer-first arithmetic | `int64` everywhere (cents, millicores, basis points, micro-cents); `float64` only at boundaries; umbrella for ADRs 0047/0064/0098/0280/0288/0291 |
| [0303](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0303-library-extraction-librobne.md) | Library extraction (librobne) | Nested in-process engine module; container-first P4; P4+ entity compute in `librobne/`; zero convert loops. How-to: [Integrating librobne](librobne.md). HTML API: [pkg/](https://pgarciaq.github.io/ros-ocp-backend/pkg/) |
| [0325](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0325-stdlib-csv-streaming-over-dataframe-library.md) | stdlib CSV streaming over DataFrame library | Why the native engine uses `encoding/csv` with `ReuseRecord=true` instead of go-gota's DataFrame or `ScanCSV` |
| [0298](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0298-composite-key-sweep-stale-detection.md) | Composite-key sweep for stale detection | Post-reconcile sweep marks rows stale when composite key changes; complements cluster-level staleness (ADR-0224) |
| [0318](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0318-horizontal-scaling-kafka-consumer-groups.md) | Horizontal scaling via Kafka consumer groups | Partition affinity + idempotent DB ops enable coordination-free scaling |
| [0319](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0319-postgresql-only-validated-100k.md) | PostgreSQL-only architecture validated at 100K | PostgreSQL handles 100K containers at 3.5 GB without Redis/Timescale/Trino |
| [0320](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0320-db-pool-arithmetic-primary-scaling-constraint.md) | DB pool arithmetic as primary scaling constraint | `ManifestDownloadWorkers x KafkaWorkers <= DBMaxConns - 2` invariant |
| [0321](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0321-raise-default-dbmaxconns-5-to-10.md) | Raise default DBMaxConns from 5 to 10 | Fix pool constraint violation with default worker settings |
| [0322](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0322-temporary-dual-write-kruize-robne-saas-migration.md) | Temporary dual-write for Kruize/robne SaaS migration | Phased SaaS-only dual engine execution for migration validation |
| [0323](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0323-unified-category-across-all-resource-types.md) | Unified category across all resource types | Single `category` field replaces boolean classifications; supersedes ADR-0307 |
| [0326](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0326-calendar-accurate-monthly-hours.md) | Calendar-accurate monthly hours | Replace fixed 730 hours/month with `HoursInMonth(year, month)` for savings extrapolation; supersedes ADR-0182 |
| [0328](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0328-hcp-cluster-topology-detection-w0.md) | HCP topology detection (W0) | Signals + hybrid operator→backend classify; suppress/annotate |
| [0329](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0329-ros-auto-include-hypershift-hcp-namespaces.md) | Auto-include HCP namespaces in ROS | Operator collects HyperShift CP ns without manual opt label |
| [0330](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0330-hcp-audience-visibility-rh-vs-customer.md) | HCP RH vs customer visibility | Both RH-internal full path and customer advisory |
| [0331](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0331-management-cp-rightsizing-filters-and-guardrails.md) | Management CP rightsizing (W1) | Label filters + strict CP guardrails |
| [0332](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0332-thin-cross-plane-causality-w2.md) | Thin cross-plane causality (W2) | Hosted API pain ↔ management CP; go-with-caveats |
| [0333](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0333-unused-hostedcluster-lifecycle-w3.md) | Unused HostedCluster FinOps (W3) | Idle hosted + CP still on → delete/review; not pausedUntil |
| [0334](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0334-fleet-admission-headroom-w4.md) | Fleet admission headroom (W4) | ROS-native published-sizing engine with separately labeled MCE reference — not lab-calibrated universal N (amended 2026-10-24) |
| [0335](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0335-api-tax-operator-webhook-w5.md) | Operator / webhook API tax (W5) | Thin top-N digest + webhook rollups; both planes |
| [0336](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0336-robne-json-entity-sibling-arrays.md) | robne JSON per-entity sibling arrays | Keep `recommendations` container-only; namespace/node/GPU/PVC/VM/quota/cluster_quota on sibling keys |
| [0337](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0337-compat-bridge-until-consumers-migrate.md) | compat bridge until consumers migrate | Synthesize Kruize shape (option 2) now; migrate consumers (option 3) at cadence; plots omitted |
| [0338](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0338-column-descriptors-over-extractor-closures.md) | Column descriptors over extractor closures on the recommendation hot path | Column is a uint8 with `Value(*DigestRow)`; removes the 312-byte per-column struct copy and all per-call closure allocations; ~2.2x faster than pre-#602 at identical allocation count and byte-identical output |
| [0339](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0339-w3-idle-leg-workload-cpu-primary.md) | W3 idle leg — workload+CPU primary (amends 0333) | API counts non-discriminating (0.9–3.6M/day background); natural-zero workload CPU primary; T deprecated |
| [0340](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0340-container-crashloop-gate-downsize-withhold.md) | Crash-loop gate — withhold cost downsize on churn (implements #78) | Crash-window baselines untrustworthy for shrinking; threshold 3 mirrors VM; implicit resume; code 86 |
| [0341](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0341-node-pressure-withhold-consolidation.md) | Node-pressure signal — notify and withhold consolidation on kubelet pressure (implements #681) | Pressure rides container rows (node file unread); worst ordinal per node/day; any-observed; code 87 |
| [0342](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0342-label-wins-over-namespace-exclusion.md) | Explicit opt-in label wins over kube/openshift namespace exclusion (implements #694) | Labeled namespaces flow regardless of name; unlabeled defaults unchanged; quota excluded; no default include list may be compiled in |
| [0343](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0343-management-overhead-scope.md) | Management-overhead scope — `filter[scope]=management` (implements #694); amended with the `management`/`incomplete` row-fact pairing (#695) | Topology class + not-HCP namespace; additive param, unknown values 400; dedicated routes and label-derived scope rejected |
| [0344](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0344-empty-request-unset-sentinel.md) | Empty CSV request cells parse as the unset-zero sentinel (implements #697) | Request-less rows ingest (namespace-parser convention); recs come from usage; malformed values still skip; NULL plumbing and operator change rejected |
| [0346](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0346-per-plugin-term-windows-shared-contract.md) | Per-plugin term windows as a shared librobne contract (fixes #705) | Single-source documented tables (server plugins delegate); effective-terms resolution with no fall-through; `plugin_terms` YAML per plugin; minimal/grouped/imported-resolver alternatives rejected |
| [0347](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0347-machineset-tier2a-customer-demand-and-machine-api-gate.md) | MachineSet Tier 2a advisory node counts and Machine API gate (supersedes ADR-0278) | Advisory node-count guidance from live machine capacity; Machine API availability gates the instance-guidance leg |
| [0348](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0348-w8-nonprod-sleep-advisory.md) | W8 non-prod sleep advisory: advisory-first, declared classification | Label-gated BH signature (declaration classifies, data gates); `insights.cost-management/hc-tier`; latest-wins tier read (majority-wins rejected — fails dangerous on relabel); org/cluster-level schedule only; zombie partition; ADR-0333 copy carry-over |
| [0349](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0349-hcp-advisories-serving-api-contract.md) | HCP advisories serving API: typed per-verdict contract + one-advisory-per-HC invariant | API is the primary consumer surface (typed `details` over raw evidence); names derived from attested conventions, `_mc` uniform, additive-only evolution; predicate partition constrains future rules, verdict-joins-PK is the escape hatch; nullable `hosted_cluster_id` for cluster-scoped verdicts |
| [0350](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0350-robne-multi-payload-input.md) | robne multi-payload input: first-is-primary, identity-based joins | Repeatable --input (first = recommendation cluster, later = advisory context); per-payload consistency guard unchanged; identity-based joins eliminate role ambiguity; advisory independent of the hcp capacity plugin; content-conditional envelope version; deferred generalizations in #725 |
| [0351](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0351-topology-reads-uncached-bounded-per-call.md) | Topology reads cluster-scoped facts uncached, bounded per call | `r.apiReader` instead of the cached client — a denied or unsynced informer blocks forever inside controller-runtime before any error exists to record; 5s per-call deadline scoped to topology, never the reconcile context; degradation named in `topology.collectionError` |
| [0352](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0352-per-request-rbac-scope-and-scope-free-caches.md) | Per-request RBAC scope; scope-free caches | Affirmative eligibility — absent AND explicitly-empty openshift grants deny (Koku lattice); enforcement in data helpers on every request, never middleware; caches hold org-level payloads, per-user rendering post-cache; new data routes must consume the helpers |
| [0353](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0353-ros-tag-push-reads-per-period-label-summaries.md) | Tag push reads Koku label summaries per period | The payload source is now the two label-summary tables the Koku Tags API itself reads, in the same month-snapped window — a single tenant-wide "latest day" slice dropped any cluster summarized a day earlier, and full-replace then wiped its tags; multi-value keys collapse deterministically until #814; the batching toggle path is unchanged |
| [0354](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0354-published-docs-use-github-slug-rule.md) | Published docs use GitHub's heading slug rule | One anchor vocabulary for `docs-site/` and `docs/`, with a fragment gate that uses the renderer's own slugger (duplicate suffixes included) — the 492 anchors moved once, and a heading change can no longer rot a link silently |
| [0355](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0355-nise-pod-identity-namespace-qualified.md) | Nise pod identity is namespace-qualified | Fixture generator: `namespace/pod` keys for every pod-keyed map, fail-fast on duplicate identity, namespace in the GPU/MIG seeds, keyword-only namespace on the PVC/VM helpers; the CSV `pod` column is unchanged |
| [0356](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0356-nise-namespace-usage-interval-container-sums.md) | Nise namespace usage aggregates the interval's container rows | Fixture generator: the namespace row sums that interval's emitted container rows instead of averaging across pods, sum-of-extremes is documented as a bound, one accumulation per pod (multi-GPU dedupe), and throttle min becomes a sum of container minima |
| [0357](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0357-stable-utc-text-page-sort-cursors.md) | Stable UTC text for page-sort cursor anchors and ordering | List pagination: timestamp sort values render as fixed-width UTC text (`to_char`), so ordering and cursor continuation are chronological in every session timezone — a DST-observing session previously reordered rows across the fall-back boundary and emptied continuation pages; the format is deliberately not RFC3339-parseable so the cursor anchor stays a verbatim string |
| [0358](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0358-cluster-liveness-and-stale-retention.md) | Cluster liveness and stale recommendation retention | A cluster that stops reporting never runs its own cycle, so no per-cycle writer could ever mark it: a 14-day `clusters.last_reported_at` sweep now marks both recommendation tables reversibly and without moving `updated_at`, `staled_at` records when the mark happened and keys a 30-day purge, `filter[stale]=only` is the escape hatch (`true` means no filter), and every fleet counter describes the live fleet |
| [0359](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0359-kafka-settle-after-processing-and-terminal-dlq.md) | Kafka offsets settle after processing; a DLQ disposition is terminal | Manual commit is the processor's contract (`KAFKA_AUTO_COMMIT=false`, both deployment surfaces): auto-commit stored an offset on poll and committed it ~5 s later, ahead of a 16-message read-ahead, so transient failures were never retried or dead-lettered; a dead-lettered message now leaves a terminal `failed` row per file (`dlq:` routed versus `dlq-drop:` not routed), with expectations registered first because the mark is UPDATE-only; the delayed-redrive and watermark paths stay with #806/#870 |
| [0360](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0360-effective-rates-money-scale-negotiated.md) | The `effective_rates` money scale is negotiated per request, and ROS has no float bridge | The payload mixed integer micro-cents (`rates[]`) with float dollars, percent and hours, so ROS quantized at the boundary — the one place a producer-side 1e8 mistake is absorbed rather than detected. The scale is now a request parameter (`money_scale=microcents`), koku echoes the scale it actually used, hours keep their `*_hours` names but count milli-hours, and ROS refuses any other echo by name (savings unavailable via `NotifNoCostData`, never wrong) |
| [0361](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0361-robne-release-notes-boundary-from-published-releases.md) | robne release notes start at the previous published release, and a cut refuses when the previous tag never published | The notes range started after the previous `robne-*` **tag**, but a tag whose publish job was skipped has no release object, so its commits appeared in no release at all (8 commits on 2026-12-02, patched by hand). The boundary is now the previous published **release**: missing and in-flight publishes are walked past into one merged range, a cut refuses while the newest tag is `missing`, and a failed `gh` query is an error rather than a boundary |

## Domains covered

The index groups ADRs by domain, including:

- **Engine / Algorithm** — percentiles, idle detection, GPU/MIG, node consolidation, PVC sizing
- **Data Model** — digests, partitions, recommendation keys, integer money types
- **API Design** — pagination, filters, settings precedence, notification codes
- **Ingestion** — Kafka commits, CSV parsing, manifest gating, reship triggers
- **Plugins** — trait interfaces, phased execution, feature gates
- **Cost / Savings** — Masu rates, fleet summary caches, savings methodology
- **Security** — RBAC, SSRF protection, entitlement middleware
- **Deployment / Ops** — retention, migrations, observability, runbooks

See the [full index](https://github.com/pgarciaq/ros-ocp-backend/tree/{{ git_branch }}/docs/adr) for the complete table.
