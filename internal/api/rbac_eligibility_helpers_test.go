package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #753: helper-level units for the two unexported api-layer RBAC helpers
// whose fall-through granted unrestricted scope to absent-grant identities.

func TestGpuMIGEntryRBACVisible_Eligibility(t *testing.T) {
	t.Setenv("RBAC_ENABLE", "true")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest) // rebuild config from restored env — no RBACEnabled leak into later tests

	// Settings-only: no data-read eligibility (pre-fix: !hasNode → true).
	assert.False(t, gpuMIGEntryRBACVisible("node-a", map[string][]string{"settings.read": {"*"}}),
		"settings-only must not see GPU MIG entries (pre-fix: absent node grant treated as unrestricted)")
	assert.False(t, gpuMIGEntryRBACVisible("node-a", map[string][]string{}),
		"empty permissions must not see GPU MIG entries")

	// Positive controls.
	assert.True(t, gpuMIGEntryRBACVisible("node-a", map[string][]string{"*": {}}),
		"global wildcard stays unrestricted")
	assert.True(t, gpuMIGEntryRBACVisible("node-a", map[string][]string{"openshift.cluster": {testutil.TestClusterUUID}}),
		"cluster-granted user with no node grant inherits the cluster scope (intentional inheritance)")
	assert.True(t, gpuMIGEntryRBACVisible("node-a", map[string][]string{"openshift.node": {"node-a"}}),
		"node-granted user sees their granted node")
	assert.False(t, gpuMIGEntryRBACVisible("node-b", map[string][]string{"openshift.node": {"node-a"}}),
		"node grant does not extend to other nodes")
}

func TestSnapshotRBACFilter_Grain(t *testing.T) {
	t.Setenv("RBAC_ENABLE", "true")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest) // rebuild config from restored env — no RBACEnabled leak into later tests

	// Settings-only: deny (pre-fix: !hasCluster → no restriction).
	_, args, _, deny := snapshotRBACFilter(map[string][]string{"settings.write": {"*"}}, 1)
	assert.True(t, deny,
		"settings-only must be denied snapshot rows (pre-fix: absent cluster grant treated as unrestricted)")
	assert.Empty(t, args)

	// Positive controls.
	_, _, _, deny = snapshotRBACFilter(map[string][]string{"*": {}}, 1)
	assert.False(t, deny, "global wildcard stays unrestricted")

	sql, args, next, deny := snapshotRBACFilter(map[string][]string{"openshift.cluster": {testutil.TestClusterUUID}}, 1)
	require.False(t, deny, "cluster-scoped user is restricted, not denied")
	require.NotEmpty(t, sql, "cluster scope produces a filter clause")
	require.Len(t, args, 1)
	assert.Equal(t, 2, next)

	// Explicit-empty grant: deny (existing behavior — the :311 guard).
	_, _, _, deny = snapshotRBACFilter(map[string][]string{"openshift.cluster": {}}, 1)
	assert.True(t, deny, "explicitly empty cluster grant denies")

	// #1162: snapshot rows are namespace-grain. A project grant used to fall
	// through to "no restriction" (no cluster key) and now bounds the
	// namespace; a node-only identity names no namespace and is denied.
	sql, args, next, deny = snapshotRBACFilter(map[string][]string{"openshift.project": {"ns-a", "ns-b"}}, 1)
	require.False(t, deny, "a project grant narrows, it does not deny")
	assert.Equal(t, " AND namespace = ANY($1::text[])", sql)
	assert.Equal(t, []interface{}{[]string{"ns-a", "ns-b"}}, args)
	assert.Equal(t, 2, next)

	_, _, _, deny = snapshotRBACFilter(map[string][]string{"openshift.node": {"node-a"}}, 1)
	assert.True(t, deny, "a node grant names no namespace, so snapshot rows are not its")

	sql, _, _, deny = snapshotRBACFilter(map[string][]string{"openshift.project": {"*"}}, 1)
	assert.False(t, deny)
	assert.Empty(t, sql, "a project wildcard is every namespace and bounds nothing")

	// Both grants compose: cluster first, then namespace, with the namespace
	// placeholder after the cluster ones.
	sql, args, next, deny = snapshotRBACFilter(map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-a"},
	}, 1)
	require.False(t, deny)
	assert.Equal(t, " AND cluster_uuid IN ($1) AND namespace = ANY($2::text[])", sql)
	assert.Equal(t, []interface{}{testutil.TestClusterUUID, []string{"ns-a"}}, args)
	assert.Equal(t, 3, next)
}
