package kafka

import (
	"fmt"
	"sync"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
)

// #1075: p is a process-wide singleton created on first use. It used to be a
// bare check-then-set on a package global, so with KafkaParallel > 1 the first
// messages of a process on two partitions could both observe nil, both create
// a librdkafka producer (one leaked with live broker connections), and race on
// the write. The mutex makes construction single-flight; CloseProducer serializes
// against it so shutdown cannot swap the global under a reader.
var (
	producerMu sync.Mutex
	p          *kafka.Producer
)

// newProducer constructs the librdkafka producer. A test seam: the concurrent
// first-use test counts constructions without needing a broker.
var newProducer = kafka.NewProducer

// GetProducer returns the shared Kafka producer, initializing it on first use.
// It returns nil when construction fails; the next call retries (a sync.Once
// would pin the failure for the process lifetime).
func GetProducer() *kafka.Producer {
	producerMu.Lock()
	defer producerMu.Unlock()
	if p == nil {
		p = startProducer()
	}
	return p
}

// CloseProducer closes the shared producer if it was initialized.
func CloseProducer() {
	producerMu.Lock()
	defer producerMu.Unlock()
	if p != nil {
		p.Close()
		p = nil
	}
}

func startProducer() *kafka.Producer {
	cfg := config.GetConfig()
	var configMap kafka.ConfigMap

	if cfg.KafkaSASLMechanism != "" {
		configMap = kafka.ConfigMap{
			"bootstrap.servers":        cfg.KafkaBootstrapServers,
			"go.delivery.reports":      true,
			"security.protocol":        cfg.KafkaSecurityProtocol,
			"sasl.mechanism":           cfg.KafkaSASLMechanism,
			"ssl.ca.location":          cfg.KafkaCA,
			"sasl.username":            cfg.KafkaUsername,
			"sasl.password":            cfg.KafkaPassword,
			"allow.auto.create.topics": false,
		}

	} else {
		configMap = kafka.ConfigMap{
			"bootstrap.servers":        cfg.KafkaBootstrapServers,
			"go.delivery.reports":      true,
			"go.logs.channel.enable":   true,
			"allow.auto.create.topics": false,
		}
	}

	producer, err := newProducer(&configMap)
	if err != nil {
		logging.GetLogger().Errorf("Error creating kafka producer: %v", err)
		return nil
	}
	return producer
}

const sendMessageMaxRetries = 3

func SendMessage(msg []byte, topic string, key string) error {
	log := logging.GetLogger()
	producer := GetProducer()
	if producer == nil {
		return fmt.Errorf("kafka producer failed to initialize; cannot send message to topic %s", topic)
	}

	var lastErr error
	for attempt := 0; attempt < sendMessageMaxRetries; attempt++ {
		lastErr = sendMessageOnce(producer, msg, topic, key)
		if lastErr == nil {
			return nil
		}
		if attempt < sendMessageMaxRetries-1 {
			backoff := time.Duration(1<<uint(attempt)) * time.Second
			log.Warnf("SendMessage attempt %d/%d failed (topic=%s, key=%s): %v; retrying in %v",
				attempt+1, sendMessageMaxRetries, topic, key, lastErr, backoff)
			time.Sleep(backoff)
		}
	}
	log.Errorf("SendMessage exhausted %d retries (topic=%s, key=%s): %v", sendMessageMaxRetries, topic, key, lastErr)
	return lastErr
}

func sendMessageOnce(producer *kafka.Producer, msg []byte, topic string, key string) error {
	log := logging.GetLogger()
	delivery_chan := make(chan kafka.Event)
	defer close(delivery_chan)
	err := producer.Produce(&kafka.Message{
		TopicPartition: kafka.TopicPartition{Topic: &topic, Partition: kafka.PartitionAny},
		Key:            []byte(key),
		Value:          []byte(msg),
	}, delivery_chan)
	if err != nil {
		return fmt.Errorf("produce failed: %w", err)
	}
	e := <-delivery_chan
	m, ok := e.(*kafka.Message)
	if !ok {
		return fmt.Errorf("unexpected delivery event type: %T", e)
	}
	if m.TopicPartition.Error != nil {
		return fmt.Errorf("delivery failed: %w", m.TopicPartition.Error)
	}
	log.Debugf("Delivered message to topic %s [%d] at offset %v",
		*m.TopicPartition.Topic, m.TopicPartition.Partition, m.TopicPartition.Offset)
	return nil
}
