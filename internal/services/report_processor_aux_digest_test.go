package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"

	// Registers the built-in plugins, so the container ingestor claims "container".
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
)

// setIngestClusterRow creates the clusters row the degradation flag lives on.
func setIngestClusterRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) {
	t.Helper()
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, "src-aux-"+clusterUUID[:8],
		clusterUUID, "aux-failure-cluster", time.Now().UTC()))
}

func assertIngestHooksFailed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) {
	t.Helper()
	var failed bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT ingest_hooks_failed FROM clusters WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID).Scan(&failed))
	assert.True(t, failed, "an auxiliary digest failure must surface as ingest_hooks_failed")
}

// #1009: a GPU digest write failure during container CSV ingest must not fail
// the ingest. Container digests are the primary product (ADR-0102), so they
// stay committed, the node domain still runs, and the degradation surfaces on
// the cluster flag instead of a failed file whose primary data already landed.
func TestProcessContainerCSVIngest_AuxiliaryGPUFailureIsNonFatal(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })

	orgID := "org-aux-nonfatal"
	clusterUUID := uuid.New().String()
	setIngestClusterRow(t, ctx, pool, orgID, clusterUUID)
	testutil.RejectTableWritesFor(t, ctx, pool, "gpu_container_digests", clusterUUID)

	csv := buildTestCSVWithGPUAndNode(2)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, csv)
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-aux-nonfatal",
		B64_identity: "dGVzdA==",
		Files:        []string{ts.URL},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-aux-" + clusterUUID[:8]
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "aux-failure-cluster"

	require.NoError(t, processContainerCSVIngest(ctx, ts.URL, kafkaMsg),
		"a GPU digest write failure must not fail the container ingest (ADR-0102, #1009)")

	var containerCount, nodeCount, gpuCount int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_container_digests WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID).Scan(&containerCount))
	assert.Greater(t, containerCount, 0,
		"container digests are the primary product and must be committed despite the GPU failure")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_node_digests WHERE cluster_uuid = $1::uuid`,
		clusterUUID).Scan(&nodeCount))
	assert.Greater(t, nodeCount, 0,
		"a GPU failure must not skip the remaining auxiliary domains")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM gpu_container_digests WHERE cluster_uuid = $1::uuid`,
		clusterUUID).Scan(&gpuCount))
	assert.Equal(t, 0, gpuCount, "the injected constraint must still reject GPU digests")

	assertIngestHooksFailed(t, ctx, pool, orgID, clusterUUID)
}

// #1009: the same isolation must hold on the fallback path, which runs when no
// CSVIngestor claims "container" (container plugin not allowlisted).
func TestProcessContainerCSVIngest_FallbackAuxiliaryGPUFailureIsNonFatal(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "gpu,node")
	config.ResetForTest()
	_ = config.GetConfig()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })

	orgID := "org-aux-nonfatal-fallback"
	clusterUUID := uuid.New().String()
	setIngestClusterRow(t, ctx, pool, orgID, clusterUUID)
	testutil.RejectTableWritesFor(t, ctx, pool, "gpu_container_digests", clusterUUID)

	csv := buildTestCSVWithGPUAndNode(1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, csv)
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-aux-nonfatal-fallback",
		B64_identity: "dGVzdA==",
		Files:        []string{ts.URL},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-aux-" + clusterUUID[:8]
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "aux-failure-cluster"

	require.NoError(t, processContainerCSVIngest(ctx, ts.URL, kafkaMsg),
		"the fallback path must apply the same non-fatal auxiliary semantics (#1009)")

	var containerCount int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_container_digests WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID).Scan(&containerCount))
	assert.Greater(t, containerCount, 0, "fallback container digests must survive the GPU failure")

	assertIngestHooksFailed(t, ctx, pool, orgID, clusterUUID)
}
