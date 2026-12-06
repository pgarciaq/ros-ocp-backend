package services

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/sirupsen/logrus"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	kafka_internal "github.com/redhatinsights/ros-ocp-backend/internal/kafka"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

const (
	defaultMaxTransientRetries = 5
	defaultDLQTopic            = "hccm.ros.events.dlq"
	retryCountHeader           = "X-Retry-Count"
	dlqAttemptHeader           = "X-DLQ-Attempts"
	defaultMaxDLQAttempts      = 3
)

const (
	headerOriginalTopic     = "X-Original-Topic"
	headerOriginalPartition = "X-Original-Partition"
	headerFailureReason     = "X-Failure-Reason"
	headerFailedAt          = "X-Failed-At"
)

type kafkaMessageProducer interface {
	Produce(msg *kafka.Message, deliveryChan chan kafka.Event) error
}

type kafkaCommitter interface {
	CommitMessage(m *kafka.Message) ([]kafka.TopicPartition, error)
}

func maxTransientRetries() int {
	cfg := config.GetConfig()
	if cfg.KafkaMaxTransientRetries > 0 {
		return cfg.KafkaMaxTransientRetries
	}
	return defaultMaxTransientRetries
}

func dlqTopicName() string {
	cfg := config.GetConfig()
	if cfg.KafkaDLQTopic != "" {
		return cfg.KafkaDLQTopic
	}
	return defaultDLQTopic
}

func getRetryCount(msg *kafka.Message) int {
	return getHeaderCount(msg, retryCountHeader)
}

func getDLQAttemptCount(msg *kafka.Message) int {
	return getHeaderCount(msg, dlqAttemptHeader)
}

// dlqAttemptBackoff spaces DLQ re-attempts. Overridden to zero in tests.
var dlqAttemptBackoff = func(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}
	d := time.Second << (attempt - 1)
	if d > 8*time.Second {
		return 8 * time.Second
	}
	return d
}

func getHeaderCount(msg *kafka.Message, key string) int {
	if msg == nil {
		return 0
	}
	for _, h := range msg.Headers {
		if h.Key == key {
			n, err := strconv.Atoi(string(h.Value))
			if err != nil {
				return 0
			}
			return n
		}
	}
	return 0
}

func produceToTopicImpl(producer kafkaMessageProducer, msg *kafka.Message, topic string, extraHeaders []kafka.Header) error {
	if msg == nil {
		return fmt.Errorf("kafka message is nil")
	}
	if topic == "" {
		return fmt.Errorf("kafka topic is empty")
	}

	headers := make([]kafka.Header, 0, len(msg.Headers)+len(extraHeaders))
	headers = append(headers, msg.Headers...)
	headers = append(headers, extraHeaders...)

	out := &kafka.Message{
		TopicPartition: kafka.TopicPartition{Topic: &topic, Partition: kafka.PartitionAny},
		Key:            msg.Key,
		Value:          msg.Value,
		Headers:        headers,
	}

	deliveryChan := make(chan kafka.Event, 1)
	if err := producer.Produce(out, deliveryChan); err != nil {
		return fmt.Errorf("produce failed: %w", err)
	}

	e := <-deliveryChan
	m, ok := e.(*kafka.Message)
	if !ok {
		return fmt.Errorf("unexpected delivery event type: %T", e)
	}
	if m.TopicPartition.Error != nil {
		return fmt.Errorf("delivery failed: %w", m.TopicPartition.Error)
	}
	return nil
}

func produceToDLQImpl(producer kafkaMessageProducer, msg *kafka.Message, failureReason string) error {
	topic := msg.TopicPartition.Topic
	partition := msg.TopicPartition.Partition
	originalTopic := ""
	if topic != nil {
		originalTopic = *topic
	}

	extraHeaders := []kafka.Header{
		{Key: headerOriginalTopic, Value: []byte(originalTopic)},
		{Key: headerOriginalPartition, Value: []byte(strconv.Itoa(int(partition)))},
		{Key: headerFailureReason, Value: []byte(failureReason)},
		{Key: headerFailedAt, Value: []byte(time.Now().UTC().Format(time.RFC3339))},
	}
	return produceToTopicImpl(producer, msg, dlqTopicName(), extraHeaders)
}

func produceRetryImpl(producer kafkaMessageProducer, msg *kafka.Message, currentRetryCount int) error {
	topic := msg.TopicPartition.Topic
	if topic == nil || *topic == "" {
		return fmt.Errorf("source topic is missing from message")
	}

	headers := make([]kafka.Header, 0, len(msg.Headers)+1)
	for _, h := range msg.Headers {
		if h.Key == retryCountHeader {
			continue
		}
		headers = append(headers, h)
	}
	headers = append(headers, kafka.Header{
		Key:   retryCountHeader,
		Value: []byte(strconv.Itoa(currentRetryCount + 1)),
	})

	retryMsg := &kafka.Message{
		TopicPartition: msg.TopicPartition,
		Key:            msg.Key,
		Value:          msg.Value,
		Headers:        headers,
	}
	return produceToTopicImpl(producer, retryMsg, *topic, nil)
}

// produceDLQRedeliveryImpl re-queues a message whose DLQ produce failed so the
// DLQ attempt is retried on redelivery. Mirrors produceRetryImpl but carries
// the DLQ attempt count instead of the transient retry count.
func produceDLQRedeliveryImpl(producer kafkaMessageProducer, msg *kafka.Message, attempts int) error {
	topic := msg.TopicPartition.Topic
	if topic == nil || *topic == "" {
		return fmt.Errorf("source topic is missing from message")
	}

	headers := make([]kafka.Header, 0, len(msg.Headers)+1)
	for _, h := range msg.Headers {
		if h.Key == dlqAttemptHeader {
			continue
		}
		headers = append(headers, h)
	}
	headers = append(headers, kafka.Header{
		Key:   dlqAttemptHeader,
		Value: []byte(strconv.Itoa(attempts + 1)),
	})

	retryMsg := &kafka.Message{
		TopicPartition: msg.TopicPartition,
		Key:            msg.Key,
		Value:          msg.Value,
		Headers:        headers,
	}
	return produceToTopicImpl(producer, retryMsg, *topic, nil)
}

// Dispositions recorded in report_file_status.error_message by
// markDLQFilesFailed. They answer the operator's first question after an alert:
// can this file be replayed from the DLQ topic, or does it need a reship?
const (
	// dlqDispositionRouted — the payload reached the DLQ topic; replay from there.
	dlqDispositionRouted = "dlq"
	// dlqDispositionDropped — the payload never reached the DLQ (attempts
	// exhausted, or every produce failed); replay requires a reship/re-upload.
	dlqDispositionDropped = "dlq-drop"
)

// markDLQFilesFailed moves a dropped or dead-lettered message's files to a
// terminal report_file_status row and records the ingestion failure metric.
//
// The failure is applied to the MANIFEST'S TRACKED set — the rows
// ensureManifestExpectations registered — not to a set re-derived from the
// message (#1075). A dead-lettered message used to re-derive basenames from
// files/object_keys even when metadata.expected_files named more; the
// registered rows it missed stayed pending forever and the manifest could
// never settle. When the message's declared set disagrees with the tracked set
// the divergence is logged as an error and the tracked rows are still the ones
// marked: they are the source of truth, and marking a different set would
// strand them again.
//
// Rows already done are left alone — another file's success is not undone by
// this message's failure.
//
// Expectations are registered first when the manifest has no rows yet:
// MarkReportFileFailed is UPDATE-only, and a message that dies before
// ensureManifestExpectations — the October shape, where CreateRHAccount fails
// during a DB outage (#893) — has no row to update. Without this, the terminal
// path would leave no trace of the file at all.
//
// Best-effort: unparsable payloads and missing DB pools are logged and skipped.
func markDLQFilesFailed(log *logrus.Entry, msg *kafka.Message, disposition, reason string) {
	if msg == nil || len(msg.Value) == 0 {
		return
	}
	var kafkaMsg types.KafkaMsg
	if err := json.Unmarshal(msg.Value, &kafkaMsg); err != nil {
		log.Errorf("kafka: unable to parse message for DLQ file marking: %v", err)
		return
	}
	pool := database.GetPool()
	if pool == nil {
		log.Warn("kafka: no DB pool; skipping DLQ file-status marking")
		return
	}
	ctx := context.Background()
	manifestID := manifestIDFromMsg(kafkaMsg)
	declared := expectedFilenamesForMsg(kafkaMsg)

	tracked, err := model.ListReportFileStatuses(ctx, pool, manifestID)
	if err != nil {
		log.Errorf("kafka: unable to read tracked files for DLQ marking (manifest=%s): %v", manifestID, err)
		return
	}
	if len(tracked) == 0 {
		// The message died before expectations were registered (#893).
		if err := model.EnsureReportFileExpectations(ctx, pool, manifestID,
			kafkaMsg.Metadata.Cluster_uuid, kafkaMsg.Metadata.Org_id,
			declared, reportTypeForFilename); err != nil {
			log.Errorf("kafka: unable to register expected files before DLQ marking (manifest=%s): %v", manifestID, err)
			return
		}
		tracked, err = model.ListReportFileStatuses(ctx, pool, manifestID)
		if err != nil {
			log.Errorf("kafka: unable to re-read tracked files for DLQ marking (manifest=%s): %v", manifestID, err)
			return
		}
	} else if onlyDeclared, onlyTracked := filenameSetDifference(declared, tracked); len(onlyDeclared) > 0 || len(onlyTracked) > 0 {
		log.WithFields(logrus.Fields{
			"manifest_id":    manifestID,
			"declared_files": onlyDeclared,
			"tracked_only":   onlyTracked,
		}).Errorf("kafka: DLQ message declares a file set that differs from the manifest's tracked expectations; marking the tracked rows (manifest=%s)", manifestID)
	}

	errMsg := fmt.Sprintf("%s: %s", disposition, reason)
	for _, row := range tracked {
		if row.Status == model.ReportFileDone {
			continue
		}
		if err := model.MarkReportFileFailed(ctx, pool, manifestID, row.Filename, errMsg); err != nil {
			log.Errorf("kafka: failed to record DLQ file failure for %s: %v", row.Filename, err)
			continue
		}
		recordFileFailure(log, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, row.ReportType, "dlq")
	}
}

// filenameSetDifference compares the message's declared filenames with the
// manifest's tracked rows. Returned slices contain the names present on only
// one side, sorted for a stable log line.
func filenameSetDifference(declared []string, tracked []model.ReportFileStatusRow) (onlyDeclared, onlyTracked []string) {
	declaredSet := make(map[string]struct{}, len(declared))
	for _, name := range declared {
		declaredSet[name] = struct{}{}
	}
	trackedSet := make(map[string]struct{}, len(tracked))
	for _, row := range tracked {
		trackedSet[row.Filename] = struct{}{}
	}
	for name := range declaredSet {
		if _, ok := trackedSet[name]; !ok {
			onlyDeclared = append(onlyDeclared, name)
		}
	}
	for name := range trackedSet {
		if _, ok := declaredSet[name]; !ok {
			onlyTracked = append(onlyTracked, name)
		}
	}
	slices.Sort(onlyDeclared)
	slices.Sort(onlyTracked)
	return onlyDeclared, onlyTracked
}

func handleKafkaTransientError(consumer kafkaCommitter, producer kafkaMessageProducer, msg *kafka.Message, kafkaTransientErr error) {
	log := logging.GetLogger()
	if kafkaTransientErr == nil {
		return
	}

	retries := getRetryCount(msg)
	maxRetries := maxTransientRetries()

	if retries >= maxRetries {
		log.Errorf("kafka: message exhausted %d retries (partition=%s), routing to DLQ: %v",
			maxRetries, msg.TopicPartition, kafkaTransientErr)
		attempts := getDLQAttemptCount(msg)
		if attempts >= defaultMaxDLQAttempts {
			log.Errorf("kafka: message exhausted %d DLQ attempts (partition=%s), dropping with alert: %v",
				defaultMaxDLQAttempts, msg.TopicPartition, kafkaTransientErr)
			metrics.KafkaDLQFailedTotal.Inc()
			markDLQFilesFailed(log, msg, dlqDispositionDropped, kafkaTransientErr.Error())
			if consumer != nil {
				if err := kafka_internal.CommitMessage(consumer, msg); err != nil {
					log.Errorf("kafka: unable to commit after DLQ exhaustion: %v", err)
				}
			}
			return
		}
		if wait := dlqAttemptBackoff(attempts); wait > 0 {
			time.Sleep(wait)
		}
		if dlqErr := produceToDLQImpl(producer, msg, kafkaTransientErr.Error()); dlqErr != nil {
			log.Errorf("kafka: DLQ produce attempt %d failed: %v", attempts+1, dlqErr)
			if rerr := produceDLQRedeliveryImpl(producer, msg, attempts); rerr != nil {
				// #803: an uncommitted return is NOT a redelivery guarantee —
				// Kafka commits are cumulative, so the next message's commit
				// would ack this offset and the report would be silently
				// lost. Commit with the DLQ-exhaustion disposition instead
				// (loud loss): the alert fires, the files are marked failed,
				// and the offset is deliberately acked. Commits are a
				// synchronous coordinator round-trip (no local success
				// path), so during a full broker outage the commit blocks
				// and then either succeeds (loud loss — the alert already
				// fired) or fails after a rebalance (redelivery). The
				// zero-loss alternative (a contiguous commit watermark) is
				// filed as #870.
				log.Errorf("kafka: failed to produce DLQ redelivery: %v (committing with alert — an uncommitted return would be silently acked by the next commit, #803)", rerr)
				metrics.KafkaDLQFailedTotal.Inc()
				markDLQFilesFailed(log, msg, dlqDispositionDropped, kafkaTransientErr.Error())
				if consumer != nil {
					if err := kafka_internal.CommitMessage(consumer, msg); err != nil {
						log.Errorf("kafka: unable to commit after DLQ redelivery failure: %v", err)
					}
				}
				return
			}
			if consumer != nil {
				if err := kafka_internal.CommitMessage(consumer, msg); err != nil {
					log.Errorf("kafka: unable to commit after DLQ redelivery produce: %v", err)
				}
			}
			return
		}
		metrics.KafkaDLQMessagesTotal.Inc()
		// #893: a DLQ'd message is a terminal disposition, not a pending one.
		// Mark before the commit so a commit failure cannot hide the file; the
		// payload is on the DLQ topic for replay either way.
		markDLQFilesFailed(log, msg, dlqDispositionRouted, kafkaTransientErr.Error())
		if consumer != nil {
			if err := kafka_internal.CommitMessage(consumer, msg); err != nil {
				log.Errorf("kafka: unable to commit after DLQ: %v", err)
			}
		}
		return
	}

	log.Warnf("kafka: transient error (attempt %d/%d, partition=%s), requeueing: %v",
		retries+1, maxRetries, msg.TopicPartition, kafkaTransientErr)
	metrics.KafkaRetriesTotal.Inc()
	if retryErr := produceRetryImpl(producer, msg, retries); retryErr != nil {
		// #803: same reasoning as the DLQ-redelivery failure above — an
		// uncommitted return would be silently acked by the next message's
		// cumulative commit. Commit with the alert instead (loud loss; see
		// the outage note above); the zero-loss watermark alternative is
		// #870.
		log.Errorf("kafka: failed to produce retry: %v (committing with alert — an uncommitted return would be silently acked by the next commit, #803)", retryErr)
		metrics.KafkaDLQFailedTotal.Inc()
		markDLQFilesFailed(log, msg, dlqDispositionDropped, kafkaTransientErr.Error())
		if consumer != nil {
			if err := kafka_internal.CommitMessage(consumer, msg); err != nil {
				log.Errorf("kafka: unable to commit after retry produce failure: %v", err)
			}
		}
		return
	}
	if consumer != nil {
		if err := kafka_internal.CommitMessage(consumer, msg); err != nil {
			log.Errorf("kafka: unable to commit after retry produce: %v", err)
		}
	}
}

// lazyKafkaProducer resolves the shared producer on first Produce. The
// settlement path only needs it for a retry or DLQ produce, and constructing a
// confluent producer eagerly spawns background goroutines a successful message
// never uses (the package's goleak check catches the leak).
type lazyKafkaProducer struct{}

func (lazyKafkaProducer) Produce(msg *kafka.Message, deliveryChan chan kafka.Event) error {
	return kafka_internal.GetProducer().Produce(msg, deliveryChan)
}

func kafkaProducerForRetry() kafkaMessageProducer {
	return lazyKafkaProducer{}
}
