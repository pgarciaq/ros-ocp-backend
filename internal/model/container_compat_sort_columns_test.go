package model_test

// #1112 / #1114 regressions: the compat container list — GET
// /recommendations/openshift/container, and the HCP surface that shares its
// query — must sort on the columns that hold the values it displays.
//
// Its allowlist still names legacy shapes: recommendation_sets.
// cpu_request_current, memory_request_current, and the twelve
// cpu_/memory_variation_<term>_<engine>_pct columns. Native ingestion writes
// none of them; it writes current_cpu_request_millicores,
// current_memory_request_kib, variation_cpu_request_pct and
// variation_memory_request_pct. Every row was NULL on the named column, so
// PostgreSQL fell through to the container_id tiebreak and the list came back
// in insertion order whatever header the user clicked.
//
// The fixtures put the container_id tiebreak order at odds with every asserted
// order: a no-op sort cannot pass by accident.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

var compatSortWildcardPerms = map[string][]string{"*": {"*"}}

// compatSortSpec is one container's sort-relevant values. shortVarCPU/Mem are
// the pinned (short/cost) variation the response displays; the medium rows get
// the mirrored value so a mapping that reads the wrong term's column inverts
// the asserted order.
type compatSortSpec struct {
	container   string
	containerID string // hand-picked: ASC order is deliberately not a sort order
	cpuMC       int64
	memKiB      int64
	shortVarCPU int32
	shortVarMem int32
}

// compatSortSpecs holds four containers. Both descending orders (CPU, memory)
// differ from container_id ASC (alpha, bravo, charlie, delta) and from each
// other, so one fixture proves both the CPU and memory translations.
var compatSortSpecs = []compatSortSpec{
	{container: "ctr-alpha", containerID: "aaaaaaaa-0000-0000-0000-000000000001",
		cpuMC: 300, memKiB: 2048, shortVarCPU: 30, shortVarMem: 20},
	{container: "ctr-bravo", containerID: "bbbbbbbb-0000-0000-0000-000000000002",
		cpuMC: 400, memKiB: 1024, shortVarCPU: 40, shortVarMem: 10},
	{container: "ctr-charlie", containerID: "cccccccc-0000-0000-0000-000000000003",
		cpuMC: 100, memKiB: 4096, shortVarCPU: 10, shortVarMem: 40},
	{container: "ctr-delta", containerID: "dddddddd-0000-0000-0000-000000000004",
		cpuMC: 200, memKiB: 3072, shortVarCPU: 20, shortVarMem: 30},
}

// Expected descending orders for the fixture above.
var (
	compatSortByCPUDESC = []string{"ctr-bravo", "ctr-alpha", "ctr-delta", "ctr-charlie"}
	compatSortByMemDESC = []string{"ctr-charlie", "ctr-delta", "ctr-alpha", "ctr-bravo"}
	compatSortIDASC     = []string{"ctr-alpha", "ctr-bravo", "ctr-charlie", "ctr-delta"}
)

// seedCompatSortContainers writes six term/engine rows per spec through the
// production writer (pgrec), then pins container_id so the fixture controls
// the tiebreak direction.
func seedCompatSortContainers(t *testing.T, pool *pgxpool.Pool, hcpNamespace bool) {
	t.Helper()
	ctx := context.Background()

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at, hcp_namespaces)
		VALUES (1, $1, $2, 'compat-sort-cluster', 'src-1', now(), $3::text[])
		ON CONFLICT DO NOTHING`,
		testutil.TestOrgID, testutil.TestClusterUUID, compatSortHCPNamespaces(hcpNamespace))
	require.NoError(t, err)

	now := time.Now().UTC()
	var recs []types.ContainerRec
	for _, spec := range compatSortSpecs {
		base := types.ContainerRec{
			OrgID:                testutil.TestOrgID,
			ClusterUUID:          testutil.TestClusterUUID,
			Namespace:            testutil.TestNamespace,
			Workload:             "web-" + spec.container,
			WorkloadType:         "Deployment",
			ContainerName:        spec.container,
			RecCPURequestMC:      spec.cpuMC / 4,
			RecMemRequestKiB:     spec.memKiB / 4,
			CurrentCPURequestMC:  spec.cpuMC,
			CurrentMemRequestKiB: spec.memKiB,
			MonitoringStartTime:  now.Add(-7 * 24 * time.Hour),
			MonitoringEndTime:    now.Add(-time.Hour),
		}
		for _, row := range []struct {
			term, engine   string
			varCPU, varMem int32
		}{
			// The medium and long rows carry variation values that would
			// invert the asserted order if a sort read their column.
			{"short", "cost", spec.shortVarCPU, spec.shortVarMem},
			{"short", "performance", spec.shortVarCPU, spec.shortVarMem},
			{"medium", "cost", 100 - spec.shortVarCPU, 100 - spec.shortVarMem},
			{"medium", "performance", 100 - spec.shortVarCPU, 100 - spec.shortVarMem},
			{"long", "cost", 50, 50},
			{"long", "performance", 50, 50},
		} {
			r := base
			r.Term = row.term
			r.Engine = row.engine
			r.VariationCPURequestPct = row.varCPU
			r.VariationMemRequestPct = row.varMem
			recs = append(recs, r)
		}
	}
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	for _, spec := range compatSortSpecs {
		_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET container_id = $2 WHERE org_id = $1 AND container_name = $3`,
			testutil.TestOrgID, spec.containerID, spec.container)
		require.NoError(t, err)
	}
}

// compatSortHCPNamespaces seeds clusters.hcp_namespaces. A non-nil empty array
// is the non-HCP case: nil would fall through to the model's hcp_mode default
// and scope the row as HCP anyway.
func compatSortHCPNamespaces(on bool) interface{} {
	if !on {
		return []string{}
	}
	return []string{testutil.TestNamespace}
}

func setupCompatSortDB(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })
}

// compatContainerOrder fetches the compat list once and returns the served
// container names in response order.
func compatContainerOrder(t *testing.T, orderBy string) []string {
	t.Helper()
	rows, _, err := (&model.RecommendationSet{}).GetRecommendationSets(
		testutil.TestOrgID,
		listoptions.ListOptions{Limit: 100, OrderBy: orderBy, OrderHow: listoptions.OrderDesc},
		nil, compatSortWildcardPerms,
	)
	require.NoError(t, err)
	require.Len(t, rows, len(compatSortSpecs), "one collapsed row per container")
	names := make([]string, 0, len(rows))
	for i := range rows {
		names = append(names, rows[i].Container)
	}
	return names
}

func TestCompatContainerList_RequestOrderByUsesNativeColumns(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortContainers(t, pool, false)

	for _, tc := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"cpu", "recommendation_sets.cpu_request_current", compatSortByCPUDESC},
		{"memory", "recommendation_sets.memory_request_current", compatSortByMemDESC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compatContainerOrder(t, tc.orderBy)
			assert.Equal(t, tc.want, got,
				"order_by=%s must order by the request column the response serves; native rows leave the legacy request column NULL, so this order is the container_id tiebreak", tc.orderBy)
			assert.NotEqual(t, compatSortIDASC, got, "a no-op sort falls back to the container_id tiebreak")
		})
	}
}

func TestCompatContainerList_VariationOrderByUsesPinnedRowColumns(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortContainers(t, pool, false)

	// Every per-term key lands on the same generic column: the compat list
	// collapses to the short/cost row and ignores term/engine for row
	// selection, so that row's variation is the value every response displays.
	// The medium keys are here on purpose — their own row's mirrored variation
	// would invert the asserted order if the sort read it.
	for _, tc := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"cpu short cost", "recommendation_sets.cpu_variation_short_cost_pct", compatSortByCPUDESC},
		{"memory short performance", "recommendation_sets.memory_variation_short_performance_pct", compatSortByMemDESC},
		{"cpu medium performance", "recommendation_sets.cpu_variation_medium_performance_pct", compatSortByCPUDESC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compatContainerOrder(t, tc.orderBy)
			assert.Equal(t, tc.want, got,
				"order_by=%s must order by the pinned row's variation the response serves; native rows leave the per-term *_variation_<term>_<engine>_pct columns NULL", tc.orderBy)
			assert.NotEqual(t, compatSortIDASC, got, "a no-op sort falls back to the container_id tiebreak")
		})
	}
}

func TestHCPContainerList_RequestAndVariationOrderByUseNativeColumns(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortContainers(t, pool, true)

	hcpOrder := func(t *testing.T, orderBy string) []string {
		t.Helper()
		rows, _, err := model.GetHCPRecommendationSets(
			testutil.TestOrgID, model.HCPScopeDefault,
			listoptions.ListOptions{Limit: 100, OrderBy: orderBy, OrderHow: listoptions.OrderDesc},
			nil, compatSortWildcardPerms,
		)
		require.NoError(t, err)
		require.Len(t, rows, len(compatSortSpecs), "all four namespaces are HCP-evidenced")
		names := make([]string, 0, len(rows))
		for i := range rows {
			names = append(names, rows[i].Container)
		}
		return names
	}

	for _, tc := range []struct {
		name    string
		orderBy string
		want    []string
	}{
		{"cpu request", "recommendation_sets.cpu_request_current", compatSortByCPUDESC},
		{"cpu variation", "recommendation_sets.cpu_variation_short_cost_pct", compatSortByCPUDESC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := hcpOrder(t, tc.orderBy)
			assert.Equal(t, tc.want, got,
				"the HCP list shares the compat allowlist; order_by=%s must follow the served column, not a NULL legacy column", tc.orderBy)
			assert.NotEqual(t, compatSortIDASC, got, "a no-op sort falls back to the container_id tiebreak")
		})
	}
}
