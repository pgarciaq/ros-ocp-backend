package model_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1174 / V21-LEG1-S14-01: exclude means "neither", not "not both".
//
// composeExistsClauses handed the whole exclude slice to one builder and
// prefixed a single NOT, so exclude[environment]=production combined with
// exclude[team]=legacy emitted NOT (has_env AND has_team). A row tagged
// production and nothing else therefore survived an exclusion naming it.
// The three sibling implementations negate per filter; this one diverged.
//
// The fixture is built so the bug is observable and no incidental property
// can green it: ns-a carries only the first excluded key (the row that
// wrongly survives), ns-b carries both (dropped either way), ns-c carries
// neither (must survive).
func TestTagFilterExistsClause_API_ExcludeAppliesPerFilter(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	schema := setupKokuLabelSchema(t, pool)
	seedDBTagCrossOrgWorld(t, pool, schema)
	useTagSource(t, "api")

	for _, row := range []struct{ namespace, tags string }{
		{dbTagNSA, `{"environment":["production"]}`},
		{dbTagNSB, `{"environment":["production"],"team":["legacy"]}`},
		{dbTagNSC, `{"environment":["staging"]}`},
	} {
		_, err := pool.Exec(context.Background(), `UPDATE org_container_keys SET resolved_tags = $2::jsonb
			WHERE org_id = $1 AND namespace = $3`, testutil.TestOrgID, row.tags, row.namespace)
		require.NoError(t, err)
	}

	filters := []model.TagFilter{
		{Key: "environment", Values: []string{"production"}, Exclude: true},
		{Key: "team", Values: []string{"legacy"}, Exclude: true},
	}
	clause, args, _ := model.TagFilterExistsClause(
		testutil.TestOrgID, "o.cluster_uuid", "o.namespace", filters, 1)
	require.NotEmpty(t, clause)

	// Shape: one NOT EXISTS per exclude. A single NOT over the conjunction is
	// the bug even when a fixture happens not to observe it.
	assert.Equal(t, 2, strings.Count(clause, "NOT EXISTS"),
		"each exclude filter needs its own negated EXISTS, got: %s", clause)
	assert.NotContains(t, clause, "NOT (EXISTS",
		"negating the exclude conjunction is the bug, got: %s", clause)

	got := runExistsClause(t, pool, clause, args...)
	namespaces := make([]string, 0, len(got))
	for _, row := range got {
		namespaces = append(namespaces, row[1])
	}
	assert.ElementsMatch(t, []string{dbTagNSC}, namespaces,
		"exclude must drop ns-a (production only) and ns-b (both); got %v", namespaces)
}
