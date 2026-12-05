//go:build integration

package kafkadlq_test

import (
	"context"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkadlq"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkatest"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

func headerValue(record *kgo.Record, name string) (string, bool) {
	for _, header := range record.Headers {
		if header.Key == name {
			return string(header.Value), true
		}
	}
	return "", false
}

func TestPublish_WritesTheOriginalKeyAndValueWithTheReason(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	dlq, err := kafkadlq.New(brokers, topic)
	require.NoError(t, err)
	t.Cleanup(dlq.Close)
	value := []byte(`{"event_id":"event-1","event_type":"order.shipped"}`)

	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	require.NoError(t, dlq.Publish(ctx, []byte("order-10"), value, "unknown event type"))

	records := kafkatest.ReadAll(t, brokers, topic, 1)
	require.Len(t, records, 1)
	require.Equal(t, []byte("order-10"), records[0].Key)
	require.Equal(t, value, records[0].Value)
	reason, ok := headerValue(records[0], "reason")
	require.True(t, ok, "the record has a reason header")
	require.Equal(t, "unknown event type", reason)
}

func TestPublish_SeveralMessagesArriveInOrder(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	dlq, err := kafkadlq.New(brokers, topic)
	require.NoError(t, err)
	t.Cleanup(dlq.Close)

	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	require.NoError(t, dlq.Publish(ctx, []byte("key-1"), []byte("value-1"), "reason-1"))
	require.NoError(t, dlq.Publish(ctx, []byte("key-2"), []byte("value-2"), "reason-2"))

	records := kafkatest.ReadAll(t, brokers, topic, 2)
	require.Len(t, records, 2)
	require.Equal(t, []byte("value-1"), records[0].Value)
	require.Equal(t, []byte("value-2"), records[1].Value)
}

// This one needs no Kafka: nothing listens on port 1. The publisher must fail
// when its context ends, and not wait for a broker forever.
func TestPublish_FailsWhenKafkaCannotBeReached(t *testing.T) {
	dlq, err := kafkadlq.New([]string{"127.0.0.1:1"}, "orders.dlq")
	require.NoError(t, err, "creating the publisher doesn't connect")
	t.Cleanup(dlq.Close)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	start := time.Now()
	err = dlq.Publish(ctx, []byte("key-1"), []byte("value-1"), "reason")

	require.Error(t, err)
	require.Less(t, time.Since(start), 5*time.Second)
}
