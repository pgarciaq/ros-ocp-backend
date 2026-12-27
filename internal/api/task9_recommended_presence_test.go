package api

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// The recommended wire object must consume the formula's transient exactness
// mask, not the scalar values left in the bundle. A known zero and an unknown
// recommendation are both omitted; only known nonzero values are emitted.
func TestTask9RecommendedPresenceUsesTransientKnownMask(t *testing.T) {
	bundle := engine.QuotaResourceBundle{
		CPURequestMillicores: 1000,
		CPULimitMillicores:   0,
		MemoryRequestBytes:   2000,
		MemoryLimitBytes:     3000,
		StorageRequestBytes:  4000,
		Pods:                 5,
	}
	known := libquota.UsedInputCPURequest |
		libquota.UsedInputCPULimit |
		libquota.UsedInputStorageRequest

	namespaceItem := quotaListItemFromRec(QuotaRecommendationListItem{}, engine.QuotaRec{
		Recommended:      bundle,
		RecommendedKnown: known,
	})
	require.NotNil(t, namespaceItem.QuotaRecommended)
	assert.Equal(t, int64(1000), *namespaceItem.QuotaRecommended.CPURequestMillicores)
	assert.Nil(t, namespaceItem.QuotaRecommended.CPULimitMillicores, "known zero must be omitted")
	assert.Nil(t, namespaceItem.QuotaRecommended.MemoryRequestBytes, "unknown must be omitted")
	assert.Nil(t, namespaceItem.QuotaRecommended.MemoryLimitBytes, "unknown must be omitted")
	assert.Equal(t, int64(4000), *namespaceItem.QuotaRecommended.StorageRequestBytes)
	assert.Nil(t, namespaceItem.QuotaRecommended.Pods, "unknown must be omitted")

	namespaceJSON, err := json.Marshal(namespaceItem.QuotaRecommended)
	require.NoError(t, err)
	assert.JSONEq(t, `{"cpu_request_millicores":1000,"storage_request_bytes":4000}`, string(namespaceJSON))

	clusterItem := clusterQuotaListItemFromRec(ClusterQuotaRecommendationListItem{}, engine.ClusterQuotaRec{
		Recommended:             bundle,
		StorageRecommendedBytes: 4000,
		PodsRecommended:         5,
		RecommendedKnown:        known,
	}, "USD")
	require.NotNil(t, clusterItem.QuotaRecommended)
	assert.Equal(t, int64(1000), *clusterItem.QuotaRecommended.CPURequestMillicores)
	assert.Nil(t, clusterItem.QuotaRecommended.CPULimitMillicores, "known zero must be omitted")
	assert.Nil(t, clusterItem.QuotaRecommended.MemoryRequestBytes, "unknown must be omitted")
	assert.Nil(t, clusterItem.QuotaRecommended.MemoryLimitBytes, "unknown must be omitted")
	assert.Equal(t, int64(4000), *clusterItem.QuotaRecommended.StorageRequestBytes)
	assert.Nil(t, clusterItem.QuotaRecommended.Pods, "unknown must be omitted")

	clusterJSON, err := json.Marshal(clusterItem.QuotaRecommended)
	require.NoError(t, err)
	assert.JSONEq(t, `{"cpu_request_millicores":1000,"storage_request_bytes":4000}`, string(clusterJSON))
}
