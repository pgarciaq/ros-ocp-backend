# ADR-0349: HCP Advisories Serving API — Typed Per-Verdict Contract and the One-Advisory-Per-HC Invariant

## Status

Accepted (design) — implementation tracked in #717

Amended (2026-12-18) — §3's collision policy is now a total precedence order enforced by one guarded upsert ([#1170](https://github.com/pgarciaq/ros-ocp-backend/issues/1170)): `review_unused_hosted_cluster > schedule_nonprod_sleep > do_not_add_workers_first`, so `RunCycle` order no longer decides which verdict a tenant sees. See the amendment in §3.

Amended (2026-11-07) — The §3 key was extended with `management_cluster_uuid` ([#763](https://github.com/pgarciaq/ros-ocp-backend/issues/763) / V15-13): api-tax's `hc_cluster_id=''` rows from **two management clusters (farms) in one org** collided on the 3-column key, and the upsert's `DO UPDATE` replaced evidence but not identity — one farm's UUID served with another farm's webhook facts, visible to the wrong farm's #791 scope grant. See the amendment in §3.

## Phase

HCP fleet FinOps — advisory serving (W2 headroom, W3 zombie, W5 api-tax advisories; W8 sleep joins at implementation)

## Context

`hcp_correlation_advisories` has three firing verdicts today (`do_not_add_workers_first` W2, `tune_noisy_webhook` W5, `review_unused_hosted_cluster` W3) and W8 adds `schedule_nonprod_sleep` — but **no API reader**: advisories are visible only through direct database access and a metrics counter. #717 adds the first serving endpoint (`GET /recommendations/openshift/hosted-clusters/advisories`). This ADR records the contract decisions. (Numbering note: 0348 is reserved for the W8 classification ADR per the committed W8 plan.)

## Decision

### 1. Typed per-verdict contract, not a raw evidence surface

Considered: (a) a minimal envelope exposing `n_signals` verbatim as an evidence array; (b) a typed per-verdict `details` object with a `oneOf` schema. **Chose (b).** The API is the primary consumption surface — most users consume the data through the API, not the web UI (owner, 2026-10-30) — and the field vocabulary is **derived from attested repo conventions rather than invented**: `cpu_usage_p50_mc` → `*_cpu_mc` usage fields; `cpu_overcommit_ratio` → `*_ratio`; `current_node_count` → count-style names; `measured_at`/`window_*` → time fields; `cluster_uuid`/`confidence` → identity/meta naming. The full field table lives in the OpenAPI spec (the contract home); the convention anchors become the per-field descriptions.

**Evolution rule:** additive only — new fields may appear; renames and removals are breaking. New verdicts extend the `oneOf`.

### 2. Uniform `_mc` suffix within this endpoint

The repo splits `_mc` (digest usage percentiles: `cpu_usage_p50_mc`) from `_millicores` (capacity/requests: `cpu_request_used_millicores`); strictly followed, one `details` block would mix suffixes. This endpoint uses **`_mc` uniformly** — all advisory evidence is digest-derived. (The one place the conventions conflict; decided rather than inherited.)

### 3. One advisory per (org, HC, window) — invariant, constraint, escape hatch

The table PK is `(org_id, hc_cluster_id, window_start)`; every correlator pass upserts it. With the shipped rules, at-most-one-advisory-per-HC is guaranteed **semantically, not just mechanically**:

- **api-tax writes `hc_cluster_id=''`** (management-cluster-scoped by design — shared-plane evidence names no single HC); it never collides with per-HC rows.
- **Headroom (worker saturation) and zombie (sustained user-idle) have contradictory predicates** — an HC cannot be both.
- **W8's sleep rule is partitioned from zombie by design** (idle-always → zombie; active-in-BH-and-idle-outside → sleep; pinned by a Review Focus test in the W8 plan).

**Constraint on future rules:** any new per-HC rule must be predicate-partitioned from the existing rules, **or** the PK must be extended with the verdict column (a migration plus changes to every write path). Rules that can co-fire on one HC with an equal `window_start` must be resolved by the precedence table in the #1170 amendment below. The endpoint contract documents at-most-one-advisory-per-HC, and a pinned test enforces the upsert semantics.

**Amendment (#763):** the PK is now `(org_id, hc_cluster_id, window_start, management_cluster_uuid)` (migration 000218; every write path's conflict target extended). The §3 invariant as originally written implicitly assumed **one management cluster (farm) per org** — a legitimate multi-farm topology broke it: two farms' api-tax writes both keyed `(org, '', window)`, and the upsert replaced evidence while keeping the first writer's identity (the mixing the V15-13 audit proved). The extension preserves the invariant's substance: for per-HC rows the management cluster is functionally determined by the HC (one farm owns an HC), so at-most-one-advisory-per-(HC, window) still holds semantically; for shared-plane rows (`hc=''`) the management cluster **is** the distinguishing identity, so each farm gets its own row — and the #791 scope filter (`management_cluster_uuid = ANY(...)`) improves from "one farm may see a mixed row" to "each farm sees exactly its own". The escape-hatch clause above was exercised with a different column than it named: the hazard that arrived first was multi-farm identity, not co-firing verdicts. The verdict-column extension remains the (still unused) remedy for co-firing per-HC rules.

**Amendment (#1084):** the W8/zombie partition was documented as a property of the predicates, but both predicates carry tenant-tunable floors and the ordering was never enforced. Zombie fires when a day's peak is at or below `z_idle_cpu_floor_mc`; sleep fires when every applicable business-hours peak is at or above `sleep_bh_activity_floor_mc`. Because a business-hours peak can never exceed the same day's peak, a single day matches both whenever `z_idle_cpu_floor_mc > sleep_bh_activity_floor_mc` — and since the key carries no verdict, the later cycle's write replaced the earlier verdict silently (V20-1084). Two changes restore the invariant. (1) `PUT /settings/hcp-correlation` cross-validates `z_idle_cpu_floor_mc <= sleep_bh_activity_floor_mc` (equality is legal: zombie needs *strictly below* the floor, sleep *at or above* it). (2) For values that bypass the API — `ROS_HCP_*` env overrides — the zombie write now reads the key's current verdict, keeps the stricter zombie verdict, counts the replacement on `rosocp_hcp_advisory_verdict_collisions_total{kept="review_unused_hosted_cluster",dropped="schedule_nonprod_sleep"}`, and the sleep write is withheld (its own counter increment and log line) when a different verdict already holds the key. The outcome therefore never depends on `RunCycle` order. Both directions are pinned by test.

Two boundary notes. (1) **Upgrade:** pre-fix shared-plane rows may already be mixed, undetectably (evidence records no originating farm) — migration 000218 purges `hc_cluster_id=''` rows rather than serve a possibly-mixed row to expiry; farms with live evidence re-fire within the hour (the table is fires-only, hourly-refreshed). (2) **HC farm moves:** per-HC enumeration follows fresh association snapshots, and two farms can transiently both claim one HC within the snapshot-freshness window — post-fix that yields two correctly-attributed rows for one HC (a transient, self-expiring deviation from at-most-one-per-HC) where pre-fix it yielded one *mixed* row; strictly better, accepted rather than re-engineered.

**Amendment (#1170):** the #1084 fix covered the zombie/sleep pair and left the general case open — each writer still carried its own local policy (headroom replaced whatever it found; zombie replaced and counted; sleep replaced only its own verdict), so any *other* collision fell back to `RunCycle` order. V21-LEG5-S09-01 demonstrated one: `window_h = 24 × sleep_window_days` is validator-legal (24/1 … 168/7; the 1/14 defaults never collide), which makes headroom's `truncate(hour)` and sleep's `truncate(day)` produce the same `window_start` for a run in `[00:00, 01:00)` UTC. Headroom wrote first, sleep's conditional update never matched, and headroom's 24h expiry outlived the day — repeating daily.

The precedence is now stated once (`internal/engine/correlate/advisory_write.go`) and every ranked writer goes through one guarded upsert:

```
review_unused_hosted_cluster (3)  >  schedule_nonprod_sleep (2)  >  do_not_add_workers_first (1)
```

| Verdict | Key grain | Keys per HC per day | Loses if displaced |
|---|---|---|---|
| `do_not_add_workers_first` | `truncate(hour)` | 24 (each re-served on a shifted window an hour later) | one of 24 daily instances |
| `schedule_nonprod_sleep` | `truncate(day)` | 1 | the whole day |
| `review_unused_hosted_cluster` | `truncate(day)` | 1 | the whole day |

The order is the key-grain asymmetry, not taste: the verdict with the *most* keys per day yields to the verdicts that hold only one. Zombie ranks above sleep because a cluster that is idle all day also satisfies sleep's predicate and zombie is the more specific finding — the two share a grain, so a total order between them is a judgment, and zombie's is the stricter statement. `tune_noisy_webhook` is deliberately outside the ranked set: it writes `hc_cluster_id = ''` (already a disjoint key since #763), so it can neither displace nor be displaced.

Three properties the implementation pins:

- **Order independence** — the outcome no longer depends on `RunCycle` order; displaced writes are counted on `rosocp_hcp_advisory_verdict_collisions_total{kept,dropped}` and logged, never silent.
- **Withheld is not fired** — a withheld write returns `wrote=false` and is counted as silence, not a firing, so `rosocp_hcp_advisories_total` never overcounts a verdict the tenant cannot see.
- **Unknown verdicts are never displaced** — a stored verdict this binary cannot rank sorts at the top of the guard (`ELSE 2147483647`). Ranking it bottom would let a rollback clobber a newer binary's output, unbounded until that binary wrote again; the row is swept at `expires_at` regardless.

### 4. Public enum, nullable identity, no pagination in v1

- `verdict` values are public constants: the four above.
- `hosted_cluster_id` is **nullable** — null on management-cluster-scoped rows (api-tax), with `management_cluster_uuid` carrying the identity.
- No pagination in v1: per-org volume is a handful of rows; a documented cap applies. (The house keyset machinery exists if volume ever justifies it.)

## Consequences

- The OpenAPI spec is the contract home for names/types/descriptions; this ADR records why the contract is shaped so.
- Future correlator rules carry the partition obligation (or extend the PK).
- `evidence` (the raw `n_signals`) may ride alongside `details` for provenance — optional and additive.
- The API-cheatsheet entry and IQE constants land with #717's completion; the koku-ui card child files once the shape ships.

## Related Decisions

- [ADR-0333](0333-unused-hostedcluster-lifecycle-w3.md) — advisory copy constraints the endpoint's content inherits
- [ADR-0339](0339-w3-idle-leg-workload-cpu-primary.md) — the zombie evidence this endpoint serves
- #717 (implementation), #396/#716 (W8), the W8 plan (`docs/superpowers/plans/2026-10-30-w8-nonprod-sleep-advisory.md`)
