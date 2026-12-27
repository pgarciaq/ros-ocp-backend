package api

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

// #1024 (S01-07): the snapshot cursor must encode the row's stored
// estimated_cost_cents. Building it after the display-currency conversion
// stored display cents, so the page boundary moved with the exchange rate and
// following the cursor compared those cents against the stored column.
func TestSnapshotFinalizePage_CursorUsesStoredCents(t *testing.T) {
	storedCents := []int64{1000, 500, 250}
	rows := make([]SnapshotRecommendationResponse, 0, len(storedCents))
	for i, cents := range storedCents {
		c := cents
		rows = append(rows, SnapshotRecommendationResponse{
			ClusterUUID:          "c1",
			Namespace:            "ns-a",
			SnapshotName:         fmt.Sprintf("snap-%d", i),
			EstimatedMonthlyCost: money.FormatCentsToAmountPtr(&c, "USD"),
		})
	}

	// Display currency EUR at a 2.0 rate: every displayed amount doubles, so a
	// cursor built from the converted body would carry 1000 instead of 500.
	const doubleRatePPB int64 = 2_000_000_000

	page, nextCursor, hasNext := snapshotFinalizePage("estimated_cost_cents", rows, 2, doubleRatePPB, "EUR")

	require.True(t, hasNext, "three rows with limit 2 must report a next page")
	require.Len(t, page, 2)
	require.NotEmpty(t, nextCursor)

	// The body keeps the conversion: only the cursor is rate-independent.
	require.NotNil(t, page[0].EstimatedMonthlyCost)
	assert.Equal(t, "20.00", page[0].EstimatedMonthlyCost.Value,
		"the returned body still renders the display-currency amount")
	assert.Equal(t, "EUR", page[0].EstimatedMonthlyCost.Units)

	decoded, err := DecodeSnapshotCursor(nextCursor)
	require.NoError(t, err)
	sortValue, err := decodeCursorSortValue(decoded.SortValue)
	require.NoError(t, err)
	require.NotNil(t, sortValue, "the cursor must carry the boundary row's sort value")

	boundary, ok := sortValue.(int64)
	require.True(t, ok, "an integer cents boundary decodes exactly as int64, got %T", sortValue)
	if boundary != 500 {
		t.Fatalf("cursor boundary %v: the seek compares estimated_cost_cents, so the cursor must carry the stored cents 500 — display-currency cents (1000 at a 2.0 rate) make the page boundary depend on the exchange rate",
			boundary)
	}
}

// A single page (no next cursor) still converts the rows it returns.
func TestSnapshotFinalizePage_SinglePageConvertsBody(t *testing.T) {
	cents := int64(1000)
	rows := []SnapshotRecommendationResponse{{
		ClusterUUID:          "c1",
		Namespace:            "ns-a",
		SnapshotName:         "snap-0",
		EstimatedMonthlyCost: money.FormatCentsToAmountPtr(&cents, "USD"),
	}}

	page, nextCursor, hasNext := snapshotFinalizePage("estimated_cost_cents", rows, 20, 2_000_000_000, "EUR")
	assert.False(t, hasNext)
	assert.Empty(t, nextCursor)
	require.Len(t, page, 1)
	assert.Equal(t, "20.00", page[0].EstimatedMonthlyCost.Value)
}

// Non-money order keys are untouched by the conversion, before or after it.
func TestSnapshotFinalizePage_NonMoneyOrderKey(t *testing.T) {
	cents := int64(1000)
	rows := []SnapshotRecommendationResponse{
		{ClusterUUID: "c1", Namespace: "ns-a", SnapshotName: "snap-0", AgeDays: 40, EstimatedMonthlyCost: money.FormatCentsToAmountPtr(&cents, "USD")},
		{ClusterUUID: "c1", Namespace: "ns-a", SnapshotName: "snap-1", AgeDays: 10, EstimatedMonthlyCost: money.FormatCentsToAmountPtr(&cents, "USD")},
	}

	if _, nextCursor, _ := snapshotFinalizePage("age_days", rows, 1, 2_000_000_000, "EUR"); nextCursor != "" {
		decoded, err := DecodeSnapshotCursor(nextCursor)
		require.NoError(t, err)
		assert.Equal(t, "40", string(decoded.SortValue))
	}
}
