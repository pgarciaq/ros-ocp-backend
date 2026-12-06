package kafka

// #1075 leg 3: the shared producer was a check-then-init on a package global.
// With KafkaParallel > 1 the first messages of a process on two partitions can
// call GetProducer concurrently, so two librdkafka producers could be created
// (one leaked) and the global written unsynchronized. These tests are
// meaningful under -race as well as without it; the construction count proves
// single-flight even when the race detector is off.

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetProducer_ConcurrentFirstUseCreatesOne(t *testing.T) {
	prevNew := newProducer
	CloseProducer()
	t.Cleanup(func() {
		CloseProducer()
		newProducer = prevNew
	})

	var calls atomic.Int32
	newProducer = func(cm *kafka.ConfigMap) (*kafka.Producer, error) {
		calls.Add(1)
		// Widen the window a pre-fix check-then-set would lose.
		time.Sleep(50 * time.Millisecond)
		return prevNew(cm)
	}

	const workers = 8
	start := make(chan struct{})
	results := make(chan *kafka.Producer, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- GetProducer()
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var first *kafka.Producer
	for got := range results {
		require.NotNil(t, got, "producer construction should succeed with the default broker config")
		if first == nil {
			first = got
			continue
		}
		assert.Same(t, first, got, "every caller must receive the one shared producer")
	}
	assert.Equal(t, int32(1), calls.Load(),
		"concurrent first use must construct exactly one producer; more leaks librdkafka instances")
}

// Construction failure is retried by the next caller. A sync.Once would pin
// the failure for the process lifetime, which is worse than the race it fixes.
func TestGetProducer_RetriesAfterFailedConstruction(t *testing.T) {
	prevNew := newProducer
	CloseProducer()
	t.Cleanup(func() {
		CloseProducer()
		newProducer = prevNew
	})

	var calls atomic.Int32
	newProducer = func(cm *kafka.ConfigMap) (*kafka.Producer, error) {
		if calls.Add(1) == 1 {
			return nil, assert.AnError
		}
		return prevNew(cm)
	}

	assert.Nil(t, GetProducer(), "a failed construction returns nil")
	got := GetProducer()
	require.NotNil(t, got, "the next call retries construction")
	assert.Equal(t, int32(2), calls.Load())
	assert.Same(t, got, GetProducer(), "the successful instance is cached")
	assert.Equal(t, int32(2), calls.Load())
}
