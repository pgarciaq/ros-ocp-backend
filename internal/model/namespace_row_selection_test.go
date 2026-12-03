package model_test

// #1095: a stale-inclusive namespace list sorts by a per-row-varying column.
// The DISTINCT ON selector (#923) keeps the term/engine-ASC-first row — the row
// the response displays — so the page order and the cursor must follow the
// displayed value, never a sibling term's extreme. These walks are the
// acceptance the issue asks for: if they pass, the display/order half is
// already coherent on this path and the issue closes on the evidence.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
)

// namespaceWasteRecs writes the two rows the DISTINCT path compares for one
// namespace: long/cost (the term/engine-ASC-first row, which the response
// displays) and short/cost (the sibling that could carry an extreme).
func namespaceWasteRecs(ns string, longCents, shortCents int64) []namespace.NamespaceRec {
	now := time.Now().UTC()
	var recs []namespace.NamespaceRec
	for _, row := range []struct {
		term  string
		cents int64
	}{{"long", longCents}, {"short", shortCents}} {
		recs = append(recs, namespace.NamespaceRec{
			OrgID:               testutil.TestOrgID,
			ClusterUUID:         testutil.TestClusterUUID,
			Namespace:           ns,
			Term:                row.term,
			Engine:              "cost",
			RecCPURequestMC:     100,
			RecMemRequestKiB:    1024,
			MonitoringStartTime: now.Add(-7 * 24 * time.Hour),
			MonitoringEndTime:   now,
		})
	}
	return recs
}

// namespaceWalk pages one namespace at a time through the stale-inclusive
// DISTINCT path (an empty predicate map routes there) and returns the served
// namespaces, the value each response displays, and the cursor sort value that
// closed each non-final page.
func namespaceWalk(
	t *testing.T,
	opts listoptions.ListOptions,
	value func(model.NativeNamespaceResult) int64,
) (names []string, values []int64, cursors []interface{}) {
	t.Helper()
	const maxPages = 8
	for i := 0; i < maxPages; i++ {
		page, err := model.GetNativeNamespaceRecommendations(
			testutil.TestOrgID, opts, map[string]interface{}{}, map[string][]string{"*": {}}, money.DefaultCurrency,
		)
		require.NoError(t, err)
		if len(page.Results) == 0 {
			break
		}
		require.Len(t, page.Results, 1)
		row := page.Results[0]
		names = append(names, row.Project)
		values = append(values, value(row))
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		cursors = append(cursors, page.LastAnchor.SortValue)

		opts.HasCursor = true
		opts.AfterNamespaceName = page.LastAnchor.Namespace
		opts.AfterNSClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNSSortPresent = true
		opts.AfterNSSortValue = page.LastAnchor.SortValue
	}
	return names, values, cursors
}

// namespaceTextWalk is namespaceWalk for the text sorts (category, idle_state).
func namespaceTextWalk(
	t *testing.T,
	opts listoptions.ListOptions,
	value func(model.NativeNamespaceResult) string,
) (names []string, values []string) {
	t.Helper()
	const maxPages = 8
	for i := 0; i < maxPages; i++ {
		page, err := model.GetNativeNamespaceRecommendations(
			testutil.TestOrgID, opts, map[string]interface{}{}, map[string][]string{"*": {}}, money.DefaultCurrency,
		)
		require.NoError(t, err)
		if len(page.Results) == 0 {
			break
		}
		require.Len(t, page.Results, 1)
		row := page.Results[0]
		names = append(names, row.Project)
		values = append(values, value(row))
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)

		opts.HasCursor = true
		opts.AfterNamespaceName = page.LastAnchor.Namespace
		opts.AfterNSClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNSSortPresent = true
		opts.AfterNSSortValue = page.LastAnchor.SortValue
	}
	return names, values
}

func namespaceWasteCents(t *testing.T, r model.NativeNamespaceResult) int64 {
	t.Helper()
	require.NotNil(t, r.EstimatedMonthlyWaste, "fixture rows carry a non-zero waste")
	return r.EstimatedMonthlyWaste.Cents
}

// TestNamespaceList_StaleInclusiveWasteSortFollowsTheDisplayedRow is #1095
// acceptance for the numeric sorts. Displayed wastes are beta 50000,
// gamma 25000, alpha 1000; alpha's short-term sibling (100000) is the global
// maximum, so a selector that ordered by the sort expression before the
// term/engine tie-break would serve alpha first while displaying 1000 — an
// order that contradicts the column.
func TestNamespaceList_StaleInclusiveWasteSortFollowsTheDisplayedRow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	recs := append(
		namespaceWasteRecs("alpha", 1000, 100000),
		append(
			namespaceWasteRecs("beta", 50000, 100),
			namespaceWasteRecs("gamma", 25000, 5000)...,
		)...,
	)
	require.NoError(t, engine.WriteNamespaceRecommendations(ctx, pool, recs))

	for _, spec := range []struct {
		ns    string
		term  string
		cents int64
	}{
		{"alpha", "long", 1000}, {"alpha", "short", 100000},
		{"beta", "long", 50000}, {"beta", "short", 100},
		{"gamma", "long", 25000}, {"gamma", "short", 5000},
	} {
		_, err := pool.Exec(ctx, `UPDATE namespace_recommendation_sets SET estimated_waste_cents = $1
			WHERE org_id = $2 AND namespace_name = $3 AND term = $4 AND engine = 'cost'`,
			spec.cents, testutil.TestOrgID, spec.ns, spec.term)
		require.NoError(t, err)
	}

	opts := listoptions.ListOptions{
		Limit:    1,
		OrderBy:  "namespace_recommendation_sets.estimated_waste_cents",
		OrderHow: listoptions.OrderDesc,
	}
	names, values, cursors := namespaceWalk(t, opts, func(r model.NativeNamespaceResult) int64 {
		return namespaceWasteCents(t, r)
	})

	assert.Equal(t, []string{"beta", "gamma", "alpha"}, names,
		"a three-page walk must serve each namespace once, ordered by the waste it displays (#1095)")
	assert.Equal(t, []int64{50000, 25000, 1000}, values,
		"displayed waste must be strictly non-increasing across three pages (#1095)")
	assert.Equal(t, []interface{}{int64(50000), int64(25000)}, cursors,
		"each cursor must carry the last displayed waste, not a sibling term's extreme (#1095)")
}

// TestNamespaceList_StaleInclusiveTextSortsFollowTheDisplayedValue is #1095
// acceptance for the text sorts: the same row-selection rule must hold for
// category and idle_state, where each fixture's short-term sibling holds the
// extreme string.
func TestNamespaceList_StaleInclusiveTextSortsFollowTheDisplayedValue(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	var recs []namespace.NamespaceRec
	for _, spec := range []struct{ ns, term string }{
		{"alpha", "long"}, {"alpha", "short"},
		{"beta", "long"}, {"beta", "short"},
		{"gamma", "long"}, {"gamma", "short"},
	} {
		recs = append(recs, namespace.NamespaceRec{
			OrgID:               testutil.TestOrgID,
			ClusterUUID:         testutil.TestClusterUUID,
			Namespace:           spec.ns,
			Term:                spec.term,
			Engine:              "cost",
			RecCPURequestMC:     100,
			RecMemRequestKiB:    1024,
			MonitoringStartTime: now.Add(-7 * 24 * time.Hour),
			MonitoringEndTime:   now,
		})
	}
	require.NoError(t, engine.WriteNamespaceRecommendations(ctx, pool, recs))

	// Displayed (long/cost) vs sibling (short/cost): each sibling is the
	// lexicographic extreme, so a sort-first selector inverts the order.
	for _, spec := range []struct{ ns, term, category, idle string }{
		{"alpha", "long", "optimized", "active"},
		{"alpha", "short", "underprovisioned", "zombie"},
		{"beta", "long", "overprovisioned", "idle"},
		{"beta", "short", "optimized", "active"},
		{"gamma", "long", "underprovisioned", "zombie"},
		{"gamma", "short", "overprovisioned", "idle"},
	} {
		_, err := pool.Exec(ctx, `UPDATE namespace_recommendation_sets SET category = $1, idle_state = $2
			WHERE org_id = $3 AND namespace_name = $4 AND term = $5 AND engine = 'cost'`,
			spec.category, spec.idle, testutil.TestOrgID, spec.ns, spec.term)
		require.NoError(t, err)
	}

	t.Run("category", func(t *testing.T) {
		opts := listoptions.ListOptions{
			Limit:    1,
			OrderBy:  "namespace_recommendation_sets.category",
			OrderHow: listoptions.OrderDesc,
		}
		names, values := namespaceTextWalk(t, opts, func(r model.NativeNamespaceResult) string {
			return r.Category
		})
		assert.Equal(t, []string{"gamma", "beta", "alpha"}, names,
			"each namespace must be served once, ordered by the category it displays (#1095)")
		assert.Equal(t, []string{"underprovisioned", "overprovisioned", "optimized"}, values,
			"displayed categories must be strictly non-increasing (#1095)")
	})

	t.Run("idle_state", func(t *testing.T) {
		opts := listoptions.ListOptions{
			Limit:    1,
			OrderBy:  "namespace_recommendation_sets.idle_state",
			OrderHow: listoptions.OrderDesc,
		}
		names, values := namespaceTextWalk(t, opts, func(r model.NativeNamespaceResult) string {
			return r.IdleState
		})
		assert.Equal(t, []string{"gamma", "beta", "alpha"}, names,
			"each namespace must be served once, ordered by the idle state it displays (#1095)")
		assert.Equal(t, []string{"zombie", "idle", "active"}, values,
			"displayed idle states must be strictly non-increasing (#1095)")
	})
}
