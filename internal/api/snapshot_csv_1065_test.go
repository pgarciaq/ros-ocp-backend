package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSnapshotRecCSV_ProjectsRestoredPVCCount pins #1065 / V20-LEG1-S01-11: the
// export advertised last_restored_at, a column nothing in the pipeline writes,
// so it was always "". The never_restored classification reads
// restored_pvc_count, which the row already carries; the export now ships that
// instead of a column that could never be populated.
func TestSnapshotRecCSV_ProjectsRestoredPVCCount(t *testing.T) {
	var buf bytes.Buffer
	rows := []SnapshotRecommendationResponse{{
		ClusterUUID:        "11111111-1111-1111-1111-111111111111",
		Namespace:          "team-a",
		SnapshotName:       "nightly-backup",
		SourcePVCName:      "data-pvc",
		RecommendationType: "unused_snapshot",
		AgeDays:            42,
		RestoreSizeBytes:   1 << 30,
		SourcePVCExists:    true,
		RestoredPVCCount:   3,
		CreationTimestamp:  "2026-01-01T00:00:00Z",
		LastReported:       "2026-01-02T00:00:00Z",
		Count:              1,
	}}

	require.NoError(t, generateSnapshotRecCSV(context.Background(), &buf, rows))

	records, err := csv.NewReader(&buf).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 2, "header + one row")

	header := records[0]
	col := func(name string) int {
		for i, h := range header {
			if h == name {
				return i
			}
		}
		t.Fatalf("column %q missing from export header %v", name, header)
		return -1
	}

	assert.NotContains(t, header, "last_restored_at",
		"a column no pipeline stage can populate must not be advertised")

	restoredIdx := col("restored_pvc_count")
	assert.Equal(t, "3", records[1][restoredIdx],
		"the classification's real input must travel with the row")
}
