package model_test

// #1026: the snapshot recommendation-quality list must not fail with a SQL
// error for project-scoped identities. snapshot_recommendation_quality is
// cluster-grain (migration 000162 has no namespace column), so the scope
// mirrors the snapshot list handler: cluster grants narrow, project grants
// neither narrow nor deny, and ineligible (settings-only) identities are
// denied.

import (
	"context"
	"fmt"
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
			name:     "project-only identity", // the #1026 reproduction
			perms:    map[string][]string{"openshift.project": {"ns-a"}},
			wantRows: 1,
			ruleOut:  "pre-fix this returned a SQL error (missing FROM-clause entry for table \"rs\") and the endpoint answered 503",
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
