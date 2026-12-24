# RHBK v26-Compatible Keycloak User Provisioning (#1229) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make both Keycloak user-provisioning paths in `cost-onprem-chart` RHBK v26-compatible: `org_id`/`account_number` attributes actually persist, users always have non-empty names, and both paths verify after write instead of trusting silent `201`/`204`.

**Architecture:** Standardize on the `unmanagedAttributePolicy: ADMIN_EDIT` realm policy (never declaring `org_id`/`account_number` in the user profile — aarch64 rule §6/§7 caution). The policy lives durably in the `KeycloakRealmImport` realm JSON *and* is re-asserted idempotently at deploy time, so pre-existing realms get fixed without a re-import. Both provisioning paths gain verify-after-write.

**Tech Stack:** Bash (`deploy-rhbk.sh`), Python/pytest (`tests/rbac_keycloak_users.py`), Keycloak Admin API on RHBK v26.6.9.

**Spec:** pgarciaq/ros-ocp-backend#1229, plus owner decisions (2026-12-24): **chart-only scope** (no koku-service-operator changes), **ADMIN_EDIT mechanism**, **realm import + idempotent re-apply**, **org-admin subgroup gap deferred** to a follow-up issue.

## Global Constraints

- Working repo: `~/dev/koku/cost-onprem-chart` (execute from a fresh worktree; the checkout's working tree is dirty with unrelated untracked files).
- Mechanism: `unmanagedAttributePolicy: ADMIN_EDIT` only. Do NOT declare `org_id`/`account_number` as explicit user-profile attributes (triggers realm-level `VERIFY_PROFILE` → "Account is not fully set up" for existing users — aarch64 rule §7).
- `org_id` values never carry the `org` prefix (existing `normalize_org_id`; orgorg regression).
- Realm import JSON carries the policy (durable across re-imports); the runtime ensure function runs unconditionally on every deploy (covers realms created before this fix, and the "realm import already exists" early branch).
- Commits/pushes happen only after the owner's explicit go-ahead (AGENTS.md approval gate).
- Live-lab steps require `oc` access; if `oc whoami` fails, stop and ask about VPN/sshuttle. Lab: **sno / ampere-hr330a-02** (owner, 2026-12-24). **Coordinate with the #1233 agent session before any deploy on the lab** (owner instruction, 2026-12-24). Owner confirmed ampere-hr330a-02 and ampere-hr330a-13 are **different clusters**: the issue's 2026-12-16 evidence and declared-profile state live on -13; -02 is the deploy target for this fix, so inspect its profile state before reconciling (Task 3 Step 1).
- Scope guard: the missing `org-admin` sub-group from `create_org_groups()` is **out of scope** (follow-up issue, Task 4).
- Cost: none at runtime — deploy-time provisioning only; +1 HTTP GET per provisioned user.

## Review Focus

(Failure modes the issue implies but no close criterion exercises; each pinned to its owning task.)

1. **Silent attribute drop on existing realm** (no policy, upgrade path) → runtime `ensure_unmanaged_attribute_policy` must fix it without re-import — Task 3 E2E.
2. **Attributes dropped while API returns 201/204** → verify-after-write raises — Task 1 unit tests.
3. **Empty `lastName` on custom `realmUsers` entries** → "Account is not fully set up" — Task 2 default + Task 1 test assertion.
4. **Re-import/reset reverting the policy** → import JSON carries the field — Task 3 E2E re-deploy check.
5. **`org`-prefixed `org_id` slipping in** (orgorg bug) → verification asserts the unprefixed value — Tasks 1–2.

---

### Task 1: Test-helper hardening — `tests/rbac_keycloak_users.py`

**Files:**
- Modify: `tests/rbac_keycloak_users.py` (`ensure_realm_user_with_password`, new `ensure_unmanaged_attribute_policy`)
- Test: `tests/suites/auth/test_rbac_keycloak_users_unit.py` (new)

**Interfaces:**
- Produces: `ensure_unmanaged_attribute_policy(base: str, realm: str, admin_token: str) -> None` — GET `/admin/realms/{realm}/users/profile`; if `unmanagedAttributePolicy != "ADMIN_EDIT"`, PUT it back with the field set; `RuntimeError` on non-2xx.
- Produces: `ensure_realm_user_with_password(...)` (unchanged signature) — now: (a) calls `ensure_unmanaged_attribute_policy` first; (b) always sends `"firstName": username.capitalize(), "lastName": "User"` (non-empty, mirroring koku-service-operator precedent); (c) after create/update + password reset, GETs the user and asserts `org_id`, `account_number`, `firstName`, `lastName` are present and `org_id` has no `org` prefix; raises `RuntimeError` naming the missing field.
- Consumers: `ensure_rbac_gateway_persona_users`, `ensure_password_grant_lab_users_with_org_admin`, and `tests/suites/auth/test_rbac_gateway.py` call sites keep working unchanged (single choke point).

- [ ] **Step 1: Write failing unit tests** in `tests/suites/auth/test_rbac_keycloak_users_unit.py` (marker `@pytest.mark.auth`, mock `requests` at `rbac_keycloak_users.requests`), cases:
  - `test_silent_attribute_drop_raises`: POST user → 201, GET user → attributes missing ⇒ `RuntimeError` mentioning the attribute (mutation test: fails pre-fix).
  - `test_payload_includes_names`: captured POST/PUT body has non-empty `firstName`/`lastName`.
  - `test_policy_ensured_before_user_creation`: profile without `ADMIN_EDIT` ⇒ profile PUT issued before the user POST.
  - `test_org_id_never_org_prefixed`: body `org_id` value has no `org` prefix.
  - `test_update_path_verifies`: existing user (PUT path) also verified by GET.
- [ ] **Step 2: Run tests to verify they fail** — `cd ~/dev/koku/cost-onprem-chart/tests && python -m pytest suites/auth/test_rbac_keycloak_users_unit.py -v`. Expected: FAIL (`ensure_unmanaged_attribute_policy` missing / no verification error).
- [ ] **Step 3: Implement** the two functions per Interfaces above.
- [ ] **Step 4: Run tests to verify they pass** — same command, Expected: PASS (5/5).
- [ ] **Step 5: Mutation check** — stash the implementation, re-run; confirm failures name the silent-drop mechanism, not an incidental property.
- [ ] **Step 6: Commit** (after owner go-ahead): `fix(tests): RHBK v26-safe realm user provisioning — ADMIN_EDIT policy, names, verify-after-write`

### Task 2: Deploy-script hardening — `scripts/deploy-rhbk.sh`

**Files:**
- Modify: `scripts/deploy-rhbk.sh` — realm import heredoc (~line 745), `create_or_update_user()` (~line 1598), main flow (~line 2148)

**Interfaces:**
- Produces (bash): `ensure_unmanaged_attribute_policy()` — same GET/PUT as the python helper, using `$KEYCLOAK_URL`/`$REALM_NAME`/admin token args; mirrors the lab-verified snippet in `.cursor/rules/aarch64-sno-deployment.mdc` §6.
- Produces: `create_or_update_user()` — `lastName` default `"User"` (was `""`); POST/PUT status now checked (update PUT currently discards it); verify-after-write: GET the user, `jq`-assert attributes non-empty and names non-empty, else `echo_error` + `return 1`.

- [ ] **Step 1:** Add `unmanagedAttributePolicy: ADMIN_EDIT` to the `spec.realm` block of the KeycloakRealmImport heredoc (next to `verifyEmail`). Verify during Task 3 that the operator accepts the field (RealmRepresentation supports it in KC 26); if the CRD rejects it, fall back to runtime-ensure only and record that in the issue comment.
- [ ] **Step 2:** Implement `ensure_unmanaged_attribute_policy()` and call it **unconditionally before** the `create_or_update_user` loop (not only on fresh installs — the "realm import already exists" branch must not skip it).
- [ ] **Step 3:** Harden `create_or_update_user()` per Interfaces: non-empty lastName default, status checks, verify-after-write with `return 1` on mismatch.
- [ ] **Step 4: Verify:** `bash -n scripts/deploy-rhbk.sh` (syntax); shellcheck if the repo lints bash.
- [ ] **Step 5: Commit** (after owner go-ahead): `fix(deploy): enforce ADMIN_EDIT unmanaged attributes and verify Keycloak user writes`

### Task 3: Live-lab E2E verification (sno / ampere-hr330a-02)

**Files:** none (verification only; lab state changes recorded in the #1229 issue comment)

**Interfaces:**
- Consumes: Tasks 1–2 outputs against the live RHBK v26.6.9 realm.

- [ ] **Step 0:** Coordinate with the #1233 agent session **before any deploy** — confirm it is not mid-run on the lab, agree a window, and re-confirm after the deploy window ends.
- [ ] **Step 1:** Confirm `oc` access; identify the cluster (ampere-hr330a-02 vs the -13 recorded in the issue) and inspect the realm's current user profile (`GET /users/profile`) to learn whether the 2026-12-16 declared-attribute state exists on this cluster.
- [ ] **Step 2:** Run the deploy script section (or full script) against the lab. Reconciliation is **conditional on Step 1's observed state**: if `org_id`/`account_number` are declared in the user profile (the 2026-12-16 manual fix), set `ADMIN_EDIT` first, then remove the declared attributes, then re-verify — users must not pass through a state where attributes are both undeclared and policy-disabled. If they were never declared on this cluster, skip straight to verification.
- [ ] **Step 3:** Close-criterion E2E: create/ensure a user **not in any group**, mint a password-grant token, assert the `org_id` claim is present, and assert the gateway answers `200` for that user; assert viewer stays read-only (`403` on write).
- [ ] **Step 4:** Re-deploy once more (idempotency check: no errors, policy still `ADMIN_EDIT`, users unchanged). Confirm with the #1233 session that its lab work is unaffected.
- [ ] **Step 5:** Record verified results (commands + output) for the #1229 completion-report comment.

### Task 4: Follow-up issue + #1229 closure bookkeeping

**Files:**
- Create: follow-up GitHub issue in pgarciaq/ros-ocp-backend — `create_org_groups()` partial application: `org-admin` sub-group missing on lab; make group provisioning idempotent + verified.
- Modify: #1229 via **comment only** (never the body): locked decisions, implementation notes, completion-report table (verified vs asserted per AGENTS.md), close after E2E passes and CI/test evidence is attached.

- [ ] **Step 1:** File the follow-up issue (question framing: what does full group provisioning look like; close criteria).
- [ ] **Step 2:** Post the completion-report comment and close #1229 (after owner go-ahead).

## Non-goals

- No koku-service-operator changes (owner decision; its group-attribute path stands until ported deliberately).
- No gateway claim-contract change, no RHBK downgrade/pinning, no `org-admin` subgroup fix here.
