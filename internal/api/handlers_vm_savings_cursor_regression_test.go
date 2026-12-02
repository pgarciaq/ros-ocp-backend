package api

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// #1022 (S01-02): the savings order key sorts on estimated_savings_cents, a
// BIGINT column. The cursor has to carry the same unit and type; encoding
// dollars made pgx narrow the float64 into the bigint bind (20.0 for 2000
// cents), so page 2 skipped every row between 20 and 2000 cents.
func TestVMSortValue_SavingsOrderKeyIsIntegerCents(t *testing.T) {
	cents := int64(2000)
	rec := model.VMRecommendation{EstimatedSavingsCents: &cents}

	for _, key := range []string{"estimated_monthly_savings", "savings", "savings_amount"} {
		t.Run(key, func(t *testing.T) {
			got, ok := vmSortValue(rec, key)
			require.True(t, ok, "%s must be an allowlisted sort key", key)
			cursorCents, isInt64 := got.(int64)
			if !isInt64 {
				t.Fatalf("%s encoded %T(%v): the keyset column is estimated_savings_cents, so the cursor must carry int64 cents, not dollars",
					key, got, got)
			}
			assert.Equal(t, int64(2000), cursorCents, "%s must encode %d cents unchanged", key, cents)
		})
	}
}

// #1022 (S10-01): a boundary row whose savings is NULL has to pin the order key
// with an explicit null. With an absent sort value HasSort stayed false, the
// seek degraded to the tie-breaker alone, and page 2 re-served every non-NULL
// row whose tie was greater than the boundary's.
func TestVMNextCursor_NullSavingsEncodesExplicitNull(t *testing.T) {
	rec := model.VMRecommendation{
		ClusterUUID: uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		VMName:      "vm-a",
		Namespace:   "ns-a",
		Term:        "medium_term",
		Engine:      "cost",
	}

	encoded, ok := vmNextCursor("estimated_monthly_savings", rec)
	require.True(t, ok, "the savings order key must produce a cursor")

	decoded, err := DecodeVMCursor(encoded)
	require.NoError(t, err)

	if len(decoded.SortValue) == 0 {
		t.Fatalf("cursor for a NULL-savings boundary carried no sort marker: HasSort stays false, so the seek falls back to the tie-breaker and page 2 re-serves the non-NULL rows")
	}
	assert.Equal(t, "null", string(decoded.SortValue),
		"the sort marker for a NULL boundary must be an explicit JSON null, distinct from an absent value")
}

// A non-NULL boundary still encodes a present value, so the explicit-null marker
// only ever replaces an omission.
func TestVMNextCursor_PresentSavingsKeepsValue(t *testing.T) {
	cents := int64(20)
	rec := model.VMRecommendation{
		ClusterUUID:           uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		VMName:                "vm-b",
		Namespace:             "ns-b",
		EstimatedSavingsCents: &cents,
	}
	encoded, ok := vmNextCursor("estimated_monthly_savings", rec)
	require.True(t, ok)
	decoded, err := DecodeVMCursor(encoded)
	require.NoError(t, err)
	assert.Equal(t, "20", string(decoded.SortValue))
}
