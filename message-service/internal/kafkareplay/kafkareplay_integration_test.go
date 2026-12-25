//go:build integration

package kafkareplay_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkareplay"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkatest"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/replay"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

// newSource creates a source and closes it when the test ends. A test that needs
// to start a second source of the same group closes the first one itself, which
// is fine: Close can be called twice.
func newSource(t *testing.T, brokers []string, group, topic string) *kafkareplay.Source {
	t.Helper()

	src, err := kafkareplay.NewSource(brokers, group, topic)
	require.NoError(t, err)
	t.Cleanup(src.Close)
	return src
}

func newPublisher(t *testing.T, brokers []string, topic string) *kafkareplay.Publisher {
	t.Helper()

	pub, err := kafkareplay.NewPublisher(brokers, topic)
	require.NoError(t, err)
	t.Cleanup(pub.Close)
	return pub
}

func poll(t *testing.T, src *kafkareplay.Source) (consumer.Record, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	return src.Poll(ctx)
}

// deadLetter builds a record the way message-service's dead-letter publisher
// writes it: the original key and value, and the reason in a header.
func deadLetter(key, value, reason string) *kgo.Record {
	record := kafkatest.Record(key, value)
	record.Headers = []kgo.RecordHeader{{Key: "reason", Value: []byte(reason)}}
	return record
}

// replayOnce runs a whole replay with a source of its own, and closes the source
// afterwards, so that the next run can join the same group.
func replayOnce(t *testing.T, brokers []string, group, deadLetterTopic, ordersTopic string) int {
	t.Helper()

	src := newSource(t, brokers, group, deadLetterTopic)
	defer src.Close()
	pub := newPublisher(t, brokers, ordersTopic)
	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()

	n, err := replay.Run(ctx, src, pub)

	require.NoError(t, err)
	return n
}

// A dead letter that arrives while the replay runs may be one that the replay
// itself sent back to the dead-letter topic, because message-service rejected
// it again. Reading it too would never end. So the source reads what was in the
// topic when it started, and stops there.
//
// The end of the topic is taken no later than the first Poll returns.
func TestSource_StopsAfterTheDeadLettersThatWereThereWhenItStarted(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(t, brokers, topic, kafkatest.Record("key-1", "value-1"), kafkatest.Record("key-2", "value-2"))
	src := newSource(t, brokers, group, topic)

	first, err := poll(t, src)
	require.NoError(t, err)
	kafkatest.Produce(t, brokers, topic, kafkatest.Record("key-3", "value-3")) // arrives after the start
	second, err := poll(t, src)
	require.NoError(t, err)
	_, err = poll(t, src)

	require.Equal(t, []byte("value-1"), first.Value)
	require.Equal(t, []byte("value-2"), second.Value)
	require.ErrorIs(t, err, replay.ErrCaughtUp, "value-3 came after the start, so it is left for the next run")
}

// One PollFetches call doesn't return the whole topic. Kafka answers a fetch
// with a limited amount of data (the client asks for at most 1 MiB per
// partition, as far as I know franz-go's default), and a dead-letter topic can
// hold much more than that after a long outage. "Caught up" must mean that the
// source has handed out everything that was in the topic when it started, not
// that the first answer ran out.
//
// So the topic needs more data than one answer holds. The values are random
// bytes: Kafka compresses what producers send by default, and a repeated
// character compresses to almost nothing, so 3 MB of it would still fit into
// one answer. 3,000 records of 1 KB of random bytes are about 3 MB on the wire.
func TestSource_HandsOutEveryDeadLetterEvenWhenThereAreMoreThanOneBatch(t *testing.T) {
	const total = 3000
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	records := make([]*kgo.Record, total)
	for i := range records {
		padding := make([]byte, 1000)
		_, err := rand.Read(padding)
		require.NoError(t, err)
		records[i] = kafkatest.Record(fmt.Sprintf("key-%d", i), fmt.Sprintf("%d-%s", i, padding))
	}
	kafkatest.Produce(t, brokers, topic, records...)
	src := newSource(t, brokers, group, topic)

	for i := 0; i < total; i++ {
		record, err := poll(t, src)
		require.NoError(t, err, "dead letter %d of %d", i+1, total)
		require.Equal(t, int64(i), record.Offset)
	}
	_, err := poll(t, src)

	require.ErrorIs(t, err, replay.ErrCaughtUp)
}

func TestSource_AnEmptyTopicIsCaughtUpAtOnce(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	src := newSource(t, brokers, group, topic)

	_, err := poll(t, src)

	require.ErrorIs(t, err, replay.ErrCaughtUp)
}

// The whole thing against a real Kafka: dead letters go in, and the same keys and
// values come out on the orders topic, without the reason of the failure.
func TestReplay_CopiesDeadLettersToTheOrdersTopicWithoutTheirHeaders(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	deadLetterTopic := kafkatest.NewTopic(t, brokers)
	ordersTopic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(
		t, brokers, deadLetterTopic,
		deadLetter("order-10", "event-1", "unknown event type"),
		deadLetter("order-11", "event-2", "user 99 not found"),
	)

	n := replayOnce(t, brokers, group, deadLetterTopic, ordersTopic)

	require.Equal(t, 2, n)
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

// The group remembers how far the replay got, so running it again doesn't send
// the same dead letters a second time. Dead letters that are added later are the
// only ones the next run picks up.
func TestReplay_ARunStartsWhereTheLastOneStopped(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	deadLetterTopic := kafkatest.NewTopic(t, brokers)
	ordersTopic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(t, brokers, deadLetterTopic, deadLetter("order-10", "event-1", "reason"))
	require.Equal(t, 1, replayOnce(t, brokers, group, deadLetterTopic, ordersTopic))

	require.Equal(t, 0, replayOnce(t, brokers, group, deadLetterTopic, ordersTopic), "nothing new to replay")

	kafkatest.Produce(t, brokers, deadLetterTopic, deadLetter("order-11", "event-2", "reason"))
	require.Equal(t, 1, replayOnce(t, brokers, group, deadLetterTopic, ordersTopic), "only the new dead letter")
}
