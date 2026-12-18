package model_test

// #1174 / V21-LEG5-DATA-07: the tag filters' cross-org guard was only ever
// exercised on the include direction.
//
// The include builders have a cross-org negative control: a tag pushed only by
// another org must not satisfy this org's filter. Exclude is the opposite
// predicate over the same subquery and had no such control — the two-org test
// calls only the positive builder, and the executed exclude test seeds one org.
// That matters because exclude fails in the opposite direction: a foreign org's
// row carrying the excluded tag makes NOT EXISTS false, so the caller's own row
// disappears from a list it should stay in. The production predicate is correct
// today; this test is the guard that keeps it correct.
//
// The fixture (seedDBTagCrossOrgWorld) already carries the shape the negative
// control needs: org A's ns-a is staging, and org B has a row for the same
// (cluster A, ns-a) tagged production. Excluding environment=production must
// retain ns-a and ns-c, and drop only ns-b.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func crossOrgExcludeFilters() []model.TagFilter {
	return []model.TagFilter{{Key: "environment", Values: []string{"production"}, Exclude: true}}
}

func TestTagFilterExistsClause_API_ExcludeIgnoresForeignOrgTags(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	schema := setupKokuLabelSchema(t, pool)
	seedDBTagCrossOrgWorld(t, pool, schema)
	useTagSource(t, "api")

	// The foreign row really carries the excluded tag; without this the
	// assertion below could pass because the fixture is empty.
	var foreignTags string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT resolved_tags::text FROM org_container_keys WHERE org_id = $1 AND namespace = $2`,
		crossOrgForeignOrgID, dbTagNSA).Scan(&foreignTags))
	require.Contains(t, foreignTags, "production")

	clause, args, _ := model.TagFilterExistsClause(
		testutil.TestOrgID, "o.cluster_uuid", "o.namespace", crossOrgExcludeFilters(), 1)
	require.NotEmpty(t, clause)
	require.Contains(t, clause, "NOT EXISTS")

	got := runExistsClause(t, pool, clause, args...)
	assert.ElementsMatch(t, [][2]string{{dbTagClusterA, dbTagNSA}, {dbTagClusterC, dbTagNSC}}, got,
		"excluding production must drop org A's ns-b only. Dropping ns-a as well means the exclude subquery "+
			"matched org %s's row at the same (cluster, namespace) — its inner ock.org_id predicate is gone",
		crossOrgForeignOrgID)
}

func TestTagFilterExistsClauseCommaNamespaces_API_ExcludeIgnoresForeignOrgTags(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	schema := setupKokuLabelSchema(t, pool)
	seedDBTagCrossOrgWorld(t, pool, schema)
	useTagSource(t, "api")

	for _, tc := range []struct {
		name      string
		cluster   string
		namespace string
		want      bool
		why       string
	}{
		{
			name:      "org A's own namespace, tagged only by the foreign org",
			cluster:   dbTagClusterA,
			namespace: dbTagNSA,
			want:      true,
			why:       "org A's ns-a is staging; org B's production row must not exclude it",
		},
		{
			name:      "org A's own excluded namespace",
			cluster:   dbTagClusterB,
			namespace: dbTagNSB,
			want:      false,
			why:       "the clause must still exclude this org's own production namespace",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clause, args, _ := model.TagFilterExistsClauseForCommaSeparatedNamespaces(
				testutil.TestOrgID, "'"+tc.cluster+"'", "'"+tc.namespace+"'", crossOrgExcludeFilters(), 1)
			require.NotEmpty(t, clause)

			var retained bool
			require.NoError(t, pool.QueryRow(context.Background(), `SELECT `+clause, args...).Scan(&retained))
			assert.Equal(t, tc.want, retained, tc.why)
		})
	}
}

func TestApplyTagFiltersToClusterNamespace_API_ExcludeIgnoresForeignOrgTags(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	schema := setupKokuLabelSchema(t, pool)
	seedDBTagCrossOrgWorld(t, pool, schema)
	useTagSource(t, "api")

	gdb := testutil.OpenTestGORM(pool)
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() { db.DB = prev })

	query := gdb.Table("org_container_keys o").
		Select("o.cluster_uuid::text, o.namespace").
		Where("o.org_id = ?", testutil.TestOrgID)
	query = model.ApplyTagFiltersToClusterNamespace(
		query, testutil.TestOrgID, crossOrgExcludeFilters(), "o.cluster_uuid", "o.namespace")

	rows, err := query.Rows()
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	var got [][2]string
	for rows.Next() {
		var cluster, namespace string
		require.NoError(t, rows.Scan(&cluster, &namespace))
		got = append(got, [2]string{cluster, namespace})
	}
	require.NoError(t, rows.Err())

	assert.ElementsMatch(t, [][2]string{{dbTagClusterA, dbTagNSA}, {dbTagClusterC, dbTagNSC}}, got,
		"the NOT EXISTS exclude subquery dropped org A's ns-a because org %s's row carries production; "+
			"its inner ock.org_id predicate is missing from the exclude block (tag_filters.go:334-351)",
		crossOrgForeignOrgID)
}
