---
title: Settings surfaces accept what they cannot honour — duplicate term spellings, null-as-unchanged, env-reported locks that do not lock, and an unbounded OOM multiplier (P2)
issue: 1173
labels: bug, correctness, severity/P2, audit
---

## What happens

Nine P3s and one P2 in the settings layer, all of one shape: **the API answers `200`/`202` for a value it did not apply, and the response says otherwise.** A tenant or an operator cannot tell a no-op from a success.

**A. One identity, two spellings.** A VM-terms payload naming the same term as `short` and `short_term` maps both to one `term_ord`; the upsert loop issues `INSERT … ON CONFLICT (org_id, recommendation_type, term_ord)` once per entry, so the second spelling's value replaces the first and the response echoes three submitted terms while two were stored (`handlers_vm_settings.go:258-400`, `V21-LEG3-S06-03`, P3). The namespace-tag duplicate check added in the same change set does reject a repeated identity — this one does not.

**B. `null` is not a value.** `businessHoursPutRequest.Enabled` is `*bool`, and `encoding/json` decodes both an absent key and an explicit `null` to nil, so `req.Enabled == nil` cannot distinguish them (`handlers_business_hours_settings.go:339-347`). Several form serializers emit `"enabled": null` for an unset boolean; that caller gets a `202` echoing the previously stored state, and the only working spelling to disable is literal `false` (`V21-LEG3-S06-04`, P3).

**C. A known name in the wrong block is silently dropped.** The nested `thresholds` check reuses `idleKnownSettingKeys`, which contains every flat setting name, so `{"thresholds":{"enabled":false}}` passes `validateIdleThresholdKey`'s switch (no default arm), decodes into `IdleDetectionThresholds`, and is dropped (`idle_settings.go:545-570`). The tenant sees `200` and nothing changes — the `#1108` inert-override class, closed for `thresholds.typo` and open for `thresholds.<flat-key>` (`V21-LEG1-S08-01`, P3).

**D. `unknown` is reported as `zero`.** Every column is read through `*int64` and `derefInt64` (`quota_projection.go:136-158`). The comment justifies that for `hard` (librobne treats `hard <= 0` as undeclared), but `used` has no such sentinel: `UtilizationBP(0, hard>0)` is 0 basis points and `quotaUsedAtHard(0, hard)` is false, so a namespace with a declared hard limit and **unknown** usage is reported as maximum headroom. Before this hunk the same input failed the list with a scan error — loud. The fix turned it into a favourable answer (`V21-LEG1-S08-02`, P3).

**E. An env value with a lower bound and no upper bound.** `OOMBumpParams` forwards `ROS_OOM_MAX_BUMP` verbatim (`recommend_all.go:44-50`), `config.go:156-157` declares it with no range, and the only downstream guard is the `< 1.0` floor. `ROS_OOM_MAX_BUMP=16` instead of `1.6` caps every OOM-bearing container's memory request at 16× and the value reaches the served recommendation. This slice added `ValidateThresholdEnvConfig` for the quota knobs **because** an unchecked env value can contradict the API contract, and left these unvalidated (`V21-LEG1-S08-03`, P3).

**F. Two env lock bugs, opposite directions.**
- `ROS_SNAPSHOT_COST_PER_GIB_MONTH` is reported as a lock (`GetLockedFields` adds the field, PUT rejects it with `ErrFieldsLocked`) while `ResolveCostPerGiBMonthWithSource` checks `hasStoredValue` **before** the env, so an org that ever saved a rate keeps it and the override never applies — an admin override that silently does nothing, plus a tenant who cannot correct the value because it is locked (`snapshot_settings.go:248-300`, `V21-LEG1-S10-06`, P3). Thresholds resolve the other way (env over DB) **inside the same settings object**.
- An **empty** `ROS_CLUSTER_QUOTA_HEADROOM_PERCENT` passes the validator, Viper loads its default, and both lock reporting and PUT rejection use `os.LookupEnv` presence — so an unapplied empty value pins the field (`threshold_env_validation.go:45-54`, `V21-LEG5-SVC-B-06`, P3). Reproduced by exporting the empty string and comparing startup validation, `GET locked_fields`, and a tenant PUT.

**G. A lost update on the scope flag.** The handler reads the stored `enabled`, then calls a separate upsert with that value; `store.go:19-27` assigns `enabled=EXCLUDED.enabled` unconditionally. A concurrent administrator's explicit `enabled=false` committed in between is overwritten by the omitted-field PUT, which then runs the enabled-side effects (`handlers_business_hours_settings.go:339-354`, `V21-LEG5-API-B-05`, **P2**; reproduced with synchronized requests on PostgreSQL).

**H. Deleted surface still published, and the new guards cannot see it.** The Unleash `Config` fields, all viper defaults and `internal/featureflags` are gone, yet `docs-site/operations/configuration.md:213-220` still presents them with defaults and `scripts/docker-compose.yml:170-172` still sets `UNLEASH_*` (`V21-LEG1-S28-03`, P3). The three docs guards added in this slice all require an **uppercase** name (`docsDefaultRow`, `docsEnvToken`, `docsSweepToken`), so the mixed-case viper keys in that table are skipped and the drift cannot fail a check.

**I. Dead flag bindings.** `cmd/start.go:188-190` binds `BoolVar(&sources…)` but `Run` reads the same flags through `GetBool` into new locals (`:162-164`); the package vars are written by parsing and never read (`V21-LEG4-S38-01`, P3).

## Why

Settings are the one API surface where "it answered" is the only evidence a tenant has. Each of these makes that evidence false in a different way: a duplicate identity, a null, a dropped key, an unknown-as-zero, an unbounded multiplier, a lock that does not lock, a concurrent overwrite, a doc row for deleted config. Review mechanism: *the answer is not the outcome*.

`S10-06` and `SVC-B-06` are a pair worth naming: one env mechanism (lock the field, resolve from env) is implemented three ways in one settings object — env-wins for thresholds, DB-wins for the snapshot rate, presence-only for the lock.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-API-B-05` | **P2** | `internal/api/handlers_business_hours_settings.go:339-354` | read-then-upsert; `enabled=EXCLUDED.enabled` overwrites a concurrent disable |
| `V21-LEG3-S06-03` | P3 | `internal/api/handlers_vm_settings.go:258-400` | two spellings → one `term_ord`, no duplicate rejection |
| `V21-LEG3-S06-04` | P3 | `internal/api/handlers_business_hours_settings.go:339-347` | `*bool` cannot tell absent from `null` |
| `V21-LEG1-S08-01` | P3 | `internal/engine/idle_settings.go:545-570` | flat key accepted under `thresholds`, dropped without error |
| `V21-LEG1-S08-02` | P3 | `internal/engine/quota_projection.go:136-158` | NULL `used` reported as 0 → maximum headroom |
| `V21-LEG1-S08-03` | P3 | `internal/engine/recommend_all.go:44-50` | `ROS_OOM_MAX_BUMP` has no upper bound |
| `V21-LEG1-S10-06` | P3 | `internal/engine/snapshot/snapshot_settings.go:248-300` | field locked but stored value wins over env |
| `V21-LEG5-SVC-B-06` | P3 | `internal/engine/threshold_env_validation.go:45-54` | empty env passes, presence alone locks |
| `V21-LEG1-S28-03` | P3 | `internal/config/config.go:586-591` | deleted Unleash surface still documented; guards need uppercase |
| `V21-LEG4-S38-01` | P3 | `cmd/start.go:179-192` | `BoolVar` package vars never read |

## Acceptance cases

- [ ] `V21-LEG5-API-B-05` — the synchronized-PUT reproduction ends with `enabled=false`; the omitted-field request must not resurrect the stale flag. The fix needs a compare-and-set (or a conditional upsert that only writes `enabled` when the request named it), not just a longer transaction.
- [ ] `V21-LEG3-S06-03` — `["short","short_term"]` answers 400, matching the namespace-tag duplicate check.
- [ ] `V21-LEG3-S06-04` — `"enabled": null` answers 400, or is documented as "unchanged" in the API spec; an absent key stays unchanged.
- [ ] `V21-LEG1-S08-01` — `thresholds.enabled` answers 400; a real threshold key still applies.
- [ ] `V21-LEG1-S08-02` — a NULL `used` with a declared hard limit reports unknown, not 0% (the `derefInt64` sentinel must distinguish them for `used` only).
- [ ] `V21-LEG1-S08-03` — `ROS_OOM_MAX_BUMP=16` fails startup validation with the accepted range named.
- [ ] `V21-LEG1-S10-06` — with the env set and a stored rate present, the response, the lock list and the applied rate agree; put the snapshot rate in the same precedence as thresholds or drop the lock.
- [ ] `V21-LEG5-SVC-B-06` — an empty env value is either a startup error or not a lock; it cannot be both passive and pinning.
- [ ] `V21-LEG1-S28-03` — no page or compose file names a config key the code does not read; a docs guard catches a mixed-case viper key (add the spelling, or make the sweep read the config struct).
- [ ] `V21-LEG4-S38-01` — delete the dead bindings (or read them); `cmd/start.go` compiles with no unused writes.

## How to prove closure

```bash
go test ./internal/api/... ./internal/engine/... ./internal/config/... -count=1
go test ./cmd/... -count=1
make docs-lint docs-drift
make test-short
```

`API-B-05` needs a real PostgreSQL fixture with two interleaved transactions — a unit test cannot prove a lost update. `SVC-B-06` already has its reproduction written in the record; turn it into a startup test.

## Cost

`Cost: none at runtime`. The compare-and-set in `API-B-05` turns one read + one upsert into one conditional upsert (same round trips). The `S08-03` validation rejects a value at startup, which is cheaper than serving a 16× memory request. `S28-03` deletes doc rows and compose env.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanisms 1 and 6.
- Records: `docs/audit/v21/findings/leg1/S08.jsonl`, `leg1/S10.jsonl`, `leg1/S28.jsonl`, `leg3/S06.jsonl`, `leg4/S38.jsonl`, `leg5/api-b.jsonl`, `leg5/svc-b.jsonl`.
- Predecessors to cite, not reopen: `#1065` (settings validation), `#1108` (inert threshold override — closed for typos, not for flat keys), `#1074`.
- Sibling: **#1164** (the millicore truncation family that also ends in a settings-visible number).
