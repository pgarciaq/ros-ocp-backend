package model

// #1174 / V21-LEG5-DATA-04: the reship dedup reset is tenant-scoped, and the
// fixture has to say so.
//
// ClearSynthManifestStatusForCluster deletes report_file_status rows for a
// cluster's synthesized manifests so reship can re-process the same files. The
// predicate carries org_id. The existing lifecycle test seeds a single org, so
// deleting "org_id = $1 AND" from the DELETE leaves it green — the guard was
// asserting cluster scoping only, on a fixture where tenancy could not be
// observed.
//
// A cluster UUID can be co-registered by two orgs (the same cross-org fixture
// the tag-filter tests use), and each org keeps its own dedup tracking. Without
// the org predicate, one org's reship clears the other's rows: its next upload
// is treated as unseen and reprocessed.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestClearSynthManifestStatusForCluster_IsOrgScoped(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const (
		callerOrg  = "org-reship-caller"
		foreignOrg = "org-reship-foreign"
		cluster    = "cluster-shared-reship"
	)
	reportType := func(string) string { return "container" }

	// Same cluster, one synth manifest per org (report_file_status is keyed by
	// (manifest_id, filename), so the rows cannot share an id and still be two
	// orgs' rows).
	for _, seed := range []struct{ manifest, org string }{
		{"synth-caller-1", callerOrg},
		{"synth-foreign-1", foreignOrg},
	} {
		require.NoError(t, EnsureReportFileExpectations(
			ctx, pool, seed.manifest, cluster, seed.org, []string{"ros.csv"}, reportType))
		require.NoError(t, MarkReportFileDone(ctx, pool, seed.manifest, "ros.csv"))
	}

	cleared, err := ClearSynthManifestStatusForCluster(ctx, pool, callerOrg, cluster)
	require.NoError(t, err)
	assert.Equal(t, int64(1), cleared,
		"only the caller org's synth manifests belong to this reset")

	status, err := GetReportFileStatus(ctx, pool, "synth-caller-1", "ros.csv")
	require.NoError(t, err)
	assert.Empty(t, status, "the caller org's dedup tracking is cleared so reship can re-process")

	foreignStatus, err := GetReportFileStatus(ctx, pool, "synth-foreign-1", "ros.csv")
	require.NoError(t, err)
	assert.Equal(t, ReportFileDone, foreignStatus,
		"another org's reship tracking for the co-registered cluster must survive: dropping org_id from the DELETE would clear it, and that org's next upload would be reprocessed")
}
