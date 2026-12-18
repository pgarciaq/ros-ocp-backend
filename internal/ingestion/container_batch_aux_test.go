package ingestion

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// containerGPUNodeHeader adds the node and GPU identity columns to the shared
// container fixture header (order-independent, matched by name).
const containerGPUNodeHeader = csvHeader + ",node,accelerator_model_name"

func containerGPUNodeCSV(hour string) string {
	return containerGPUNodeHeader + "\n" +
		"2026-10-25T" + hour + ":00:00Z,2026-10-25T" + hour + ":59:59Z,ns-1,pod-1,wl-1,Deployment,ctr-1," +
		"1.0,2.0,0.5,0.0,1048576.0,2097152.0,1048576.0,1048576.0,0,worker-01,NVIDIA-A100-SXM4-40GB\n"
}

// #1009: the staged/batch path (ContainerDigestBatch.Flush) must keep the same
// auxiliary isolation as the per-file stream. A GPU digest write failure may
// not fail the manifest: the container digests stay committed (so the payload
// is not replayed), the node domain still runs, and the failure is reported as
// *AuxiliaryError for the non-fatal dispatch treatment.
func TestContainerBatch_AuxiliaryGPUFailureIsNonFatal(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-batch-aux-" + uuid.NewString()[:8]
	clusterUUID := uuid.NewString()
	manifestID := "m-batch-aux-" + uuid.NewString()[:8]

	batch, err := NewContainerDigestBatch(ctx, pool, orgID, clusterUUID, manifestID,
		ParseDigestOptions{EnableGPU: true, EnableNode: true})
	require.NoError(t, err)

	testutil.RejectTableWritesFor(t, ctx, pool, "gpu_container_digests", clusterUUID)

	_, err = batch.AddFile(ctx, strings.NewReader(containerGPUNodeCSV("10")))
	require.NoError(t, err)

	err = batch.Flush(ctx)
	var aux *AuxiliaryError
	require.ErrorAs(t, err, &aux, "a GPU digest failure after the container commit is auxiliary, not fatal")
	require.Len(t, aux.Failures, 1)
	assert.Equal(t, "gpu", aux.Failures[0].Domain)

	var containerCount, nodeCount, gpuCount int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_container_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		orgID, clusterUUID).Scan(&containerCount))
	assert.Greater(t, containerCount, 0,
		"container digests must be committed before the auxiliary flush, despite its failure")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_node_digests WHERE cluster_uuid = $1`,
		clusterUUID).Scan(&nodeCount))
	assert.Greater(t, nodeCount, 0, "a GPU failure must not skip the node domain")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM gpu_container_digests WHERE cluster_uuid = $1`,
		clusterUUID).Scan(&gpuCount))
	assert.Equal(t, 0, gpuCount, "the injected constraint must still reject GPU digests")
}

// #1171 (S17-04): one Flush can hit a domain failure AND a staged-run delete
// failure. The delete is not a domain — labelling it one would put a non-plugin
// name into the plugin-labelled hook-error metric — and it is not swallowed by
// the domain report either: it rides AuxiliaryError.Fatal, so the caller
// records the degradation and still fails the file.
func TestContainerBatch_StagedRunDeleteFailureRidesFatal(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-batch-del-" + uuid.NewString()[:8]
	clusterUUID := uuid.NewString()
	manifestID := "m-batch-del-" + uuid.NewString()[:8]

	batch, err := NewContainerDigestBatch(ctx, pool, orgID, clusterUUID, manifestID,
		ParseDigestOptions{EnableGPU: true, EnableNode: true})
	require.NoError(t, err)

	testutil.RejectTableWritesFor(t, ctx, pool, "gpu_container_digests", clusterUUID)
	testutil.RejectTableDeletesFor(t, ctx, pool, "container_metric_samples_staging", clusterUUID)

	_, err = batch.AddFile(ctx, strings.NewReader(containerGPUNodeCSV("10")))
	require.NoError(t, err)
	// Force the staged path so Flush has a run of its own to delete.
	require.NoError(t, batch.stageDigestGroups(ctx))
	require.Equal(t, 1, batch.digestBatchesStaged)

	err = batch.Flush(ctx)
	var aux *AuxiliaryError
	require.ErrorAs(t, err, &aux, "the delete failure must not replace the auxiliary report")
	require.Len(t, aux.Failures, 1)
	assert.Equal(t, "gpu", aux.Failures[0].Domain, "the domain that failed is still reported")
	require.Error(t, aux.Fatal, "the staged-run delete failure must still fail the file")
	assert.Contains(t, aux.Fatal.Error(), "delete staged samples for run",
		"the fatal cause must name the cleanup that failed")
	assert.NotContains(t, aux.Error(), "staging_cleanup",
		"a cleanup is not a plugin domain and must not be labelled as one")

	// The staged rows survived, so the retry (and the 24h sweep) still own them.
	var stagedLeft int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM container_metric_samples_staging WHERE run_id = $1`,
		batch.runID).Scan(&stagedLeft))
	assert.Greater(t, stagedLeft, 0)
}
