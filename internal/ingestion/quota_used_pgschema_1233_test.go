package ingestion

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgschema"
)

// TestPGSchemaUsedMergeTruthTable executes the SQL-only builders on real
// PostgreSQL. String checks alone cannot catch a SQL three-valued-logic error
// in the unknown-absorbing merge. The state list deliberately includes
// legacy zero/negative values, presence-v1 zero, and both transition
// directions; the known bit is test metadata, not an input to the expression.
func TestPGSchemaUsedMergeTruthTable(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	type state struct {
		label     string
		value     *int64
		semantics int16
		mask      int16
		known     bool
	}
	states := []state{
		{label: "legacy_null", value: nil, semantics: 0, mask: 1, known: false},
		{label: "legacy_zero", value: qupPtr(0), semantics: 0, mask: 2, known: false},
		{label: "legacy_negative", value: qupPtr(-3), semantics: 0, mask: 4, known: false},
		{label: "legacy_positive", value: qupPtr(11), semantics: 0, mask: 8, known: true},
		{label: "presence_null", value: nil, semantics: 1, mask: 16, known: false},
		{label: "presence_zero", value: qupPtr(0), semantics: 1, mask: 32, known: true},
		{label: "presence_negative", value: qupPtr(-5), semantics: 1, mask: 64, known: true},
		{label: "presence_positive", value: qupPtr(7), semantics: 1, mask: 0, known: true},
	}

	values := ""
	for i, s := range states {
		if i > 0 {
			values += ",\n"
		}
		values += fmt.Sprintf("\t\t('%s', %s::bigint, %d::smallint, %d::smallint, %t)",
			s.label, qupSQLValue(s.value), s.semantics, s.mask, s.known)
	}
	mergeValues := pgschema.MergeUsedExpr("e.value", "i.value", "e.semantics", "i.semantics")
	mergeSemantics := pgschema.MergeUsedSemanticsExpr("e.semantics", "i.semantics")
	mergeMask := pgschema.MergeUsedInputMaskExpr("e.mask", "i.mask")

	// Map all seven resource bits to the same legacy value expression so the
	// 64-state truth table exercises every bit derivation. Production tests
	// separately pin each resource column to its own bit.
	resourceBits := []int16{1, 2, 4, 8, 16, 32, 64}
	legacyResources := make([]pgschema.UsedResourceBit, 0, len(resourceBits))
	for _, bit := range resourceBits {
		legacyResources = append(legacyResources, pgschema.UsedResourceBit{
			ValueExpr: "e.value", Bit: int(bit),
		})
	}
	mergeTransitionMask := pgschema.MergeUsedInputMaskWithLegacyPositiveExpr(
		"e.mask", "i.mask", "e.semantics", "i.semantics", legacyResources)
	query := fmt.Sprintf(`
		WITH states(label, value, semantics, mask, known) AS (
			VALUES
%s
		), merged AS (
			SELECT e.label AS existing_case, i.label AS incoming_case,
			       e.value AS existing_value, i.value AS incoming_value,
			       e.known AS existing_known, i.known AS incoming_known,
			       e.semantics AS existing_semantics, i.semantics AS incoming_semantics,
			       e.mask AS existing_mask, i.mask AS incoming_mask,
			       %s AS merged_value,
			       %s AS merged_semantics,
			       %s AS merged_mask,
			       %s AS transition_mask
			FROM states e CROSS JOIN states i
		)
		SELECT existing_case, incoming_case,
		       existing_value, incoming_value, existing_known, incoming_known,
		       existing_semantics, incoming_semantics, existing_mask, incoming_mask,
		       merged_value, merged_semantics, merged_mask, transition_mask
		FROM merged
		ORDER BY existing_case, incoming_case`, values, mergeValues, mergeSemantics, mergeMask, mergeTransitionMask)

	rows, err := pool.Query(ctx, query)
	require.NoError(t, err)
	defer rows.Close()

	checked := 0
	for rows.Next() {
		var existingCase, incomingCase string
		var existingValue, incomingValue, mergedValue *int64
		var existingKnown, incomingKnown bool
		var existingSemantics, incomingSemantics, mergedSemantics int16
		var existingMask, incomingMask, mergedMask, transitionMask int16
		require.NoError(t, rows.Scan(
			&existingCase, &incomingCase,
			&existingValue, &incomingValue, &existingKnown, &incomingKnown,
			&existingSemantics, &incomingSemantics, &existingMask, &incomingMask,
			&mergedValue, &mergedSemantics, &mergedMask, &transitionMask,
		))

		var wantValue *int64
		if existingKnown && incomingKnown {
			require.NotNil(t, existingValue, "%s marked known with NULL", existingCase)
			require.NotNil(t, incomingValue, "%s marked known with NULL", incomingCase)
			want := max(*existingValue, *incomingValue)
			wantValue = &want
		}
		wantSemantics := max(existingSemantics, incomingSemantics)
		wantMask := existingMask | incomingMask
		wantTransitionMask := wantMask
		if existingSemantics == 0 && incomingSemantics == 1 &&
			existingValue != nil && *existingValue > 0 {
			for _, bit := range resourceBits {
				wantTransitionMask |= bit
			}
		}

		label := existingCase + " + " + incomingCase
		if wantValue == nil {
			assert.Nilf(t, mergedValue, "%s: unknown must be SQL NULL", label)
		} else if assert.NotNilf(t, mergedValue, "%s: known max must be present", label) {
			assert.Equalf(t, *wantValue, *mergedValue, "%s", label)
		}
		assert.Equalf(t, wantSemantics, mergedSemantics, "%s: semantics", label)
		assert.Equalf(t, wantMask, mergedMask, "%s: mask", label)
		assert.Equalf(t, wantTransitionMask, transitionMask,
			"%s: legacy-positive transition mask", label)
		checked++
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, len(states)*len(states), checked,
		"the complete existing/incoming truth table must execute")
}
