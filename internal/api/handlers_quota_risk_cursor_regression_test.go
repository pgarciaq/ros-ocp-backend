package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// quotaRiskOrderCol is the order expression both routes register for
// risk_level; the seek SQL compares it as an integer rank.
const quotaRiskOrderCol = `CASE risk_level WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END`

// #1023 (S01-03 / S01-04): both quota routes encode the risk_level rank the
// seek SQL binds. The string "high" against the integer CASE expression made
// the follow-up request answer 503 instead of serving page 2.
func TestQuotaRiskLevelCursorEncodesIntegerRank(t *testing.T) {
	cases := []struct {
		level string
		rank  int
	}{
		{"high", 3},
		{"medium", 2},
		{"low", 1},
		{"", 0},
		{"unexpected", 0},
	}

	for _, tc := range cases {
		t.Run("/quota "+tc.level, func(t *testing.T) {
			got := quotaSortValue(QuotaRecommendationListItem{RiskLevel: tc.level}, quotaRiskOrderCol)
			rank, ok := got.(int)
			if !ok {
				t.Fatalf("/quota encoded %T(%v) for risk_level=%q: the seek compares the integer rank CASE, so the cursor must carry the int rank %d",
					got, got, tc.level, tc.rank)
			}
			assert.Equal(t, tc.rank, rank)
		})

		t.Run("/cluster-quota "+tc.level, func(t *testing.T) {
			got := clusterQuotaSortValue(ClusterQuotaRecommendationListItem{RiskLevel: tc.level}, quotaRiskOrderCol)
			rank, ok := got.(int)
			if !ok {
				t.Fatalf("/cluster-quota encoded %T(%v) for risk_level=%q: the seek compares the integer rank CASE, so the cursor must carry the int rank %d",
					got, got, tc.level, tc.rank)
			}
			assert.Equal(t, tc.rank, rank)
		})
	}
}

// The round trip is what the client exercises: encoder -> cursor -> seek args.
// A label bound against the rank expression is the page-2 503.
func TestQuotaRiskLevelSeekBindsRankNotLabel(t *testing.T) {
	for _, level := range []string{"high", "medium", "low"} {
		t.Run("/quota "+level, func(t *testing.T) {
			sortValue := quotaSortValue(QuotaRecommendationListItem{RiskLevel: level}, quotaRiskOrderCol)
			cursor := QuotaCursor{
				ClusterUUID: "c1",
				Namespace:   "ns-a",
				QuotaName:   "quota-a",
				SortValue:   model.PaginationSortValueJSON(sortValue),
				OrderBy:     quotaRiskOrderCol,
			}
			clause, args, _, err := quotaSeekSQL(quotaRiskOrderCol, "asc", cursor, true, 4)
			require.NoError(t, err)
			assert.Contains(t, clause, "CASE risk_level")
			require.NotEmpty(t, args)
			if label, isLabel := args[0].(string); isLabel {
				t.Fatalf("seek bound %q as text against the integer rank CASE: that is the page-2 503 (#1023)", label)
			}
		})

		t.Run("/cluster-quota "+level, func(t *testing.T) {
			sortValue := clusterQuotaSortValue(ClusterQuotaRecommendationListItem{RiskLevel: level}, quotaRiskOrderCol)
			cursor := ClusterQuotaCursor{
				ClusterUUID:      "c1",
				ClusterQuotaName: "crq-a",
				SortValue:        model.PaginationSortValueJSON(sortValue),
				OrderBy:          quotaRiskOrderCol,
			}
			clause, args, _, err := clusterQuotaSeekSQL(quotaRiskOrderCol, "asc", cursor, true, 4)
			require.NoError(t, err)
			assert.Contains(t, clause, "CASE risk_level")
			require.NotEmpty(t, args)
			if label, isLabel := args[0].(string); isLabel {
				t.Fatalf("seek bound %q as text against the integer rank CASE: that is the page-2 503 (#1023)", label)
			}
		})
	}
}

// #1172 (V21-LEG5-API-A-04): a projection rewrites RiskLevel on the page after
// the SQL already ordered it on the persisted rank. The cursor was encoded from
// the projected label, so a boundary row persisted "medium" and projected down to
// "low" carried rank 1 into a seek that orders on the persisted rank — the
// following descending page then skipped the persisted-medium row sitting
// between rank 3 and rank 1.
func TestQuotaRiskLevelCursorEncodesPersistedRankAfterProjection(t *testing.T) {
	t.Run("/quota", func(t *testing.T) {
		item := QuotaRecommendationListItem{RiskLevel: "low"} // what the projection returned
		item.rawRiskLevel = "medium"                          // what the SQL ordered on

		got := quotaSortValue(item, quotaRiskOrderCol)
		rank, ok := got.(int)
		require.True(t, ok, "risk_level encodes the integer rank, not %T(%v)", got, got)
		assert.Equal(t, 2, rank,
			"the cursor must carry the persisted rank the ORDER BY/seek compares, not the projected one")

		cursor := QuotaCursor{
			ClusterUUID: "c1", Namespace: "ns-a", QuotaName: "quota-a",
			SortValue: model.PaginationSortValueJSON(got),
			OrderBy:   quotaRiskOrderCol,
		}
		_, args, _, err := quotaSeekSQL(quotaRiskOrderCol, "desc", cursor, true, 4)
		require.NoError(t, err)
		require.NotEmpty(t, args)
		assert.EqualValues(t, 2, args[0], "the descending seek must bind the persisted rank; args: %v", args)
	})

	t.Run("/cluster-quota", func(t *testing.T) {
		item := ClusterQuotaRecommendationListItem{RiskLevel: "low"}
		item.rawRiskLevel = "medium"

		got := clusterQuotaSortValue(item, quotaRiskOrderCol)
		rank, ok := got.(int)
		require.True(t, ok, "risk_level encodes the integer rank, not %T(%v)", got, got)
		assert.Equal(t, 2, rank,
			"the cursor must carry the persisted rank the ORDER BY/seek compares, not the projected one")

		cursor := ClusterQuotaCursor{
			ClusterUUID: "c1", ClusterQuotaName: "crq-a",
			SortValue: model.PaginationSortValueJSON(got),
			OrderBy:   quotaRiskOrderCol,
		}
		_, args, _, err := clusterQuotaSeekSQL(quotaRiskOrderCol, "desc", cursor, true, 4)
		require.NoError(t, err)
		require.NotEmpty(t, args)
		assert.EqualValues(t, 2, args[0], "the descending seek must bind the persisted rank; args: %v", args)
	})

	// A row built in memory (the projection's own output, no persisted read)
	// still encodes its own level: there is no persisted rank to prefer.
	t.Run("in-memory rows fall back to their own level", func(t *testing.T) {
		assert.Equal(t, 1, quotaSortValue(QuotaRecommendationListItem{RiskLevel: "low"}, quotaRiskOrderCol))
		assert.Equal(t, 1, clusterQuotaSortValue(ClusterQuotaRecommendationListItem{RiskLevel: "low"}, quotaRiskOrderCol))
	})
}
