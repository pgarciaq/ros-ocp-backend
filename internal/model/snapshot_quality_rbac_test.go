package model_test

// #1026: the snapshot recommendation-quality list must not fail with a SQL
// error for project-scoped identities. snapshot_recommendation_quality is
// cluster-grain (migration 000162 has no namespace column), so the scope is
// Scope.ClusterGrain: a cluster grant narrows to its clusters, and every
// identity holding no cluster grant — project-only, project-wildcard,
// node-only, settings-only, empty grant — is denied (#1162, owner decision:
// deny rather than narrow, because the rows carry no namespace to narrow by).

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const snapshotQualityRBACOrg = testutil.TestOrgID

// ensureSnapshotQualityPartition creates the monthly partition for ts when the
// fixture month predates the migrations' window (same helper contract as the
// API-level quality tests).
func ensureSnapshotQualityPartition(t *testing.T, pool *pgxpool.Pool, ts time.Time) {
	t.Helper()
	monthStart := time.Date(ts.UTC().Year(), ts.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	part := "snapshot_recommendation_quality_" + monthStart.Format("200601")
	var exists bool
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM pg_class WHERE relname = $1)`, part).Scan(&exists))
	if exists {
		return
	}
	_, err := pool.Exec(context.Background(), fmt.Sprintf(
		`CREATE TABLE %s PARTITION OF snapshot_recommendation_quality FOR VALUES FROM ('%s') TO ('%s')`,
		part, monthStart.Format("2006-01-02"), monthStart.AddDate(0, 1, 0).Format("2006-01-02")))
	require.NoError(t, err)
}

func TestGetSnapshotRecommendationQuality_RBACScope(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	t.Setenv("RBAC_ENABLE", "true")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest) // rebuild config from restored env — no RBACEnabled leak

	const clusterUUID = testutil.TestClusterUUID
	const otherClusterUUID = "22222222-2222-2222-2222-222222222222"
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, snapshotQualityRBACOrg)
	require.NoError(t, err)
	for _, cluster := range []struct{ uuid, alias string }{
		{clusterUUID, "quality-cluster"},
		{otherClusterUUID, "other-cluster"},
	} {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, org_id, last_reported_at)
			VALUES (1, $1::uuid, $2, 'src-quality-rbac', $3, now()) ON CONFLICT DO NOTHING`,
			cluster.uuid, cluster.alias, snapshotQualityRBACOrg)
		require.NoError(t, err)
	}

	now := time.Now().UTC()
	ensureSnapshotQualityPartition(t, pool, now)
	_, err = pool.Exec(ctx, `INSERT INTO snapshot_recommendation_quality
		(measured_at, org_id, cluster_uuid, snapshot_name, adoption_detected, recommendation_age_hours)
		VALUES ($1, $2, $3::uuid, 'snap-rbac', true, 12)`,
		now, snapshotQualityRBACOrg, clusterUUID)
	require.NoError(t, err)

	opts := listoptions.ListOptions{Limit: 10, OrderBy: "q.measured_at", OrderHow: listoptions.OrderDesc}

	cases := []struct {
		name     string
		perms    map[string][]string
		wantRows int
		ruleOut  string
	}{
		{
			// #1026 fixed a SQL error here (empty nsColumn defaulted to
			// rs.namespace, which the q/c join does not have); #1162 changed
			// the answer. A project grant names namespaces and this table
			// stores none, so it is a deny — 0 rows, still without a SQL
			// error, which is what this case keeps pinning.
			name:     "project-only identity is denied",
			perms:    map[string][]string{"openshift.project": {"ns-a"}},
			wantRows: 0,
			ruleOut:  "pre-fix this served the org's cluster-grain quality rows (after #1026 it no longer errored, but it did not deny either)",
		},
		{
			name:     "project wildcard is not a cluster grant",
			perms:    map[string][]string{"openshift.project": {"*"}},
			wantRows: 0,
			ruleOut:  "the #789-era shape read a project wildcard as unscoped and served every cluster",
		},
		{
			name:     "cluster grant for the fixture cluster",
			perms:    map[string][]string{"openshift.cluster": {clusterUUID}},
			wantRows: 1,
		},
		{
			name:     "cluster grant for another cluster",
			perms:    map[string][]string{"openshift.cluster": {otherClusterUUID}},
			wantRows: 0,
		},
		{
			// #951: the bound compares text grants against a uuid column, so
			// PostgreSQL casts and an uppercase grant still matches. The other
			// cluster-grain paths needed canonicalisation because they compare
			// text to text; this one must not lose the property the lattice
			// inherited.
			name:     "uppercase cluster grant still matches",
			perms:    map[string][]string{"openshift.cluster": {strings.ToUpper(clusterUUID)}},
			wantRows: 1,
		},
		{
			name:     "cluster wildcard ignores project grants",
			perms:    map[string][]string{"openshift.cluster": {"*"}, "openshift.project": {"ns-a"}},
			wantRows: 1,
		},
		{
			name:     "settings-only identity is denied",
			perms:    map[string][]string{"settings.read": {"*"}},
			wantRows: 0,
		},
		{
			name:     "eligible identity with an empty cluster grant is denied",
			perms:    map[string][]string{"openshift.node": {"node-a"}, "openshift.cluster": {}},
			wantRows: 0,
		},
		{
			name:     "node-only identity is denied", // #1119
			perms:    map[string][]string{"openshift.node": {"node-a"}},
			wantRows: 0,
			ruleOut:  "pre-fix a node-only grant read org-wide snapshot quality rows",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows, count, err := model.GetSnapshotRecommendationQuality(
				snapshotQualityRBACOrg, opts, map[string]interface{}{}, tc.perms,
			)
			if tc.ruleOut != "" {
				require.NoError(t, err, tc.ruleOut)
			} else {
				require.NoError(t, err)
			}
			assert.Len(t, rows, tc.wantRows)
			assert.Equal(t, tc.wantRows, count)
			if tc.wantRows == 1 {
				assert.Equal(t, "snap-rbac", rows[0].SnapshotName)
			}
		})
	}
}
