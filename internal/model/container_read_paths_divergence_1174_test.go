package model

// #1174 / V21-LEG1-S13-02: the two container readers pick the pinned term/engine
// row differently, and today only a hardcoded `true` keeps the wrong one out of
// service.
//
// The live org_container_keys path puts the term/engine pin in the LEFT JOIN's ON
// clause (#996), so a container that has no short/cost row still appears — the
// #850 review added the LEFT JOIN for exactly that population. The dormant
// recommendation_sets path puts the pin in a WHERE, which evaluates to NULL for
// that container and turns the same join into an inner join: the container
// vanishes from the list while the count, which never receives the pin, keeps it.
//
// Deleting the path would contradict the coverage #840's review demanded for it,
// and ADR-0306 keeps it as the fallback, so the divergence is pinned here
// instead: the two populations are measured, and the routing switch is asserted.
// Anyone re-routing to the DISTINCT path reads this failure first and moves the
// pin into a join, rather than shipping a list whose rows and total disagree.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

func TestContainerReadPaths_PinPlacementDecidesWhichContainersAppear_1174(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	const clusterUUID = "7c1e2b30-4a5e-4a5d-9d1f-3f0c1d2e3f40"
	orgID := testutil.TestOrgID
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'pin-placement', 'src-1', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	base := types.ContainerRec{
		OrgID:           orgID,
		ClusterUUID:     clusterUUID,
		Namespace:       "demo-app",
		Workload:        "web",
		WorkloadType:    "deployment",
		RecCPURequestMC: 100,
	}
	pinned := base
	pinned.ContainerName = "c-pinned"
	pinned.Term = "short"
	pinned.Engine = "cost"
	// No short/cost row at all: the container exists only under medium/performance.
	pinless := base
	pinless.ContainerName = "c-pinless"
	pinless.Term = "medium"
	pinless.Engine = "performance"
	require.NoError(t, pgrec.WriteRecommendations(ctx, pool, []types.ContainerRec{pinned, pinless}))

	for _, c := range []string{"c-pinned", "c-pinless"} {
		testutil.SeedOrgContainerKey(t, pool, orgID, clusterUUID, "demo-app", "web", "deployment", c)
	}

	// A per-term variation sort is what produces the pin. Ordering by an
	// ordinary column leaves pin == nil on both paths and hides the difference.
	opts := listoptions.ListOptions{
		Limit:    10,
		OrderHow: listoptions.OrderDesc,
		OrderBy:  "recommendation_sets.cpu_variation_medium_performance_pct",
	}
	params := map[string]interface{}{}
	perms := map[string][]string{"*": {}}

	keysPage, err := getNativeRecommendationsFromOrgKeys(
		database.DB, orgID, opts, params, perms, money.DefaultCurrency)
	require.NoError(t, err)
	distinctPage, err := getNativeRecommendationsDistinct(
		database.DB, orgID, opts, params, perms, money.DefaultCurrency)
	require.NoError(t, err)

	assert.Len(t, keysPage.Results, 2,
		"the live keys path LEFT JOINs the pinned row (#996), so the container without a short/cost row is still listed")
	assert.Len(t, distinctPage.Results, 1,
		"the dormant DISTINCT path puts the same pin in a WHERE, so that container disappears (recommendation_set_native.go:649-656). "+
			"Before routing this path back into service, move the pin into the LEFT JOIN like the keys path: otherwise the page "+
			"drops rows the count keeps (#996/#850)")
	assert.Equal(t, 2, keysPage.Count,
		"the keys path's total agrees with its rows; the DISTINCT path cannot, because its count never receives the pin")
}

// TestUsesOrgContainerKeys_RoutingIsTheOnlyGuard_1174 names what keeps the
// divergent path dormant. A hardcoded true is not documentation: if this
// assertion fails, make the DISTINCT path agree with the keys path before
// changing the route (see the test above).
func TestUsesOrgContainerKeys_RoutingIsTheOnlyGuard_1174(t *testing.T) {
	assert.True(t, usesOrgContainerKeys(nil),
		"getNativeRecommendationsDistinct is dormant while this returns true (ADR-0306). "+
			"Re-routing it without moving the pin from WHERE into the LEFT JOIN serves a list that drops pin-less containers")
}
