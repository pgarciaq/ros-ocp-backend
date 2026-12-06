package model

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestSplitNativeListQueryParams_DuplicatesFilterAtomsToDetail(t *testing.T) {
	t.Parallel()

	queryParams := map[string]interface{}{
		"rs.stale = ?":                false,
		"LOWER(rs.workload_type) = ?": []string{"deployment"},
		TagFiltersQueryKey:            []TagFilter{{Key: "environment", Values: []string{"production"}}},
	}
	keys, detail := splitNativeListQueryParams(queryParams)

	require.Equal(t, []string{"deployment"}, keys["LOWER(rs.workload_type) = ?"])
	assert.Equal(t, false, keys["rs.stale = ?"], "stale filter must appear in keysParams for ock.is_stale")
	assert.Equal(t, []string{"deployment"}, detail["LOWER(rs.workload_type) = ?"])
	assert.Equal(t, false, detail["rs.stale = ?"], "stale filter must also appear in detailParams for rs.stale")
	_, hasTagFilters := keys[TagFiltersQueryKey]
	assert.False(t, hasTagFilters)
	_, hasTagFiltersDetail := detail[TagFiltersQueryKey]
	assert.False(t, hasTagFiltersDetail)
}

func TestRemapNativeKeysQueryKey_WorkloadType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		input, expected string
	}{
		{"rs.workload_type = ?", "ock.workload_type = ?"},
		{"rs.workload_type != ?", "ock.workload_type != ?"},
		{"rs.workload_type ILIKE ? ESCAPE '\\'", "ock.workload_type ILIKE ? ESCAPE '\\'"},
		{"LOWER(rs.workload_type) = ?", "LOWER(ock.workload_type) = ?"},
		{"LOWER(rs.workload_type) != ?", "LOWER(ock.workload_type) != ?"},
	}
	for _, tc := range cases {
		mapped, ok := remapNativeKeysQueryKey(tc.input)
		assert.True(t, ok, "remapNativeKeysQueryKey(%q) should succeed", tc.input)
		assert.Equal(t, tc.expected, mapped, "remapNativeKeysQueryKey(%q)", tc.input)
	}
}

// #1071: the heavy-timeout predicate. The window keys are on every request, so
// they can never count as narrowing; any other predicate means a real filter.
func TestNativeListUsesHeavyTimeout_KeySet(t *testing.T) {
	window := map[string]interface{}{
		"rs.updated_at >= ?": time.Now().Add(-24 * time.Hour),
		"rs.updated_at < ?":  time.Now(),
		"rs.stale = ?":       false,
	}
	if !NativeListUsesHeavyTimeout(window) {
		t.Fatal("window + stale is the fleet-wide default and must use the heavy timeout")
	}

	window["rs.has_gpu = ?"] = true
	if NativeListUsesHeavyTimeout(window) {
		t.Fatal("has_gpu narrows the scan and must use the regular timeout")
	}
	delete(window, "rs.has_gpu = ?")

	window["rs.namespace ILIKE ? ESCAPE '\\'"] = []string{"%payments%"}
	if NativeListUsesHeavyTimeout(window) {
		t.Fatal("a project filter narrows the scan and must use the regular timeout")
	}
	delete(window, "rs.namespace ILIKE ? ESCAPE '\\'")

	window[TagFiltersQueryKey] = []TagFilter{{Key: "env", Values: []string{"prod"}}}
	if NativeListUsesHeavyTimeout(window) {
		t.Fatal("tag filters go through the org_container_keys join; keep the regular path")
	}
}

// #1071: detailParams holding only rs.stale has nothing to add — the keys leg
// already filters ock.is_stale. The guard is one, not the three copies a botched
// merge left behind.
func TestApplyNativeContainerDetailEligibility_StaleOnlyIsNoOp(t *testing.T) {
	q := &gorm.DB{}
	got := applyNativeContainerDetailEligibility(q, map[string]interface{}{"rs.stale = ?": false})
	if got != q {
		t.Fatal("a stale-only detail map must leave the query untouched")
	}
}

// #1071: a botched merge left the same `if len(args) == 0 { return query }`
// guard three times in a row inside applyNativeContainerDetailEligibility. The
// copies are behaviourally identical, so no runtime test can tell one from
// three — and that is exactly the hazard: editing one copy silently diverges
// from the others. Pin the shape at the source.
func TestApplyNativeContainerDetailEligibility_GuardAppearsOnce(t *testing.T) {
	src, err := os.ReadFile("native_list_keys.go") //nolint:gosec // G304: fixed repo-relative source path
	if err != nil {
		t.Fatalf("reading native_list_keys.go: %v", err)
	}
	body := string(src)
	start := strings.Index(body, "func applyNativeContainerDetailEligibility")
	if start < 0 {
		t.Fatal("applyNativeContainerDetailEligibility not found")
	}
	fn := body[start:]
	if end := strings.Index(fn, "\nfunc "); end >= 0 {
		fn = fn[:end]
	}
	if got := strings.Count(fn, "if len(args) == 0 {"); got != 1 {
		t.Fatalf("applyNativeContainerDetailEligibility has %d copies of the empty-args guard; want exactly 1", got)
	}
}
