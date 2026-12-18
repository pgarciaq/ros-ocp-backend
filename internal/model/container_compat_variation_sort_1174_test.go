package model_test

// #1174 / V21-LEG1-S13-01: the compat variation sort must read the row the
// response shows.
//
// compatContainerVariationColumn mapped all twelve per-term/per-engine keys
// onto the pinned short/cost row's variation column, while the response is
// synthesized from every sibling row. Sorting by cpu_variation_medium_performance
// therefore ordered by the short/cost value and displayed medium/performance
// values — the order contradicted the column the client sorted by.
//
// The seed fixture mirrors every container's medium variation against its
// short one (100 - short), so the two orders are exact reversals: a sort that
// reads the pinned column cannot produce the expected order by accident, and
// the container_id tiebreak is a third, different order.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// The mirrored medium order: reverse of the short/cost order.
var (
	compatSortByMediumCPUDESC = []string{"ctr-charlie", "ctr-delta", "ctr-alpha", "ctr-bravo"}
	compatSortByMediumMemDESC = []string{"ctr-bravo", "ctr-alpha", "ctr-delta", "ctr-charlie"}
)

func TestCompatContainerList_MediumVariationSortsByRequestedSibling(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortContainers(t, pool, false)

	for _, tc := range []struct {
		name    string
		orderBy string
		want    []string
		pinned  []string
	}{
		{"cpu medium performance", "recommendation_sets.cpu_variation_medium_performance_pct",
			compatSortByMediumCPUDESC, compatSortByCPUDESC},
		{"memory medium cost", "recommendation_sets.memory_variation_medium_cost_pct",
			compatSortByMediumMemDESC, compatSortByMemDESC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compatContainerOrder(t, tc.orderBy)
			assert.Equal(t, tc.want, got,
				"order_by=%s must order by the requested term/engine row's variation, which is the value the response shows for it", tc.orderBy)
			assert.NotEqual(t, tc.pinned, got,
				"ordering by the pinned short/cost row is the bug: those values are the exact reverse here")
			assert.NotEqual(t, compatSortIDASC, got, "a no-op sort falls back to the container_id tiebreak")
		})
	}

	// The short keys still read the pinned row: that IS the displayed value
	// for the collapsed row's own term.
	assert.Equal(t, compatSortByCPUDESC,
		compatContainerOrder(t, "recommendation_sets.cpu_variation_short_cost_pct"),
		"short keys keep the pinned row's value")
}

// TestCompatContainerList_ShortTermSpellingStillSorts guards the join's
// vocabulary. COALESCE already falls back to the pinned row, so for the short
// keys the term spelling cannot change the order — but for medium and long it
// can: a row spelled medium_term that the join misses would sort by the
// pinned short/cost value, the exact contradiction being fixed. The compat
// pin is bilingual (term IN ('short','short_term')) because the kruize poller
// spelled terms that way while the native engine emits short/medium/long, so
// the join must speak both. The vocabulary comes from a fixed table, never
// from the request.
func TestCompatContainerList_ShortTermSpellingStillSorts(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortContainers(t, pool, false)

	// Rewrite charlie's medium rows to the other accepted spelling. charlie
	// carries the highest medium variation (90), so a join that speaks only
	// "medium" misses it, falls back to its pinned short value (10), and sends
	// it to the tail instead of the front.
	_, err := pool.Exec(t.Context(), `UPDATE recommendation_sets SET term = 'medium_term'
		WHERE org_id = $1 AND container_name = 'ctr-charlie' AND term = 'medium'`,
		testutil.TestOrgID)
	require.NoError(t, err)

	got := compatContainerOrder(t, "recommendation_sets.cpu_variation_medium_performance_pct")
	assert.Equal(t, compatSortByMediumCPUDESC, got,
		"a medium_term-vocabulary row carries the same value and must sort with it, not fall back to the pinned row")

	// And the container is still served at all (the pin keeps its bilingual form).
	rows, _, err := (&model.RecommendationSet{}).GetRecommendationSets(
		testutil.TestOrgID,
		listoptions.ListOptions{Limit: 100, OrderBy: "recommendation_sets.cpu_variation_medium_performance_pct", OrderHow: listoptions.OrderDesc},
		nil, compatSortWildcardPerms,
	)
	require.NoError(t, err)
	found := false
	for i := range rows {
		if rows[i].Container == "ctr-charlie" {
			found = true
		}
	}
	assert.True(t, found, "the bilingual pin must still serve a short_term-vocabulary container")
}
