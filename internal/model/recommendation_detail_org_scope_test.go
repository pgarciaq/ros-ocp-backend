package model

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
)

func TestDetailQueries_ScopeByOrgID(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
	require.NoError(t, err)

	database.DB = db
	t.Cleanup(func() { database.DB = nil })

	const orgID = "1234567"
	const recID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	t.Run("legacy container detail", func(t *testing.T) {
		sql := getRecommendationQuery(orgID).
			Where("recommendation_sets.container_id = ?", recID).
			ToSQL(func(tx *gorm.DB) *gorm.DB {
				return tx.First(nil)
			})
		assert.Contains(t, strings.ToLower(sql), "org_id")
		assert.Contains(t, sql, orgID)
		assert.NotContains(t, strings.ToLower(sql), "rh_accounts")
		// #1054: a bare org_id/orgID pair is satisfied by an org-scoped
		// clusters join with the recommendation row unconstrained (the #840
		// shape). Only the qualified predicate proves the row is scoped.
		assert.Contains(t, sql, "recommendation_sets.org_id = ")
	})

	t.Run("legacy namespace detail", func(t *testing.T) {
		sql := getNamespaceRecommendationQuery(orgID).
			Where("namespace_recommendation_sets.id = ?", recID).
			ToSQL(func(tx *gorm.DB) *gorm.DB {
				return tx.First(nil)
			})
		assert.Contains(t, strings.ToLower(sql), "org_id")
		assert.Contains(t, sql, orgID)
		// #1054: the join's `clusters.org_id = namespace_recommendation_sets.org_id`
		// correlation satisfies the unqualified assertions even when the
		// namespace row itself is unscoped.
		assert.Contains(t, sql, "namespace_recommendation_sets.org_id = ")
	})

	t.Run("native container detail", func(t *testing.T) {
		sql := nativeContainerDetailQuery(db, orgID, recID, map[string][]string{"*": {}}).
			ToSQL(func(tx *gorm.DB) *gorm.DB {
				return tx.Find(nil)
			})
		assert.Contains(t, strings.ToLower(sql), "org_id")
		assert.Contains(t, sql, orgID)
		assert.Contains(t, sql, recID)
		assert.NotContains(t, strings.ToLower(sql), "rh_accounts")
		// #840 review W2: the qualified predicate — the clusters join alone
		// supplies a bare org_id and the org value, so an unqualified
		// assertion passes with the recommendation row unconstrained (the
		// tenant-isolation bug shape this suite exists to catch).
		assert.Contains(t, sql, "rs.org_id = ")
	})

	t.Run("native namespace detail", func(t *testing.T) {
		sql := nativeNamespaceDetailQuery(db, orgID, recID, map[string][]string{"*": {}}).
			ToSQL(func(tx *gorm.DB) *gorm.DB {
				return tx.Find(nil)
			})
		assert.Contains(t, strings.ToLower(sql), "org_id")
		assert.Contains(t, sql, orgID)
		assert.Contains(t, sql, recID)
		assert.NotContains(t, strings.ToLower(sql), "rh_accounts")
		// #1054: same masking as native container — the clusters join carries
		// its own org condition, so the qualified namespace predicate is the
		// only proof the recommendation row is scoped.
		assert.Contains(t, sql, "ns.org_id = ")
	})
}
