package model

// #1174 static guard: every allowlisted per-term variation sort key must
// resolve to a sibling pin. compatContainerOrderBy falls through to the raw
// column when compatContainerVariationPinFor has no entry, and those legacy
// columns are all-NULL under native ingestion — the silent no-op sort #1112
// fixed. This test is the tripwire: a key added to ContainerAllowedOrderBy (or
// a term dropped from compatTermVocabulary) fails here instead of quietly
// sorting nothing.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
)

func TestCompatContainerOrderBy_EveryVariationKeyHasASiblingPin_1174(t *testing.T) {
	variationKeys := 0
	for apiKey, dbCol := range listoptions.ContainerAllowedOrderBy {
		m := containerVariationOrderByRe.FindStringSubmatch(apiKey)
		if m == nil {
			continue
		}
		variationKeys++
		t.Run(apiKey, func(t *testing.T) {
			sort := compatContainerOrderBy(dbCol)
			require.NotNil(t, sort.pin,
				"%s resolves to no sibling pin; it would sort the all-NULL legacy column instead", dbCol)
			assert.Len(t, sort.pin.terms, 2,
				"the pin must carry both spellings the store accepts (kruize poller + native)")
			assert.Equal(t, m[3], sort.pin.engine)
			want := "variation_cpu_request_pct"
			if m[1] == "memory" {
				want = "variation_memory_request_pct"
			}
			assert.Equal(t, want, sort.pin.column)
			assert.Contains(t, sort.expr, "sort_sibling."+want,
				"the ordering expression must read the sibling, not the pinned row")
		})
	}
	assert.Equal(t, 12, variationKeys,
		"twelve per-term variation keys (2 resources x 3 terms x 2 engines) are allowlisted; "+
			"if this count changes, the pin table and the vocabulary must follow")
}

// TestCompatNamespaceOrderBy_EveryVariationKeyHasASiblingPin_1174 is the same
// tripwire for the namespace compat surface: NsAllowedOrderBy carries the same
// twelve keys, and a key without a pin falls through to the per-term column
// native ingestion never writes.
func TestCompatNamespaceOrderBy_EveryVariationKeyHasASiblingPin_1174(t *testing.T) {
	variationKeys := 0
	for apiKey, dbCol := range listoptions.NsAllowedOrderBy {
		m := containerVariationOrderByRe.FindStringSubmatch(apiKey)
		if m == nil {
			continue
		}
		variationKeys++
		t.Run(apiKey, func(t *testing.T) {
			sort := compatNamespaceOrderBy(dbCol)
			require.NotNil(t, sort.pin,
				"%s resolves to no sibling pin; it would sort the all-NULL per-term column instead", dbCol)
			assert.Len(t, sort.pin.terms, 2,
				"the pin must carry both spellings the store accepts (kruize poller + native)")
			assert.Equal(t, m[3], sort.pin.engine)
			want := "variation_cpu_request_pct"
			if m[1] == "memory" {
				want = "variation_memory_request_pct"
			}
			assert.Equal(t, want, sort.pin.column)
			assert.Contains(t, sort.expr, "sort_sibling."+want,
				"the ordering expression must read the sibling, not the pinned row")
			assert.Contains(t, sort.expr, "namespace_recommendation_sets."+want,
				"the COALESCE fallback must read the pinned namespace row")
		})
	}
	assert.Equal(t, 12, variationKeys,
		"twelve per-term variation keys (2 resources x 3 terms x 2 engines) are allowlisted; "+
			"if this count changes, the pin table and the vocabulary must follow")
}
