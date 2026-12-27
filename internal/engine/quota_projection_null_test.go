package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// Authoritative quota reprojection reads daily_namespace_quota_digests. Hard
// columns still scan NULL to the unset zero, while used columns must preserve
// the marker-aware distinction between unknown, observed zero, and a legacy
// positive observation.
func TestQueryNamespaceQuotaSnapshotsForNamespaces_NullHardAndUsedColumns(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-quota-null-" + t.Name()
	cluster := "550e8400-e29b-41d4-a716-4466554401f9"
	observed := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	legacy := func(namespace string, row testutil.NamespaceQuotaDigestRow) {
		t.Helper()
		row.OrgID = orgID
		row.ClusterUUID = cluster
		row.Namespace = namespace
		row.ReportDate = observed
		testutil.SeedNamespaceQuotaDigest(t, pool, row)
	}

	// ns-undeclared is the row a namespace emits when it declares no storage or
	// pod quota: those columns — and the limit halves — are NULL.
	legacy("ns-undeclared", testutil.NamespaceQuotaDigestRow{
		CPURequestHard:    ptrInt64(8001),
		CPURequestUsed:    ptrInt64(2003),
		MemoryRequestHard: ptrInt64(17179869185),
		MemoryRequestUsed: ptrInt64(4294967297),
	})
	// ns-declared keeps every column populated with distinct values, so a fix
	// that merely zeroes the whole snapshot cannot pass.
	legacy("ns-declared", testutil.NamespaceQuotaDigestRow{
		CPURequestHard:     ptrInt64(4001),
		CPULimitHard:       ptrInt64(6001),
		MemoryRequestHard:  ptrInt64(8589934593),
		MemoryLimitHard:    ptrInt64(12884901889),
		CPURequestUsed:     ptrInt64(1009),
		CPULimitUsed:       ptrInt64(1507),
		MemoryRequestUsed:  ptrInt64(2147483649),
		MemoryLimitUsed:    ptrInt64(3221225473),
		StorageRequestHard: ptrInt64(1073741825),
		StorageRequestUsed: ptrInt64(268435457),
		PodsHard:           ptrInt64(13),
		PodsUsed:           ptrInt64(5),
	})
	// A legacy zero and a legacy NULL are both ambiguous and therefore
	// unknown, even though the row can carry a valid hard limit.
	legacy("ns-legacy-zero", testutil.NamespaceQuotaDigestRow{
		CPURequestHard:    ptrInt64(1000),
		CPURequestUsed:    ptrInt64(0),
		MemoryRequestHard: ptrInt64(2000),
		MemoryRequestUsed: nil,
	})

	// Presence-v1 rows can distinguish an observed zero from an explicit
	// unknown. They require the real active-fence attestation path.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	presence := func(namespace string, row testutil.NamespaceQuotaDigestRow) {
		t.Helper()
		row.OrgID = orgID
		row.ClusterUUID = cluster
		row.Namespace = namespace
		row.ReportDate = observed
		testutil.SeedNamespaceQuotaDigestPresenceV1(t, pool, row)
	}
	presence("ns-present-zero", testutil.NamespaceQuotaDigestRow{
		CPURequestHard:     ptrInt64(9000),
		CPURequestUsed:     ptrInt64(0),
		MemoryRequestHard:  ptrInt64(10000),
		MemoryRequestUsed:  ptrInt64(0),
		StorageRequestHard: ptrInt64(11000),
		StorageRequestUsed: ptrInt64(0),
		PodsHard:           ptrInt64(12),
		PodsUsed:           ptrInt64(0),
		ObjectCountHard:    ptrInt64(13),
		ObjectCountUsed:    ptrInt64(0),
		UsedInputMask:      int16(libquota.UsedInputCPURequest | libquota.UsedInputMemoryRequest | libquota.UsedInputStorageRequest | libquota.UsedInputPods | libquota.UsedInputObjectCount),
	})
	presence("ns-present-null", testutil.NamespaceQuotaDigestRow{
		CPURequestHard: ptrInt64(7000),
		CPURequestUsed: nil,
		UsedInputMask:  int16(libquota.UsedInputCPURequest),
	})

	snaps, err := QueryNamespaceQuotaSnapshotsForNamespaces(ctx, pool, orgID, cluster,
		libquota.ParseNamespaceRoster("ns-undeclared,ns-declared,ns-legacy-zero,ns-present-zero,ns-present-null"))
	require.NoError(t, err, "a NULL hard/used column must not fail the namespace snapshot read")
	require.Len(t, snaps, 5, "every authoritative namespace row must be returned")

	byNamespace := make(map[string]NamespaceQuotaSnapshot, len(snaps))
	for _, s := range snaps {
		require.NotZero(t, s.LastObservedAt, "last_observed_at is NOT NULL in the table")
		assert.WithinDuration(t, observed, s.LastObservedAt, time.Second, "%s", s.Namespace)
		byNamespace[s.Namespace] = s
	}

	undeclared := byNamespace["ns-undeclared"]
	assert.Equal(t, int64(8001), undeclared.CPURequestHardMC)
	assert.Equal(t, int64(0), undeclared.CPULimitHardMC)
	assert.Equal(t, int64(17179869185), undeclared.MemoryRequestHardBytes)
	assert.Equal(t, int64(0), undeclared.MemoryLimitHardBytes)
	assert.Equal(t, libquota.KnownUsed(2003), undeclared.CPURequestUsedMC)
	assert.Equal(t, libquota.UnknownUsed(), undeclared.CPULimitUsedMC)
	assert.Equal(t, libquota.KnownUsed(4294967297), undeclared.MemoryRequestUsedBytes)
	assert.Equal(t, libquota.UnknownUsed(), undeclared.MemoryLimitUsedBytes)
	assert.Equal(t, int64(0), undeclared.StorageRequestHardBytes)
	assert.Equal(t, libquota.UnknownUsed(), undeclared.StorageRequestUsedBytes)
	assert.Equal(t, int64(0), undeclared.PodsHard)
	assert.Equal(t, libquota.UnknownUsed(), undeclared.PodsUsed)
	assert.Equal(t, libquota.UsedSemanticsLegacy, undeclared.UsedSemantics)

	declared := byNamespace["ns-declared"]
	assert.Equal(t, int64(4001), declared.CPURequestHardMC)
	assert.Equal(t, int64(6001), declared.CPULimitHardMC)
	assert.Equal(t, int64(8589934593), declared.MemoryRequestHardBytes)
	assert.Equal(t, int64(12884901889), declared.MemoryLimitHardBytes)
	assert.Equal(t, libquota.KnownUsed(1009), declared.CPURequestUsedMC)
	assert.Equal(t, libquota.KnownUsed(1507), declared.CPULimitUsedMC)
	assert.Equal(t, libquota.KnownUsed(2147483649), declared.MemoryRequestUsedBytes)
	assert.Equal(t, libquota.KnownUsed(3221225473), declared.MemoryLimitUsedBytes)
	assert.Equal(t, int64(1073741825), declared.StorageRequestHardBytes)
	assert.Equal(t, libquota.KnownUsed(268435457), declared.StorageRequestUsedBytes)
	assert.Equal(t, int64(13), declared.PodsHard)
	assert.Equal(t, libquota.KnownUsed(5), declared.PodsUsed)

	legacyZero := byNamespace["ns-legacy-zero"]
	assert.Equal(t, libquota.UnknownUsed(), legacyZero.CPURequestUsedMC,
		"marker-0 zero is ambiguous and must not become observed zero")
	assert.Equal(t, libquota.UnknownUsed(), legacyZero.MemoryRequestUsedBytes,
		"marker-0 NULL remains unknown")

	presentZero := byNamespace["ns-present-zero"]
	assert.Equal(t, libquota.UsedSemanticsPresenceV1, presentZero.UsedSemantics)
	assert.Equal(t, libquota.KnownUsed(0), presentZero.CPURequestUsedMC)
	assert.Equal(t, libquota.KnownUsed(0), presentZero.MemoryRequestUsedBytes)
	assert.Equal(t, libquota.KnownUsed(0), presentZero.StorageRequestUsedBytes)
	assert.Equal(t, libquota.KnownUsed(0), presentZero.PodsUsed)
	assert.Equal(t, libquota.KnownUsed(0), presentZero.ObjectCountUsed)
	assert.Equal(t, int64(13), presentZero.ObjectCountHard)
	assert.True(t, presentZero.UsedInput.Has(libquota.UsedInputObjectCount))

	presentNull := byNamespace["ns-present-null"]
	assert.Equal(t, libquota.UsedSemanticsPresenceV1, presentNull.UsedSemantics)
	assert.Equal(t, libquota.UnknownUsed(), presentNull.CPURequestUsedMC)
	assert.True(t, presentNull.UsedInput.Has(libquota.UsedInputCPURequest))
}
