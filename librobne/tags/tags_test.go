package tags_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/tags"
	"github.com/redhatinsights/ros-ocp-backend/librobne/tags/tagstest"
)

// decodedLabels round-trips a fixture through JSON so Match sees the same value
// shapes the server's JSONB column yields (float64 numbers, []any arrays, nil
// for null) rather than the Go types the fixture happened to be written with.
func decodedLabels(t *testing.T, labels map[string]any) map[string]any {
	t.Helper()
	if labels == nil {
		return nil
	}
	raw, err := json.Marshal(labels)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// TestMatchParityMatrix runs the shared table against the Go predicate. The SQL
// half of the same table runs in internal/model (testcontainers); the fixtures
// are not special-cased per implementation.
func TestMatchParityMatrix(t *testing.T) {
	t.Parallel()
	for _, c := range tagstest.Matrix() {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, c.Want, tags.Match(decodedLabels(t, c.Labels), c.Filters))
		})
	}
}

func TestParseLegacy(t *testing.T) {
	t.Parallel()

	t.Run("key value", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseLegacy([]string{"environment:production"})
		require.NoError(t, err)
		require.Len(t, filters, 1)
		assert.Equal(t, tags.TagFilter{Key: "environment", Values: []string{"production"}}, filters[0])
	})

	t.Run("wildcard", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseLegacy([]string{"environment:*"})
		require.NoError(t, err)
		assert.Equal(t, []tags.TagFilter{{Key: "environment", Values: []string{"*"}}}, filters)
	})

	t.Run("value may contain colons", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseLegacy([]string{"url:https://example.test:8443"})
		require.NoError(t, err)
		require.Len(t, filters, 1)
		assert.Equal(t, "https://example.test:8443", filters[0].Values[0])
	})

	t.Run("repeated key unions values", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseLegacy([]string{"env:prod", "env:stage", "team:pay"})
		require.NoError(t, err)
		byKey := map[string][]string{}
		for _, f := range filters {
			byKey[f.Key] = f.Values
		}
		assert.Equal(t, []string{"prod", "stage"}, byKey["env"])
		assert.Equal(t, []string{"pay"}, byKey["team"])
	})

	t.Run("empty values are skipped", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseLegacy([]string{"", "  ", "env:prod"})
		require.NoError(t, err)
		assert.Len(t, filters, 1)
	})

	t.Run("missing colon is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := tags.ParseLegacy([]string{"environment"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected key:value")
	})

	t.Run("empty key is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := tags.ParseLegacy([]string{":prod"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected key:value")
	})
}

func TestParseQueryParams(t *testing.T) {
	t.Parallel()

	t.Run("include splits comma values", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseQueryParams(map[string][]string{
			"filter[tag:environment]": {"production", "staging,dev"},
		})
		require.NoError(t, err)
		require.Len(t, filters, 1)
		assert.Equal(t, []string{"production", "staging", "dev"}, filters[0].Values)
		assert.False(t, filters[0].Exclude)
	})

	t.Run("exact folds into include", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseQueryParams(map[string][]string{
			"filter[exact:tag:environment]": {"production"},
		})
		require.NoError(t, err)
		require.Len(t, filters, 1)
		assert.Equal(t, "environment", filters[0].Key)
		assert.False(t, filters[0].Exclude)
	})

	t.Run("exclude forms set the direction", func(t *testing.T) {
		t.Parallel()
		for _, key := range []string{"exclude[tag:environment]", "exclude[exact:tag:environment]"} {
			filters, err := tags.ParseQueryParams(map[string][]string{key: {"production"}})
			require.NoError(t, err)
			require.Len(t, filters, 1)
			assert.True(t, filters[0].Exclude, "key %q", key)
		}
	})

	t.Run("unrelated keys are ignored", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseQueryParams(map[string][]string{"filter[cluster]": {"c1"}})
		require.NoError(t, err)
		assert.Empty(t, filters)
	})

	t.Run("repeated parameters union values", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseQueryParams(map[string][]string{
			"filter[tag:env]": {"prod,stage", "dev"},
		})
		require.NoError(t, err)
		require.Len(t, filters, 1)
		assert.Equal(t, []string{"prod", "stage", "dev"}, filters[0].Values)
	})

	t.Run("empty key is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := tags.ParseQueryParams(map[string][]string{"filter[tag:]": {"production"}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid tag filter key")
	})

	t.Run("no values is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := tags.ParseQueryParams(map[string][]string{"filter[tag:env]": {",", " "}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requires at least one value")
	})

	t.Run("key may contain a colon", func(t *testing.T) {
		t.Parallel()
		filters, err := tags.ParseQueryParams(map[string][]string{"filter[tag:a:b]": {"v"}})
		require.NoError(t, err)
		require.Len(t, filters, 1)
		assert.Equal(t, "a:b", filters[0].Key)
	})
}

func TestSplitDirections_DropsWildcardExclude(t *testing.T) {
	t.Parallel()
	include, exclude := tags.SplitDirections([]tags.TagFilter{
		{Key: "env", Values: []string{"prod"}},
		{Key: "team", Values: []string{"pay"}, Exclude: true},
		{Key: "zone", Values: []string{"*"}, Exclude: true},
		{Key: "", Values: []string{"orphan"}},
		{Key: "novalue"},
	})
	require.Len(t, include, 1)
	assert.Equal(t, "env", include[0].Key)
	require.Len(t, exclude, 1)
	assert.Equal(t, "team", exclude[0].Key)
}
