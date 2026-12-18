package model_test

// #1174 / V21-LEG1-S13-01, namespace surface: the compat namespace list must
// sort on the column it displays.
//
// The compat list collapses each namespace to its short/cost row (#607) and
// synthesizes the response blob from every term/engine sibling, exactly like
// the container collapse. The twelve per-term sort keys nevertheless pointed
// at namespace_recommendation_sets.<term>_<engine>_pct, which native ingestion
// never writes (librobne/pgrec/namespace.go populates only the generic
// variation_cpu_request_pct / variation_memory_request_pct). For native data
// every one of those keys was NULL, so PostgreSQL appended the
// (cluster_uuid, namespace_name) tiebreak and the list came back in name order
// whatever header was clicked (#1112 class); for legacy blob rows it read the
// pinned short/cost value while the client saw another term (#1174).
//
// The fixture mirrors each namespace's medium variation against its short one
// (100 - short), so the pinned order and the requested-sibling order are exact
// reversals, and the name tiebreak is a third, different order.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// nsSortSpec is one namespace's sort-relevant values. short* are the pinned
// (short/cost) variations the old order read; medium* are what the response
// shows for the medium keys and what the sort must now use.
type nsSortSpec struct {
	ns                         string
	shortVarCPU, shortVarMem   int32
	mediumVarCPU, mediumVarMem int32
}

var nsSortSpecs = []nsSortSpec{
	{ns: "ns-alpha", shortVarCPU: 30, shortVarMem: 20, mediumVarCPU: 70, mediumVarMem: 80},
	{ns: "ns-bravo", shortVarCPU: 40, shortVarMem: 10, mediumVarCPU: 60, mediumVarMem: 90},
	{ns: "ns-charlie", shortVarCPU: 10, shortVarMem: 40, mediumVarCPU: 90, mediumVarMem: 60},
	{ns: "ns-delta", shortVarCPU: 20, shortVarMem: 30, mediumVarCPU: 80, mediumVarMem: 70},
}

// Expected descending orders. Each differs from the pinned order and from the
// name tiebreak, so a no-op or pinned sort cannot pass by accident.
var (
	nsSortByMediumCPUDESC = []string{"ns-charlie", "ns-delta", "ns-alpha", "ns-bravo"}
	nsSortByMediumMemDESC = []string{"ns-bravo", "ns-alpha", "ns-delta", "ns-charlie"}
	nsSortByShortCPUDESC  = []string{"ns-bravo", "ns-alpha", "ns-delta", "ns-charlie"}
	nsSortByShortMemDESC  = []string{"ns-charlie", "ns-delta", "ns-alpha", "ns-bravo"}
	nsSortNameASC         = []string{"ns-alpha", "ns-bravo", "ns-charlie", "ns-delta"}
)

// seedCompatSortNamespaces writes six term/engine rows per namespace with the
// native write shape: generic variation columns only, per-term columns left
// NULL exactly as ingestion leaves them.
func seedCompatSortNamespaces(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, $2, 'compat-ns-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, orgID, clusterUUID)
	require.NoError(t, err)

	for _, spec := range nsSortSpecs {
		nsID := model.NativeNamespaceID(clusterUUID, spec.ns)
		for _, row := range []struct {
			term, engine   string
			varCPU, varMem int32
		}{
			{"short", "cost", spec.shortVarCPU, spec.shortVarMem},
			{"short", "performance", spec.shortVarCPU, spec.shortVarMem},
			// The medium rows carry the mirrored value: reading the pinned row
			// for a medium key inverts the expected order.
			{"medium", "cost", spec.mediumVarCPU, spec.mediumVarMem},
			{"medium", "performance", spec.mediumVarCPU, spec.mediumVarMem},
			{"long", "cost", 50, 50},
			{"long", "performance", 50, 50},
		} {
			_, err := pool.Exec(ctx, `
				INSERT INTO namespace_recommendation_sets (
					org_id, cluster_uuid, namespace_name, namespace_id, term, engine,
					rec_cpu_request_millicores, rec_cpu_limit_millicores,
					rec_memory_request_kib, rec_memory_limit_kib,
					current_cpu_request_millicores, current_cpu_limit_millicores,
					current_memory_request_kib, current_memory_limit_kib,
					variation_cpu_request_pct, variation_memory_request_pct,
					monitoring_start_time, monitoring_end_time, confidence_level, updated_at
				) VALUES ($1, $2::uuid, $3, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
					$15, $16, now() - interval '1 day', now(), 0.92, now())`,
				orgID, clusterUUID, spec.ns, nsID, row.term, row.engine,
				500, 600, 524288, 629145,
				1000, 2000, 1048576, 2097152,
				row.varCPU, row.varMem)
			require.NoError(t, err)
		}
	}
}

// compatNamespaceOrder fetches the compat namespace list once and returns the
// served namespace names in response order.
func compatNamespaceOrder(t *testing.T, orderBy string) []string {
	t.Helper()
	rows, _, err := (&model.NamespaceRecommendationSet{}).GetNamespaceRecommendationSets(
		testutil.TestOrgID,
		listoptions.ListOptions{Limit: 100, OrderBy: orderBy, OrderHow: listoptions.OrderDesc},
		nil, compatSortWildcardPerms,
	)
	require.NoError(t, err)
	require.Len(t, rows, len(nsSortSpecs), "one collapsed row per namespace")
	names := make([]string, 0, len(rows))
	for i := range rows {
		names = append(names, rows[i].Project)
	}
	return names
}

func TestCompatNamespaceList_MediumVariationSortsByRequestedSibling(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortNamespaces(t, pool)

	for _, tc := range []struct {
		name    string
		orderBy string
		want    []string
		pinned  []string
	}{
		{"cpu medium performance", "namespace_recommendation_sets.cpu_variation_medium_performance_pct",
			nsSortByMediumCPUDESC, nsSortByShortCPUDESC},
		{"memory medium cost", "namespace_recommendation_sets.memory_variation_medium_cost_pct",
			nsSortByMediumMemDESC, nsSortByShortMemDESC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compatNamespaceOrder(t, tc.orderBy)
			assert.Equal(t, tc.want, got,
				"order_by=%s must order by the requested term/engine sibling's variation, the value the response shows for it", tc.orderBy)
			assert.NotEqual(t, tc.pinned, got,
				"ordering by the pinned short/cost row is the bug: those values are the exact reverse here")
			assert.NotEqual(t, nsSortNameASC, got,
				"a no-op sort falls back to the (cluster_uuid, namespace_name) tiebreak")
		})
	}

	// The short keys still read the pinned row: that IS the displayed value
	// for the collapsed row's own term.
	assert.Equal(t, nsSortByShortCPUDESC,
		compatNamespaceOrder(t, "namespace_recommendation_sets.cpu_variation_short_cost_pct"),
		"short keys keep the pinned row's value")
}

// TestCompatNamespaceList_MediumTermSpellingStillSorts guards the join's
// vocabulary on the namespace surface: a medium_term row the join misses falls
// back to the pinned short/cost value. ns-charlie carries the highest medium
// variation, so a single-spelling join sends it to the tail.
func TestCompatNamespaceList_MediumTermSpellingStillSorts(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortNamespaces(t, pool)

	ctx := context.Background()
	_, err := pool.Exec(ctx, `UPDATE namespace_recommendation_sets SET term = 'medium_term'
		WHERE org_id = $1 AND namespace_name = 'ns-charlie' AND term = 'medium'`,
		testutil.TestOrgID)
	require.NoError(t, err)

	got := compatNamespaceOrder(t, "namespace_recommendation_sets.cpu_variation_medium_performance_pct")
	assert.Equal(t, nsSortByMediumCPUDESC, got,
		"a medium_term-vocabulary row carries the same value and must sort with it, not fall back to the pinned row")

	// And the namespace is still served at all: the pin keeps its bilingual form.
	require.Len(t, got, len(nsSortSpecs))
}

// TestCompatNamespaceList_SiblingJoinIsOrgScoped is the mutation guard for the
// org predicate: cluster_uuid + namespace_name is not globally unique, so an
// org-blind ON clause matches a co-registered org's rows and duplicates the
// page. The foreign copy's variations are mirrored, so any foreign value that
// enters the sort inverts the asserted order too.
func TestCompatNamespaceList_SiblingJoinIsOrgScoped(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortNamespaces(t, pool)

	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM namespace_recommendation_sets WHERE org_id = $1`, compatSortForeignOrgID)
	})
	_, err := pool.Exec(ctx, `INSERT INTO namespace_recommendation_sets (
			org_id, cluster_uuid, namespace_name, namespace_id, term, engine,
			rec_cpu_request_millicores, rec_cpu_limit_millicores,
			rec_memory_request_kib, rec_memory_limit_kib,
			current_cpu_request_millicores, current_cpu_limit_millicores,
			current_memory_request_kib, current_memory_limit_kib,
			variation_cpu_request_pct, variation_memory_request_pct,
			monitoring_start_time, monitoring_end_time, confidence_level, updated_at)
		SELECT $2, cluster_uuid, namespace_name, namespace_id, term, engine,
			rec_cpu_request_millicores, rec_cpu_limit_millicores,
			rec_memory_request_kib, rec_memory_limit_kib,
			current_cpu_request_millicores, current_cpu_limit_millicores,
			current_memory_request_kib, current_memory_limit_kib,
			100 - variation_cpu_request_pct, 100 - variation_memory_request_pct,
			monitoring_start_time, monitoring_end_time, confidence_level, updated_at
		FROM namespace_recommendation_sets WHERE org_id = $1`,
		testutil.TestOrgID, compatSortForeignOrgID)
	require.NoError(t, err)

	var foreignRows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM namespace_recommendation_sets WHERE org_id = $1`, compatSortForeignOrgID).Scan(&foreignRows))
	require.Equal(t, len(nsSortSpecs)*6, foreignRows,
		"the foreign org must carry the same (cluster_uuid, namespace_name, term, engine) key and mirrored values")

	rows, _, err := (&model.NamespaceRecommendationSet{}).GetNamespaceRecommendationSets(
		testutil.TestOrgID,
		listoptions.ListOptions{Limit: 100, OrderBy: "namespace_recommendation_sets.cpu_variation_medium_performance_pct", OrderHow: listoptions.OrderDesc},
		nil, compatSortWildcardPerms,
	)
	require.NoError(t, err)
	names := make([]string, 0, len(rows))
	for i := range rows {
		names = append(names, rows[i].Project)
	}
	assert.Len(t, names, len(nsSortSpecs),
		"the sibling join must be scoped to the reading org: an org-blind join matches the co-registered org's copy of every namespace key and multiplies the page (got %v)", names)
	assert.Equal(t, nsSortByMediumCPUDESC, names,
		"a sibling from another org must not enter the sort; got %v", names)
}
