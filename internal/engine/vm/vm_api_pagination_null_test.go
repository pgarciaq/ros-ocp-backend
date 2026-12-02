package vm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1022 (S10-01): the cursor stores an explicit JSON null when the boundary
// row's sort value was NULL. The seek must then continue inside the NULL block
// (the columns sort NULLS LAST). Binding a value — which is what decoding "null"
// as an empty string used to do — matched the non-NULL rows page 1 had already
// served.
func TestVMKeysetSeekClause_ExplicitNullSortValueStaysInNullBlock(t *testing.T) {
	cursor := VMListCursor{
		ClusterUUID: "c1",
		VMName:      "vm-a",
		Namespace:   "ns-a",
		Term:        "medium_term",
		Engine:      "cost",
		SortValue:   json.RawMessage("null"),
		HasSort:     true,
	}

	clause, args, nextIdx, err := vmKeysetSeekClause("estimated_savings_cents", "DESC", cursor, 7)
	require.NoError(t, err, "an explicit null sort value is a valid cursor")

	if !strings.Contains(clause, "(estimated_savings_cents) IS NULL") {
		t.Fatalf("seek clause %q does not stay inside the NULL block: page 2 would re-serve the non-NULL savings rows", clause)
	}
	if strings.Contains(clause, "IS NOT DISTINCT FROM") {
		t.Fatalf("seek clause %q binds a sort value for a NULL boundary instead of the is-null predicate", clause)
	}
	assert.Equal(t,
		[]any{"c1", "vm-a", "ns-a", "medium_term", "cost"},
		args,
		"a NULL boundary binds only the tie-breaker columns")
	assert.Equal(t, 12, nextIdx)
}

// The bigint keyset column keeps its exact cents: decoding must not round-trip
// integer cents through float64.
func TestDecodeVMCursorSortValue_IntegerCentsDecodeAsInt64(t *testing.T) {
	got, err := decodeVMCursorSortValue(json.RawMessage("2000"))
	require.NoError(t, err)

	cents, ok := got.(int64)
	if !ok {
		t.Fatalf("decoded %T(%v): estimated_savings_cents is BIGINT, so integer cents must decode as int64 rather than float64", got, got)
	}
	assert.Equal(t, int64(2000), cents)
}

func TestDecodeVMCursorSortValue_ExplicitNull(t *testing.T) {
	got, err := decodeVMCursorSortValue(json.RawMessage(" null "))
	require.NoError(t, err)
	assert.Nil(t, got, "an explicit JSON null means the boundary row's sort value was NULL")
}

// The three-page walk over cents {5000, 2000, 500, 20} in both directions: with
// the cursor holding cents, each page's seek drops only the rows already served.
// This asserts the two page-1 artifacts directly — the encoded type is int64 and
// the DESC predicate compares that exact value.
func TestVMKeysetSeekClause_SavingsCentsWalk(t *testing.T) {
	cents := []int64{5000, 2000, 500, 20}
	for _, orderHow := range []string{"DESC", "ASC"} {
		for i, boundary := range cents {
			t.Run(fmt.Sprintf("%s/%d", orderHow, i), func(t *testing.T) {
				raw, err := json.Marshal(boundary)
				require.NoError(t, err)
				cursor := VMListCursor{
					ClusterUUID: "c1",
					VMName:      fmt.Sprintf("vm-%d", i),
					Namespace:   "ns",
					Term:        "medium_term",
					Engine:      "cost",
					SortValue:   raw,
					HasSort:     true,
				}
				clause, args, _, seekErr := vmKeysetSeekClause("estimated_savings_cents", orderHow, cursor, 1)
				require.NoError(t, seekErr)
				require.GreaterOrEqual(t, len(args), 2)
				boundCents, isInt64 := args[0].(int64)
				if !isInt64 {
					t.Fatalf("%s seek bound %T(%v): the boundary must bind int64 cents, not dollars", orderHow, args[0], args[0])
				}
				assert.Equal(t, boundary, boundCents, "%s seek must bind the cursor's exact cents", orderHow)
				if orderHow == "DESC" {
					assert.Contains(t, clause, "(estimated_savings_cents) < $1")
				} else {
					assert.Contains(t, clause, "(estimated_savings_cents) > $1")
				}
			})
		}
	}
}
