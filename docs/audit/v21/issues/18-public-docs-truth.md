---
title: Four public pages state facts the code contradicts — a documented 422 that is 400, a "separate table" that is the same rows, a "never implemented" flag still injected by the deployment, and an envelope version 11 nothing documents (P3)
issue: 1177
labels: bug, documentation, severity/P3, audit
---

## What happens

Four `docs-site/` pages publish a contract the server or the manifest does not honour. Each is a small edit; three of them change what a client or an operator *does*, not just what they read.

**A. `decay_half_life_hours` is documented as 422, answered as 400.**

> `decay_halflife_hours` accepts `0` (no decay) through `8760` (one year). Negative values and values above 8760 are rejected with `422 Unprocessable Entity`.
> — `docs-site/architecture/decay-weights.md:163-165`

Both handlers answer **400**: `handlers_terms.go:188-201` returns `StatusBadRequest` for a negative value and for `> 8760`, and `handlers_vm_settings.go:312-323` does the same. The only 422 in the terms handlers is the administrator-lock rejection (`handlers_terms.go:207`). A client that branches on 422 (field-level validation) versus 400 (malformed request) takes the wrong branch and never surfaces the message. The page was re-verified in this range (`Last verified` bumped to 2026-12-08) and edited two lines below the sentence — so the stamp is an active claim, not a stale one (`V21-LEG2-S30-01`, P3).

**B. `/settings/vm/terms` is called a separate table; it is the same rows.**

> `| /settings/vm/terms | VM term-window overrides (separate from generic terms table) |`
> — `docs-site/architecture/configurability.md:282`

`handlers_vm_settings.go:374` upserts `org_recommendation_terms` with `recommendation_type='vm'`; `engine/vm/vm_settings.go:809` deletes from the same table with `vmRecommendationType`; `handlers_terms.go:245-250,305-307` writes and deletes identical rows for whatever `recommendation_type` the caller passes, and `termNameToOrd` accepts the `_term` spellings for any type. So a `DELETE /settings/terms?recommendation_type=vm` **does** reset VM term overrides — the opposite of what the row says. The page's own paragraph at `:106` already states that DELETE clears every stored row for the org and type, which contradicts the table (`V21-LEG2-S30-02`, P3).

**C. A flag documented as never implemented is still injected by the deployment.**

> … `DISABLE_NAMESPACE_RECOMMENDATION` was documented but never implemented
> — `docs-site/known-issues.md:20`

The page is right about the code: `internal/config/env.go:77-80` lists the name among the ones Viper silently ignores, and `BoundEnvNames()` does not contain it. But `clowdapp.yaml:78-79` still passes it into the `rosocp-processor` container, and `:337-340` still declares it as a parameter (marked "Deprecated" in a description no operator reads from the container spec). An operator who flips it in the SaaS manifest sees no effect and no error — and the page's suggested switch is a *different* variable (`ROS_DISABLED_PLUGINS`), so following the manifest's name keeps namespace recommendations on with no diagnostic (`V21-LEG2-S31-02`, P3). The `#1050` guard that catches this class scans docs pages (`internal/config/docs_env_test.go`), never `clowdapp.yaml`.

**D. The envelope `version` summary omits 11.**

> That `"version"` integer is **this run** (max plugin sibling; 10 when business hours is on; 12 when hcp is on; 13 when `hcp_advisories` are emitted)
> — `docs-site/features/robne-cli.md:590-592`

`cmd/robne/output.go:526-533` assigns 11 when business hours **and** one of `node`, `gpu`, `vm` is enabled — the `<plugin>_business_hours` ladder — and only then considers 12/13. A consumer reading the parenthetical predicts 10 for a node/GPU/VM business-hours run without HCP; `robne` emits 11. The same page documents the bump table separately, so the summary contradicts the table on the same page. The prose test checks 10, 12 and 13 only (`V21-LEG5-SVC-B-04`, P3).

## Why

Mechanism: **the published contract is a second implementation.** Each of these pages restates a server decision — a status code, a table's identity, a flag's existence, a version ladder — and nothing joins the restatement to the code at build time. `A` and `D` mislead a *client*; `B` misleads an *operator deleting settings*; `C` misleads a *deployment*.

The severity is P3 because no data is lost and no number is wrong — but `B` and `C` are the two where a reader acting on the page gets a silently different outcome, not just a wrong sentence. If this issue splits, fix those first.

## Where

| Finding | Sev | Page | What the code does |
|---|---|---|---|
| `V21-LEG2-S30-01` | P3 | `docs-site/architecture/decay-weights.md:163-165` | `handlers_terms.go:188-201`, `handlers_vm_settings.go:312-323` answer 400 |
| `V21-LEG2-S30-02` | P3 | `docs-site/architecture/configurability.md:282` | both routes write/delete `org_recommendation_terms` rows for `vm` |
| `V21-LEG2-S31-02` | P3 | `docs-site/known-issues.md:20` + `clowdapp.yaml:78-79,337-340` | no reader exists; the manifest still injects it |
| `V21-LEG5-SVC-B-04` | P3 | `docs-site/features/robne-cli.md:590-592` | `cmd/robne/output.go:526-533` returns 11 for node/GPU/VM + BH |

## Acceptance cases

- [ ] `V21-LEG2-S30-01` — the page states 400 (or the handlers change to 422; pick and make both agree). If the status changes, it is an API contract change: update the `costmgmt-api-cheatsheet` prose and Bruno requests and coordinate with the UI's error branch.
- [ ] `V21-LEG2-S30-02` — the row says the same table, and states that a delete on either path clears the `vm` rows. A one-line test that deletes via `/settings/terms?recommendation_type=vm` and reads back `/settings/vm/terms` would pin it.
- [ ] `V21-LEG2-S31-02` — `clowdapp.yaml` no longer injects the variable (container env and parameter), and the manifest guard scans `clowdapp.yaml` for unbound names, not only docs pages. Removing a template parameter is a deployment change: confirm nothing outside this repo references it before deleting.
- [ ] `V21-LEG5-SVC-B-04` — the summary lists 11 (or is replaced by a pointer to the bump table), and the prose test covers 11.

## How to prove closure

```bash
go test ./internal/config/... ./internal/api/... . -count=1   # docs/manifest guards + handlers
make docs-lint docs-drift
make docs-check-generated
```

`docs-check-generated` matters for `configurability.md`: it carries generated term markers (see #1175), and a hand edit near a marker is the failure mode that check exists for. `S31-02` needs the manifest guard extended — deleting the variable without extending it leaves the next dead env to ship the same way.

## Cost

`Cost: none at runtime`. Three are sentences; `S31-02` removes two env entries from the manifest (a smaller container spec). If `S30-01` is resolved by changing the handler to 422 instead of the page to 400, that is a served-status change and is not "documentation only" — say so in the commit, because IQE and the UI both branch on it.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 11 (the state the user requested is not the state the fetch used) and the docs-truth cluster.
- Records: `docs/audit/v21/findings/leg2/S30.jsonl`, `leg2/S31.jsonl`, `leg5/svc-b.jsonl`.
- Predecessors to cite, not reopen: `#1050` (the docs env-name guard), `#187` (the flag that was never implemented), `#1060` (the corrected CSV knobs), `#1154` (the term-block generation that touches `configurability.md`).
- Sibling: **#1165** (the first docs-truth pass) and the internal-docs twin filed alongside it.
