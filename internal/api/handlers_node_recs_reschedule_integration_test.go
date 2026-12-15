package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestGetNodeRecommendations_RescheduledGPUModelAnswersOnlyTheCurrentModel pins
// #1172 (V21-LEG5-SVC-A-04-S01). The compute-at-read fallback expands a page of
// persisted (node, model) triples by reading that node's GPU digests. It used to
// read them *through the triple's model*, so the "latest digest" that names the
// container's hardware was chosen among the pre-reschedule rows: a container that
// moved from a V100 to an H100 kept answering a V100 group beside the H100 one,
// describing hardware the node no longer runs.
//
// The fixture is one container on one node across one window: V100 for the first
// four days, H100 for the rest. Both models appear as triples, so the page must
// answer from the H100 rows only.
func TestGetNodeRecommendations_RescheduledGPUModelAnswersOnlyTheCurrentModel(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'gpu-rescheduled', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	const nodeName = "gpu-resched-node"
	const legacyModel = "NVIDIA Tesla V100"
	const currentModel = "NVIDIA L40S"

	for day := 0; day < 7; day++ {
		gpuModel := legacyModel
		// Neither model is MIG-capable (a MIG slice would take precedence over
		// time slicing), and ~24% frame-buffer use keeps the container a
		// time-slicing candidate on both.
		fbMaxMiB := 8000.0 // V100 32 GiB
		if day >= 4 {
			gpuModel = currentModel
			fbMaxMiB = 12000.0 // L40S 48 GiB
		}
		testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
			OrgID:               testutil.TestOrgID,
			IntervalStart:       start.AddDate(0, 0, day),
			ClusterUUID:         testutil.TestClusterUUID,
			Namespace:           "ml-team",
			Workload:            "training-a",
			WorkloadType:        "deployment",
			ContainerName:       "gpu-worker",
			GPUModelName:        gpuModel,
			NodeName:            nodeName,
			FBUsageMinMiB:       fbMaxMiB - 2000,
			FBUsageMaxMiB:       fbMaxMiB,
			FBUsageAvgMiB:       fbMaxMiB - 1000,
			TensorPipeActiveMin: 0.01,
			TensorPipeActiveMax: 0.10,
			TensorPipeActiveAvg: 0.05,
			DRAMActiveMin:       0.02,
			DRAMActiveMax:       0.08,
			DRAMActiveAvg:       0.05,
			SMActiveMin:         0.09,
			SMActiveMax:         0.17,
			SMActiveAvg:         0.12,
		})
	}

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.NotEmpty(t, response.Data, "the rescheduled node still has an H100 recommendation")

	models := map[string]bool{}
	for _, nodeRec := range response.Data {
		assert.NotContains(t, strings.ToUpper(nodeRec.GPUModel), "V100",
			"a pre-reschedule model must not surface beside the current one (node %s); rows: %+v",
			nodeRec.NodeName, response.Data)
		models[nodeRec.GPUModel] = true
	}
	assert.Equal(t, map[string]bool{currentModel: true}, models,
		"the page must describe only the hardware the container runs on now")
}
