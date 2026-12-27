package api

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// #1233 D8: comparing adjacent integer keys after converting both to float64
// makes 2^53+1 and 2^53+2 the same cursor position.
func TestTask10CompareSortValuesExactIntegers(t *testing.T) {
	const (
		twoTo53       = int64(9007199254740992)
		above2p53     = int64(9007199254740993)
		nextAbove2p53 = int64(9007199254740994)
	)
	assert.Equal(t, -1, compareSortValues(twoTo53, above2p53),
		"2^53 and 2^53+1 collapse through float64")
	assert.Equal(t, -1, compareSortValues(above2p53, nextAbove2p53))
	assert.Equal(t, 1, compareSortValues(nextAbove2p53, above2p53))
	assert.Equal(t, 0, compareSortValues(above2p53, above2p53))
	assert.Equal(t, -1, compareSortValues(int64(math.MinInt64), above2p53))
	assert.Equal(t, 1, compareSortValues(int64(math.MaxInt64), above2p53))
}

func TestTask10QuotaCursorMetadataAcceptsExactIntegerAndKnownZero(t *testing.T) {
	for _, tc := range []struct {
		name     string
		orderBy  string
		raw      string
		expected bool
	}{
		{name: "risk known zero", orderBy: quotaRiskOrderExpr, raw: `0`, expected: true},
		{name: "risk exact above 2^53", orderBy: quotaRiskOrderExpr, raw: `9007199254740993`, expected: true},
		{name: "utilization exact above 2^53", orderBy: quotaNamespaceUtilizationOrderExpr, raw: `9007199254740994`, expected: true},
		{name: "savings exact above 2^53", orderBy: quotaNamespaceSavingsSortKeySQL(), raw: `9007199254740993`, expected: true},
		{name: "legacy decimal remains numeric", orderBy: quotaRiskOrderExpr, raw: `1.5`, expected: true},
		{name: "namespace is text", orderBy: "namespace", raw: `"ns-a"`, expected: true},
		{name: "namespace rejects integer", orderBy: "namespace", raw: `1`, expected: false},
		{name: "out of int64 range is rejected", orderBy: quotaRiskOrderExpr, raw: `9223372036854775808`, expected: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, quotaSortValueMatchesOrder(tc.orderBy, json.RawMessage(tc.raw)))
		})
	}

	assert.True(t, quotaFlatCursorMetadataValid(
		"known", "asc", "flat", "namespace", "namespace", "asc", json.RawMessage(`"ns-a"`),
	))
	assert.True(t, quotaFlatCursorMetadataValid(
		"known", "asc", "flat", quotaRiskOrderExpr, quotaRiskOrderExpr, "asc", json.RawMessage(`0`),
	), "known zero must carry sv=0")
	assert.True(t, quotaFlatCursorMetadataValid(
		"null", "desc", "flat", quotaRiskOrderExpr, quotaRiskOrderExpr, "desc", nil,
	), "null state must omit sv")
	assert.False(t, quotaFlatCursorMetadataValid(
		"known", "asc", "flat", quotaRiskOrderExpr, quotaRiskOrderExpr, "asc", nil,
	), "known state without sv is inconsistent")
	assert.False(t, quotaFlatCursorMetadataValid(
		"null", "asc", "flat", quotaRiskOrderExpr, quotaRiskOrderExpr, "asc", json.RawMessage(`0`),
	), "null state carrying sv=0 is inconsistent")
	assert.False(t, quotaFlatCursorMetadataValid(
		"known", "desc", "flat", quotaRiskOrderExpr, quotaRiskOrderExpr, "asc", json.RawMessage(`1`),
	), "direction changes restart at page 1")
	assert.False(t, quotaFlatCursorMetadataValid(
		"known", "asc", "grouped", quotaRiskOrderExpr, quotaRiskOrderExpr, "asc", json.RawMessage(`1`),
	), "flat/grouped mode changes restart at page 1")
	assert.True(t, quotaGroupedCursorMetadataValid("known", "asc", "grouped", "cluster-a", nil, ""))
	assert.False(t, quotaGroupedCursorMetadataValid("known", "asc", "grouped", "", nil, ""))
}
