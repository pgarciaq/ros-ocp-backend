# Quota used-presence cutover

> **Last verified:** 2026-12-29

Use this runbook to move a migration-242 installation to quota used-presence
(#1233). It applies to hosted (SaaS) and self-managed (on-prem) ROS.
Migration 243 first expands the schema with the legacy writer fence inactive.
Activation is a separate, irreversible step. Current namespace and cluster
quota recommendations are reconciled before the new writers resume. Historical
marker-0 rows remain valid and continue to read as unknown.

## 1. Approve the window and rehearse

Record the old and new image digests, database endpoint, database, application
schema, runtime and migration principals, writer owners, queue budget, maximum
pause, and forward-recovery owner. Approve these for each topology separately;
lab timings do not establish a production pause budget. Reserve at least
**1.5 GiB** for the reconcile pod at 50K scale. Rehearse the largest target with
that configuration and measure process RSS, database RSS, queue headroom and
end-to-end pause time separately.

Run the file-based commands from the pinned release checkout. Set
`app_schema`, `org_id` and `cluster_uuid` to the reviewed values. The checks
use `psql`, `jq`, and the approved libpq connection configuration.

Rehearse on a private restored copy. Compare the catalog for fresh `0→243`
and upgraded `242→243` databases both before and after CHECK validation.
Exercise old writers against inactive validated 243, including native
namespace ingest, quota and cluster quota, and current/history writes. Verify
the non-owner runtime grants separately from the production shared-owner
topology. Reconcile at least one real matching marker-0 row of each grain;
verify dry-run changes no rows, first apply clears both current marker-0 rows,
unchanged repeat apply writes zero rows, and digest/history rows stay unchanged.

## 2. Install consumers and expand

1. Deploy the compatible UI and downstream consumers before the new API.
2. Back up the target and verify restoration. As the migration principal, apply
   **only** migration 243 from the pinned release, with the old writer release
   still running. The expand transaction has a 5-second lock timeout. It
   installs `NOT VALID` checks that already enforce new writes; its DDL still
   takes short exclusive locks.
3. In a separate session after the expand commits, run
   `psql -X -v ON_ERROR_STOP=1 -f scripts/quota-used-presence/validate-schema-243.sql`
   with the approved PostgreSQL connection and runtime-equivalent schema path.
   Validation permits legacy DML. On validation failure, keep the fence
   inactive; fix the underlying cause before retrying validation.
4. Require a clean `243`, pristine inactive fence, exact catalog and all 17
   new checks validated. Save the output of
   `scripts/quota-used-presence/check-cutover.sh preflight "$app_schema"` using
   the migration connection. Compare the runtime connection's database,
   principal and schema independently. Rehearse and preview the full target
   inventory with the new one-shot `rosocp` against the **normal runtime**
   configuration. This pricing probe does not replace the quiesced preview.
   Every Koku HTTP 404 blocks the affected target; resolve provisioning,
   credentials, routing or configuration with the cost-data owner before
   activation. A valid empty price model can return HTTP 200; a 404 may not be
   treated as empty.

## 3. Pause intake and drain all writers

Record original replicas, schedules, ingress/dispatch state and image digests.
Hold them at the owning reconciler or release controller so they stay paused.
Keep quota **and container** inputs, settings and pricing edits frozen across
the reviewed dry-run and apply.

| Topology | Inventory to hold |
|---|---|
| On-prem | Cost Management Metrics Operator uploads and Koku/Masu ROS forwarding/reships. Pause the `koku-service-operator`-managed ROS processor, recommendation poller and housekeeper (`cost-onprem-ros-processor`, `cost-onprem-ros-rec-poller`, `cost-onprem-ros-housekeeper` with the default example instance name). Suspend the partition cleaner, correlator where deployed, and any other ROS Job/CronJob. Inspect live object names and owning controller before acting. |
| SaaS | Upstream Koku/Masu publish/reship and Clowder-managed processor intake (`hccm.ros.events`), recommendation poller (`rosocp.kruize.recommendations`), and sources housekeeper (`platform.sources.event-stream`). Hold `delete-rosocp-partitions`, other scheduled jobs, any batch/CJI launches and their active Jobs. Check the deployed ClowdApp's resolved topics and consumer groups. |
| Both | Block ROS API mutation routes including `POST /internal/recalculate-savings` and quota settings changes. Drain in-flight uploads, finalize/recommendation jobs, savings and retention work, and disable manual runs and PostgreSQL-mode `robne` writers. Block settings or pricing mutations from other services. |

Check that no active Jobs, writer sessions/transactions, or in-flight
processing remain. For Kafka, record offsets, remaining lag, membership,
retention and storage headroom; pending work may be retained for the new
consumer, but it must not be processing during the cutover. If you keep read
traffic open, document the bounded window of legacy/mixed responses and route
only to the new reader once reconciliation starts. If read/write isolation
cannot be assured, hold API traffic for the window.

## 4. Activate, switch readers, reconcile

If the drain or any prerequisite misses the preactivation budget, verify the
fence is inactive and restore the old configuration. Otherwise use only an
isolated release-operator invocation of the pinned image. Provide
`ROS_QUOTA_ACTIVATION_DSN` from a secret, matching the runtime endpoint, port,
database, principal and effective application schema. Use the existing
migration/runtime principal for the shared-owner topology; do not provision
a new superuser or give the DSN to a normal workload.

```bash
rosocp db activate-quota-used-writer --confirm=activate-quota-used-presence --format json
```

Save the committed activation result and independently check the singleton.
If a lock times out, inspect blockers and retry at most once after verified
drain within the pause budget. If the result is uncertain, read the committed
singleton before deciding what to start. The fence is a release safety
mechanism; an owner with direct database access already controls its objects.

Switch the API to the pinned new image with its write paths held. Keep
processor, poller, retention and batch writers paused. In the *normal runtime
configuration*, take the quiesced preview and review the target list, expected
counts, versioned result hashes and UTC `as_of`. Save the original JSON and use
it unchanged for apply:

```bash
rosocp db reconcile-quota-used-presence --dry-run --format json \
  --org-id "$org_id" > reviewed-plan.json
# Review the file and confirm the whole approved target list for this chunk.
as_of=$(jq -er '.as_of' reviewed-plan.json)
rosocp db reconcile-quota-used-presence --apply --format json \
  --org-id "$org_id" --as-of "$as_of" --reviewed-plan reviewed-plan.json \
  > apply-result.json
```

Use `--org-id` to bound chunks; use the same selector on preview and apply.
If needed, narrow both commands with the same `--cluster-uuid`. An unfiltered
run covers the entire inventory. A target commits atomically across both
grains. Any failure or changed hash stops progression: inspect per-target
statuses, keep writers held, and generate a new reviewed preview before
retrying the failed or pending chunk. Reuse `as_of` to continue the same
reviewed time window. Do not skip a failing target or override pricing
errors. Once all chunks are committed, verify global residuals before resume.

## 5. Verify and resume the new writers

- Save `scripts/quota-used-presence/check-cutover.sh postflight "$app_schema"`
  output: active fence, clean validated catalog, and zero `used_semantics=0`
  rows in **both current** tables. Historical and digest markers are outside
  this zero-residual check. Verify the reviewed and applied target lists agree.
- As the runtime principal, run the transaction-only old-writer canary
  `psql -X -v ON_ERROR_STOP=1 -v app_schema="$app_schema" -v org_id="$org_id"
  -v cluster_uuid="$cluster_uuid" -f scripts/quota-used-presence/old-writer-canary.sql`
  against an approved cluster with existing current rows at both grains.
  Require fence-specific SQLSTATE `42501` and unchanged rows. If the live
  inventory is empty, document that limitation and retain the row-matching
  rehearsal proof; do not seed live data just to make the canary pass.
- Restore intake and schedules **only** with the pinned new images. Verify
  all workloads are ready, queues drain, and at least one normal upload
  traverses the entire pipeline. On the approved validation environment,
  run the two installed IQE quota modules against same-source `robne` and
  verify the collection and JUnit with
  `scripts/quota-used-presence/check_iqe_junit.py`. Require the exact 14 tests,
  zero failures/errors/skips, and restored lab RBAC policy where applicable.
- Monitor fence-specific `42501` and
  `rosocp_quota_writer_fence_rejections_total{writer}` on instrumented
  paths; old executables may only report it in logs or PostgreSQL. Stop a
  rejected writer and check its revision and rollout configuration. Monitor
  `rosocp_quota_recommendations_written_total{grain,outcome}` as a rate and
  compare `unknown` against total writes per grain, alongside recommendation
  duration and ingestion health. Establish alert thresholds from rehearsal
  baselines; the global marker-0 count remains a SQL release check.

## Recovery

**Before activation:** resume the old release only after proving the fence is
inactive and the schema is compatible. If `golang-migrate` refused a down
migration, its ledger can show `242 dirty` while the actual schema remains
243. Verify no partial DDL, the exact catalog, retained data and fence state.
Only then use the installed `golang-migrate` tool's `force 243` against the
same database/schema/migration table to clear bookkeeping. For a failed up,
verify the actual schema and recover the verified version. `force` repairs
the ledger only; it does not repair a schema.

**After activation:** missed deadline, failed reconciliation or failed
verification is a forward-recovery incident. Keep writers held and escalate
to the named recovery owner. Do not start old writers, downgrade 243 or
attempt to deactivate the fence. Keep the reviewed inputs paused while
remediating failures and verify the global residuals before resume.
