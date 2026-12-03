package engine

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// The settings hash gates every cluster recalc: a type whose hash is unchanged
// is skipped wholesale. Idle-detection settings were absent from the payload,
// so a PUT that changed only an idle threshold compared equal and skipped every
// cluster while the response reported the new values (#1102).

const idleHashRecalcOrgID = "org-idle-hash-recalc"

func setupIdleHashRecalcTest(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	config.ResetForTest()
	InitThresholdDefaults(config.GetConfig())
	ClearThresholdSettingsCacheForTest()
	t.Cleanup(ClearThresholdSettingsCacheForTest)

	pool := testutil.SetupTestDB(t) // skips under -short and truncates public tables
	seedClustersForRecalcTest(t, pool, idleHashRecalcOrgID, testutil.TestClusterUUID)
	return pool, context.Background()
}

type recalcRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recalcRecorder) record(_ context.Context, _ *pgxpool.Pool, _, _, recType string) error {
	r.mu.Lock()
	r.calls = append(r.calls, recType)
	r.mu.Unlock()
	return nil
}

func (r *recalcRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

// seedCurrentRecalcHashes writes the pre-change hash for each type, which is
// what a real org holds after its last settings change or ingest.
func seedCurrentRecalcHashes(t *testing.T, pool *pgxpool.Pool, ctx context.Context, recTypes ...string) map[string]string {
	t.Helper()
	hashes := make(map[string]string, len(recTypes))
	for _, recType := range recTypes {
		hash, err := computeThresholdSettingsHash(ctx, pool, idleHashRecalcOrgID, recType)
		require.NoError(t, err)
		require.NoError(t, setClusterRecalcHash(ctx, pool, idleHashRecalcOrgID, testutil.TestClusterUUID, recType, hash))
		hashes[recType] = hash
	}
	return hashes
}

func TestRecalculateThresholdsForOrg_IdleThresholdChangeRecalculates(t *testing.T) {
	pool, ctx := setupIdleHashRecalcTest(t)

	before := seedCurrentRecalcHashes(t, pool, ctx, "container", "gpu", "namespace", "node", "pvc")

	body := json.RawMessage(`{"idle_detection":{"thresholds":{"zombie_cpu_millicores":2,"zombie_peak_millicores":20}}}`)
	require.NoError(t, UpdateIdleDetectionSettings(ctx, pool, idleHashRecalcOrgID, body))

	after, err := computeThresholdSettingsHash(ctx, pool, idleHashRecalcOrgID, "container")
	require.NoError(t, err)
	assert.NotEqual(t, before["container"], after,
		"an idle threshold change must change the container settings hash; "+
			"an unchanged hash is what makes every cluster skip (#1102)")

	rec := &recalcRecorder{}
	restore := SetClusterRecalcFuncForTest(rec.record)
	defer restore()

	for _, recType := range []string{"container", "gpu", "namespace"} {
		RecalculateThresholdsForOrg(ctx, pool, idleHashRecalcOrgID, recType)
	}
	assert.ElementsMatch(t, []string{"container", "gpu", "namespace"}, rec.take(),
		"the types that read idle settings must recalculate after an idle threshold change")

	// node reads librobne/node ThresholdSettings and pvc has no idle_state, so
	// the same PUT must leave their hash unchanged and skip them.
	for _, recType := range []string{"node", "pvc"} {
		RecalculateThresholdsForOrg(ctx, pool, idleHashRecalcOrgID, recType)
	}
	assert.Empty(t, rec.take(), "node and pvc must stay skipped: they do not read idle settings")

	// An identical PUT changes no effective setting and must not recalculate.
	require.NoError(t, UpdateIdleDetectionSettings(ctx, pool, idleHashRecalcOrgID, body))
	for _, recType := range []string{"container", "gpu", "namespace"} {
		RecalculateThresholdsForOrg(ctx, pool, idleHashRecalcOrgID, recType)
	}
	assert.Empty(t, rec.take(), "an identical idle-settings PUT must not recalculate")
}

func TestRecalculateThresholdsForOrg_IdleExclusionsChangeRecalculates(t *testing.T) {
	pool, ctx := setupIdleHashRecalcTest(t)

	seedCurrentRecalcHashes(t, pool, ctx, "container")

	// kube-system is a compiled default; adding kube-public changes the
	// resolved exclusion list the classifier consumes.
	require.NoError(t, UpdateIdleDetectionSettings(ctx, pool, idleHashRecalcOrgID,
		json.RawMessage(`{"idle_detection":{"exclusions":{"namespaces":["kube-public"]}}}`)))

	rec := &recalcRecorder{}
	restore := SetClusterRecalcFuncForTest(rec.record)
	defer restore()

	RecalculateThresholdsForOrg(ctx, pool, idleHashRecalcOrgID, "container")
	assert.Equal(t, []string{"container"}, rec.take(),
		"an exclusion change alters container idle classification, so it must recalculate")
}
