//go:build integration

package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkatest"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

// deadLetter builds a record the way message-service's dead-letter publisher
// writes it: the original key and value, and the reason in a header.
func deadLetter(key, value, reason string) *kgo.Record {
	record := kafkatest.Record(key, value)
	record.Headers = []kgo.RecordHeader{{Key: "reason", Value: []byte(reason)}}
	return record
}

func TestRun_CopiesTheDeadLettersToTheOrdersTopicAndSaysHowMany(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	deadLetterTopic := kafkatest.NewTopic(t, brokers)
	ordersTopic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(
		t, brokers, deadLetterTopic,
		deadLetter("order-10", "event-1", "unknown event type"),
		deadLetter("order-11", "event-2", "user 99 not found"),
	)
	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	var out bytes.Buffer

	err := run(ctx, lookupFrom(replaySettings(brokers, ordersTopic, deadLetterTopic, group)), &out)

	require.NoError(t, err)
	require.Contains(t, out.String(), "dead letters replayed: 2")
	records := kafkatest.ReadAll(t, brokers, ordersTopic, 2)
	require.Len(t, records, 2)
	require.Equal(t, []byte("order-10"), records[0].Key)
	require.Equal(t, []byte("event-1"), records[0].Value)
	require.Equal(t, []byte("order-11"), records[1].Key)
	require.Equal(t, []byte("event-2"), records[1].Value)
	for _, record := range records {
		require.Empty(t, record.Headers, "the reason of the earlier failure doesn't belong on the new attempt")
	}
}

func TestRun_AnEmptyDeadLetterTopicReplaysNothing(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	deadLetterTopic := kafkatest.NewTopic(t, brokers)
	ordersTopic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	var out bytes.Buffer

	err := run(ctx, lookupFrom(replaySettings(brokers, ordersTopic, deadLetterTopic, group)), &out)

	require.NoError(t, err)
	require.Contains(t, out.String(), "dead letters replayed: 0")
}
