package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libgpu "github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// #1129: gpu_container_digests carried the workload kind all along; the query
// dropped it and the persist path never set it, so every server-written MIG row
// shipped workload_type = "" and an id hashed from that empty string (which no
// container detail can resolve).

func migTerms() []engine.TermConfig {
	return []engine.TermConfig{{Name: "short", WindowDays: 7, MinDataDays: 3}}
}

// seedMIGWorld creates the tenant + cluster rows the persist path reads.
func seedMIGWorld(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`,
		testutil.TestOrgID)
	require.NoError(t, err)

	cluster := uuid.NewString()
	_, err = pool.Exec(ctx,
		`INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		 VALUES (1, $1::uuid, 'mig-kind-test', 'src-mig-kind', now())`,
		cluster)
	require.NoError(t, err)
	return cluster
}

// seedMIGDigestDays writes seven daily underutilized digests under one kind, so
// the short term clears MinDataDays and yields a MIG profile recommendation.
func seedMIGDigestDays(t *testing.T, pool *pgxpool.Pool, cluster, ns, wl, workloadType, container string) {
	t.Helper()
	start := testutil.RecentStart()
	for day := 0; day < 7; day++ {
		seedMIGDigestDay(t, pool, cluster, ns, wl, workloadType, container, start, day)
	}
}

// seedMIGDigestDay writes one underutilized daily digest. day is counted from
// start so a caller can vary the kind per interval.
func seedMIGDigestDay(t *testing.T, pool *pgxpool.Pool, cluster, ns, wl, workloadType, container string, start time.Time, day int) {
	t.Helper()
	testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
		OrgID:               testutil.TestOrgID,
		IntervalStart:       start.AddDate(0, 0, day),
		ClusterUUID:         cluster,
		Namespace:           ns,
		Workload:            wl,
		WorkloadType:        workloadType,
		ContainerName:       container,
		GPUModelName:        "NVIDIA A100-SXM4-40GB",
		NodeName:            "gpu-node-kind",
		FBUsageMinMiB:       400,
		FBUsageMaxMiB:       1200,
		FBUsageAvgMiB:       800,
		TensorPipeActiveMin: 0.02,
		TensorPipeActiveMax: 0.12,
		TensorPipeActiveAvg: 0.08,
		DRAMActiveMin:       0.05,
		DRAMActiveMax:       0.20,
		DRAMActiveAvg:       0.12,
		SMActiveMin:         0.08,
		SMActiveMax:         0.18,
		SMActiveAvg:         0.12,
	})
}

// readMIGKinds returns workload → workload_type for a cluster's persisted rows.
func readMIGKinds(t *testing.T, pool *pgxpool.Pool, cluster string) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT workload, workload_type FROM gpu_mig_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND term = 'short'`,
		testutil.TestOrgID, cluster)
	require.NoError(t, err)
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var wl, kind string
		require.NoError(t, rows.Scan(&wl, &kind))
		out[wl] = kind
	}
	require.NoError(t, rows.Err())
	return out
}

func readMIGKind(t *testing.T, pool *pgxpool.Pool, cluster, workload string) string {
	t.Helper()
	var kind string
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT workload_type FROM gpu_mig_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND workload = $3 AND term = 'short'`,
		testutil.TestOrgID, cluster, workload).Scan(&kind))
	return kind
}

func TestPersistGPUMIG_WorkloadTypeFromDigest(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := seedMIGWorld(t, pool)

	seedMIGDigestDays(t, pool, cluster, "ns-kind", "wl-statefulset", "statefulset", "ctr-1")
	seedMIGDigestDays(t, pool, cluster, "ns-kind2", "wl-daemonset", "daemonset", "ctr-2")
	seedMIGDigestDays(t, pool, cluster, "ns-kind3", "wl-domain", "domain", "ctr-3")

	require.NoError(t, engine.PersistGPUMIGRecommendationSets(
		ctx, pool, testutil.TestOrgID, cluster, migTerms(), nil))

	got := readMIGKinds(t, pool, cluster)
	require.Contains(t, got, "wl-statefulset", "persist wrote no row to check")
	// Three distinct kinds: a hardcoded or collapsed value cannot satisfy all three.
	assert.Equal(t, "statefulset", got["wl-statefulset"], "MIG row must carry the digest's workload_type")
	assert.Equal(t, "daemonset", got["wl-daemonset"], "MIG row must carry the digest's workload_type")
	assert.Equal(t, "domain", got["wl-domain"], "MIG row must carry the digest's workload_type")
}

// TestPersistGPUMIG_IDResolvesToContainerRecommendation is acceptance item 3 at
// the data layer: GET /recommendations/openshift/{id} looks the id up as
// recommendation_sets.container_id, and only a statefulset container
// recommendation is seeded here — so a MIG row carrying any other kind (or "")
// hashes an id that resolves to nothing.
func TestPersistGPUMIG_IDResolvesToContainerRecommendation(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := seedMIGWorld(t, pool)

	const ns, wl, container = "ns-id", "wl-id", "ctr-id"
	seedMIGDigestDays(t, pool, cluster, ns, wl, "statefulset", container)

	containerID := model.NativeContainerID(cluster, ns, wl, "statefulset", container)
	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, container_id, term, engine, stale, updated_at
		) VALUES ($1, $2::uuid, $3, $4, 'statefulset', $5, $6, 'short', 'cost', false, now())`,
		testutil.TestOrgID, cluster, ns, wl, container, containerID)
	require.NoError(t, err)

	require.NoError(t, engine.PersistGPUMIGRecommendationSets(
		ctx, pool, testutil.TestOrgID, cluster, migTerms(), nil))

	kind := readMIGKind(t, pool, cluster, wl)
	require.Equal(t, "statefulset", kind, "MIG row must carry the digest's workload_type")

	migID := model.NativeContainerID(cluster, ns, wl, kind, container)
	assert.Equal(t, containerID, migID,
		"the MIG item id must equal the container recommendation id it points at")

	var found string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND container_id = $2`,
		testutil.TestOrgID, migID).Scan(&found),
		"detail resolves /recommendations/openshift/{id} as recommendation_sets.container_id; the MIG id must find a row")
	assert.Equal(t, containerID, found)
}

// TestPersistGPUMIG_ServerAndCLIWriteSameWorkloadType is acceptance item 4: the
// server (digest re-query) and robne (in-memory recs) upsert the same row key,
// so neither writer may drop the kind the other wrote. The CLI's kind is read
// through the same librobne reader robne uses, not asserted into the fixture.
func TestPersistGPUMIG_ServerAndCLIWriteSameWorkloadType(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := seedMIGWorld(t, pool)

	const ns, wl, container = "ns-parity", "wl-parity", "ctr-parity"
	seedMIGDigestDays(t, pool, cluster, ns, wl, "daemonset", container)

	start := testutil.RecentStart()
	grouped, kinds, err := pgdigest.ReadGPUContainerDigestsWithKinds(
		ctx, pool, testutil.TestOrgID, cluster, start, start.AddDate(0, 0, 6), pgdigest.ScheduleAllHours)
	require.NoError(t, err)
	key := libgpu.GPUContainerKey{Namespace: ns, Workload: wl, ContainerName: container}
	require.NotEmpty(t, grouped[key], "the reader must group the seeded digests")
	require.Equal(t, "daemonset", kinds[key], "the CLI reader must surface the digest's kind")

	cliRows := []pgrec.GPURecWrite{
		{
			Namespace:     ns,
			Workload:      wl,
			WorkloadType:  kinds[key],
			ContainerName: container,
			NodeName:      "gpu-node-kind",
			Rec: libgpu.GPURec{
				GPUModelName:          "NVIDIA A100-SXM4-40GB",
				RecommendedGPUProfile: "1g.5gb",
				Classification:        libgpu.GPUClassUnderutilized,
				Term:                  "short",
			},
		},
	}

	require.NoError(t, pgrec.WriteGPURecs(
		ctx, pool, testutil.TestOrgID, cluster, cliRows, time.Now().UTC()))
	assert.Equal(t, "daemonset", readMIGKind(t, pool, cluster, wl),
		"CLI write must carry its workload_type")

	require.NoError(t, engine.PersistGPUMIGRecommendationSets(
		ctx, pool, testutil.TestOrgID, cluster, migTerms(), nil))
	assert.Equal(t, "daemonset", readMIGKind(t, pool, cluster, wl),
		"the server re-persist must not erase the CLI's workload_type")

	require.NoError(t, pgrec.WriteGPURecs(
		ctx, pool, testutil.TestOrgID, cluster, cliRows, time.Now().UTC()))
	assert.Equal(t, "daemonset", readMIGKind(t, pool, cluster, wl),
		"a later CLI write must agree with the server's row")
}

// TestWriteGPUContainerDigests_PersistsTheContainersKind is V21-LEG3-S19-02 at
// the writer: csv.GPUDataset.Kinds is computed for every GPU container, but the
// digest writer stamped every persisted row as a deployment. A statefulset's
// stored digest therefore disagreed with the kind its own recommendation id is
// hashed from, and the pool round trip handed the MIG persist path the wrong
// kind — so the MIG id resolved to no container detail.
func TestWriteGPUContainerDigests_PersistsTheContainersKind(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := seedMIGWorld(t, pool)
	start := testutil.RecentStart()

	const ns, wl, container = "ns-writer-kind", "wl-writer-kind", "ctr-writer-kind"
	key := libgpu.GPUContainerKey{Namespace: ns, Workload: wl, ContainerName: container}
	days := make([]libgpu.GPUDigestRow, 0, 3)
	for day := 0; day < 3; day++ {
		days = append(days, libgpu.GPUDigestRow{
			IntervalStart:       start.AddDate(0, 0, day),
			NodeName:            "gpu-node-kind",
			GPUModelName:        "NVIDIA A100-SXM4-40GB",
			FBUsageMinMiB:       400,
			FBUsageMaxMiB:       1200,
			FBUsageAvgMiB:       800,
			SMActiveMin:         8,
			SMActiveMax:         18,
			SMActiveAvg:         12,
			DRAMActiveMin:       5,
			DRAMActiveMax:       20,
			DRAMActiveAvg:       12,
			TensorPipeActiveMin: 2,
			TensorPipeActiveMax: 12,
			TensorPipeActiveAvg: 8,
			GPUCount:            1,
		})
	}
	grouped := map[libgpu.GPUContainerKey][]libgpu.GPUDigestRow{key: days}
	kinds := map[libgpu.GPUContainerKey]string{key: "statefulset"}

	require.NoError(t, pgdigest.WriteGPUContainerDigests(
		ctx, pool, testutil.TestOrgID, cluster, grouped, kinds))

	readGrouped, readKinds, err := pgdigest.ReadGPUContainerDigestsWithKinds(
		ctx, pool, testutil.TestOrgID, cluster, start, start.AddDate(0, 0, 6), pgdigest.ScheduleAllHours)
	require.NoError(t, err)
	require.Len(t, readGrouped[key], 3, "the writer's rows must round-trip")
	assert.Equal(t, "statefulset", readKinds[key],
		"the persisted digest must carry the container's kind, not the table default")

	// The MIG persist path reads exactly this kind back and hashes the item id
	// from it, so the id chain closes on the same row a detail request looks up.
	containerID := model.NativeContainerID(cluster, ns, wl, "statefulset", container)
	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, container_id, term, engine, stale, updated_at
		) VALUES ($1, $2::uuid, $3, $4, 'statefulset', $5, $6, 'short', 'cost', false, now())`,
		testutil.TestOrgID, cluster, ns, wl, container, containerID)
	require.NoError(t, err)

	require.NoError(t, engine.PersistGPUMIGRecommendationSets(
		ctx, pool, testutil.TestOrgID, cluster, migTerms(), nil))

	kind := readMIGKind(t, pool, cluster, wl)
	require.Equal(t, "statefulset", kind)
	assert.Equal(t, containerID, model.NativeContainerID(cluster, ns, wl, kind, container),
		"a digest persisted with the real kind yields a MIG id that equals its container recommendation id")
}

// TestWriteGPUContainerDigests_UnknownKindUsesTheTableDefault keeps the fallback
// meaningful: an absent kind (a container the digest never saw) still persists a
// readable value rather than an empty string.
func TestWriteGPUContainerDigests_UnknownKindUsesTheTableDefault(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := seedMIGWorld(t, pool)
	start := testutil.RecentStart()

	key := libgpu.GPUContainerKey{Namespace: "ns-no-kind", Workload: "wl-no-kind", ContainerName: "ctr-no-kind"}
	grouped := map[libgpu.GPUContainerKey][]libgpu.GPUDigestRow{key: {{
		IntervalStart: start,
		NodeName:      "gpu-node-kind",
		GPUModelName:  "NVIDIA A100-SXM4-40GB",
		FBUsageMaxMiB: 1200,
		GPUCount:      1,
	}}}

	require.NoError(t, pgdigest.WriteGPUContainerDigests(
		ctx, pool, testutil.TestOrgID, cluster, grouped, nil))

	_, readKinds, err := pgdigest.ReadGPUContainerDigestsWithKinds(
		ctx, pool, testutil.TestOrgID, cluster, start, start.AddDate(0, 0, 6), pgdigest.ScheduleAllHours)
	require.NoError(t, err)
	assert.Equal(t, pgdigest.DefaultGPUWorkloadType, readKinds[key],
		"an unknown kind falls back to the table default, never an empty string")
}

// TestPersistGPUMIG_KindTieBreak pins the side map's documented rule, because a
// wrong pick here hashes a different item id. The digest's natural key omits
// workload_type, so one container can hold rows under several kinds: the latest
// non-empty kind wins, and a later empty kind must not erase a known one.
func TestPersistGPUMIG_KindTieBreak(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := seedMIGWorld(t, pool)
	start := testutil.RecentStart()

	// Latest row repeats the earlier kind: nothing to decide.
	seedMIGDigestDays(t, pool, cluster, "ns-tie-a", "wl-tie-a", "daemonset", "ctr-a")
	seedMIGDigestDay(t, pool, cluster, "ns-tie-a", "wl-tie-a", "", "ctr-a", start, 7)

	// Latest row changes the kind: the newer kind wins.
	seedMIGDigestDays(t, pool, cluster, "ns-tie-b", "wl-tie-b", "statefulset", "ctr-b")
	seedMIGDigestDay(t, pool, cluster, "ns-tie-b", "wl-tie-b", "deployment", "ctr-b", start, 7)

	require.NoError(t, engine.PersistGPUMIGRecommendationSets(
		ctx, pool, testutil.TestOrgID, cluster, migTerms(), nil))

	got := readMIGKinds(t, pool, cluster)
	assert.Equal(t, "daemonset", got["wl-tie-a"],
		"a later empty kind must not erase the kind recorded before it")
	assert.Equal(t, "deployment", got["wl-tie-b"],
		"the most recent non-empty kind wins")
}
