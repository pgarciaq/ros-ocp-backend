package vm

import (
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildVMRecWhere_IsNetworkBound(t *testing.T) {
	isBound := true
	where, args := buildVMRecWhere("org-1", VMRecommendationFilters{IsNetworkBound: &isBound})
	assert.Contains(t, where, "is_network_bound = $2")
	require.Len(t, args, 2)
	assert.Equal(t, "org-1", args[0])
	assert.Equal(t, true, args[1])
}

// TestBuildVMRecWhere_CategoryBooleans pins the #961 filter semantics: each
// boolean narrows on the category the response derives the same boolean from,
// and false is the complement. Distinct categories keep a same-value collision
// (all three bound to one column) from passing.
func TestBuildVMRecWhere_CategoryBooleans(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name     string
		filters  VMRecommendationFilters
		clause   string
		category string
	}{
		{"is_idle true", VMRecommendationFilters{IsIdle: &yes}, "category = $2", model.VMCategoryIdle},
		{"is_abandoned true", VMRecommendationFilters{IsAbandoned: &yes}, "category = $2", model.VMCategoryAbandoned},
		{"is_oversized true", VMRecommendationFilters{IsOversized: &yes}, "category = $2", model.VMCategoryOversized},
		{"is_idle false", VMRecommendationFilters{IsIdle: &no}, "category <> $2", model.VMCategoryIdle},
		{"is_abandoned false", VMRecommendationFilters{IsAbandoned: &no}, "category <> $2", model.VMCategoryAbandoned},
		{"is_oversized false", VMRecommendationFilters{IsOversized: &no}, "category <> $2", model.VMCategoryOversized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			where, args := buildVMRecWhere("org-1", tc.filters)
			require.Contains(t, where, tc.clause)
			require.Len(t, args, 2)
			assert.Equal(t, tc.category, args[1])
		})
	}
}

func TestBuildVMRecWhere_CategoryBooleansCombine(t *testing.T) {
	yes := true
	where, args := buildVMRecWhere("org-1", VMRecommendationFilters{IsIdle: &yes, IsOversized: &yes})
	require.Contains(t, where, "category = $2")
	require.Contains(t, where, "category = $3")
	require.Len(t, args, 3)
	assert.Equal(t, model.VMCategoryIdle, args[1])
	assert.Equal(t, model.VMCategoryOversized, args[2])
}

func TestBuildVMRecWhere_GuestOS(t *testing.T) {
	where, args := buildVMRecWhere("org-1", VMRecommendationFilters{GuestOS: "linux,windows"})
	assert.Contains(t, where, "guest_os ILIKE")
	assert.Contains(t, where, " OR ")
	require.Len(t, args, 3)
	assert.Equal(t, "%linux%", args[1])
	assert.Equal(t, "%windows%", args[2])
}

func TestBuildVMRecWhere_TagFilter(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ENABLED", "true")
	t.Setenv("ROS_TAGS_SOURCE", "api")

	where, args := buildVMRecWhere("org-1", VMRecommendationFilters{
		TagFilters: []model.TagFilter{{Key: "environment", Values: []string{"production"}}},
	})
	assert.Contains(t, where, "EXISTS")
	assert.Contains(t, where, "org_container_keys")
	require.GreaterOrEqual(t, len(args), 2)
}
