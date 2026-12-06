package services

// #1075 leg 1: the DLQ terminal path must move the MANIFEST'S TRACKED rows to
// a terminal state, not a file set re-derived from the dead-lettered message.
// Pre-fix, markDLQFilesFailed re-derived basenames from files/object_keys even
// when metadata.expected_files named more, so the rows it missed stayed
// pending forever and the manifest never settled.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

func dlqMessage(t *testing.T, kafkaMsg types.KafkaMsg) *kafka.Message {
	t.Helper()
	value, err := json.Marshal(kafkaMsg)
	require.NoError(t, err)
	topic := "hccm.ros.events"
	return &kafka.Message{
		TopicPartition: kafka.TopicPartition{Topic: &topic, Partition: 0},
		Key:            []byte("dlq-key"),
		Value:          value,
	}
}

func dlqTestMsg(manifestID string, files []string, expected []string) types.KafkaMsg {
	msg := types.KafkaMsg{
		Request_id:   "dlq-1075",
		B64_identity: "test",
		Files:        files,
	}
	msg.Metadata.Org_id = "dlq-org-1075"
	msg.Metadata.Source_id = "dlq-src-1075"
	msg.Metadata.Cluster_uuid = "550e8400-e29b-41d4-a716-446655440075"
	msg.Metadata.Cluster_alias = "dlq-cluster-1075"
	msg.Metadata.Manifest_id = manifestID
	msg.Metadata.Expected_files = expected
	return msg
}

// The divergence in the issue: the manifest tracked two files (from
// metadata.expected_files at first delivery), but the dead-lettered message
// only names one. Both tracked rows must end failed; pre-fix, the second row
// stayed pending forever.
func TestMarkDLQFilesFailed_DivergentMetadataMarksTheTrackedSet(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const manifestID = "dlq-manifest-divergent-1075"
	first := dlqTestMsg(manifestID,
		[]string{"http://localhost:8888/dlq/a.csv"},
		[]string{"a.csv", "b.csv"})
	require.NoError(t, ensureManifestExpectations(ctx, pool, first))

	// On the DLQ the message declares only a.csv: it disagrees with the set
	// ensureManifestExpectations tracked.
	divergent := dlqTestMsg(manifestID,
		[]string{"http://localhost:8888/dlq/a.csv"},
		[]string{"a.csv"})

	markDLQFilesFailed(logging.GetLogger(), dlqMessage(t, divergent), dlqDispositionRouted, "transient fetch error")

	for _, name := range []string{"a.csv", "b.csv"} {
		status, err := model.GetReportFileStatus(ctx, pool, manifestID, name)
		require.NoError(t, err)
		assert.Equal(t, model.ReportFileFailed, status,
			"%s was tracked for this manifest; a divergent DLQ message must not strand it pending", name)
	}
}

// A sibling file another delivery already completed must not be undone by this
// message's failure.
func TestMarkDLQFilesFailed_PreservesCompletedSibling(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const manifestID = "dlq-manifest-done-sibling-1075"
	msg := dlqTestMsg(manifestID,
		[]string{"http://localhost:8888/dlq/a.csv"},
		[]string{"a.csv", "b.csv"})
	require.NoError(t, ensureManifestExpectations(ctx, pool, msg))
	require.NoError(t, model.MarkReportFileDone(ctx, pool, manifestID, "a.csv"))

	markDLQFilesFailed(logging.GetLogger(), dlqMessage(t, msg), dlqDispositionDropped, "attempts exhausted")

	statusA, err := model.GetReportFileStatus(ctx, pool, manifestID, "a.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileDone, statusA, "a completed file stays done")

	statusB, err := model.GetReportFileStatus(ctx, pool, manifestID, "b.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileFailed, statusB)
}

// #893 shape: the message died before ensureManifestExpectations registered
// anything. The terminal path must still leave a trace — register from the
// message, then mark failed.
func TestMarkDLQFilesFailed_RegistersWhenManifestUntracked(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const manifestID = "dlq-manifest-untracked-1075"
	msg := dlqTestMsg(manifestID,
		[]string{"http://localhost:8888/dlq/late.csv"},
		[]string{"late.csv"})

	markDLQFilesFailed(logging.GetLogger(), dlqMessage(t, msg), dlqDispositionDropped, "DB outage before expectations")

	status, err := model.GetReportFileStatus(ctx, pool, manifestID, "late.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileFailed, status,
		"a message that died before expectation registration still needs a terminal row")
}
