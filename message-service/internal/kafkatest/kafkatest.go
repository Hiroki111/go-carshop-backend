//go:build integration

// Package kafkatest holds the helpers shared by the integration tests that run
// against a real Kafka. It is compiled only with -tags integration.
//
// Every test gets a topic and a group of its own, with names nobody used before,
// so tests don't see each other's records, and an earlier run can't confuse a
// later one. The broker doesn't create topics by itself (see
// KAFKA_AUTO_CREATE_TOPICS_ENABLE in docker-compose.yaml), so NewTopic does.
package kafkatest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Timeout is how long a test waits for Kafka to do something, such as handing
// out a record to a consumer that has just joined its group.
const Timeout = 15 * time.Second

// Brokers returns the addresses in KAFKA_BROKERS, and skips the test when the
// variable isn't set, e.g. KAFKA_BROKERS=localhost:29092.
func Brokers(t *testing.T) []string {
	t.Helper()

	value := os.Getenv("KAFKA_BROKERS")
	if value == "" {
		t.Skip("KAFKA_BROKERS is not set; start Kafka and set it, e.g. KAFKA_BROKERS=localhost:29092")
	}
	return strings.Split(value, ",")
}

var counter atomic.Int64

// unique returns a name that no other test and no earlier run has used.
func unique(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), counter.Add(1))
}

// NewTopic creates a topic with one partition, so that the order of its records
// is the order they were produced in, and deletes it when the test ends.
func NewTopic(t *testing.T, brokers []string) string {
	t.Helper()

	return NewTopicWithPartitions(t, brokers, 1)
}

// NewTopicWithPartitions is NewTopic for a test that needs several partitions,
// such as one with two consumers that share a topic. Only the records of one
// partition are in order.
func NewTopicWithPartitions(t *testing.T, brokers []string, partitions int32) string {
	t.Helper()

	topic := unique("it-topic")
	adm := admin(t, brokers)

	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	_, err := adm.CreateTopic(ctx, partitions, 1, nil, topic)
	require.NoError(t, err, "create the topic %s", topic)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		_, _ = adm.DeleteTopics(ctx, topic)
	})
	return topic
}

// NewGroup returns the name of a consumer group nobody has used, and deletes the
// group when the test ends. The test's consumers must be closed by then, which
// they are if they were closed with t.Cleanup after calling NewGroup.
func NewGroup(t *testing.T, brokers []string) string {
	t.Helper()

	group := unique("it-group")
	adm := admin(t, brokers)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		_, _ = adm.DeleteGroups(ctx, group)
	})
	return group
}

func admin(t *testing.T, brokers []string) *kadm.Client {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return kadm.NewClient(client)
}

// Record builds a record to produce. Produce sets its topic.
func Record(key, value string) *kgo.Record {
	return &kgo.Record{Key: []byte(key), Value: []byte(value)}
}

// Produce writes the records to the topic, in order, and returns once Kafka has
// acknowledged all of them.
func Produce(t *testing.T, brokers []string, topic string, records ...*kgo.Record) {
	t.Helper()

	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	require.NoError(t, err)
	defer client.Close()

	for _, record := range records {
		record.Topic = topic
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	require.NoError(t, client.ProduceSync(ctx, records...).FirstErr(), "produce to %s", topic)
}

// ProduceTo is Produce for a test that decides which partition each record goes
// to, instead of leaving it to the hash of the key.
func ProduceTo(t *testing.T, brokers []string, topic string, partition int32, records ...*kgo.Record) {
	t.Helper()

	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.RecordPartitioner(kgo.ManualPartitioner()),
	)
	require.NoError(t, err)
	defer client.Close()

	for _, record := range records {
		record.Topic = topic
		record.Partition = partition
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	require.NoError(t, client.ProduceSync(ctx, records...).FirstErr(), "produce to %s, partition %d", topic, partition)
}

// WaitForMembers blocks until the group has exactly n members and is not in the
// middle of a rebalance, so that every member has its partitions.
func WaitForMembers(t *testing.T, brokers []string, group string, n int) {
	t.Helper()

	adm := admin(t, brokers)
	var last string
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		groups, err := adm.DescribeGroups(ctx, group)
		if err != nil {
			last = err.Error()
			return false
		}
		described := groups[group]
		last = fmt.Sprintf("state %s, %d members", described.State, len(described.Members))
		return described.Err == nil && described.State == "Stable" && len(described.Members) == n
	}, Timeout, 100*time.Millisecond, "waiting for %d members in %s; last seen: %s", n, group, last)
}

// ReadAll reads the topic from its first record, without a consumer group, until
// it has n records or Timeout has passed, and returns what it got.
func ReadAll(t *testing.T, brokers []string, topic string, n int) []*kgo.Record {
	t.Helper()

	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	require.NoError(t, err)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()

	var records []*kgo.Record
	for len(records) < n && ctx.Err() == nil {
		fetches := client.PollFetches(ctx)
		if ctx.Err() != nil {
			break
		}
		require.Empty(t, fetches.Errors(), "read from %s", topic)
		fetches.EachRecord(func(record *kgo.Record) { records = append(records, record) })
	}
	return records
}
