# Running targeted ROS HCP IQE tests without Nexus

**Scope:** the three read-only HCP management-scope API tests in
`iqe_ros_ocp/tests/rest/test_hcp_recommendations.py`. This is not a recipe for
the full Cost Management or ROS IQE suites.

**Validation status (2026-10-22):** the targeted run passed **3 tests** with
**5 deselected** using the Quay IQE Core image, local IQE plugin sources, and
public PyPI. It ran without Vault SSO. This validates only the three tests
listed below, not the full plugin suite. See
[ros-ocp-backend #698](https://github.com/pgarciaq/ros-ocp-backend/issues/698)
for feasibility notes.

**Validation status (2026-12-05):** the Batch G regression pins —
`test_node_only_rbac.py` (3), `test_namespace_native_only_filters.py` (2),
`test_alias_filter_forms.py` (3) — ran green on the fixed lab image and failed
on the pre-fix image exactly as the defects predicted, with the plugin checked
out locally and the `RBAC_API_URL` forward up. That run produced the rule that
denials need a service-account identity, the RBAC payload shape, and the
`-p iqe_ros_ocp` workaround recorded in their sections. The pins never ran in
plugin CI: the shared job cannot pull `quay.io/cloudservices/iqe-core` from this
network (`unauthorized`), so a local run is the evidence path.

**Validation status (2026-12-05, #1119):** `test_node_only_rbac.py` grew from 3
to 19 legs (the workload-grain deny matrix, the #789 fleet/savings exception,
and the three route pairs). On the pre-fix image
(`quay.io/pgarciaq/ros-ocp-backend:phase17-1120b-202612052134`) it ran **8
failed, 6 passed, 5 skipped**; the same file on the fix image ran **14 passed,
5 skipped** (~21s) — three times: twice on the `--platform linux/arm64`
cross-build (`phase17-1119-202612052222`, before and after the pre-fix
deployment, which also proves the fixture tears its role/group/principal down)
and once on the native hypervisor build (`phase17-1119b-202612052242`) with the
same counts. The pre-fix failures name the leak in
their assertion text: PVC list **50 rows**, quota list **100 rows**, cluster
quota, VM list, snapshot quality, workload types, and the `/pvcs`–`/quality/pvcs`
and `/vm`–`/quality/vms` pair disagreements. The 5 skips are snapshot legs: the
lab org's seeded data has no `snapshot_recommendation_sets` rows, so the "the
org has data to leak" precondition is unmet — the in-repo Go tests cover those
shapes. Run it with `ENV_FOR_DYNACONF=cost_onprem`; `local` matches no block in
the current `/iqe-local-config` and fails at fixture setup on the packaged
profile — see the env-key trap in
[Configure the API target](#configure-the-api-target).

## Nexus access and VPN access are separate

- **Nexus-free:** use the prebuilt IQE Core image and local checkouts of the
  internal IQE plugins. Set pip/uv indexes explicitly to public PyPI for
  public dependencies. IQE packages are not generally available from public
  PyPI.
- **Not necessarily VPN-free:** private GitLab checkouts and Quay may require
  internal network access. More importantly, the SNO API is on the internal
  lab network. Reaching it requires the VPN/sshuttle path in
  [SNO Cluster Operations](../agents/sno-cluster-operations.md). Pre-staging
  images and source checkouts does not provide a route to the cluster. If the
  target API cannot be reached, stop rather than trying alternate auth or
  network workarounds.

For a genuinely disconnected setup, stage the image, internal source checkouts,
and public dependency artifacts beforehand, and use only a test target that is
reachable from the disconnected host. That case has not been validated here.

## What this run covers

Run only these tests when validating management scope against a shared SNO:

| Test | Check |
|---|---|
| `test_hcp_list_scope_management` | Management list rows do not carry hosted-cluster attribution |
| `test_hcp_list_scope_unknown_rejected` | Unknown scope returns HTTP 400 |
| `test_hcp_detail_scope_management_gate` | Management detail is returned with management scope and returns 404 without it |

They issue GET requests. Do not replace the selection with the full plugin
suite: other IQE tests create sources, upload reports, change settings, or
otherwise write persistent test data.

## Prerequisites

- Linux/amd64 host with Podman; the pinned IQE Core image is `linux/amd64`.
- A pullable IQE Core image and public PyPI. The runs below use the fork's
  mirror, `quay.io/pgarciaq/iqe-core@sha256:a12d3efd…` (private: `podman login
  quay.io` with a robot account that has pull access, or ask the maintainer).
  `quay.io/cloudservices/iqe-core` is not anonymously pullable, and the digest
  this page used to pin is gone from it — see the pin section below.
- Local source checkouts for `iqe-cost-management-plugin`,
  `iqe-ros-ocp-plugin`, `iqe-sources-plugin`, `iqe-platform-ui-plugin`,
  `iqe-rbac-plugin`, `iqe-report-portal-plugin`, `iqe-settings-plugin`,
  `iqe-bindings`, and `iqe-service-accounts-plugin`.
- The local Nise fork, with its `5.4.0` tag available. The Cost Management
  plugin pins `koku-nise==5.4.0`; do not install the current Nise working tree
  if it is at another version. **Exception (#919, 2026-11-24; SHA advanced
  2026-11-25):** runs that need features past the pinned version — notably
  `OCPVirtualMachineGenerator` (the `ocp_report_ros_vm.yml` and
  `ocp_report_ros_complete.yml` templates) — use the fork at the pinned SHA
  `65192c994d615d515a97c8e5eff2981052a89fa1` (supersedes
  `9c35c0fee815abd40c869003350a027b0ebe4277`, the #894/#919 lineage, and
  carries #928/#931: ros-\* files omitted without a ROS mode, the storage
  file's `cm-openshift-storage-usage-` identity). A fixed SHA, not a
  moving branch — the same reproducibility discipline as the tag pin. The
  plugin pin itself moves to a published version at the upstreaming phase; no
  fork tag exists that carries the VM generator (verified: upstream tags
  5.4.2–5.4.5 predate it).
- For SNO execution: read the linked SNO operations guide, connect VPN/start
  sshuttle, and verify `oc whoami` before continuing. The SNO API must have
  management-scope recommendation data for the list/detail checks not to skip.

The image is `iqe-core==26.10.07.0`, pinned by manifest digest:

```bash
# The cloudservices digest this page pinned on 2026-10-22
# (sha256:2380a23a…) and its tag 26.10.07.0 now return `manifest unknown`, and
# anonymous pulls of that repo are `unauthorized`; its :latest has since moved
# to v26.11.19.0, which nothing below was validated against. This mirror serves
# the exact image the runs below used (image ID 8282441c4c82…).
CORE_IMAGE='quay.io/pgarciaq/iqe-core@sha256:a12d3efd80d532b0c5797107c96d4352cc85500b2c12d97b0e42f410d35cf6c3'
podman login quay.io   # robot account with pull access to the mirror
podman pull "$CORE_IMAGE"
```

Quay availability without VPN depends on the host's registry access; do not
assume it from the fact that Nexus is not used. The mirror is private — do not
assume anonymous access to it either.

## Vault SSO for this targeted run

Vault SSO is **not** required by these HCP API tests. The IQE Core image's
global defaults enable `IQE_VAULT_LOADER_ENABLED`, which starts Vault OIDC
authentication during runner startup. The broader QE suites use Vault for
stage/prod user credentials and cloud-service secrets; these tests use the
local test identity below and make read-only API requests.

Disable the loader only for this local, targeted run by passing
`DYNACONF_IQE_VAULT_LOADER_ENABLED=false` to the IQE command. This leaves
unrequested Vault-backed settings unavailable (IQE may warn about them). Do not
use this override for tests that need those secrets.

## Prepare the local source tree

Set `IQE_SRC_ROOT` to the directory containing the IQE checkouts. Make a
temporary snapshot so package builds cannot modify the original clones. The
Nise snapshot must be checked out at the pinned tag:

```bash
IQE_SRC_ROOT="$HOME/dev/koku"
STAGE="$(mktemp -d /tmp/iqe-hcp-src.XXXXXX)"
set -euo pipefail

for repo in iqe-cost-management-plugin iqe-ros-ocp-plugin \
            iqe-platform-ui-plugin iqe-rbac-plugin iqe-report-portal-plugin \
            iqe-settings-plugin iqe-bindings iqe-service-accounts-plugin; do
  git clone --quiet --local --no-hardlinks "$IQE_SRC_ROOT/$repo" "$STAGE/$repo"
done
if [[ -d "$IQE_SRC_ROOT/iqe-sources-plugin/.git" ]]; then
  git clone --quiet --local --no-hardlinks \
    "$IQE_SRC_ROOT/iqe-sources-plugin" "$STAGE/iqe-sources-plugin"
else
  # This private checkout may require VPN. Pre-stage it before disconnecting.
  git clone --quiet --depth 1 \
    https://gitlab.cee.redhat.com/insights-qe/iqe-sources-plugin.git \
    "$STAGE/iqe-sources-plugin"
fi
git clone --quiet --local --no-hardlinks --branch 5.4.0 --single-branch \
  "$IQE_SRC_ROOT/nise" "$STAGE/nise-5.4.0"
```

If a required private checkout is missing, obtain it through the approved
internal source path before disconnecting from VPN. Do not substitute an
upstream PyPI package for the local Nise fork.

## Start an isolated runner

Create a temporary directory containing the `settings.local.yaml` and
`cost_management.local.yaml` shown below, then start the image with the source
and config directories mounted. `:Z` is needed on SELinux hosts; the runner
uses host networking so it can reach the host's `oc port-forward` listener.

```bash
CONFIG_DIR="$(mktemp -d /tmp/iqe-hcp-config.XXXXXX)"
# Save the settings.local.yaml from the next section to this directory first.
podman run -d --name iqe-hcp-runner --network host \
  -v "$STAGE:/source:ro,Z" \
  -v "$CONFIG_DIR:/iqe-local-config:ro,Z" \
  --entrypoint /bin/bash "$CORE_IMAGE" -lc 'sleep infinity'

# Copy the read-only mount to the container's writable temp area. Hatch may
# generate a version file while building some local plugin wheels.
podman exec iqe-hcp-runner /bin/bash -lc \
  'mkdir -p /tmp/iqe-src && cp -R /source/. /tmp/iqe-src/'
```

Install internal packages from those local copies with dependency resolution
disabled, and explicitly direct public packages to PyPI:

```bash
podman exec -e PIP_INDEX_URL=https://pypi.org/simple \
  -e UV_INDEX_URL=https://pypi.org/simple \
  iqe-hcp-runner /bin/bash -lc '
    set -e
    P=/iqe_venv/bin/python
    $P -m pip install --index-url https://pypi.org/simple hatchling hatch-vcs
    $P -m pip install --index-url https://pypi.org/simple \
      --no-deps --no-build-isolation \
      /tmp/iqe-src/iqe-bindings \
      /tmp/iqe-src/iqe-platform-ui-plugin \
      /tmp/iqe-src/iqe-report-portal-plugin \
      /tmp/iqe-src/iqe-service-accounts-plugin \
      /tmp/iqe-src/iqe-rbac-plugin \
      /tmp/iqe-src/iqe-settings-plugin \
      /tmp/iqe-src/iqe-cost-management-plugin \
      /tmp/iqe-src/iqe-sources-plugin \
      /tmp/iqe-src/nise-5.4.0 \
      /tmp/iqe-src/iqe-ros-ocp-plugin
  '

podman exec -e PIP_INDEX_URL=https://pypi.org/simple \
  -e UV_INDEX_URL=https://pypi.org/simple \
  iqe-hcp-runner /bin/bash -lc '
    /iqe_venv/bin/python -m pip install --index-url https://pypi.org/simple \
      openshift statsmodels wait_for PyGithub python-sketch \
      axe-playwright-python widgetastic.patternfly5 pypdf faker \
      pytest-lazy-fixture tenacity nulltype reportportal-client xmltodict \
      pytest-reportportal tfacon google-api-python-client google-auth msal \
      slack-sdk splunk-sdk azure-identity==1.25.3 azure-mgmt-core==1.6.0 \
      azure-mgmt-costmanagement==5.0.0 azure-storage-blob \
      google-cloud-storage google-cloud-bigquery
  '
```

These are the declared public dependencies used by the selected plugin set;
the Nise cloud-provider SDKs are included so its distribution dependencies are
present as well. Do not let pip fall back to the image's Nexus index. The full
source-plugin dependency graph is not guaranteed to resolve this way:
`openapi-validator` is an internal dependency absent from public PyPI and the
local checkouts. It is used by the source plugin's own OpenAPI tests, not by
the three HCP tests listed above. This runbook does not cover the source plugin
suite or claim a fully resolved environment for every IQE test.

## Configure the API target

Create `$CONFIG_DIR/settings.local.yaml` and substitute the identity for the
test tenant available on the target cluster. IQE Core 26.10 uses the nested
`attributes` / `auth` user format; this non-secret example targets the standard
on-prem development tenant. The password is required by the IQE user model but
is unused for `default_auth_type: identity`:

```yaml
cost_onprem:
  default_user: default
  cost_management:
    local_sources: false
    use_sources: false
    wait_with_nise: false
  main:
    hostname: "127.0.0.1:18484"
    scheme: http
  http:
    default_auth_type: identity
  users:
    default:
      attributes:
        type: User
        account_number: "10001"
        org_id: "1234567"
        email: admin@example.com
        first_name: User
        last_name: Dev
        is_active: true
        is_org_admin: true
        is_internal: false
        locale: en_US
      auth:
        username: admin
        password: local-test-unused
        user_id: "10001"
      entitlements:
        cost_management:
          is_entitled: true
```

The Cost Management plugin's own config overrides the global API host, so also
create `$CONFIG_DIR/cost_management.local.yaml`:

```yaml
cost_onprem:
  main:
    hostname: "127.0.0.1:18484"
    scheme: http
  service_objects:
    koku:
      config:
        hostname: "127.0.0.1:18484"
        port: ""
        scheme: http
  http:
    default_auth_type: identity
```

Without this plugin-specific file, its bundled default points to
`localhost:8000`, not the port-forward below.

**The env name must match a top-level key in `$IQE_ADDITIONAL_CONF_PATH`.** The
blocks above are `cost_onprem`, so every command on this page runs with
`ENV_FOR_DYNACONF=cost_onprem` — the prebuilt `/iqe-local-config` on the lab
runner uses the same key. A value that names no block (`local`, for instance)
loads nothing: Dynaconf falls back to its packaged `default` profile,
`application.config.current_env` is not in `ROS_NATIVE_ENVS`, and every guarded
test **skips** with `Requires ROS-OCP native engine`, exit code 0, in well under
a second. An all-skipped, sub-second run is this mismatch, not a target without
the native engine: compare `ENV_FOR_DYNACONF` with the YAML key before reading
the skip as a limitation. Tests that are not native-guarded instead reach
fixture setup and fail there on the packaged profile — observed on the lab
runner as 14 failures in 1.3s, `5 validation errors for ExplicitUser` on
`attributes.email`, `attributes.first_name`, `attributes.last_name`,
`attributes.locale` and `auth.user_id`, against hostname
`console.redhat.com`, org `default_principal` and account `5410155`.

The current IQE Core also warns that `settings.local.yaml` looks like plugin
settings and that `cost_management.local.yaml` sits in the core conf folder;
the warnings are noise here — the files load from `IQE_ADDITIONAL_CONF_PATH`
in the profile the env var names.

In a separate terminal, forward the ROS API service. Use the service/namespace
for the target environment if they differ:

```bash
oc port-forward -n cost-onprem svc/cost-onprem-ros-api 18484:8000
```

## Run only the HCP management-scope tests

```bash
podman exec \
  -e ENV_FOR_DYNACONF=cost_onprem \
  -e IQE_ADDITIONAL_CONF_PATH=/iqe-local-config \
  -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false \
  iqe-hcp-runner \
  /iqe_venv/bin/iqe tests plugin ros_ocp \
  /iqe_venv/lib64/python3.12/site-packages/iqe_ros_ocp/tests/rest/test_hcp_recommendations.py \
  -p iqe_ros_ocp \
  -k 'test_hcp_list_scope_management or test_hcp_list_scope_unknown_rejected or test_hcp_detail_scope_management_gate'
```

The explicit file argument is intentional. In the inspected local plugin
checkout, running `-k` against the whole plugin also collected unrelated
`test_boxplots.py` (unresolved conflict marker) and
`test_gpu_recommendations.py` (missing `RECOMMENDATIONS` import), preventing
collection. The command above selected and ran the three HCP tests: **3 passed,
5 deselected**. Do not infer success from a preflight GET or collection alone.

**If collection dies with a circular import** — `ImportError: cannot import
name 'OCPDetailsView' from partially initialized module
'iqe_cost_management'` — the `-p iqe_ros_ocp` in the command above is what
prevents it; keep it. The current `iqe_cost_management` re-exports ROS constants
from `iqe_ros_ocp.fixtures.constants`, while `iqe_ros_ocp/__init__.py` imports
`iqe_cost_management`; loading the ROS package first breaks the cycle. Verified
2026-12-05 with the Batch G pins, where a bare `iqe tests plugin ros_ocp <file>`
failed at collection.

## RBAC-scoped tests — real grants through the gateway (validated 2026-11-22, #913)

The tests above run with an org-admin identity. To exercise **RBAC scoping**
(the layer in-repo tests mock — real grants narrowing what the API returns),
the lab needs three pieces beyond the standard run:

1. **RBAC enforcement on the ros-api**: `RBAC_ENABLE=true` on the
   `cost-onprem-ros-api` deployment. Without it the API ignores permissions
   entirely and every scoped test trivially passes against unscoped data.
2. **`ROLE_CREATE_ALLOW_LIST=cost-management` on the rbac-api**: unlocks
   role and group creation through the standard RBAC v1 API for the
   `cost-management` application. Tests provision their own scoped grants
   (group + role + principal) and clean them up — no seed data.
3. **A second port-forward for the rbac-api** (e.g. `18485 →
   svc/cost-onprem-rbac-api 8000`) and `RBAC_API_URL=http://127.0.0.1:18485`
   in the runner environment so tests can manage fixtures.

The fixture pattern (see `test_pvc_list_project_scoped`,
`test_fleet_heatmap_node_scoped`, and `test_container_detail_tenant_isolation`
in `iqe_ros_ocp/tests/rest/test_hcp_recommendations.py`): create a group with
a role granting a scoped permission (e.g. `openshift.project:read` on specific
cluster/project UUIDs), send an `x-rh-identity` carrying the group's principal,
assert the API narrows to the granted scope, then delete the group.

**The platform-default constraint — and the service-account exemption (#920):** the insights-rbac "Default access" group grants every **user** principal `openshift.cluster:*` and `aws.account:*`, so the cluster dimension cannot narrow for user identities. **Service-account principals get no default groups at all** (`service-account-<uuid>` username pattern; the identity carries `type: ServiceAccount` + `service_account_id`) — a scoped grant on a service-account identity fully narrows the cluster dimension, live-verified end-to-end (#920's close record; the fixture pattern with payloads is on #925).

**Any test that asserts a *denial* needs a service-account identity, whatever the
dimension.** A user principal's default `openshift.cluster:*` keeps every cluster in
the org visible, so a node-only or project-only grant on a user still serves the
whole org's rows: on 2026-12-05 a `cost-management:openshift.node:read` grant on a
user identity returned **64 namespace rows and 505 container rows**, and the
"node-only" pin could only fail. Moving the same grant to a service-account
principal made the deny legs green (`#1020`). Allow-side legs pass either way — which
is exactly why the fixture must be an SA, or the deny leg silently tests nothing.

Three mechanics the #1020/#1029/#1030 runs established:

- **Provision through the RBAC API, not `application.rbac`.** On a local target the
  plugin's `application.rbac` service object still resolves the *cloud* RBAC host.
  Use `RBAC_API_URL` (e.g. `http://127.0.0.1:18485`) with an org-admin
  `x-rh-identity` for role/group/principal create and delete.
- **Order matters for SAs:** call `/api/rbac/v1/access/?application=cost-management`
  as the SA *before* adding it to a group. The group-principal path creates an
  unknown principal as a regular user, which would hand it the platform defaults.
- **Group role-add payload is a list of UUID strings:** `{"roles": ["<uuid>"]}`. The
  `{"roles": [{"uuid": "<uuid>"}]}` object form is rejected by this RBAC build with
  `400 Must be a valid UUID` (`source: roles.0`).

**Identity-bearing legs call ros-api directly.** The gateway derives identity from
its own token and ignores a client-supplied `x-rh-identity`, so scoped assertions
hit the ros-api forward (`18484`) with `requests` and the encoded identity header —
the same path `test_hcp_recommendations.py` uses. Route through the gateway only for
legs that test the gateway itself.

The lab state (enforcement on, allow-list, fixture group) is recorded in the cluster's `ACCESS.md`. Reference close-outs: #913, #920; the arm64 insights-rbac build note lives there too (the published image is amd64-only; the arm64 build is a lab artifact).

## DB-direct fixture seeding — the multi-match alias tests (#949)

`test_cluster_alias_multi_match.py` (the #947/#949 union + RBAC-intersection
pins) needs a **same-prefix cluster pair** with rows in the recommendation
tables — a fixture no environment has naturally (the #799 parity suite is
discovery-based and skips multi-match aliases). The test seeds it directly
into the lab DB; the run needs one more port-forward and one more package:

1. **A DB port-forward** to the lab Postgres:
   ```bash
   oc port-forward -n cost-onprem pod/cost-onprem-database-0 15432:5432
   ```
   The forwarded connection lands as the pod's loopback, where pg_hba is
   `trust` — **no password** (off-loopback sources are password-enforced;
   both probed 2026-11-26). If the local 15432 is taken (the koku test DB
   convention), forward another port (e.g. 15433) and pass
   `IQE_ROS_DB_DSN=postgresql://ros_user@127.0.0.1:15433/costonprem_ros`.
   The runner's host networking reaches the host's forwarded port.
   **`IQE_ROS_DB_DSN` is required — there is no default** (since #955): 15432
   is the koku *test*-DB convention, and a default that reaches a different
   database seeds rows the API under test never reads, which then looks like
   a product bug. Unset ⇒ the test skips with this pointer.
2. **psycopg2-binary** in the runner (not in the base image):
   ```bash
   podman exec -e PIP_INDEX_URL=https://pypi.org/simple <runner> \
     /iqe_venv/bin/python -m pip install --index-url https://pypi.org/simple psycopg2-binary
   ```
3. **Run the test** (with the API, RBAC, and DB port-forwards all up):
   ```bash
   podman exec -e ENV_FOR_DYNACONF=cost_onprem -e IQE_ADDITIONAL_CONF_PATH=/iqe-local-config \
     -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false \
     -e RBAC_API_URL=http://127.0.0.1:18485 \
     -e IQE_ROS_DB_DSN=postgresql://ros_user@127.0.0.1:15433/costonprem_ros \
     <runner> /iqe_venv/bin/iqe tests plugin ros_ocp \
     /iqe_venv/lib64/python3.12/site-packages/iqe_ros_ocp/tests/rest/test_cluster_alias_multi_match.py
   ```
   The run takes ~40–60s: both tests poll until the seeded clusters clear the
   API's per-org cluster cache (`ROS_CLUSTER_CACHE_TTL`, default 30s) before
   asserting. A deployment that raises that TTL needs the same value exported
   to the test.

**Skip semantics by design:** an unreachable DB, a missing driver, or a seed
failure (schema drift after a backend migration) skips the test with a
pointer here — the seed is fixture infrastructure, while the API assertions
still fail on product breakage. When a migration touches
`node_recommendations`, `node_gpu_timeslicing_recommendations`,
`gpu_mig_recommendation_sets`, or `clusters`, resync the seed SQL in the
test's `_seed_multi_match_pair`.

**Stale fixtures and the seed org (pagination harness, #1124).** A killed run
(Ctrl-C, timeout, pod restart) leaves its `iqe-` cluster and rows behind. On the
first DB connection of a run, the pagination harness deletes any `iqe-` cluster
whose `last_reported_at` is older than two hours, together with every row that
cluster owns, and logs `swept N stale iqe- fixture cluster(s)`; a concurrent
run's younger fixture is untouched, and a clean DB costs one query and an INFO
line. The seeded org comes from `IQE_ROS_ORG_ID` (default `1234567`) and must
match the identity the run authenticates as; the target org also needs an
`rh_accounts` row and at least one row per cloned table, or the seed skips.

The test combines this seeding with the #925 service-account pattern (the
RBAC-scoped section above) for the intersection leg; its RBAC grant and DB
rows are per-run unique and torn down on exit (verified: zero residue,
2026-11-26 and 2026-11-27). Validated live 2026-11-27: **2 passed** on the
batch-A backend (`batcha-202611270108`, #951 + #956 + #953 + #954), twice in
a row with a warm cluster cache — and **failing on the right legs** against
the previous tag `branch-202611261759`: `%` matched the fixture pair,
`_` matched the `-` in the alias, and an uppercase UUID returned rows on
`/nodes` while the GPU surfaces returned none.

## The cluster-filter matrix — batch E + batch G across the gateway (#962 + #971)

`test_cluster_filter_matrix.py` is the IQE counterpart to the in-repo matrices
(`internal/api/filter_contract_matrix_test.go`,
`cluster_filter_modes_matrix_test.go`, `cluster_filter_detail_matrix_test.go`).
The in-repo pin runs handlers against real PostgreSQL with a **mocked** RBAC
layer and an org_admin identity; this file crosses the deployed gateway and
resolves a **real** RBAC grant, which is the drift class #911 keeps finding.

It seeds its own four clusters per run (two sharing a `prod` substring, one
mixed-case alias, one the partial grant may not read) and clones one real row
per surface onto each — so it needs the #949 setup above: **DB port-forward,
`IQE_ROS_DB_DSN`, psycopg2-binary**.

Two more pieces are needed for this file:

1. **The gateway and a JWT.** The gateway derives identity from its own
   Keycloak token and **ignores** a client-supplied `x-rh-identity` (verified
   live 2026-11-29: a bogus `org_id` header still returned the JWT org's
   rows). Mint one with the operator client-credentials grant:
   ```bash
   oc port-forward -n keycloak svc/keycloak-service 18080:8080
   oc get secret keycloak-client-secret-cost-management-operator -n keycloak \
     -o jsonpath='{.data.CLIENT_SECRET}' | base64 -d
   oc port-forward -n cost-onprem svc/cost-onprem-gateway 18488:80
   ```
   Export `IQE_ROS_KEYCLOAK_TOKEN_URL` (the realm's token endpoint),
   `IQE_ROS_OPERATOR_CLIENT_SECRET`, and `IQE_ROS_GATEWAY_URL`. A pre-minted
   token works too (`IQE_ROS_GATEWAY_TOKEN`), which is what a run with no
   Keycloak forward needs.
2. **The ros-api forward for the RBAC legs.** `18484` (above) — the per-run
   service account's `x-rh-identity` cannot be carried through the gateway, so
   the partial-grant legs call ros-api directly. The grant is still real (RBAC
   API, `RBAC_API_URL`), so the leg exercises the identity→cluster resolution
   the in-repo mocks cannot.

```bash
podman exec -e ENV_FOR_DYNACONF=cost_onprem -e IQE_ADDITIONAL_CONF_PATH=/iqe-local-config \
  -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false \
  -e RBAC_API_URL=http://127.0.0.1:18485 \
  -e IQE_ROS_DB_DSN=postgresql://ros_user@127.0.0.1:15433/costonprem_ros \
  -e IQE_ROS_GATEWAY_URL=http://127.0.0.1:18488 \
  -e IQE_ROS_KEYCLOAK_TOKEN_URL=http://127.0.0.1:18080/realms/cost-management/protocol/openid-connect/token \
  -e IQE_ROS_OPERATOR_CLIENT_SECRET=<secret> \
  <runner> /iqe_venv/bin/iqe tests plugin ros_ocp \
  /iqe_venv/lib64/python3.12/site-packages/iqe_ros_ocp/tests/rest/test_cluster_filter_matrix.py
```

Validated live 2026-11-29: on `469acf25` the matrix alone ran **32 passed, 1
skipped** (33 legs); after #982 landed it is **33 passed, 0 skipped** (123s),
and the reconciled `test_filters.py` collision leg passes in the same run. The
pass count is per leg, not a blanket claim — the file covers node identity
(#958), literal user values and the single wildcard (#957), one term
vocabulary and its shared 400 — on the list surfaces *and* on the detail,
history and savings routes (#959) — the alias union on the snapshot summary
(#963), the GPU history union and the one-cluster hourly rule (#964), the
detail family and VM history (#967), `filter[exact:cluster]` binding the whole
alias on the six F1 readers (#968/#969), and the `exclude`/`exact` collision.

**The former skip is a fixed product defect, kept as a regression pin.**
`test_958_gpu_detail_case_variant_with_digests_is_404` covers the GPU detail's
live fallback, which runs only when the persisted lookup misses — so it needs a
node that exists *only* as digests (the fixture clones one
`gpu_container_digests` row per cluster at today's midnight). Against the
pre-#982 image it fails with `got 200`; against the fix it passes. Keep the
seed when resyncing: without a digest for that node the leg would pass
vacuously.

A surface whose table holds nothing to clone is skipped with a named reason,
never silently passed; resync the seed SQL when a migration touches any table
listed in the file's `_ROW_SEEDS` / `_EXPLICIT_SEEDS`.

## Running cost_management-plugin tests (the koku-api base)

The cost_management plugin's package conftest has session-scoped autouse
fixtures that probe **koku-api** routes (`/exchange-rates/`); the default
local config points the shared client at the ROS API (18484), which 404s
them. For files under `iqe_cost_management/`, run with a koku-api-pointed
config variant and the koku-api port-forward:

```bash
# port-forward: 18000 -> svc/cost-onprem-koku-api 8000
# inside the runner (root, once):
cp -r /iqe-local-config /iqe-koku-config
sed -i 's/127.0.0.1:18484/127.0.0.1:18000/' /iqe-koku-config/*.yaml
chmod -R a+rX /iqe-koku-config
# then per-run:
podman exec -e ENV_FOR_DYNACONF=cost_onprem -e IQE_ADDITIONAL_CONF_PATH=/iqe-koku-config \
  -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false iqe-<runner> \
  /iqe_venv/bin/iqe tests plugin ros_ocp \
  /iqe_venv/lib64/python3.12/site-packages/iqe_cost_management/tests/rest_api/v1/<file>.py
```

Direct-masu tests (e.g. the #918 effective-rates pins) additionally need
`18042 -> svc/cost-onprem-koku-masu 8000` and reach the endpoint with raw
requests (validated 2026-11-24, #918).

## Cleanup

Stop the port-forward with Ctrl-C, then remove the temporary runner:

```bash
podman rm -f iqe-hcp-runner
```

After confirming they are the temporary paths created for this run, remove
`$STAGE` and `$CONFIG_DIR` if they are no longer needed. The pulled image can
remain cached for later Nexus-free runs. Do not remove other containers or
user source checkouts as part of cleanup.

## Related

- [SNO Cluster Operations](../agents/sno-cluster-operations.md) — VPN,
  sshuttle, and cluster access prerequisites.
- [IQE requirement registration](iqe-requirements-registration.md) — plugin
  requirement metadata and CI filtering.
- [Spike #698](https://github.com/pgarciaq/ros-ocp-backend/issues/698) —
  feasibility evidence and the current test result.

## Local API target (no cluster) — validated 2026-11-14

The SNO port-forward is not required: the runner can target a **local
rosocp API**. Validated with the read-only list tests
(`test_container_filter_engine`, `test_namespace_filter_engine` both
PASSED against a locally-run API seeded via SQL).

### Stand up the target

```bash
podman run -d --name iqe-local-pg -p 15432:5432 -e POSTGRES_PASSWORD=postgres postgres:16-alpine
make build   # bin/rosocp
DB_HOST=localhost DB_PORT=15432 DB_USER=postgres DB_PASSWORD=postgres \
  bin/rosocp db migrate up
DB_HOST=localhost DB_PORT=15432 DB_USER=postgres DB_PASSWORD=postgres \
  API_PORT=8000 bin/rosocp start api   # background
```

Seed the IQE tenant (org `1234567`) via SQL: `rh_accounts`, `clusters`,
`org_container_keys` + `recommendation_sets`, `org_namespace_keys` +
`namespace_recommendation_sets`. For the engine-filter and
variation-sort tests the seed needs **both engines and all three
terms** per identity, and the per-row `variation_cpu_request_pct` /
`variation_memory_request_pct` columns (the list's nested
`variation.requests.*.amount` serializes from those, not the
precomputed `*_variation_*` alias columns used for sorting).

### Configuration differences from the SNO run

- **Env name must match a top-level key in `$IQE_ADDITIONAL_CONF_PATH`**
  (`ENV_FOR_DYNACONF=cost_onprem` here): the tests' `_requires_ros_native`
  guard skips unless the env name is in `("cost_onprem", "stage",
  "stage_proxy", "clowder_smoke")`. This target and the prebuilt
  `/iqe-local-config` use `cost_onprem:`; a block authored as `local:` would
  need `ENV_FOR_DYNACONF=local`. An all-skipped run that finishes in well under
  a second with `Requires ROS-OCP native engine` is this mismatch, not a target
  without the native engine — compare the env value with the YAML key (see
  [Configure the API target](#configure-the-api-target)).
- **The plugin host override must target `service_objects.koku.config`**
  in `cost_management.local.yaml` — the plugin default's
  `hostname: "@jinja {{ main.get('ONPREM_KOKU_HOSTNAME') }}"` renders
  to the literal string `None` when the var is unset and SHADOWS any
  `main.hostname` override (the service config is a ChainMap with the
  service-object entry first):

  ```yaml
  cost_onprem:
    service_objects:
      koku:
        config:
          hostname: "127.0.0.1:8000"
          scheme: http
    http:
      default_auth_type: identity
  ```

- The plugin file must be named **`cost_management.local.yaml`**
  (literally `{plugin}.local.yaml`) — the loader ignores other names. The same
  applies to the ROS plugin: a test that reads `application.ros_ocp.rest_api_address`
  (the served-spec guards, `test_apispec.py`, the history tests) resolves it from
  the **`ros_ocp_api`** REST client, whose `cost_onprem` default is
  `hostname: "@jinja {{ main.get('ONPREM_KOKU_HOSTNAME') }}"` — also `none` when the
  var is unset, even with `main.hostname` set. Without
  `ros_ocp.local.yaml` those tests fail with
  `HTTPSConnectionPool(host='none', port=443)`, which reads like a down target:

  ```yaml
  cost_onprem:
    service_objects:
      ros_ocp_api:
        config:
          hostname: "127.0.0.1:8000"
          port: ""
          scheme: http
  ```

  A `koku`-only config is enough for the tests that go through `call_api`; the
  spec/history tests need this second override.
- The config directory must be readable by the container's non-root user
  (UID 1001 in the runner image). A bind mount owned by another UID fails at
  collection with `PermissionError: … /iqe-local-config/settings.local.yaml`;
  `podman cp` the two or three YAML files into the container instead.
- The global `settings.local.yaml` keeps the identity (the same tenant
  as the seed).

### Scope notes (honest limits)

- The **variation-ordering** IQE tests skip their ordering assertion by
  design in the default projection (the list projects `short_term` +
  `cost`; the assertion reads `medium_term...variation`): verify the
  ordering directly with `filter[term]=medium` + `order_by=<variation>`
  + `order_how=desc` and check descending distinct values. The tests'
  contract part (the API accepts variation order_by keys) still runs.
- Write-path fixtures (sources creation, report upload) need the
  sources service object overridden too and the full ingestion stack —
  out of the read-only scope; they ERROR on the un-overridden
  `cost_management_sources` host.
- Tag-filter tests skip without seeded `resolved_tags`.

## RBAC error-injection tests — the stub and the twin (validated 2026-11-25, #921)

The #532/#543/#546 error-semantics legs run against a **ros-api twin** whose
`RBACHOST` points at a **stub** impersonating insights-rbac with controllable
failure modes. The normal path is untouched.

Deploy (on the hypervisor, from a ros-ocp-backend checkout):

```bash
cd docs/testing/rbacstub && bash deploy.sh
# wait for both rollouts, then port-forward:
oc -n cost-onprem port-forward svc/cost-onprem-ros-api-rbacstub 18486:8000 &
oc -n cost-onprem port-forward svc/cost-onprem-rbacstub 18487:8080 &
# laptop: ssh -N -L 18486:localhost:18486 -L 18487:localhost:18487 <hypervisor>
```

- **18486** — the twin (generated from the live ros-api deployment with three
  deltas: `RBACHOST` → the stub, `ROS_RBAC_CACHE_TTL=300`, an extra
  `rbacstub-twin=true` label for its Service). The helm labels are kept
  deliberately: the namespace's NetworkPolicies (`cost-onprem-rbac-api-access`,
  `cost-onprem-masu-access`) admit pods by component label — relabeling breaks
  the twin's rbac and masu access.
- **18487** — the stub's control endpoint (`PUT /__control/mode`, `GET
  /__control/hits`, `PUT /__control/reset`; modes: normal, error-first-429,
  error-first-408, error-page2-429, truncated, deny-403).

Run:

```bash
podman exec -e ENV_FOR_DYNACONF=cost_onprem -e IQE_ADDITIONAL_CONF_PATH=/iqe-local-config \
  -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false iqe-913-runner \
  /iqe_venv/bin/iqe tests plugin ros_ocp \
  /iqe_venv/lib64/python3.12/site-packages/iqe_ros_ocp/tests/rest/test_rbac_error_semantics.py \
  -p iqe_ros_ocp
```

The tests self-skip with a pointer here when the twin or stub is unreachable.
**The drift chore**: the twin is generated from the live deployment — re-run
`deploy.sh` whenever the main ros-api image changes to refresh the twin (the
tests cannot detect a stale twin: the ros-api exposes no build/commit on any
served surface).

## HCP advisory tests — the sleep-advisory fixture (validated 2026-11-25, #925)

The #791 visibility leg and the #845 shifted-schedule pin run against the lab's
sleep-advisory fixture: two HC pairs (aligned + timezone-shifted) refreshed via
nise payloads and a correlator trigger. The fixture recipe, the cluster UUIDs,
the shifted schedule seed, and the 24-hour expiry chore live in the lab
ACCESS.md ("HCP advisory fixture for #925").

Run:

```bash
podman exec -e ENV_FOR_DYNACONF=cost_onprem -e IQE_ADDITIONAL_CONF_PATH=/iqe-local-config \
  -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false iqe-913-runner \
  /iqe_venv/bin/iqe tests plugin ros_ocp \
  /iqe_venv/lib64/python3.12/site-packages/iqe_ros_ocp/tests/rest/test_service_account_rbac_scoping.py \
  -p iqe_ros_ocp
```

The advisory tests self-skip with a pointer here when the fixture is absent or
expired. The RBAC scoping legs need the 18485 rbac-api port-forward as well.

## The VM run-clock pin — a processor outcome, not an API mock (#1013)

`test_vm_run_clock_window.py` pins the served half of #1013: VM term windows
end on the **run clock**, not on the VM's newest digest. The in-repo test
(`librobne/vm/vm_recommender_run_clock_test.go`) covers the helper; only a real
processor run shows the served list, because the engine writes
`vm_recommendations`.

The fixture drives the deployed processor end to end (per-run synthetic
cluster, torn down in `finally`):

1. writes a VM CSV with one **fresh** VM (20 daily digests ending today) and one
   **stale** VM (20 daily digests ending 20 days ago);
2. uploads it to the `ros-data` bucket and mints an in-cluster presigned URL
   (`ROS_CSV_ALLOWED_HOSTS` admits the MinIO service host, not the forwarded one);
3. publishes an `hccm.ros.events` message with `manifest_id`,
   `expected_files` and `object_keys` — all three matter: without
   `object_keys` the manifest key mixes the presigned query string in and the
   file never reaches `done`; without `manifest_id` the recommendation engine is
   never dispatched;
4. seeds a `clusters` row so `filter[cluster]` resolves and the alias renders;
5. polls the ros-api list until the fresh VM appears, then asserts the served
   row set.

The stale VM is chosen so the **pre-#1013 window would have qualified**: 20
digest days, and the longest default term looks back 30 days with a 15-day
minimum. If the fixture ever drifts (a shorter stale span), the pre-fix build
would also produce nothing and the denial assertion stops proving anything —
the test therefore asserts the fixture's own digest bounds before asserting the
absence.

Setup is the #949 DB path plus `oc` (kubeconfig copied into the runner) and
MinIO/Kafka reachability through it:

```bash
oc port-forward -n cost-onprem pod/cost-onprem-database-0 15432:5432 &
podman cp ~/.kube/config <runner>:/tmp/kubeconfig
podman exec -e ENV_FOR_DYNACONF=cost_onprem -e IQE_ADDITIONAL_CONF_PATH=/iqe-local-config \
  -e DYNACONF_IQE_VAULT_LOADER_ENABLED=false -e RBAC_API_URL=http://127.0.0.1:18485 \
  -e KUBECONFIG=/tmp/kubeconfig \
  -e IQE_ROS_DB_DSN=postgresql://ros_user@127.0.0.1:15432/costonprem_ros \
  <runner> /iqe_venv/bin/iqe tests plugin ros_ocp \
  /iqe_venv/lib64/python3.12/site-packages/iqe_ros_ocp/tests/rest/test_vm_run_clock_window.py \
  -p iqe_ros_ocp
```

Optional knobs (defaults match the SNO lab): `IQE_ROS_API_URL`
(`http://127.0.0.1:18484/api/cost-management/v1`), `IQE_ROS_ORG_ID`
(`1234567`), `IQE_ROS_K8S_NAMESPACE` (`cost-onprem`),
`IQE_ROS_KAFKA_NAMESPACE` (`kafka`), `IQE_ROS_KAFKA_POD`,
`IQE_ROS_KAFKA_PRODUCER`, `IQE_ROS_MINIO_BUCKET` (`ros-data`),
`IQE_ROS_MINIO_INTERNAL_URL` (`http://minio.cost-onprem.svc.cluster.local:9000`),
`IQE_ROS_MINIO_SECRET` (`cost-onprem-storage-credentials`), and
`IQE_ROS_VM_CLOCK_TOLERANCE_SECS` (`600`, the `last_recommended_at` tolerance).

**Skip vs fail.** Unreachable DB/MinIO/Kafka, no `oc` context, a missing
driver, or a CSV that never lands as digests ⇒ SKIP with this pointer (fixture
infrastructure). An empty list for a VM whose digests **did** land is the
product failure, and it fails.

Validated live 2026-12-05 on the arm64 SNO lab:

- `phase17-1119b-202612052242` (post-#1013, `a7e3d918`): **3 passed** in a row
  (13.3–19.0s), zero residue across `clusters`, `daily_vm_digests`,
  `vm_recommendations`, `report_file_status`;
- `pgarciaq-rosocp-superpowers-phase17-20261205-175518-29334d9` (pre-#1013
  parent of `71738ea9`, processor swapped in place): **1 failed** —
  `served ['iqe1013-fresh-…', 'iqe1013-stale-…']`, naming the stale VM and
  citing #1013. The processor and API deployments were restored afterwards.

The pin is processor-side: the API only reads `vm_recommendations`, so a
backend change to the engine needs no API redeploy to reproduce the difference.

## Settings-write legs need the field unlocked — the idle zombie threshold pin (#1010)

`test_idle_detection.py` pins the #1010 contract live: a stored
`zombie_cpu_millicores` / `zombie_peak_millicores` of 0 is accepted, reported by
GET, and **used** — it disables the p95/peak threshold branch, while the all-zero
rule keeps classifying a zero-usage container as zombie. The write legs skip when
the deployment locks those fields: a set `ROS_IDLE_*` variable makes every
settings write a `403` with `locked_fields` (ADR-0210), so a locked field cannot
be exercised at all. The SNO lab pins all eleven idle fields, so as shipped the
file reports **12 passed, 5 skipped** there.

Two legs:

- `test_idle_zombie_threshold_zero_roundtrip` — PUT 0/0 → 200 echoing 0, GET
  reporting 0, a negative value a 400 that persists nothing, and DELETE back to
  the deployment baseline.
- `test_idle_zombie_threshold_zero_disables_threshold_branch` — seeds a private
  cluster (`idle_cluster_support.py`) with a container at CPU P95 0 mC, peak
  5 mC, memory > 0, plus an all-zero container; asserts the served
  `category` / `idle_state` flips for the first and not the second, then that
  DELETE flips it back.

The fixture is required: the lab's only threshold-branch row (P95 0, peak 1–9,
memory > 0) is a **stale long-term** row that recalculation never rewrites, and
no **non-stale** row matches it, so a discovery-based leg would prove nothing.
The seeded cluster is enumerated by the same org recalculation the settings write
triggers; teardown deletes its rows from `recommendation_sets`,
`recommendation_history`, `namespace_recommendation_sets`, `org_container_keys`,
`daily_container_digests`, `workloads` (by cluster cascade) and `clusters`.

Unlock the two fields for the run and put them back afterwards. On this lab the
variables hold the compiled defaults (1 and 10), so removing and restoring them
changes nothing but the lock:

```bash
oc get deploy cost-onprem-ros-api -n cost-onprem \
  -o jsonpath='{range .spec.template.spec.containers[*]}{range .env[*]}{.name}{"="}{.value}{"\n"}{end}{end}' \
  | grep '^ROS_IDLE' | sort > /tmp/ros-api-idle-env-before.txt
oc set env deploy/cost-onprem-ros-api -n cost-onprem \
  ROS_IDLE_ZOMBIE_CPU_MILLICORES- ROS_IDLE_ZOMBIE_PEAK_MILLICORES-
oc rollout status deploy/cost-onprem-ros-api -n cost-onprem --timeout=600s
# ... run the file (setup is the #949 path: DB forward, IQE_ROS_DB_DSN, psycopg2) ...
oc set env deploy/cost-onprem-ros-api -n cost-onprem \
  ROS_IDLE_ZOMBIE_CPU_MILLICORES=1 ROS_IDLE_ZOMBIE_PEAK_MILLICORES=10
oc rollout status deploy/cost-onprem-ros-api -n cost-onprem --timeout=600s
oc get deploy cost-onprem-ros-api -n cost-onprem -o jsonpath='...' \
  | grep '^ROS_IDLE' | sort | diff /tmp/ros-api-idle-env-before.txt - && echo restored
```

Check `GET .../settings/idle-detection` before the run: with the two variables
removed, `locked_fields` loses exactly those names while the thresholds still
read 1 and 10.

**Skip vs fail.** Locked fields, an unreachable DB, or a missing driver ⇒ SKIP.
A recalculation that never flips the seeded row inside its timeout is the product
failure and fails, naming the rows it last saw.

Validated live 2026-12-06 on the arm64 SNO lab:

- only the two zombie fields unlocked: **15 passed, 2 skipped** (the
  cpu/memory lock guards), 38 s;
- all eleven fields unlocked: **17 passed**, 59 s;
- lab restored: **12 passed, 5 skipped**, `locked_fields` back to the same eleven
  names, thresholds back to 1/10, deployment env byte-identical to the capture;
- zero residue afterwards across `clusters`, `daily_container_digests`,
  `recommendation_sets`, `recommendation_history`, `workloads`,
  `org_container_keys`, and no stored idle settings row left behind.

Run against the pre-#1010 classifier 2026-12-06: `a7e3d918` (the deployed image's
source) with the idle-settings hunk of `87871368` reverse-applied, cross-built
for `linux/arm64` as
`quay.io/pgarciaq/ros-ocp-backend:prefix1010-202612060917` and swapped into
`cost-onprem-ros-api` — the recalculation runs inside the API process, so the
processor is untouched. Result: **1 failed, 14 passed, 2 skipped** in 327 s, and
the only failure is `test_idle_zombie_threshold_zero_disables_threshold_branch`:
`recalculation did not reach {'threshold-branch': 'not-zombie', …} within 300s`,
with every `threshold-branch` row still `('zombie', 'zombie')` while `all-zero`
stayed zombie as designed. The roundtrip leg passed, which is the expected
split — the defect was never in the GET path. The same file on the restored
image: **12 passed, 5 skipped**. Image, `ROS_IDLE_*` env and lock state were
restored byte-identically afterwards, and the failing run left no residue
either.

## The PVC quality pin compares short to short — storage stability needs a seeded previous row (#1031)

`test_pvc_quality.py` pins the #1031 defect live: `BuildPVCQualityRows` keeps
the **short**-term recommendation, but `ReadClusterOldPVCRecommendations` read
`term = 'medium'`, so every served `stability_pct` and
`recommendation_age_hours` compared two different windows.

The row cannot be produced through the API and the lab's own data cannot show
the bug: `pvc_recommendation_quality` is written by the engine, and each
recalculation overwrites the previous short row, leaving nothing to compare
against. So the leg seeds a private cluster (`pvc_quality_support.py`) with

- seven daily `daily_pvc_digests` rows per PVC (100 GiB capacity, 8 GiB peak —
  a usage ratio far below `oversized_threshold`, so the term classifies
  `oversized` and `recommended_bytes = peak × multiplier`), and
- the previous `pvc_recommendation_sets` rows for **both** terms, deliberately
  different in size and age: `pvc-stable` 20 GiB short / 40 GiB medium,
  `pvc-drift` 10 GiB short / 5 GiB medium, aged 30 h and 300 h;

then PUTs one PVC threshold to run the same org recalculation an operator's
settings change runs, polls `pvc_recommendation_quality` for the cluster, and
asserts the served row through `GET …/quality/pvcs?filter[project]=<namespace>`.
At the compiled 2× multiplier the two terms serve 0.80 / 0.40 (short) and
0.40 / 0.00 (medium), and the ages 30 h / 300 h name the row even if a tuned
multiplier makes the sizes coincide.

Prerequisites beyond the DSN in the #949 path:

- `ROS_THRESHOLD_RECALCULATION_ENABLED=true` — the PUT is the only entry point
  that runs the recalculation on demand;
- `days_to_full_alert` unlocked on `settings/pvc` — it is the trigger field
  (a value the PUT can change without moving the classification or the size);
  a locked field skips the leg;
- the `IQE_ROS_DB_DSN` role needs `CREATE` on schema `public` — the seed
  creates the `daily_pvc_digests` month partition the digests land in, unless
  ingestion already created it for that month. A role without it skips with the
  partition named.

**Skip vs fail.** Unset/unreachable DSN, a missing driver, a locked trigger
field, a `401`/`403` on the settings PUT, or a seed the schema no longer
accepts ⇒ SKIP. A recalculation that writes no quality row inside 300 s, or a
served age/stability that matches the medium row, ⇒ FAIL naming `term='medium'`.
Teardown drops the seeded cluster **before** the settings `DELETE`, because
`DELETE` fires its own recalculation (#1066) and must not find the cluster.

Validated 2026-12-08 against the local API target (no cluster):

- clean `bin/rosocp` at `c9e42a13`: served `stability_pct` 0.80 / 0.40 at
  `recommendation_age_hours` 30 for both PVCs — the short-vs-short comparison;
- the same binary with `pvcQualityTerm = "medium"` (#1031's pre-fix read):
  served 0.40 / 0.00 at 300 h, and the leg failed on the age assertion naming
  `term='medium'`;
- teardown left no `clusters`, `daily_pvc_digests`, `pvc_recommendation_sets`
  or `pvc_recommendation_quality` rows, and the `DELETE`-triggered
  recalculation wrote none afterwards.

## The sliced-node savings bound counts physical cards — a node whose slots outnumber them (#1110)

`test_gpu_timeslicing_savings_bound.py` pins #1094 live. Before it, node
time-slicing savings were bounded by `daily_node_digests.node_gpu_count` — the
operator's `nvidia.com/gpu` **allocatable**, which on a time-sliced node is
`cards × replicas` — instead of the physical card count. With C cards, R
replicas and per-card rate, a packed sliced node claimed
`min(candidates, slots) × rate × (1 − 1/R) = C × rate × (R − 1)`, up to
`(R − 1)×` the node's GPU spend.

**The bound in #1110's table cannot fail pre-fix.** It asks for
`total ≤ cards × rate × (replicas − 1)`, and the buggy total is *identically*
that expression — the assertion holds with equality against the defect. The
distinguishing form divides the rate out, using the served per-card share:

```
savings_per_gpu = rate × (1 − 1/R)        # inventory-independent, same pre/post-fix
total           = savings_per_gpu × min(candidates, inventory)

physical bound:  total ≤ cards × savings_per_gpu
```

Post-fix the claim is `min(candidates, C) ≤ C`; pre-fix it is
`min(candidates, C×R)`, which exceeds `C` whenever R ≥ 2 and the node is packed.
That is the assertion the leg makes — no external rate lookup, because
`savings_per_gpu` already carries the rate the API does not expose.

The fixture (`gpu_timeslicing_bound_support.py`) seeds a private cluster with
one node digest carrying **both** numbers — `node_gpu_cards = 1`,
`node_gpu_count = 4` — and eight days of `gpu_container_digests` for four
containers on that node. The utilization (SM 0.22, DRAM 0.10, tensor 0.05,
T4 → non-MIG) classifies `underutilized` and makes `computeReplicas` return 4,
so the seeded R is the R the node advertises and `min(candidates, slots)`
saturates at the slot count. Eight days cover every term's `min_data_days`
(short 1 / medium 3 / long 7), so all three terms serve a row.

Both surfaces are asserted, and both read the same inventory query:

1. `GET …/gpu/timeslicing/{node}` — computed at read time; the detail handler
   never reads the persisted table, so this needs no recalculation.
2. `GET …/gpu/timeslicing?filter[cluster]=…&filter[node]=…` — the persisted
   path the deployed processor writes. The list serves persisted rows only once
   the org has any, so the leg first triggers the recalculation.

Prerequisites beyond the DSN in the #949 path:

- a GPU monthly rate the API can fetch — `KOKU_MASU_URL` answering
  `effective_rates` with `configured_rates.gpu_cost_per_month` for the seeded
  cluster id. Without it both savings fields are omitted and the leg **skips**
  naming that precondition: there is no number to bound. The local runs below
  used a Koku-shaped stub (1,000 USD per card-month);
- `ROS_THRESHOLD_RECALCULATION_ENABLED=true` — the settings PUT is the only
  entry point that runs the recalculation on demand;
- `timeslicing_base_penalty` unlocked on `settings/gpu` — it is the trigger
  field, and the leg writes its **current value** back: the handler
  recalculates after every settings write (#1066), while a confidence
  multiplier cannot move the classification, the replica count or the savings.
  A locked field or locked settings skip the leg;
- the `IQE_ROS_DB_DSN` role needs `CREATE` on schema `public` — the seed
  creates the `gpu_container_digests` / `daily_node_digests` month partitions
  it writes into, unless ingestion already created them. A role without it
  skips with the partition named.

**Skip vs fail.** Unset/unreachable DSN, a missing driver, no GPU rate, a
disabled `gpu` plugin, locked settings/trigger field, a `401`/`403` on the
settings PUT, or a seed the schema no longer accepts ⇒ SKIP. No served row, a
replica count that is not the seeded 4, a recalculation that persists nothing
inside 300 s, or a served total above `cards × savings_per_gpu` ⇒ FAIL naming
the claimed card shares and the two digest columns. Teardown drops the seeded
cluster **before** the settings `DELETE`, and only deletes that override when
the org had none — the PUT merged into whatever overrides existed.

Validated 2026-12-08 against the local API target (no cluster):

- clean `bin/rosocp` at `fb2806c2`: detail and list both served
  `estimated_monthly_savings` 750.00 with `savings_per_gpu` 750.00 for 1 card /
  4 slots / 4 candidates — one card share, inside the bound;
- the same binary with `QueryNodeGPUCards`' `COALESCE` order swapped
  (`COALESCE(MAX(node_gpu_count), MAX(node_gpu_cards))`, #1094's pre-fix
  inventory): the leg failed on the detail route with
  `estimated_monthly_savings 3000.00 exceeds 1 card(s) x savings_per_gpu
  750.00 = 750.00 (it claims 4.00 card shares)`, naming `node_gpu_count = 4`
  against `node_gpu_cards = 1`; with the detail assertion out of the way the
  recalculation persisted `estimated_savings_cents` 300000 against
  `savings_per_gpu_cents` 75000 on the list surface — the same overstatement;
- teardown left no `clusters`, `gpu_container_digests`, `daily_node_digests`,
  `node_gpu_timeslicing_recommendations` or `recommendation_thresholds` rows.

## The ROS UI flow lane — eight V21 repairs, browser-driven (#1214)

`iqe-ros-ocp-plugin/iqe_ros_ocp/tests/ui/test_v21_flow_repairs.py` (commit
`fc83e8e`, branch `pgarciaq-rosocp-superpowers-phase17`) pins the batch-1..3 UI
repairs against the on-prem shell. It is the lane #1201–#1215's completion
reports deferred their coverage to; nothing in the REST suites can see these
contracts, because every one of them is about what the *browser* sends or
renders.

**Entered by deep link, never by tab click.** The `tab` / `sub` / `*_term` /
`*_engine` / `*_filter_by[...]` parameters are the route contract the tests are
about, and the on-prem shell's tab buttons are host-app markup that has already
drifted from the cloud app (`//button[@id="projects"]` matches nothing in
current koku-ui). A tab click also adds ~20-30 s of federation delay on this
lab; a hard navigation costs 20-40 s.

| Test | Repair | What is read (the discriminating observable) |
|---|---|---|
| `breakdown_deep_link_requests_its_own_projection` | #1201 | the `GET …/recommendations/openshift/<uuid>` carries `filter[term]` and `filter[engine]` from the URL |
| `vm_and_pvc_rows_carry_the_projection` | #1201 | the VM row `href` carries `term` + `engine`; the PVC row `href` carries `term` |
| `vm_term_labels_fall_back_to_the_vm_family` | #1202 | on a 500 `/settings/vm/terms`, the term dropdown offers 7/15/30 and not "Last 24 hrs (24h)" |
| `decay_save_reports_on_its_own_tab` | #1204 | a same-tab save shows its banner; a save whose tab changed shows nothing |
| `containers_cluster_cell_filters_on_the_uuid` | #1208 | clicking the cluster cell sends `filter[cluster]=<uuid>`, not the alias |
| `stored_order_by_is_upgraded_before_the_request` | #1208 | `ctr_order_by=cpu_current_request:asc` is sent as `order_by=cpu_request_current` |
| `pvc_back_link_survives_a_stateless_entry` | #1210 | the breadcrumb `href` is the Storage PVC tab, from a fresh document and from the not-found view |
| `namespaces_cluster_cell_filters_on_the_uuid` | #1215 | same as the containers cell, on the namespaces route |

**Two assertions had to be shaped by the pre-fix code, not by the issue text.**

*#1201's rendered value cannot discriminate.* An earlier draft also asserted the
rendered memory limit. The display labels already read the URL first; the pre-fix
bug is only that the **request** dropped the projection, so a rendered-value
assertion passes against the defect. The request is the assertion.

*#1204's switched-tab silence passes vacuously.* The parent commit clears the
banner inside the very reload the save triggers (`loadSettings` opens with
`setAlert(null)`), so pre-fix *no* save reports at all — the switched-tab
assertion alone would pass. The test therefore asserts the same-tab confirmation
first (which the parent fails) and the switched-tab silence second (which guards
the shipped behaviour). The fix's own comment says it: *"the success message used
to be wiped by the very load it triggered, so a save never showed an outcome."*

**Read-only against the shared lab.** Term-settings `PUT`s are fulfilled in the
browser; the tab-race leg holds one and releases it after the switch. The VM
settings `GET` is answered 500 to reach the fallback family. Everything else is
a `GET`. Verified by the request log during the runs below, not assumed.

**Run it** (the #949 path's prerequisites are not needed — no DSN, no fixtures):

```bash
# laptop: reach the lab
sshuttle --dns -r <hypervisor> 192.168.122.0/24

podman run -d --name iqe1214-browser --network host \
  mcr.microsoft.com/playwright:v1.49.0-noble \
  npx playwright run-server --port 3000 --host 0.0.0.0

podman run -d --name iqe1214-runner --network host \
  -v "$HOME/dev/koku/iqe-ros-ocp-plugin:/mnt/iqe:ro" \
  -v /tmp/opencode/iqe1214/config:/iqe-local-config:ro \
  quay.io/pgarciaq/iqe-core:20261206-1112 sleep infinity

podman exec iqe1214-runner /bin/bash -lc \
  'rsync -a --delete /mnt/iqe/ /tmp/work/iqe-ros-ocp-plugin/ && \
   cd /tmp/work/iqe-ros-ocp-plugin && /iqe_venv/bin/python -m pytest \
     iqe_ros_ocp/tests/ui/test_v21_flow_repairs.py -q --no-header -p no:cacheprovider'
```

Environment for the run: `ENV_FOR_DYNACONF=cost_onprem`,
`IQE_ADDITIONAL_CONF_PATH=/iqe-local-config`,
`DYNACONF_IQE_VAULT_LOADER_ENABLED=false`,
`PYTHONPATH=/tmp/work/iqe-ros-ocp-plugin`. Markers are
`ui` + `cost_ocp_on_prem`, requirement `ROS-OCP-UI`.

**Skip vs fail.** The file has no skips. Its data-dependent legs poll for a row
whose `cluster_alias` differs from its `cluster_uuid` and **fail** naming the
missing fixture: a lab where every cluster is self-aliased cannot exercise the
cluster-cell legs, and silently passing would be worse. The containers leg
derives its project filter from the namespaces list because the lab's newest 100
container rows all sit on one self-aliased cluster.

**Mutation evidence** (2026-12-18, `koku-ui` fork):

- fix image `koku-ui:phase17-1215-202612141838` → `8 passed in 519.66s`;
- head with the six fixes' files reverted (`git status` 28 files, no overlapping
  files) built as `koku-ui:mut1214b-202612180142` → `8 failed in 501.83s`, each
  naming its mechanism:
  `filter[term]=medium_term is missing` · `the VM row link dropped the active
  term` · `a 30-day long term … is missing` · `a save that never left its tab
  reported nothing` · `sent ['demo-bench'] instead of the UUID 1f859c07…` (twice)
  · `carried order_by=['cpu_current_request']` · `resolved to
  '/openshift/cost-management/optimizations/pvc-breakdown'`;
- the revert was applied to all six repairs at once, so what is demonstrated is
  "each leg reddens, naming its mechanism, when the fixes are absent" — not the
  stronger "each leg stays green when only another repair is reverted", which
  would need one image per repair.

**Timing.** 8 tests, ~8.7 min single-threaded on this lab (per test 40-112 s,
dominated by the 20-40 s hard navigations).

**Deferred, not covered here.** #1203's live half needs the Unleash quality flag;
#1215's HCP half needs a lane that can seed an HCP cluster (the lab reports 0 HCP
rows in every scope); #1204's snapshot-request guard is pinned by a Jest test in
koku-ui.
