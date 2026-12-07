package model_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1054: cross-org seeding. Every tag-filter test before this file seeded one
// org, so the inner `ock.org_id` predicates could be deleted with the suites
// still green: a foreign org's row with the same (cluster_uuid, namespace) is
// indistinguishable from none at all.
//
// Only the API-mode paths read org_container_keys.resolved_tags. Those are the
// paths where a foreign org's tag values can satisfy this org's filter, and
// they are the ones guarded here. The db-mode clause builders keep an inner
// ock.org_id as defence in depth — their summary predicates are evaluated in
// this org's tenant schema and see the row only through (cluster_uuid,
// namespace), so removing the predicate is an equivalent mutation no fixture
// can observe (see the comment on tagFilterDBExistsClause).
const (
	crossOrgForeignOrgID = "2222222"

	// The foreign rows reuse org A's (cluster_uuid, namespace) and differ only
	// in workload/container: org_container_keys' PK is
	// (org_id, namespace, workload, container_name), so a same-workload row
	// would collide on the PK instead of demonstrating the leak.
	crossOrgForeignWorkloadA   = "w-foreign-a"
	crossOrgForeignContainerA  = "c-foreign-a"
	crossOrgForeignWorkloadB   = "w-foreign-b"
	crossOrgForeignContainerB  = "c-foreign-b"
	crossOrgProductionTagsJSON = `{"environment":["production"]}`
	crossOrgStagingTagsJSON    = `{"environment":["staging"]}`
)

// seedDBTagCrossOrgWorld builds the org A two-cluster world and adds a second
// org's key rows for the same (cluster, namespace) pairs.
//
// Org A's own pushed tags: ns-b carries environment=production, ns-a and ns-c
// carry staging. A correct api-mode filter therefore returns ns-b only; a
// filter missing the inner org predicate also returns ns-a, because the
// foreign org's row for (cluster A, ns-a) carries production.
//
// In db mode the label summaries are org A's ground truth (ns-a and ns-b both
// production, in window), so the same fixture proves the keys scope there.
func seedDBTagCrossOrgWorld(t *testing.T, pool *pgxpool.Pool, schema string) {
	t.Helper()
	ctx := context.Background()
	seedDBTagTwoClusterWorld(t, pool, schema)

	for _, row := range []struct{ namespace, tags string }{
		{dbTagNSA, crossOrgStagingTagsJSON},
		{dbTagNSB, crossOrgProductionTagsJSON},
		{dbTagNSC, crossOrgStagingTagsJSON},
	} {
		_, err := pool.Exec(ctx, `UPDATE org_container_keys SET resolved_tags = $2::jsonb
			WHERE org_id = $1 AND namespace = $3`, testutil.TestOrgID, row.tags, row.namespace)
		require.NoError(t, err)
	}

	for _, row := range []struct {
		cluster, namespace, workload, container string
	}{
		{dbTagClusterA, dbTagNSA, crossOrgForeignWorkloadA, crossOrgForeignContainerA},
		{dbTagClusterB, dbTagNSB, crossOrgForeignWorkloadB, crossOrgForeignContainerB},
	} {
		_, err := pool.Exec(ctx, `INSERT INTO org_container_keys
			(org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
			VALUES ($1, $2::uuid, $3, $4, 'Deployment', $5, $6::jsonb)`,
			crossOrgForeignOrgID, row.cluster, row.namespace, row.workload, row.container, crossOrgProductionTagsJSON)
		require.NoError(t, err)
	}
}

// useTagSource pins the tags configuration for one test. Without the reset the
// cached source from an earlier test leaks in and the mode-specific builder
// never runs.
func useTagSource(t *testing.T, source string) {
	t.Helper()
	config.ResetTagsForTest()
	t.Cleanup(config.ResetTagsForTest)
	t.Setenv("ROS_TAGS_ENABLED", "true")
	t.Setenv("ROS_TAGS_SOURCE", source)
}

func crossOrgFilters() []model.TagFilter {
	return []model.TagFilter{{Key: "environment", Values: []string{"production"}}}
}

// runExistsClause executes a clause builder's output against org A's key rows.
func runExistsClause(t *testing.T, pool *pgxpool.Pool, clause string, args ...interface{}) [][2]string {
	t.Helper()
	sql := `SELECT o.cluster_uuid::text, o.namespace FROM org_container_keys o
		WHERE o.org_id = '` + testutil.TestOrgID + `' AND ` + clause
	rows, err := pool.Query(context.Background(), sql, args...)
	require.NoError(t, err)
	defer rows.Close()

	var got [][2]string
	for rows.Next() {
		var cluster, namespace string
		require.NoError(t, rows.Scan(&cluster, &namespace))
		got = append(got, [2]string{cluster, namespace})
	}
	require.NoError(t, rows.Err())
	return got
}

// TestTagFilterExistsClause_API_CrossOrgTagsDoNotMatch is the guard for
// tagFilterAPIExistsClause's inner ock.org_id. Deleting it makes org A's
// ns-a row match on a tag only org B pushed.
func TestTagFilterExistsClause_API_CrossOrgTagsDoNotMatch(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	schema := setupKokuLabelSchema(t, pool)
	seedDBTagCrossOrgWorld(t, pool, schema)
	useTagSource(t, "api")

	clause, args, _ := model.TagFilterExistsClause(
		testutil.TestOrgID, "o.cluster_uuid", "o.namespace", crossOrgFilters(), 1)
	require.NotEmpty(t, clause)

	// The foreign row really carries the tag: without this the negative below
	// would pass for the wrong reason (an empty table proves nothing).
	var foreignTags string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT resolved_tags::text FROM org_container_keys WHERE org_id = $1`,
		crossOrgForeignOrgID).Scan(&foreignTags))
	require.Contains(t, foreignTags, "production")

	got := runExistsClause(t, pool, clause, args...)
	assert.ElementsMatch(t, [][2]string{{dbTagClusterB, dbTagNSB}}, got,
		"org A's clause matched %s through org %s's resolved_tags; the inner ock.org_id predicate is missing",
		dbTagNSA, crossOrgForeignOrgID)
}

// TestTagFilterExistsClauseCommaNamespaces_API_CrossOrgTagsDoNotMatch is the
// same guard for the comma-separated-namespaces builder (cluster-quota path).
func TestTagFilterExistsClauseCommaNamespaces_API_CrossOrgTagsDoNotMatch(t *testing.T) {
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
			name:      "org A's own matching namespace",
			cluster:   dbTagClusterB,
			namespace: dbTagNSB,
			want:      true,
			why:       "the clause must still work for this org",
		},
		{
			name:      "namespace tagged only by the foreign org",
			cluster:   dbTagClusterA,
			namespace: dbTagNSA,
			want:      false,
			why:       "org B's resolved_tags must not satisfy org A's filter",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clause, args, _ := model.TagFilterExistsClauseForCommaSeparatedNamespaces(
				testutil.TestOrgID, "'"+tc.cluster+"'", "'"+tc.namespace+"'", crossOrgFilters(), 1)
			require.NotEmpty(t, clause)

			var matched bool
			require.NoError(t, pool.QueryRow(context.Background(), `SELECT `+clause, args...).Scan(&matched))
			assert.Equal(t, tc.want, matched, tc.why)
		})
	}
}

// TestApplyTagFiltersToClusterNamespace_API_CrossOrgTagsDoNotMatch guards the
// same predicate in the gorm helper used by the history and namespace list
// paths. Its subquery is built on database.GetDB(), not the passed session.
func TestApplyTagFiltersToClusterNamespace_API_CrossOrgTagsDoNotMatch(t *testing.T) {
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
		query, testutil.TestOrgID, crossOrgFilters(), "o.cluster_uuid", "o.namespace")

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

	assert.ElementsMatch(t, [][2]string{{dbTagClusterB, dbTagNSB}}, got,
		"org A's list matched %s through org %s's resolved_tags; the inner ock.org_id predicate is missing",
		dbTagNSA, crossOrgForeignOrgID)
}

// TestMatchingContainerKeys_CrossOrgKeysNeverLeak guards the outer scope on
// the raw-pgx keys site (node GPU recommendations). Unlike the clause
// builders this one is observable in both modes, because the leaked rows are
// the foreign org's own keys rather than a match on this org's rows.
func TestMatchingContainerKeys_CrossOrgKeysNeverLeak(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	schema := setupKokuLabelSchema(t, pool)
	seedDBTagCrossOrgWorld(t, pool, schema)

	for _, tc := range []struct {
		source     string
		wantOwnKey [4]string
	}{
		{
			source: "api",
			// api mode reads org A's pushed tags: only ns-b matches.
			wantOwnKey: [4]string{dbTagClusterB, dbTagNSB, "w-b", "c-b"},
		},
		{
			source: "db",
			// db mode reads the label summaries: ns-a and ns-b both match.
			wantOwnKey: [4]string{dbTagClusterA, dbTagNSA, "w-a", "c-a"},
		},
	} {
		t.Run(tc.source, func(t *testing.T) {
			useTagSource(t, tc.source)

			keys, err := model.MatchingContainerKeys(
				context.Background(), pool, testutil.TestOrgID, crossOrgFilters())
			require.NoError(t, err)
			require.NotNil(t, keys, "a nil set matches every key")

			assert.True(t, keys.Contains(tc.wantOwnKey[0], tc.wantOwnKey[1], tc.wantOwnKey[2], tc.wantOwnKey[3]),
				"org A's own matching key must be present — otherwise the negatives below are vacuous")
			assert.False(t, keys.Contains(dbTagClusterA, dbTagNSA, crossOrgForeignWorkloadA, crossOrgForeignContainerA),
				"org %s's key for %s/%s leaked into org A's key set (missing outer ock.org_id)",
				crossOrgForeignOrgID, dbTagClusterA, dbTagNSA)
			assert.False(t, keys.Contains(dbTagClusterB, dbTagNSB, crossOrgForeignWorkloadB, crossOrgForeignContainerB),
				"org %s's key for %s/%s leaked into org A's key set (missing outer ock.org_id)",
				crossOrgForeignOrgID, dbTagClusterB, dbTagNSB)
		})
	}
}
